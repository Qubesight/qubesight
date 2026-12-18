// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/hostres"
)

const tgb = 1 << 30

// hostSnap: a snapshot measured with the server's /proc, with the data and backup directories on the same file system.
func hostSnap(at time.Time, memPct, cpuAvg, diskPct float64) *hostres.Snapshot {
	total := uint64(1000 * tgb)
	free := uint64(float64(total) * (100 - diskPct) / 100)
	return &hostres.Snapshot{At: at, Available: true, HostProc: true, ProcConfigured: true, PathsConfigured: true,
		Memory: &hostres.Memory{Total: 16 * tgb, Available: uint64(16 * tgb * (100 - memPct) / 100), UsedPercent: memPct, Source: hostres.SourceHost},
		CPU:    &hostres.CPU{BusyPercent: cpuAvg, WindowSec: 60, Avg15: cpuAvg, Avg15Sec: 900, Cores: 8, Source: hostres.SourceHost},
		Disks:  []hostres.Disk{{Name: "data", Also: []string{"backup"}, Label: "/srv/qs/clickhouse", Total: total, Free: free, UsedPercent: diskPct, Source: hostres.SourceHost}}}
}

func TestHostDiskParamsCarryOver(t *testing.T) {
	for _, c := range []struct {
		old        map[string]any
		warn, crit int
	}{
		{map[string]any{"used_percent": float64(85)}, 80, 90}, // default not changed: the approved defaults
		{map[string]any{}, 80, 90},
		{map[string]any{"used_percent": float64(70)}, 65, 70},  // the customer threshold becomes critical
		{map[string]any{"used_percent": float64(95)}, 80, 95},  // warning at most 80
		{map[string]any{"used_percent": float64(250)}, 80, 90}, // invalid: default
	} {
		p := hostDiskParamsFrom(c.old)
		if p["warn_percent"] != c.warn || p["critical_percent"] != c.crit {
			t.Errorf("%v → %v, want warn %d critical %d", c.old, p, c.warn, c.crit)
		}
	}
}

// On a node whose path disk is measured, the ClickHouse fallback is not added (a disk is not counted twice); on an unmeasured node the data disk is ClickHouse.
// If the server's /proc is absent (AM8) memory/CPU is not evaluated; if there are no mounts at all, the AM9 note.
func TestBuildHostNodeSourcesAndFallback(t *testing.T) {
	now := time.Now().UTC()
	ch := []hostres.Disk{hostres.CHDisk([]string{"default"}, 100*tgb, 30*tgb)}
	n := buildHostNode("n1", hostRoleFull, &workerBeat{At: now, HostResources: hostSnap(now, 50, 10, 85)}, ch, now)
	if !n.Measured || n.DiskSource != hostDiskSourcePaths || n.DataDisk != "data" || len(n.Disks) != 1 || !n.MemCPUEvaluated || n.MountsMissing {
		t.Fatalf("paths node = %+v", n)
	}
	old := &hostres.Snapshot{At: now, Available: true, Memory: &hostres.Memory{Total: tgb, UsedPercent: 95, Source: hostres.SourceContainer, Limited: true}, Disks: []hostres.Disk{}}
	n = buildHostNode("n2", hostRoleFull, &workerBeat{At: now, HostResources: old}, ch, now)
	if n.DiskSource != hostDiskSourceCH || n.DataDisk != hostres.CHDataDiskName || len(n.Disks) != 1 || n.MemCPUEvaluated || !n.MountsMissing {
		t.Fatalf("fallback node = %+v", n)
	}
	// Old worker (heartbeat without a measurement) and stale heartbeat: not measured, the disk is still from ClickHouse.
	n = buildHostNode("n3", hostRoleFull, &workerBeat{At: now.Add(-10 * time.Minute), HostResources: hostSnap(now, 1, 1, 1)}, ch, now)
	if n.Measured || n.DiskSource != hostDiskSourceCH || n.Memory != nil {
		t.Fatalf("stale node = %+v", n)
	}
	if w := buildHostNode("w", hostRoleWitness, nil, ch, now); len(w.Disks) != 0 || w.DiskSource != hostDiskSourceNone {
		t.Fatalf("witness = %+v", w)
	}
}

