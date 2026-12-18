// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capacity"
	"github.com/qubesight/control-plane/internal/worker"
)

func TestParseComposeSizes(t *testing.T) {
	for in, want := range map[string]float64{"12G": 12, "512M": 0.5, "2T": 2048, "1g": 1, "1.5G": 1.5, "1024m": 1, "512MB": 0.5, "": 0, "abc": 0, "12": 0, "-1G": 0} {
		if got := parseComposeGiB(in); math.Abs(got-want) > 1e-9 {
			t.Errorf("parseComposeGiB(%q) = %v, beklenen %v", in, got, want)
		}
	}
	for in, want := range map[string]float64{"1.0": 1, "0.5": 0.5, " 6 ": 6, "": 0, "0": 0, "-2": 0, "abc": 0, "NaN": 0, "Inf": 0} {
		if got := parseComposeCPUs(in); got != want {
			t.Errorf("parseComposeCPUs(%q) = %v, beklenen %v", in, got, want)
		}
	}
}

func TestServiceReplicasCountsDistinctDNSAddresses(t *testing.T) {
	orig := benchLookupHost
	defer func() { benchLookupHost = orig }()
	cases := []struct {
		host  string
		addrs []string
		err   error
		want  int
		src   string
	}{
		{"worker", []string{"10.0.0.2", "10.0.0.3", "10.0.0.2"}, nil, 2, "dns"},
		{"worker", []string{"10.0.0.2", "fe80::1"}, nil, 1, "dns"}, // the same container's IPv6 does not count as a second replica
		{"worker", []string{"fe80::1", "fe80::2"}, nil, 2, "dns"},
		{"worker", nil, errors.New("no such host"), 1, "assumed"},
		{"worker", []string{}, nil, 1, "assumed"},
		{"127.0.0.1", nil, nil, 1, "assumed"}, // if an IP is given it is not resolved
		{"", nil, nil, 1, "assumed"},
	}
	for _, c := range cases {
		benchLookupHost = func(context.Context, string) ([]string, error) { return c.addrs, c.err }
		if got, src := serviceReplicas(c.host); got != c.want || src != c.src {
			t.Errorf("%+v → %d/%s", c, got, src)
		}
	}
}

