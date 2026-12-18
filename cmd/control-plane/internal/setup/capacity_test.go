// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/capacity"
)

func TestCapacitySpecNormalize(t *testing.T) {
	// Without a target, the path and SQL type are cleared too: the plan summary and .env stay clean.
	c := CapacitySpec{IngestPath: "KAFKA", SQLProfile: "heavy"}
	if err := c.normalize(); err != nil || c.ExpectedTPS != 0 || c.IngestPath != "" || c.SQLProfile != "" {
		t.Fatalf("hedefsiz: %+v %v", c, err)
	}
	c = CapacitySpec{ExpectedTPS: 5000}
	if err := c.normalize(); err != nil || c.IngestPath != "syslog" || c.SQLProfile != "simple" {
		t.Fatalf("varsayılanlar: %+v %v", c, err)
	}
	c = CapacitySpec{ExpectedTPS: 5000, IngestPath: " Kafka ", SQLProfile: "HEAVY"}
	if err := c.normalize(); err != nil || c.IngestPath != "kafka" || c.SQLProfile != "heavy" {
		t.Fatalf("büyük/küçük harf: %+v %v", c, err)
	}
	for _, bad := range []CapacitySpec{{ExpectedTPS: -1}, {ExpectedTPS: maxExpectedTPS + 1}, {ExpectedTPS: 10, IngestPath: "smtp"}, {ExpectedTPS: 10, SQLProfile: "custom"}} {
		b := bad
		if err := b.normalize(); err == nil {
			t.Errorf("geçersiz hedef kabul edildi: %+v", bad)
		}
	}
}

