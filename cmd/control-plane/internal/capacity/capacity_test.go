// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capacity

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

type goldenCase struct {
	Input struct {
		EPS               float64 `json:"eps"`
		Path              string  `json:"path"`
		SQLMix            string  `json:"sql_mix"`
		EventBytes        int     `json:"event_bytes"`
		RetentionDays     int     `json:"retention_days"`
		BufferHours       float64 `json:"buffer_hours"`
		Compression       string  `json:"compression"`
		CHBytesPerEvent   float64 `json:"ch_bytes_per_event"`
		Headroom          float64 `json:"headroom"`
		QueryCores        float64 `json:"query_cores"`
		QueryRAMGiB       float64 `json:"query_ram_gib"`
		CompressRatio     float64 `json:"compress_ratio"`
		MeasuredWorkerEPS float64 `json:"measured_worker_eps"`
	} `json:"input"`
	Output map[string]any `json:"output"`
}

func near(a, b float64) bool {
	if a == b {
		return true
	}
	return math.Abs(a-b) <= 1e-6*math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
}

// Python (scripts/loadtest/sizing.py) and Go (Recommend) must produce the same plan for the same inputs; Python generates golden.json
// (`python3 scripts/loadtest/sizing.py --write-golden`). If either implementation changes or a coefficient in model.json moves, this test (and the Python-side
// "is the golden file current" test) breaks.
func TestRecommendMatchesThePythonCalculator(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []goldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 40 {
		t.Fatalf("altın dosya eksik görünüyor: %d durum", len(cases))
	}
	confidenceName := map[string]string{ConfidenceMeasured: "ölçüldü", ConfidenceExtrapolated: "uzatma", ConfidenceMeasuredHere: "ölçüldü (bu ortam)"}
	for _, gc := range cases {
		in := Input{EPS: gc.Input.EPS, Path: gc.Input.Path, SQLMix: gc.Input.SQLMix, EventBytes: gc.Input.EventBytes, RetentionDays: gc.Input.RetentionDays, BufferHours: gc.Input.BufferHours,
			Compression: gc.Input.Compression, CHBytesPerEvent: gc.Input.CHBytesPerEvent, Headroom: gc.Input.Headroom, QueryCores: gc.Input.QueryCores, QueryRAMGiB: gc.Input.QueryRAMGiB,
			CompressRatio: gc.Input.CompressRatio, MeasuredWorkerEPS: gc.Input.MeasuredWorkerEPS}
		p := Recommend(in)
		name := func(f string) string { return f }
		_ = name
		label := func() string { b, _ := json.Marshal(gc.Input); return string(b) }()

		num := func(path string, got float64, want any) {
			w, ok := want.(float64)
			if !ok || !near(got, w) {
				t.Errorf("%s: %s = %v, Python %v", label, path, got, want)
			}
		}
		out := gc.Output
		num("capacity_eps", p.CapacityEPS, out["capacity_eps"])
		if confidenceName[p.Confidence] != out["confidence"] {
			t.Errorf("%s: confidence = %s, Python %v", label, p.Confidence, out["confidence"])
		}
		w := out["worker"].(map[string]any)
		num("worker.replicas", float64(p.Worker.Replicas), w["replicas"])
		num("worker.partitions", float64(p.Worker.Partitions), w["partitions"])
		num("worker.capacity_eps", p.Worker.CapacityEPS, w["capacity_eps"])
		num("worker.per_worker_eps", p.Worker.PerWorkerEPS, w["per_worker_eps"])
		num("worker.ram_gib_each", p.Worker.RAMGiBEach, w["ram_gib_each"])
		num("worker.cpu_each", p.Worker.CPUEach, w["cpu_each"])
		if v, ok := out["vector"].(map[string]any); ok {
			if p.Vector == nil {
				t.Errorf("%s: Vector planı yok", label)
			} else {
				num("vector.instances", float64(p.Vector.Instances), v["instances"])
				num("vector.cpu_usage", p.Vector.CPUUsage, v["cpu_usage"])
				num("vector.cpu_reserve", p.Vector.CPUReserve, v["cpu_reserve"])
				num("vector.cpu_limit_each", p.Vector.CPULimitEach, v["cpu_limit_each"])
				num("vector.raw_intake_cpu", p.Vector.RawIntakeCPU, v["raw_intake_cpu"])
			}
		} else if p.Vector != nil {
			t.Errorf("%s: Python'da Vector yok, Go'da var", label)
		}
		ch := out["clickhouse"].(map[string]any)
		num("clickhouse.cpu_ingest_avg", p.ClickHouse.CPUIngestAvg, ch["cpu_ingest_avg"])
		num("clickhouse.cpu_ingest_peak", p.ClickHouse.CPUIngestPeak, ch["cpu_ingest_peak"])
		num("clickhouse.cpu_min", p.ClickHouse.CPUMin, ch["cpu_min"])
		num("clickhouse.cpu_recommended", p.ClickHouse.CPURecommended, ch["cpu_recommended"])
		num("clickhouse.ram_ingest_gib", p.ClickHouse.RAMIngestGiB, ch["ram_ingest_gib"])
		num("clickhouse.ram_min_gib", p.ClickHouse.RAMMinGiB, ch["ram_min_gib"])
		num("clickhouse.ram_recommended_gib", p.ClickHouse.RAMRecommendedGiB, ch["ram_recommended_gib"])
		num("clickhouse.disk_per_day_bytes", p.ClickHouse.DiskPerDayBytes, ch["disk_per_day_bytes"])
		num("clickhouse.disk_total_bytes", p.ClickHouse.DiskTotalBytes, ch["disk_total_bytes"])
		num("clickhouse.bytes_per_event", p.ClickHouse.BytesPerEvent, ch["bytes_per_event"])
		ar := out["archive"].(map[string]any)
		num("archive.cold_years", float64(p.Archive.ColdYears), ar["cold_years"])
		num("archive.bytes_per_row", p.Archive.BytesPerRow, ar["bytes_per_row"])
		num("archive.per_day_bytes", p.Archive.PerDayBytes, ar["per_day_bytes"])
		num("archive.year_bytes", p.Archive.YearBytes, ar["year_bytes"])
		num("archive.total_bytes", p.Archive.TotalBytes, ar["total_bytes"])
		num("archive.witness_vs_node_factor", p.Archive.WitnessFactor, ar["witness_vs_node_factor"])
		rp := out["redpanda"].(map[string]any)
		num("redpanda.cpu", p.Redpanda.CPU, rp["cpu"])
		num("redpanda.cpu_avg", p.Redpanda.CPUAvg, rp["cpu_avg"])
		num("redpanda.smp", float64(p.Redpanda.SMP), rp["smp"])
		num("redpanda.bytes_per_event", p.Redpanda.BytesPerEvent, rp["bytes_per_event"])
		num("redpanda.buffer_bytes", p.Redpanda.BufferBytes, rp["buffer_bytes"])
		num("redpanda.per_day_bytes", p.Redpanda.PerDayBytes, rp["per_day_bytes"])
		num("redpanda.event_bytes", float64(p.Redpanda.EventBytes), rp["event_bytes"])
		if p.Redpanda.Compression != rp["compression"] {
			t.Errorf("%s: redpanda.compression = %s, Python %v", label, p.Redpanda.Compression, rp["compression"])
		}
		hm, ht := out["host_min"].(map[string]any), out["host_total"].(map[string]any)
		num("host_min.cpu", p.HostMin.CPU, hm["cpu"])
		num("host_min.ram_gib", p.HostMin.RAMGiB, hm["ram_gib"])
		num("host_total.cpu", p.HostTotal.CPU, ht["cpu"])
		num("host_total.ram_gib", p.HostTotal.RAMGiB, ht["ram_gib"])
		env := out["env"].(map[string]any)
		if len(env) != len(p.Env) {
			t.Errorf("%s: env anahtar sayısı %d, Python %d (%v / %v)", label, len(p.Env), len(env), p.Env, env)
		}
		for k, v := range env {
			if p.Env[k] != v {
				t.Errorf("%s: env[%s] = %q, Python %v", label, k, p.Env[k], v)
			}
		}
	}
}