// Disk thresholds per node: warning medium, critical high; data+backup on the same file system is a single alert; no witness.
func TestHostDiskMatchesPerNode(t *testing.T) {
	now := time.Now().UTC()
	v := hostResourcesView{Cluster: true, Nodes: []hostNode{
		buildHostNode("node-1", hostRoleFull, &workerBeat{At: now, HostResources: hostSnap(now, 10, 10, 85)}, nil, now),
		buildHostNode("node-2", hostRoleFull, &workerBeat{At: now, HostResources: hostSnap(now, 10, 10, 92)}, nil, now),
		buildHostNode("node-3", hostRoleFull, &workerBeat{At: now, HostResources: hostSnap(now, 10, 10, 50)}, nil, now),
		{Node: "witness", Role: hostRoleWitness, Disks: []hostres.Disk{{Name: "data", UsedPercent: 99}}},
	}}
	for i := range v.Nodes {
		v.Nodes[i].Guidance = hostGuidance("aws", true, v.Nodes[i].Node)
		v.Nodes[i].DocsURL = hostDocsURL("aws")
	}
	ms := hostDiskMatches(v, 80, 90)
	if len(ms) != 2 {
		t.Fatalf("matches = %d, want 2 (node-1 warn, node-2 critical): %+v", len(ms), ms)
	}
	if ms[0].Fingerprint != "host_disk|node-1|data" || ms[0].Severity != "medium" || ms[1].Fingerprint != "host_disk|node-2|data" || ms[1].Severity != "high" {
		t.Fatalf("fingerprints/severity = %s %s / %s %s", ms[0].Fingerprint, ms[0].Severity, ms[1].Fingerprint, ms[1].Severity)
	}
	if !strings.Contains(ms[1].SummaryEN, "on node-2: extend the EBS data volume") || !strings.Contains(ms[1].SummaryEN, "#grow-the-data-volume-later") ||
		!strings.Contains(ms[1].Summary, "node-2 düğümünde") {
		t.Fatalf("summary does not name the node and the AWS step: %s", ms[1].SummaryEN)
	}
	if alertKindOf(Alert{Evidence: ms[0].Evidence}, "") != "health_host_disk" {
		t.Fatal("evidence shape must map back to health_host_disk")
	}
}

// Memory and CPU only on a node measured with the server's /proc (AM8); no alert even if the container limit is 99%.
func TestHostMemCPUOnlyWithHostProc(t *testing.T) {
	now := time.Now().UTC()
	host := buildHostNode("a", hostRoleFull, &workerBeat{At: now, HostResources: hostSnap(now, 95, 95, 10)}, nil, now)
	cont := hostSnap(now, 99, 99, 10)
	cont.HostProc = false
	cont.Memory.Source, cont.Memory.Limited, cont.CPU.Source = hostres.SourceContainer, true, hostres.SourceContainer
	box := buildHostNode("b", hostRoleFull, &workerBeat{At: now, HostResources: cont}, nil, now)
	v := hostResourcesView{Nodes: []hostNode{host, box}}
	samples := map[string][]hostres.MemSample{}
	for i := 0; i < 11; i++ {
		for _, n := range []string{"a", "b"} {
			samples[n] = append(samples[n], hostres.MemSample{At: now.Add(-time.Duration(i) * time.Minute), UsedPercent: 96})
		}
	}
	mm := hostMemMatches(v, samples, 90, 10, now, "")
	if len(mm) != 1 || mm[0].Fingerprint != "host_mem|a" || !strings.Contains(mm[0].SummaryEN, "memory of the server") {
		t.Fatalf("memory matches = %+v", mm)
	}
	cm := hostCPUMatches(v, 90)
	if len(cm) != 1 || cm[0].Fingerprint != "host_cpu|a" {
		t.Fatalf("cpu matches = %+v", cm)
	}
	if len(hostCPUMatches(v, 96)) != 0 {
		t.Fatal("95% average under a 96% threshold must not alarm")
	}
	if alertKindOf(Alert{Evidence: mm[0].Evidence}, "") != "health_host_memory" || alertKindOf(Alert{Evidence: cm[0].Evidence}, "") != "health_host_cpu" {
		t.Fatal("evidence shapes must map back to their kinds")
	}
}