func TestQuantityFormatters(t *testing.T) {
	for in, want := range map[float64]string{0.05: "100m", 0.5: "500m", 1: "1", 1.25: "1300m", 2: "2", 2.5: "2500m", 8: "8"} {
		if got := cpuQuantity(in); got != want {
			t.Errorf("cpuQuantity(%v) = %q, beklenen %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{0.01: "128Mi", 0.25: "256Mi", 1: "1Gi", 1.5: "1536Mi", 4: "4Gi", 12.25: "12544Mi"} {
		if got := memoryQuantity(in); got != want {
			t.Errorf("memoryQuantity(%v) = %q, beklenen %q", in, got, want)
		}
	}
	for in, want := range map[float64]string{1: "10Gi", 11e9: "11Gi", 500 * (1 << 30): "500Gi", 1025 * (1 << 30): "2Ti", 5.2 * (1 << 40): "6Ti"} {
		if got := storageQuantity(in); got != want {
			t.Errorf("storageQuantity(%v) = %q, beklenen %q", in, got, want)
		}
	}
}

// The recommended values must pass the plan's own validation after "Apply": otherwise the wizard would reject its own recommendation.
func TestSuggestedResourcesAlwaysPassPlanValidation(t *testing.T) {
	for _, eps := range []float64{1, 50, 500, 1000, 2500, 5000, 8000, 10000, 25000, 60000, 200000, 1000000} {
		for _, path := range []string{capacity.PathSyslog, capacity.PathKafka} {
			for _, mix := range []string{capacity.MixSimple, capacity.MixHeavy} {
				sug := BuildCapacitySuggestion(capacity.Input{EPS: eps, Path: path, SQLMix: mix, RetentionDays: 365}, nil)
				plan := DefaultDetailedSetupPlan()
				plan.AdminUser = "qsadmin"
				plan.AdminPassword = "Render-Strong!2026"
				r := sug.Resources
				plan.Resources.WorkerCPU, plan.Resources.WorkerMemory = r.WorkerCPU, r.WorkerMemory
				plan.Resources.ClickHouseCPU, plan.Resources.ClickHouseMemory = r.ClickHouseCPU, r.ClickHouseMemory
				plan.Resources.VectorCPU, plan.Resources.VectorMemory = r.VectorCPU, r.VectorMemory
				plan.Resources.ClickHouseStorageSize = r.ClickHouseStorageSize
				plan.Capacity = CapacitySpec{ExpectedTPS: int(eps), IngestPath: path, SQLProfile: mix}
				if err := plan.Validate(); err != nil {
					t.Fatalf("eps=%v %s/%s: öneri doğrulamadan geçmedi: %v (%+v)", eps, path, mix, err, r)
				}
				if (path == capacity.PathSyslog) != (r.VectorCPU != "") {
					t.Fatalf("eps=%v %s: Vector önerisi yalnızca syslog yolunda olmalı: %+v", eps, path, r)
				}
			}
		}
	}
}

func TestSuggestionScaleOutAndFit(t *testing.T) {
	// A single worker is enough: no scale-out command.
	small := BuildCapacitySuggestion(capacity.Input{EPS: 2000, Path: capacity.PathKafka}, &HostResources{CPUs: 16, MemoryGiB: 64})
	if len(small.ScaleOutCommands) != 0 || small.Plan.Worker.Replicas != 1 {
		t.Fatalf("küçük yük: %+v", small.ScaleOutCommands)
	}
	if small.Fit == nil || small.Fit.Level != "ok" {
		t.Fatalf("geniş makine: %+v", small.Fit)
	}
	// Large load: commands with the replica count and partition count, consistent with the plan.
	big := BuildCapacitySuggestion(capacity.Input{EPS: 20000, Path: capacity.PathKafka}, &HostResources{CPUs: 4, MemoryGiB: 8})
	if big.Plan.Worker.Replicas < 2 || len(big.ScaleOutCommands) != 2 {
		t.Fatalf("büyük yük: %+v", big.Plan.Worker)
	}
	if !strings.Contains(big.ScaleOutCommands[0], "add-partitions raw-db-logs -n ") || !strings.Contains(big.ScaleOutCommands[1], "--scale worker=") {
		t.Fatalf("komutlar: %v", big.ScaleOutCommands)
	}
	if big.Fit == nil || big.Fit.Level != "insufficient" {
		t.Fatalf("küçük makine yetersiz görünmeli: %+v", big.Fit)
	}
	if len(big.Notes) == 0 {
		t.Fatal("ölçeklendirme notu bekleniyordu")
	}
	// Middle case: the minimum fits, the recommended does not.
	p := capacity.Recommend(capacity.Input{EPS: 5000, Path: capacity.PathKafka})
	tight := fitOf(p, &HostResources{CPUs: int(p.HostMin.CPU), MemoryGiB: p.HostMin.RAMGiB})
	if p.HostMin.CPU >= p.HostTotal.CPU || tight.Level != "tight" {
		t.Fatalf("tight: min=%+v total=%+v fit=%+v", p.HostMin, p.HostTotal, tight)
	}
	if unknown := fitOf(p, &HostResources{CPUs: 8}); unknown.Level != "unknown" {
		t.Fatalf("bellek bilinmiyorsa unknown: %+v", unknown)
	}
	if fitOf(p, nil) != nil {
		t.Fatal("makine bilgisi yoksa sığma hesabı olmamalı")
	}
	// A warning is given beyond the measured range.
	huge := BuildCapacitySuggestion(capacity.Input{EPS: 500000, Path: capacity.PathKafka}, nil)
	found := false
	for _, n := range huge.Notes {
		found = found || strings.Contains(n, "estimate")
	}
	if huge.Plan.Confidence != capacity.ConfidenceExtrapolated || !found {
		t.Fatalf("aralık dışı not: %v (%s)", huge.Notes, huge.Plan.Confidence)
	}
}

func TestPlanRejectsInvalidOptionalResourcesAndKeepsEmptyOnes(t *testing.T) {
	plan := envPlan(t)
	if plan.Resources.ClickHouseCPU != "" || plan.Capacity.ExpectedTPS != 0 {
		t.Fatalf("isteğe bağlı alanlar boş kalmalı: %+v %+v", plan.Resources, plan.Capacity)
	}
	for field, mutate := range map[string]func(*DetailedSetupPlan){
		"clickhouse CPU":    func(p *DetailedSetupPlan) { p.Resources.ClickHouseCPU = "two" },
		"clickhouse memory": func(p *DetailedSetupPlan) { p.Resources.ClickHouseMemory = "4G" },
		"vector CPU":        func(p *DetailedSetupPlan) { p.Resources.VectorCPU = "0.5" },
		"vector memory":     func(p *DetailedSetupPlan) { p.Resources.VectorMemory = "512" },
	} {
		p := envPlan(t)
		mutate(p)
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("%s: geçersiz değer kabul edildi (%v)", field, err)
		}
	}
	p := envPlan(t)
	p.Capacity = CapacitySpec{ExpectedTPS: 2_000_000}
	if err := p.Validate(); err == nil {
		t.Error("sınır dışı TPS kabul edildi")
	}
	// The summary shows the target; the target enters the plan summary (hash).
	a, b := envPlan(t), envPlan(t)
	b.Capacity = CapacitySpec{ExpectedTPS: 5000}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if a.PlanHash == b.PlanHash {
		t.Fatal("beklenen yük plan özetini değiştirmeli")
	}
	cap, _ := b.SanitizedPreview()["capacity"].(map[string]interface{})
	if cap["expected_tps"] != 5000 || cap["ingest_path"] != "syslog" || cap["sql_profile"] != "simple" {
		t.Fatalf("önizleme: %v", cap)
	}
}

func TestRenderStackEnvWritesExpectedLoadAndLimitsOnlyWhenGiven(t *testing.T) {
	// If not provided: the operator's existing values are left untouched, and the ClickHouse/Vector limits stay at the template default.
	plain := envPlan(t)
	rendered, err := RenderStackEnv(StackEnvParams{Plan: plain, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", Existing: map[string]string{"EXPECTED_TPS": "777", "CLICKHOUSE_CPUS": "6.0"}, Random: deterministicRandom()})
	if err != nil {
		t.Fatal(err)
	}
	env := ParseEnvFile([]byte(rendered))
	if env["EXPECTED_TPS"] != "777" || env["CLICKHOUSE_CPUS"] != "6.0" {
		t.Fatalf("verilmeyen alanlar mevcut değeri korumalı: tps=%q ch=%q", env["EXPECTED_TPS"], env["CLICKHOUSE_CPUS"])
	}
	if _, set := env["VECTOR_CPUS"]; set {
		t.Fatalf("Vector sınırı verilmediyse yazılmamalı: %q", env["VECTOR_CPUS"])
	}

	// If provided, it is written from the plan (over the existing value).
	sized := envPlan(t)
	sug := BuildCapacitySuggestion(capacity.Input{EPS: 5000, Path: capacity.PathSyslog, SQLMix: capacity.MixHeavy}, nil)
	r := sug.Resources
	sized.Resources.ClickHouseCPU, sized.Resources.ClickHouseMemory = r.ClickHouseCPU, r.ClickHouseMemory
	sized.Resources.VectorCPU, sized.Resources.VectorMemory = r.VectorCPU, r.VectorMemory
	sized.Capacity = CapacitySpec{ExpectedTPS: 5000, IngestPath: "syslog", SQLProfile: "heavy"}
	if err := sized.Validate(); err != nil {
		t.Fatal(err)
	}
	rendered, err = RenderStackEnv(StackEnvParams{Plan: sized, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", Existing: map[string]string{"EXPECTED_TPS": "777"}, Random: deterministicRandom()})
	if err != nil {
		t.Fatal(err)
	}
	env = ParseEnvFile([]byte(rendered))
	if env["EXPECTED_TPS"] != "5000" || env["EXPECTED_INGEST_PATH"] != "syslog" || env["EXPECTED_SQL_PROFILE"] != "heavy" {
		t.Fatalf("beklenen yük: %q %q %q", env["EXPECTED_TPS"], env["EXPECTED_INGEST_PATH"], env["EXPECTED_SQL_PROFILE"])
	}
	for key, want := range map[string]string{
		"CLICKHOUSE_CPUS": composeCPU(r.ClickHouseCPU, ""), "CLICKHOUSE_MEMORY": composeMemory(r.ClickHouseMemory, ""),
		"VECTOR_CPUS": composeCPU(r.VectorCPU, ""), "VECTOR_MEMORY": composeMemory(r.VectorMemory, ""),
	} {
		if want == "" || env[key] != want {
			t.Fatalf("%s = %q, beklenen %q", key, env[key], want)
		}
	}
}

func TestCapacityRecommendEndpoint(t *testing.T) {
	srv, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := srv.Router()
	detectHostResources = func() HostResources { return HostResources{CPUs: 8, MemoryGiB: 16} }
	t.Cleanup(func() { detectHostResources = DetectHostResources })

	// Oturum olmadan reddedilir.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/capacity/recommend?eps=5000", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("oturumsuz: %d", rec.Code)
	}

	cookie := issueSetupSession(t, srv, router)
	get := func(query string) (int, CapacitySuggestion, string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/capacity/recommend?"+query, nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var out CapacitySuggestion
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out, w.Body.String()
	}
	code, sug, raw := get("eps=5000&path=kafka&sql_mix=simple&retention_days=90")
	if code != 200 || sug.Plan.EPS != 5000 || sug.Plan.Path != "kafka" || sug.Plan.ClickHouse.RetentionDays != 90 || sug.Host == nil || sug.Host.CPUs != 8 || sug.Fit == nil || sug.Fit.Level == "" {
		t.Fatalf("öneri: %d %s", code, raw)
	}
	if sug.Resources.WorkerCPU == "" || sug.Resources.ClickHouseStorageSize == "" || sug.Resources.VectorCPU != "" {
		t.Fatalf("kaynak önerisi: %+v", sug.Resources)
	}
	// Defaults: syslog + simple; the Vector recommendation is returned.
	code, sug, _ = get("eps=1000")
	if code != 200 || sug.Plan.Path != "syslog" || sug.Plan.Vector == nil || sug.Resources.VectorCPU == "" {
		t.Fatalf("varsayılan: %d %+v", code, sug.Plan.Path)
	}
	// On a distributed installation this machine's resources are not asked for (the wizard may not run on the target machine).
	if code, sug, _ = get("eps=1000&deployment=distributed"); code != 200 || sug.Host != nil || sug.Fit != nil {
		t.Fatalf("dağıtık: %d %+v %+v", code, sug.Host, sug.Fit)
	}
	for _, q := range []string{"", "eps=0", "eps=-3", "eps=abc", "eps=5000.5", "eps=2000000", "eps=100&path=smtp", "eps=100&sql_mix=custom", "eps=100&retention_days=0", "eps=100&retention_days=99999"} {
		if code, _, raw := get(q); code != http.StatusBadRequest {
			t.Errorf("%q: %d %s", q, code, raw)
		}
	}
	// GET only.
	post := httptest.NewRequest("POST", "/api/capacity/recommend?eps=100", nil)
	post.AddCookie(cookie)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, post)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", w.Code)
	}
}

func TestDetectHostResourcesReportsCPUs(t *testing.T) {
	h := DetectHostResources()
	if h.CPUs <= 0 || h.MemoryGiB < 0 {
		t.Fatalf("makine kaynakları: %+v", h)
	}
}

// The fields filled in by the wizard and the .env recommendation shown by Settings -> Benchmark are the same numbers (single source of truth: plan.Env).
func TestSuggestedResourcesMatchTheModelsEnvRecommendation(t *testing.T) {
	for _, eps := range []float64{500, 5000, 20000} {
		for _, path := range []string{capacity.PathSyslog, capacity.PathKafka} {
			sug := BuildCapacitySuggestion(capacity.Input{EPS: eps, Path: path, SQLMix: capacity.MixHeavy}, nil)
			env, r := sug.Plan.Env, sug.Resources
			for key, quantity := range map[string]string{"WORKER_CPUS": r.WorkerCPU, "CLICKHOUSE_CPUS": r.ClickHouseCPU, "VECTOR_CPUS": r.VectorCPU} {
				if _, inEnv := env[key]; !inEnv {
					if quantity != "" {
						t.Fatalf("eps=%v %s: %s önerisi .env'de yok ama alanda var (%q)", eps, path, key, quantity)
					}
					continue
				}
				want, _ := strconv.ParseFloat(env[key], 64)
				got, _ := strconv.ParseFloat(composeCPU(quantity, ""), 64)
				if got != want {
					t.Fatalf("eps=%v %s: %s alanı %q (%v), .env önerisi %q", eps, path, key, quantity, got, env[key])
				}
			}
			for key, quantity := range map[string]string{"WORKER_MEMORY": r.WorkerMemory, "CLICKHOUSE_MEMORY": r.ClickHouseMemory, "VECTOR_MEMORY": r.VectorMemory} {
				if _, inEnv := env[key]; !inEnv {
					if quantity != "" {
						t.Fatalf("eps=%v %s: %s önerisi .env'de yok ama alanda var (%q)", eps, path, key, quantity)
					}
					continue
				}
				if got := composeMemory(quantity, ""); got != env[key] {
					t.Fatalf("eps=%v %s: %s alanı %q → %q, .env önerisi %q", eps, path, key, quantity, got, env[key])
				}
			}
		}
	}
}

func TestComposeQuantityConversions(t *testing.T) {
	for in, want := range map[string]string{"1.0": "1", "1.5": "1500m", "0.5": "500m", "6.0": "6", "abc": "", "": "", "-1": ""} {
		if got := quantityFromComposeCPU(in); got != want {
			t.Errorf("quantityFromComposeCPU(%q) = %q, beklenen %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"12G": "12Gi", "512M": "512Mi", "2T": "2Ti", "0G": "", "G": "", "12": "", "1.5G": ""} {
		if got := quantityFromComposeMemory(in); got != want {
			t.Errorf("quantityFromComposeMemory(%q) = %q, beklenen %q", in, got, want)
		}
	}
}

// Docker does not create a container whose CPU limit exceeds the machine's core count: the limits from the plan are lowered to the machine (so that, even if the wizard wrote
// a large recommendation with "apply", the installation does not fail to start because of it).
func TestRenderStackEnvNeverAsksForMoreCPUsThanTheMachineHas(t *testing.T) {
	plan := envPlan(t)
	plan.Resources.ControlPlaneCPU, plan.Resources.WorkerCPU = "1", "4"
	plan.Resources.ClickHouseCPU, plan.Resources.VectorCPU = "6", "1500m"
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	render := func(hostCPUs int) map[string]string {
		rendered, err := RenderStackEnv(StackEnvParams{Plan: plan, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", HostCPUs: hostCPUs, Random: deterministicRandom()})
		if err != nil {
			t.Fatal(err)
		}
		return ParseEnvFile([]byte(rendered))
	}
	small := render(2)
	for key, want := range map[string]string{"CONTROL_PLANE_CPUS": "1.0", "WORKER_CPUS": "2.0", "CLICKHOUSE_CPUS": "2.0", "VECTOR_CPUS": "1.500"} {
		if small[key] != want {
			t.Errorf("2 çekirdekli makine: %s = %q, beklenen %q", key, small[key], want)
		}
	}
	big := render(16)
	for key, want := range map[string]string{"WORKER_CPUS": "4.0", "CLICKHOUSE_CPUS": "6.0", "VECTOR_CPUS": "1.500"} {
		if big[key] != want {
			t.Errorf("16 çekirdekli makine: %s = %q, beklenen %q", key, big[key], want)
		}
	}
	// If the machine is unknown (0), no clamping is done.
	if unknown := render(0); unknown["CLICKHOUSE_CPUS"] != "6.0" {
		t.Errorf("makine bilinmiyorken sınırlama olmamalı: %q", unknown["CLICKHOUSE_CPUS"])
	}
	for in, want := range map[string]string{"6.0": "4.0", "3.5": "3.5", "4.0": "4.0", "": "", "abc": "abc"} {
		if got := capComposeCPU(in, 4); got != want {
			t.Errorf("capComposeCPU(%q, 4) = %q, beklenen %q", in, got, want)
		}
	}
}

// If the plan did not give a ClickHouse core count, the limit is based on the machine: two cores are left to the ingest pipeline, at least 2. The value the operator wrote is preserved.
func TestRenderStackEnvSizesClickHouseCPUsToTheMachine(t *testing.T) {
	plan := envPlan(t)
	plan.Resources.ClickHouseCPU = ""
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	render := func(hostCPUs int, existing map[string]string) string {
		rendered, err := RenderStackEnv(StackEnvParams{Plan: plan, SecretsDir: "/opt/qs/secrets", HostDir: "/opt/qs", HostCPUs: hostCPUs, Existing: existing, Random: deterministicRandom()})
		if err != nil {
			t.Fatal(err)
		}
		return ParseEnvFile([]byte(rendered))["CLICKHOUSE_CPUS"]
	}
	for _, c := range []struct {
		cpus     int
		existing map[string]string
		want     string
	}{
		{8, nil, "6.0"},
		{16, nil, "14.0"},
		{3, nil, "2.0"},
		{2, nil, "2.0"},
		{8, map[string]string{"CLICKHOUSE_CPUS": "2.0"}, "6.0"}, // the template's value
		{8, map[string]string{"CLICKHOUSE_CPUS": "3.0"}, "3.0"}, // the operator's value
	} {
		if got := render(c.cpus, c.existing); got != c.want {
			t.Errorf("%d çekirdek, .env %v: CLICKHOUSE_CPUS = %q, beklenen %q", c.cpus, c.existing, got, c.want)
		}
	}
	if got := render(0, nil); got != "2.0" {
		t.Errorf("makine bilinmiyorken şablonun değeri kalmalı: %q", got)
	}
}