func TestMeasuredWorkerCeilingDrivesTheReplicaCount(t *testing.T) {
	ref := Recommend(Input{EPS: 10000, Path: PathKafka})
	slow := Recommend(Input{EPS: 10000, Path: PathKafka, MeasuredWorkerEPS: 3000})
	if slow.Worker.Replicas <= ref.Worker.Replicas {
		t.Fatalf("daha yavaş ölçülen worker daha çok kopya gerektirmeli: %d ≤ %d", slow.Worker.Replicas, ref.Worker.Replicas)
	}
	if slow.Worker.PerWorkerEPS != 3000 || slow.Confidence != ConfidenceMeasuredHere {
		t.Fatalf("ölçülen değer kullanılmadı: %+v %s", slow.Worker, slow.Confidence)
	}
	// If the measured ceiling carries 70% of the target with a single replica, one replica + one partition is enough.
	one := Recommend(Input{EPS: 4000, Path: PathKafka, MeasuredWorkerEPS: 6000})
	if one.Worker.Replicas != 1 || one.Worker.Partitions != 1 {
		t.Fatalf("tek kopya beklenirdi: %+v", one.Worker)
	}
}

func TestSyslogPathAddsVectorAndKafkaPathDoesNot(t *testing.T) {
	if Recommend(Input{EPS: 5000, Path: PathSyslog}).Vector == nil {
		t.Fatal("syslog yolunda Vector planı olmalı")
	}
	if Recommend(Input{EPS: 5000, Path: PathKafka}).Vector != nil {
		t.Fatal("Kafka yolunda Vector planı olmamalı")
	}
	p := Recommend(Input{EPS: 10000, Path: PathSyslog})
	if p.Vector.Instances < 4 || p.CapacityEPS > p.Worker.CapacityEPS {
		t.Fatalf("10 bin satır/sn için birden çok Vector örneği ve Vector sınırlı kapasite beklenirdi: %+v cap=%v", p.Vector, p.CapacityEPS)
	}
}