func TestDiskForecastMatchesAndTexts(t *testing.T) {
	left := 6.0
	fits := false
	f := hostres.Forecast{State: hostres.ForecastOK, GrowthPerDay: 20 * tgb, GuardPercent: 90, DaysLeft: &left, RetentionDays: 90, Fits: &fits, HoldsDays: 30, SuggestRetentionDays: 30}
	n := hostNode{Node: "", Role: hostRoleSingle, DataDisk: "data", Disks: []hostres.Disk{{Name: "data"}}, Forecast: &f, Guidance: hostGuidance("", false, "")}
	ms := diskForecastMatches(hostResourcesView{Nodes: []hostNode{n}}, 14)
	if len(ms) != 1 || ms[0].Fingerprint != "disk_forecast||data" || !strings.Contains(ms[0].TitleEN, "6.0 days") || !strings.Contains(ms[0].SummaryEN, "Does not fit") ||
		!strings.Contains(ms[0].SummaryEN, "extend the volume or free space") {
		t.Fatalf("forecast matches = %+v", ms)
	}
	if alertKindOf(Alert{Evidence: ms[0].Evidence}, "") != "health_disk_forecast" {
		t.Fatal("evidence shape must map back to health_disk_forecast")
	}
	if len(diskForecastMatches(hostResourcesView{Nodes: []hostNode{n}}, 5)) != 0 {
		t.Fatal("6 days left, limit 5: no alarm")
	}
	coll := forecastText(hostres.Forecast{State: hostres.ForecastCollecting, DaysCollected: 1, DaysNeeded: 3})
	if coll.EN != "Collecting data for the forecast: 1 of 3 days" || !strings.Contains(coll.TR, "1 / 3 gün") {
		t.Fatalf("collecting text = %+v", coll)
	}
	yes := true
	fitText := forecastText(hostres.Forecast{State: hostres.ForecastOK, GrowthPerDay: 10 * tgb, DaysLeft: &left, RetentionDays: 30, Fits: &yes, NeedBytes: 300 * tgb, AvailBytes: 350 * tgb})
	if !strings.HasPrefix(fitText.EN, "Fits: a retention of 30 days needs about 300 GB, 350 GB available") {
		t.Fatalf("fits text = %q", fitText.EN)
	}
	unl := forecastText(hostres.Forecast{State: hostres.ForecastOK, GrowthPerDay: 10 * tgb, DaysLeft: &left, GuardPercent: 90, SuggestRetentionDays: 70})
	if !strings.HasPrefix(unl.EN, "About 6.0 more days of logs fit at the current rate (≈ 10.0 GB/day") || !strings.Contains(unl.EN, "retention of ≈ 70 days would fit") {
		t.Fatalf("unlimited text = %q", unl.EN)
	}
}

func TestHostGuidancePerDeployment(t *testing.T) {
	if g := hostGuidance("azure", false, "x"); g.EN != "extend the managed data disk" || hostDocsURL("azure") != "https://qubesight.io/docs/installation/azure/" {
		t.Fatalf("azure = %+v", g)
	}
	if g := hostGuidance("", false, ""); !strings.Contains(g.EN, "set a retention period") || hostDocsURL("") != "" {
		t.Fatalf("plain = %+v", g)
	}
	if memWhat(true).EN != "the container limit" || memWhat(false).EN != "the server" {
		t.Fatal("cgroup wording")
	}
}

// putBeat writes a worker heartbeat to system_settings.
func putBeat(t *testing.T, env alertEnv, host string, b workerBeat) {
	t.Helper()
	raw, _ := json.Marshal(b)
	if _, err := env.pg.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingWorkerBeatPrefix+host, string(raw)); err != nil {
		t.Fatal(err)
	}
}