// If DNS does not respond the recommendation does not hold up the page: the replica count becomes "assumed (1)" within 2 s.
func TestServiceReplicasGivesUpOnASlowResolver(t *testing.T) {
	orig := benchLookupHost
	defer func() { benchLookupHost = orig }()
	benchLookupHost = func(ctx context.Context, _ string) ([]string, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	started := time.Now()
	n, src := serviceReplicas("worker")
	if n != 1 || src != "assumed" || time.Since(started) > 4*time.Second {
		t.Fatalf("%d %s %v", n, src, time.Since(started))
	}
}

func TestBuildCurrentFindsTheNarrowestStage(t *testing.T) {
	measured := &benchMeasured{EffectiveWorkerEPS: 7200}
	eff := capacity.Constants()["worker_scale_eff"].Value
	// A single worker, Vector unknown -> bottleneck worker.
	c := buildCurrent(benchNow{WorkerReplicas: 1}, measured, capacity.PathSyslog)
	if c.PipelineEPS != 7200 || c.Bottleneck != "worker" || c.VectorEPS != 0 {
		t.Fatalf("tek worker: %+v", c)
	}
	// Many replicas: with the model's scaling efficiency.
	c = buildCurrent(benchNow{WorkerReplicas: 3}, measured, capacity.PathKafka)
	if want := math.Round(7200*3*eff*10) / 10; c.WorkerEPS != want || c.PipelineEPS != want {
		t.Fatalf("üç kopya: %+v (beklenen %v)", c, want)
	}
	// A single Vector with 0.5 CPU on the syslog path ~1,050 lines/s: consistent with the 1,063 measured in the lab; the bottleneck is Vector.
	c = buildCurrent(benchNow{WorkerReplicas: 1, VectorCPU: 0.5, VectorInstances: 1}, measured, capacity.PathSyslog)
	if c.Bottleneck != "vector" || c.PipelineEPS < 1000 || c.PipelineEPS > 1100 || c.PipelineEPS != c.VectorEPS {
		t.Fatalf("0,5 CPU Vector: %+v", c)
	}
	// The per-instance ceiling (model: 3,500) is not exceeded however much the CPU increases: a single Vector is narrower than a single worker (7,200); when the instance count grows the worker becomes the bottleneck.
	c = buildCurrent(benchNow{WorkerReplicas: 1, VectorCPU: 4, VectorInstances: 1}, measured, capacity.PathSyslog)
	if c.VectorEPS != capacity.Constants()["vector_parse_eps"].Value || c.Bottleneck != "vector" {
		t.Fatalf("4 CPU Vector: %+v", c)
	}
	if c3 := buildCurrent(benchNow{WorkerReplicas: 1, VectorCPU: 4, VectorInstances: 3}, measured, capacity.PathSyslog); c3.Bottleneck != "worker" || c3.PipelineEPS != 7200 {
		t.Fatalf("3 Vector örneği: %+v", c3)
	}
	// Two instances double the capacity.
	c2 := buildCurrent(benchNow{WorkerReplicas: 1, VectorCPU: 0.5, VectorInstances: 2}, measured, capacity.PathSyslog)
	if math.Abs(c2.VectorEPS-2*buildCurrent(benchNow{WorkerReplicas: 1, VectorCPU: 0.5, VectorInstances: 1}, measured, capacity.PathSyslog).VectorEPS) > 0.2 {
		t.Fatalf("iki örnek: %+v", c2)
	}
	// On the Kafka path Vector is not counted; if there is no measurement the capacity is unknown (0), Vector alone is not counted as the pipeline.
	if c := buildCurrent(benchNow{WorkerReplicas: 1, VectorCPU: 0.5}, measured, capacity.PathKafka); c.VectorEPS != 0 || c.Bottleneck != "worker" {
		t.Fatalf("kafka yolu: %+v", c)
	}
	if c := buildCurrent(benchNow{WorkerReplicas: 1, VectorCPU: 0.5}, nil, capacity.PathSyslog); c.PipelineEPS != 0 || c.Bottleneck != "" {
		t.Fatalf("ölçüm yok: %+v", c)
	}
}

func gapOf(t *testing.T, gaps []benchGap, component, resource string) benchGap {
	t.Helper()
	for _, g := range gaps {
		if g.Component == component && g.Resource == resource {
			return g
		}
	}
	t.Fatalf("%s/%s satırı yok: %+v", component, resource, gaps)
	return benchGap{}
}

func TestBenchGapsNameWhatToIncrease(t *testing.T) {
	plan := capacity.Recommend(capacity.Input{EPS: 12000, Path: capacity.PathSyslog, SQLMix: capacity.MixSimple, MeasuredWorkerEPS: 7200})
	// A small environment: 1 worker (1 CPU / 1 GiB), ClickHouse 2 CPU / 4 GiB, a single Vector with 0.5 CPU, Redpanda 1 core / 1 GiB, a 4 CPU / 8 GiB machine, 50 GiB free disk.
	n := benchNow{
		WorkerReplicas: 1, ReplicasSrc: "dns", WorkerCPU: 1, WorkerGiB: 1, WorkerSrc: "benchmark",
		CHCPU: 2, CHGiB: 4, CHSrc: "env", CHDiskFree: 50 << 30,
		VectorInstances: 1, VectorCPU: 0.5, VectorGiB: 0.5, VectorSrc: "env",
		RedpandaCPU: 1, RedpandaGiB: 1, RedpandaSrc: "env",
		HostCPUs: 4, HostGiB: 8, HostSrc: "benchmark",
	}
	gaps := benchGaps(plan, n)

	if g := gapOf(t, gaps, "worker", "replicas"); g.Status != "increase" || g.Now != 1 || g.Need != float64(plan.Worker.Replicas) || g.Delta != float64(plan.Worker.Replicas-1) || g.Source != "dns" {
		t.Errorf("worker kopya: %+v", g)
	}
	if g := gapOf(t, gaps, "worker", "cpu"); g.Status != "ok" || g.Key != "WORKER_CPUS" || g.Delta != 0 {
		t.Errorf("worker CPU yeterli olmalı: %+v", g)
	}
	ch := gapOf(t, gaps, "clickhouse", "cpu")
	if ch.Status != "increase" || ch.Key != "CLICKHOUSE_CPUS" || ch.Now != 2 || ch.Need != parseComposeCPUs(plan.Env["CLICKHOUSE_CPUS"]) || math.Abs(ch.Delta-(ch.Need-2)) > 1e-9 {
		t.Errorf("ClickHouse CPU: %+v", ch)
	}
	if g := gapOf(t, gaps, "clickhouse", "ram"); g.Status != "increase" || g.Key != "CLICKHOUSE_MEMORY" || g.Need != parseComposeGiB(plan.Env["CLICKHOUSE_MEMORY"]) {
		t.Errorf("ClickHouse RAM: %+v", g)
	}
	if g := gapOf(t, gaps, "clickhouse", "disk"); g.Status != "increase" || g.Unit != "bytes" || g.Need != plan.ClickHouse.DiskTotalBytes || g.Delta != plan.ClickHouse.DiskTotalBytes-50*(1<<30) {
		t.Errorf("ClickHouse disk: %+v", g)
	}
	if g := gapOf(t, gaps, "vector", "replicas"); g.Status != "increase" || g.Need != float64(plan.Vector.Instances) {
		t.Errorf("Vector örnekleri: %+v", g)
	}
	if g := gapOf(t, gaps, "vector", "cpu"); g.Key != "VECTOR_CPUS" || g.Status != "increase" || g.Need != parseComposeCPUs(plan.Env["VECTOR_CPUS"]) {
		t.Errorf("Vector CPU: %+v", g)
	}
	// Redpanda memory: 1 GiB meets the minimum (measured), does not meet the recommended 2 GiB -> "tight" (a warning), not "increase".
	if g := gapOf(t, gaps, "redpanda", "ram"); g.Key != "REDPANDA_MEMORY" || g.Need != plan.Redpanda.RAMGiB || g.Status != "tight" || g.Min != float64(plan.Redpanda.SMP) {
		t.Errorf("Redpanda RAM: %+v", g)
	}
	if g := gapOf(t, gaps, "redpanda", "cpu"); g.Status != "ok" || g.Key != "REDPANDA_SMP" {
		t.Errorf("Redpanda CPU: %+v", g)
	}
	// Machine: 4 CPU / 8 GiB is below the minimum.
	hc := gapOf(t, gaps, "host", "cpu")
	if hc.Status != "increase" || hc.Min != round2f(plan.HostMin.CPU) || hc.Need != round2f(plan.HostTotal.CPU) {
		t.Errorf("makine CPU: %+v", hc)
	}

	// In a sufficient environment no row is "increase"; unknowns stay "unknown".
	rich := benchNow{
		WorkerReplicas: plan.Worker.Replicas, WorkerCPU: 8, WorkerGiB: 16, CHCPU: 64, CHGiB: 256, CHDiskFree: 1 << 50,
		VectorInstances: plan.Vector.Instances, VectorCPU: 8, VectorGiB: 8, RedpandaCPU: 8, RedpandaGiB: 32, HostCPUs: 128, HostGiB: 512,
	}
	for _, g := range benchGaps(plan, rich) {
		if g.Status != "ok" {
			t.Errorf("zengin ortam: %+v", g)
		}
	}
	// If the machine meets the minimum but not the recommended it is "tight".
	mid := rich
	mid.HostCPUs, mid.HostGiB = int(math.Ceil(plan.HostMin.CPU)), math.Ceil(plan.HostMin.RAMGiB)
	if mid.HostCPUs < int(math.Ceil(plan.HostTotal.CPU)) {
		if g := gapOf(t, benchGaps(plan, mid), "host", "cpu"); g.Status != "tight" || g.Delta <= 0 {
			t.Errorf("tight: %+v", g)
		}
	}
	unknown := benchGaps(plan, benchNow{WorkerReplicas: 1})
	if g := gapOf(t, unknown, "clickhouse", "cpu"); g.Status != "unknown" || g.Delta != 0 || g.Now != 0 {
		t.Errorf("bilinmeyen: %+v", g)
	}
	// On the Kafka path there is no Vector row.
	for _, g := range benchGaps(capacity.Recommend(capacity.Input{EPS: 5000, Path: capacity.PathKafka}), n) {
		if g.Component == "vector" {
			t.Errorf("kafka yolunda Vector satırı olmamalı: %+v", g)
		}
	}
}

// End to end (API): the current environment with the .env limits, the limits the worker read in the measurement and DNS; the capacity as it is and what to increase.
func TestBenchmarkAdmin_RecommendDescribesTheCurrentEnvironment(t *testing.T) {
	orig := benchLookupHost
	defer func() { benchLookupHost = orig }()
	benchLookupHost = func(_ context.Context, host string) ([]string, error) {
		if host == "vector" {
			return []string{"172.20.0.9"}, nil
		}
		return nil, errors.New("unexpected host " + host)
	}
	origHost := benchOwnHost
	defer func() { benchOwnHost = origHost }()
	benchOwnHost = func() (int, float64) { return 99, 99 }

	env := &worker.BenchEnvironment{NumCPU: 8, WorkerCPULimit: 1, WorkerMemoryLimit: 1 << 30, HostMemoryBytes: 16 << 30, DiskFreeBytes: 200 << 30, ClickHouseCPUs: 8, ClickHouseMemoryBytes: 12 << 30}
	run := finishedRun("r1", worker.BenchProfileResult{Profile: "simple", TPSAvg: 8000})
	run.Environment = env
	store := &fakeBenchStore{runs: []worker.BenchStatus{run}}
	h, _ := benchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin, store)
	t.Setenv("LIMIT_CLICKHOUSE_CPUS", "2.0")
	t.Setenv("LIMIT_CLICKHOUSE_MEMORY", "4G")
	t.Setenv("LIMIT_VECTOR_CPUS", "0.5")
	t.Setenv("LIMIT_VECTOR_MEMORY", "512M")
	t.Setenv("LIMIT_REDPANDA_CPUS", "1")
	t.Setenv("LIMIT_REDPANDA_MEMORY", "1G")

	code, _, raw := benchCall(h, "GET", "/api/v1/admin/benchmark/recommend?eps=12000&path=syslog&sql_mix=simple", "")
	var r benchRecommendResponse
	if err := json.Unmarshal([]byte(raw), &r); err != nil || code != http.StatusOK {
		t.Fatalf("%d %v %s", code, err, raw)
	}
	// As it is: worker 8000 x 0.9 = 7200; Vector 0.5 CPU ~1,050 -> the bottleneck is Vector; safely 70% of that.
	if r.Current.WorkerReplicas != 1 || r.Current.WorkerEPS != 7200 || r.Current.Bottleneck != "vector" || r.Current.PipelineEPS != r.Current.VectorEPS {
		t.Fatalf("mevcut kapasite: %+v", r.Current)
	}
	if r.Verdict.State != "scale_out" || r.Verdict.CurrentEPS != r.Current.PipelineEPS || r.Verdict.Bottleneck != "vector" || r.Verdict.SafeEPS >= 1100*0.7+1 {
		t.Fatalf("karar: %+v", r.Verdict)
	}
	if r.Current.HostCPUs != 8 || r.Current.HostMemoryGiB != 16 || r.Current.HostSource != "benchmark" {
		t.Fatalf("makine: %+v", r.Current)
	}
	byKey := map[string]benchGap{}
	for _, g := range r.Gaps {
		byKey[g.Component+"/"+g.Resource] = g
	}
	if g := byKey["worker/cpu"]; g.Source != "benchmark" || g.Now != 1 || g.Status != "ok" {
		t.Errorf("worker CPU (cgroup sınırı ölçümden): %+v", g)
	}
	if g := byKey["clickhouse/cpu"]; g.Source != "env" || g.Now != 2 || g.Status != "increase" || g.Key != "CLICKHOUSE_CPUS" {
		t.Errorf("ClickHouse CPU (.env sınırı): %+v", g)
	}
	// The default retention is unlimited (Settings > Data Lifecycle): no "required disk"; the daily need and how many days the free disk will last are given.
	if g := byKey["clickhouse/disk"]; g.Now != float64(200<<30) || g.Status != "unlimited" || g.Need != 0 {
		t.Errorf("disk (süresiz): %+v", g)
	}
	if r.Disk.RetentionDays != 0 || r.Disk.RetentionSource != "lifecycle" || r.Disk.PerDayBytes <= 0 || r.Disk.NeedBytes != 0 || r.Disk.DaysFit <= 0 || r.Disk.GuardAction != "pause_new" {
		t.Errorf("disk bloğu (süresiz): %+v", r.Disk)
	}
	// When a retention period is given the required disk is computed and if it is not enough "increase" is said.
	_, _, raw90 := benchCall(h, "GET", "/api/v1/admin/benchmark/recommend?eps=12000&path=syslog&sql_mix=simple&retention_days=90", "")
	var r90 benchRecommendResponse
	if err := json.Unmarshal([]byte(raw90), &r90); err != nil {
		t.Fatal(err)
	}
	for _, g := range r90.Gaps {
		if g.Component == "clickhouse" && g.Resource == "disk" && (g.Status != "increase" || g.Need <= g.Now) {
			t.Errorf("disk (90 gün): %+v", g)
		}
	}
	if r90.Disk.RetentionDays != 90 || r90.Disk.NeedBytes <= 0 {
		t.Errorf("disk bloğu (90 gün): %+v", r90.Disk)
	}
	if g := byKey["vector/replicas"]; g.Now != 1 || g.Status != "increase" || g.Source != "dns" {
		t.Errorf("Vector örnekleri: %+v", g)
	}
	if g := byKey["redpanda/ram"]; g.Now != 1 || g.Source != "env" {
		t.Errorf("Redpanda: %+v", g)
	}

	// Even when there is no measurement the component rows come (unknowns "unknown"), the decision "unknown".
	h2, _ := benchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin, &fakeBenchStore{})
	_, _, raw = benchCall(h2, "GET", "/api/v1/admin/benchmark/recommend?eps=12000&path=kafka", "")
	var none benchRecommendResponse
	_ = json.Unmarshal([]byte(raw), &none)
	if none.Verdict.State != "unknown" || none.Current.PipelineEPS != 0 || len(none.Gaps) == 0 {
		t.Fatalf("ölçümsüz: %+v / %d satır", none.Verdict, len(none.Gaps))
	}
	if none.Current.HostSource != "control-plane" || none.Current.HostCPUs != 99 {
		t.Fatalf("makine control-plane'den okunmalı: %+v", none.Current)
	}
}