func TestPlanIsMonotonicAndEnvIsComposeShaped(t *testing.T) {
	prev := Recommend(Input{EPS: 0, Path: PathKafka})
	for eps := 500.0; eps <= 60000; eps += 500 {
		p := Recommend(Input{EPS: eps, Path: PathKafka})
		if p.Worker.Replicas < prev.Worker.Replicas || p.ClickHouse.CPURecommended < prev.ClickHouse.CPURecommended || p.HostTotal.CPU < prev.HostTotal.CPU {
			t.Fatalf("%v olay/sn: plan küçüldü: %+v → %+v", eps, prev, p)
		}
		if p.CapacityEPS < eps/(1-p.Headroom)-1e-6 {
			t.Fatalf("%v olay/sn: planlanan kapasite %v yetersiz", eps, p.CapacityEPS)
		}
		prev = p
	}
	p := Recommend(Input{EPS: 10000, Path: PathSyslog, SQLMix: MixHeavy})
	for _, key := range []string{"WORKER_CPUS", "WORKER_MEMORY", "CLICKHOUSE_CPUS", "CLICKHOUSE_MEMORY", "VECTOR_CPUS", "VECTOR_MEMORY"} {
		if p.Env[key] == "" {
			t.Errorf("env[%s] boş", key)
		}
	}
	if p.Env["WORKER_MEMORY"] != "2G" {
		t.Errorf("ağır SQL'de worker belleği 2G olmalı: %q", p.Env["WORKER_MEMORY"])
	}
}

func TestOverloadFormulas(t *testing.T) {
	s := Overload(10000, 6000, 30000, 10, 2000, 7)
	if s.BacklogEvents != 20000*600 || s.BacklogBytes != 20000*600*2000 {
		t.Fatalf("birikim: %+v", s)
	}
	if s.LagSecondsAtEnd == nil || math.Abs(*s.LagSecondsAtEnd-1200) > 1e-9 {
		t.Fatalf("gecikme: %+v", s.LagSecondsAtEnd)
	}
	if s.DrainSeconds == nil || math.Abs(*s.DrainSeconds-3000) > 1e-9 {
		t.Fatalf("boşalma: %+v", s.DrainSeconds)
	}
	if s.SustainedExpiryDay == nil || math.Abs(*s.SustainedExpiryDay-3.5) > 1e-9 {
		t.Fatalf("saklama aşımı: %+v", s.SustainedExpiryDay)
	}
	if s := Overload(5000, 5000, 9000, 5, 2000, 7); s.DrainSeconds != nil {
		t.Fatal("taban hız kapasiteye eşitken birikim hiç boşalmamalı")
	}
	if s := Overload(7000, 5000, 7000, 10, 2000, 7); s.BacklogEvents != 0 || s.SustainedExpiryDay != nil {
		t.Fatalf("kapasiteyi aşmayan hızda birikim olmamalı: %+v", s)
	}
	if _, err := json.Marshal(Overload(0, 0, 100, 1, 1, 7)); err != nil {
		t.Fatalf("kapasite 0 iken JSON'a yazılabilmeli: %v", err)
	}
}

func TestEveryConstantHasAStatusAndANote(t *testing.T) {
	for name, k := range Constants() {
		if k.Status == "" || k.Note == "" {
			t.Errorf("%s: durum/not boş", name)
		}
	}
	if DefaultHeadroom() <= 0 || DefaultHeadroom() >= 0.9 {
		t.Fatalf("kapasite payı makul olmalı: %v", DefaultHeadroom())
	}
}

// The archive disk plan uses the same formula as clusternode.EstimateArchive (the model value is 0.8 x ClickHouse bytes per row).
func TestArchivePlanFormula(t *testing.T) {
	p := Recommend(Input{EPS: 1000, Path: PathKafka, ColdYears: 5})
	if p.Archive.ColdYears != 5 || !near(p.Archive.BytesPerRow, 0.8*p.ClickHouse.BytesPerEvent) {
		t.Fatalf("%+v", p.Archive)
	}
	const gib = 1 << 30
	day := 1000 * 86400.0 * p.Archive.BytesPerRow
	want := (day*365*5+day*1.45*33+0.5*gib*5)*1.2 + 10*gib
	if math.Abs(p.Archive.TotalBytes-want)/want > 1e-3 {
		t.Fatalf("toplam %v != %v", p.Archive.TotalBytes, want)
	}
	if one := Recommend(Input{EPS: 1000, Path: PathKafka, ColdYears: 1}); one.Archive.TotalBytes >= p.Archive.TotalBytes {
		t.Fatal("yıl arttıkça arşiv büyümeli")
	}
}