// End to end (PostgreSQL + ClickHouse): the worker writes the measurement to host_metrics; the endpoint is read by role; the forecast is computed from history; the memory alert
// from history; the old built-in health_disk rule migrates to the new type (the threshold is carried over, running again changes nothing); while a custom rule of the old type
// exists a disk produces a single alert and the old open alert resolves on its own.
func TestHostResourcesEndToEnd(t *testing.T) {
	env := newAlertEnv(t, "health-disk", "health-host-memory", "health-host-cpu", "health-disk-forecast")
	ctx := context.Background()
	a := env.eng.assurance
	now := time.Now().UTC()

	// 1. Worker write: the table is created if absent, one row per disk (data+backup a single disk).
	proc := fstest.MapFS{"meminfo": {Data: []byte("MemTotal: 1048576 kB\nMemAvailable: 524288 kB\n")}, "stat": {Data: []byte("cpu  1 0 0 1 0 0 0 0 0 0\ncpu0 1 0 0 1 0 0 0 0 0 0\n")}}
	hsmp := &hostSampler{c: &hostres.Collector{FS: fstest.MapFS{}, Proc: proc}, ch: env.conn, node: "wtest"}
	if s := hsmp.tick(ctx, now); s == nil || !s.HostProc {
		t.Fatalf("sample = %+v", s)
	}
	var rows uint64
	if err := env.conn.QueryRow(ctx, `SELECT count() FROM host_metrics WHERE node = 'wtest'`).Scan(&rows); err != nil || rows < 1 {
		t.Fatalf("host_metrics rows = %d, %v", rows, err)
	}
	if s2 := hsmp.tick(ctx, now.Add(10*time.Second)); s2 == nil || !s2.At.Equal(now) {
		t.Fatal("a second beat within 55 s must reuse the measurement")
	}

	// 2. This server's heartbeat + history: 5 full days, 10 GB growth per day; memory 95% for the last 12 minutes.
	putBeat(t, env, "c1", workerBeat{Host: "c1", At: now, HostResources: hostSnap(now, 95, 20, 85)})
	today := now.Truncate(24 * time.Hour)
	var hist []hostres.MetricRow
	used := uint64(700 * tgb)
	for d := 5; d >= 1; d-- {
		day := today.AddDate(0, 0, -d)
		hist = append(hist, hostres.MetricRow{TS: day.Add(time.Hour), DiskName: "data", DiskTotal: 1000 * tgb, DiskFree: 1000*tgb - used},
			hostres.MetricRow{TS: day.Add(23 * time.Hour), DiskName: "data", DiskTotal: 1000 * tgb, DiskFree: 1000*tgb - used - 10*tgb})
		used += 10 * tgb
	}
	for i := 0; i < 12; i++ {
		hist = append(hist, hostres.MetricRow{TS: now.Add(-time.Duration(i) * time.Minute).Truncate(time.Second), MemUsedPct: 95, DiskName: "data", DiskTotal: 1000 * tgb, DiskFree: 150 * tgb})
	}
	if err := insertHostMetrics(ctx, env.conn, hist); err != nil {
		t.Fatal(err)
	}
	v := a.hostResources(ctx, true)
	if len(v.Nodes) != 1 || !v.Nodes[0].Measured || v.Nodes[0].DataDisk != "data" || v.Nodes[0].Forecast == nil {
		t.Fatalf("view = %+v", v)
	}
	f := v.Nodes[0].Forecast
	if f.State != hostres.ForecastOK || f.DaysCollected != 5 || f.GrowthPerDay != 10*tgb || f.DaysLeft == nil || *f.DaysLeft != 5 {
		t.Fatalf("forecast = %+v days left %v (want 10 GB/day, (900-850)/10 = 5 days)", f, f.DaysLeft)
	}

	// 3. Endpoint: read roles 200, access manager 403, unauthenticated 401.
	h := newHTTPHarness(t, a)
	for _, r := range []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor} {
		code, body := h.do(r, "u", "GET", "/api/v1/assurance/platform/host-resources", nil)
		nodes, _ := body["nodes"].([]any)
		if code != http.StatusOK || len(nodes) != 1 {
			t.Fatalf("%s: %d %v", r, code, body)
		}
	}
	if code, _ := h.do(auth.RoleAccessManager, "am", "GET", "/api/v1/assurance/platform/host-resources", nil); code != http.StatusForbidden {
		t.Fatalf("access manager: %d", code)
	}
	if code, _ := h.do("", "", "GET", "/api/v1/assurance/platform/host-resources", nil); code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", code)
	}

	// 4. The old built-in rule (as of 2.0.138) migrates to the new type; the customer threshold (70) becomes critical; a second seeding changes nothing.
	if _, err := env.pg.Exec(`UPDATE alert_rules SET kind = 'health_disk', params = '{"used_percent": 70}', name = 'Disk dolu' WHERE id = 'health-disk'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := env.eng.SeedBuiltinRules(ctx); err != nil {
			t.Fatal(err)
		}
		r, err := env.eng.GetRule(ctx, "health-disk")
		if err != nil {
			t.Fatal(err)
		}
		if r.Kind != "health_host_disk" || pInt(r.Params, "critical_percent", 0) != 70 || pInt(r.Params, "warn_percent", 0) != 65 || r.Name != hostDiskRuleName || !r.Enabled {
			t.Fatalf("seed %d: rule = %s %v %q enabled=%v", i, r.Kind, r.Params, r.Name, r.Enabled)
		}
	}

	// 5. One disk does not produce two alerts: a custom rule of the old type with a 1% threshold + the old built-in rule's open "disk|default" alert.
	if _, err := env.eng.SaveRule(ctx, "", RuleInput{Name: "custom old disk", Kind: "health_disk", Category: AlertCatPlatform, Severity: "high", Params: map[string]any{"used_percent": 1}}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.pg.Exec(`INSERT INTO alerts (rule_id, rule_name, category, fingerprint, severity, title, summary, evidence, event_count, status)
		VALUES ('health-disk', 'Disk dolu', 'platform', 'disk|default', 'high', 'Disk dolu: ClickHouse diski "default" %90', '', '{"disk":"default","used_percent":90}', 1, 'open')`); err != nil {
		t.Fatal(err)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var open []string
	rs, err := env.pg.Query(`SELECT a.fingerprint FROM alerts a JOIN alert_rules r ON r.id = a.rule_id WHERE a.status IN ('open','acknowledged')
		AND r.kind IN ('health_disk','health_host_disk') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rs.Next() {
		var fp string
		_ = rs.Scan(&fp)
		open = append(open, fp)
	}
	rs.Close()
	if strings.Join(open, ",") != "host_disk||data" {
		t.Fatalf("open disk alarms = %v, want exactly one (host_disk||data at 85%% ≥ critical 70)", open)
	}
	hd := env.alertsBy(t, "health-disk")
	for _, al := range hd {
		if al.Fingerprint == "host_disk||data" && (al.Severity != "high" || al.Status != "open") {
			t.Fatalf("host disk alarm = %+v", al)
		}
		if al.Fingerprint == "disk|default" && al.Status != "resolved" {
			t.Fatalf("the old built-in alarm must auto-resolve, got %s", al.Status)
		}
	}

	// 6. Memory (95% for 12 minutes, the server's /proc) alert; CPU 20% no alert; forecast 5 days < 14 alert.
	for rule, want := range map[string]string{"health-host-memory": "host_mem|", "health-disk-forecast": "disk_forecast||data"} {
		al := env.alertsBy(t, rule)
		if len(al) != 1 || al[0].Fingerprint != want {
			t.Fatalf("%s alarms = %+v, want %s", rule, al, want)
		}
	}
	if al := env.alertsBy(t, "health-host-cpu"); len(al) != 0 {
		t.Fatalf("cpu alarms = %+v", al)
	}

	// 7. If the heartbeat has no mounts (old compose), the memory alert resolves (is not evaluated) and the disk is measured from ClickHouse.
	box := hostSnap(now, 99, 99, 0)
	box.HostProc, box.ProcConfigured, box.PathsConfigured, box.Disks = false, false, false, []hostres.Disk{}
	box.Memory.Source, box.Memory.Limited = hostres.SourceContainer, true
	putBeat(t, env, "c1", workerBeat{Host: "c1", At: time.Now().UTC(), HostResources: box})
	v = a.hostResources(ctx, false)
	if n := v.Nodes[0]; n.MemCPUEvaluated || !n.MountsMissing || n.DiskSource != hostDiskSourceCH {
		t.Fatalf("no-mount view = %+v", n)
	}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	// The memory alarm resolves; the silence is not silent any more: one open low finding says monitoring is not active (round 9).
	nOpen, resolved := 0, 0
	for _, a := range env.alertsBy(t, "health-host-memory") {
		switch {
		case a.Fingerprint == "host_mem|" && a.Status == "resolved":
			resolved++
		case a.Fingerprint == "host_monitor|" && a.Status == "open" && a.Severity == "low":
			nOpen++
		default:
			t.Fatalf("unexpected alert without the host /proc: %+v", a)
		}
	}
	if nOpen != 1 || resolved != 1 {
		t.Fatalf("memory alarm without the host /proc must resolve and the monitoring finding must open: open=%d resolved=%d", nOpen, resolved)
	}
}

// Lab finding H1 (2.0.139): on an unreplicated ClickHouse the attached ClickHouse's disks are written to the responding node, not to the cluster's source node.
func TestHostLocalNodeIsTheAnsweringNode(t *testing.T) {
	if got := hostLocalNode("node-2", "node-1"); got != "node-2" {
		t.Fatalf("answering node known: got %q", got)
	}
	if got := hostLocalNode(" ", "node-1"); got != "node-1" {
		t.Fatalf("answering node unknown: got %q", got)
	}
}
