// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capacity"
	"github.com/qubesight/control-plane/internal/worker"
)

type fakeBenchWorker struct {
	mu       sync.Mutex
	requests []string
	bodies   map[string]string
	tokens   []string
	status   map[string]int
	reply    map[string]string
}

func newFakeBenchWorker() *fakeBenchWorker {
	return &fakeBenchWorker{bodies: map[string]string{}, status: map[string]int{}, reply: map[string]string{}}
}

func (f *fakeBenchWorker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, key)
	f.bodies[key] = string(b)
	f.tokens = append(f.tokens, r.Header.Get(auth.HeaderInternalToken))
	st, ok := f.status[key]
	if !ok {
		st = http.StatusOK
	}
	body := f.reply[key]
	if body == "" {
		body = `{"ok":true}`
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(st)
	_, _ = io.WriteString(w, body)
}

type fakeBenchStore struct {
	mu       sync.Mutex
	settings map[string]string
	runs     []worker.BenchStatus
	failLoad bool
}

func (s *fakeBenchStore) LoadSettings(_ context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failLoad {
		return nil, io.ErrUnexpectedEOF
	}
	out := map[string]string{}
	for k, v := range s.settings {
		out[k] = v
	}
	return out, nil
}

func (s *fakeBenchStore) SaveSettings(_ context.Context, kv map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings == nil {
		s.settings = map[string]string{}
	}
	for k, v := range kv {
		s.settings[k] = v
	}
	return nil
}

func (s *fakeBenchStore) History(_ context.Context, limit int) ([]worker.BenchStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	runs := s.runs
	if limit > 0 && len(runs) > limit {
		runs = runs[:limit]
	}
	return runs, nil
}

type auditRecord struct {
	action, outcome, target string
	details                 map[string]any
}

func benchRouter(t *testing.T, workerURL string, role auth.Role, store benchStore) (http.Handler, *[]auditRecord) {
	t.Helper()
	t.Setenv("WORKER_URL", workerURL)
	t.Setenv("INTERNAL_API_TOKEN", "svc-token-123")
	for _, k := range []string{"EXPECTED_TPS", "EXPECTED_INGEST_PATH", "EXPECTED_SQL_PROFILE"} {
		t.Setenv(k, "")
	}
	a := &Assurance{}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	var mu sync.Mutex
	records := &[]auditRecord{}
	b := &benchmarkAdmin{a: a, store: store, client: &http.Client{Timeout: 10 * time.Second}}
	b.audit = func(r *http.Request, action, outcome, targetID string, details map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		details["operator"] = operatorOf(r)
		*records = append(*records, auditRecord{action, outcome, targetID, details})
	}
	mux := http.NewServeMux()
	b.register(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.ContextWithUser(r.Context(), &auth.User{Username: "alice", Role: role})
		mux.ServeHTTP(w, r.WithContext(ctx))
	}), records
}

func benchCall(h http.Handler, method, path, body string) (int, map[string]any, string) {
	rec := httptest.NewRecorder()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	h.ServeHTTP(rec, httptest.NewRequest(method, path, rd))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Body.String()
}

func TestBenchmarkAdmin_OnlyAdministratorsPass(t *testing.T) {
	fw := newFakeBenchWorker()
	ts := httptest.NewServer(fw)
	defer ts.Close()
	for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleAccessManager} {
		h, records := benchRouter(t, ts.URL, role, &fakeBenchStore{})
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/v1/admin/benchmark/status"}, {"POST", "/api/v1/admin/benchmark/start"}, {"POST", "/api/v1/admin/benchmark/cancel"},
			{"GET", "/api/v1/admin/benchmark/history"}, {"GET", "/api/v1/admin/benchmark/recommend?eps=1000"},
			{"GET", "/api/v1/admin/benchmark/settings"}, {"PUT", "/api/v1/admin/benchmark/settings"},
		} {
			if code, _, _ := benchCall(h, c.method, c.path, `{}`); code != http.StatusForbidden {
				t.Errorf("role %s %s %s: %d, want 403", role, c.method, c.path, code)
			}
		}
		if len(*records) != 0 {
			t.Errorf("a refused role must not write audit records: %v", *records)
		}
	}
	if len(fw.requests) != 0 {
		t.Fatalf("a refused role must never reach the worker: %v", fw.requests)
	}
}

func TestBenchmarkAdmin_StartForwardsOperatorTokenAndAuditsWithoutSQL(t *testing.T) {
	fw := newFakeBenchWorker()
	fw.status["POST /api/v1/worker/benchmark/start"] = http.StatusAccepted
	fw.reply["POST /api/v1/worker/benchmark/start"] = `{"id":"ab12cd34","state":"running"}`
	ts := httptest.NewServer(fw)
	defer ts.Close()
	h, records := benchRouter(t, ts.URL, auth.RoleAdmin, &fakeBenchStore{})

	body := `{"duration_seconds":10,"profiles":["simple","custom"],"sql_samples":["SELECT card_no FROM payments","-- comment","UPDATE salaries SET amount=1"],"requested_by":"mallory"}`
	code, out, raw := benchCall(h, "POST", "/api/v1/admin/benchmark/start", body)
	if code != http.StatusAccepted || out["id"] != "ab12cd34" {
		t.Fatalf("start: %d %s", code, raw)
	}
	fw.mu.Lock()
	sent := fw.bodies["POST /api/v1/worker/benchmark/start"]
	tokens := append([]string(nil), fw.tokens...)
	fw.mu.Unlock()
	var fwd map[string]any
	_ = json.Unmarshal([]byte(sent), &fwd)
	if fwd["requested_by"] != "alice" {
		t.Fatalf("the operator must come from the session, not the body: %v", fwd["requested_by"])
	}
	if fwd["duration_seconds"] != float64(10) || len(fwd["sql_samples"].([]any)) != 3 {
		t.Fatalf("forwarded request: %s", sent)
	}
	if len(tokens) != 1 || tokens[0] != "svc-token-123" {
		t.Fatalf("worker must be called with the internal service token: %v", tokens)
	}
	if len(*records) != 1 {
		t.Fatalf("audit records: %v", *records)
	}
	rec := (*records)[0]
	if rec.action != "benchmark_start" || rec.outcome != "success" || rec.target != "ab12cd34" || rec.details["operator"] != "alice" || rec.details["sql_sample_count"] != 2 {
		t.Fatalf("audit record: %+v", rec)
	}
	enc, _ := json.Marshal(rec.details)
	if strings.Contains(string(enc), "card_no") || strings.Contains(string(enc), "salaries") {
		t.Fatalf("the audit trail must not hold the user's SQL: %s", enc)
	}
}

func TestBenchmarkAdmin_WorkerAnswersArePassedThroughOrMappedSafely(t *testing.T) {
	fw := newFakeBenchWorker()
	ts := httptest.NewServer(fw)
	defer ts.Close()
	h, records := benchRouter(t, ts.URL, auth.RoleAdmin, &fakeBenchStore{})

	// 409: already running -> relayed with the running status; audited as a failure.
	fw.status["POST /api/v1/worker/benchmark/start"] = http.StatusConflict
	fw.reply["POST /api/v1/worker/benchmark/start"] = `{"error":"already_running","message":"x","status":{"id":"run1"}}`
	code, out, _ := benchCall(h, "POST", "/api/v1/admin/benchmark/start", `{}`)
	if code != http.StatusConflict || out["error"] != "already_running" {
		t.Fatalf("409 relay: %d %v", code, out)
	}
	if len(*records) != 1 || (*records)[0].outcome != "failure" || (*records)[0].details["error"] != "already_running" {
		t.Fatalf("audit of the refused start: %+v", *records)
	}
	// 400 from the worker's validation.
	fw.status["POST /api/v1/worker/benchmark/start"] = http.StatusBadRequest
	fw.reply["POST /api/v1/worker/benchmark/start"] = `{"error":"invalid_request","message":"x"}`
	if code, _, _ := benchCall(h, "POST", "/api/v1/admin/benchmark/start", `{"duration_seconds":1}`); code != http.StatusBadRequest {
		t.Fatalf("400 relay: %d", code)
	}
	// Garbage body never reaches the worker.
	n := len(fw.requests)
	if code, out, _ := benchCall(h, "POST", "/api/v1/admin/benchmark/start", `{"duration_seconds":`); code != http.StatusBadRequest || out["error"] != "invalid_request" || len(fw.requests) != n {
		t.Fatalf("garbage body: %d %v", code, out)
	}
	// status and cancel are relayed; cancel is audited.
	fw.reply["GET /api/v1/worker/benchmark/status"] = `{"state":"running","progress_pct":42}`
	if code, out, _ := benchCall(h, "GET", "/api/v1/admin/benchmark/status", ""); code != 200 || out["state"] != "running" {
		t.Fatalf("status: %d %v", code, out)
	}
	fw.reply["POST /api/v1/worker/benchmark/cancel"] = `{"cancelled":true}`
	before := len(*records)
	if code, out, _ := benchCall(h, "POST", "/api/v1/admin/benchmark/cancel", ""); code != 200 || out["cancelled"] != true {
		t.Fatalf("cancel: %d %v", code, out)
	}
	if len(*records) != before+1 || (*records)[before].action != "benchmark_cancel" || (*records)[before].outcome != "success" {
		t.Fatalf("cancel audit: %+v", *records)
	}
	// A rejected service token is a configuration fault: never a 401 (the UI would log the administrator out).
	fw.status["GET /api/v1/worker/benchmark/status"] = http.StatusUnauthorized
	if code, out, _ := benchCall(h, "GET", "/api/v1/admin/benchmark/status", ""); code != http.StatusServiceUnavailable || out["error"] != "worker_rejected" {
		t.Fatalf("401 mapping: %d %v", code, out)
	}
}

func TestBenchmarkAdmin_WorkerMissingOrDown(t *testing.T) {
	h, records := benchRouter(t, "", auth.RoleAdmin, &fakeBenchStore{})
	if code, out, _ := benchCall(h, "GET", "/api/v1/admin/benchmark/status", ""); code != http.StatusServiceUnavailable || out["error"] != "worker_not_configured" {
		t.Fatalf("no WORKER_URL: %d %v", code, out)
	}
	if code, out, _ := benchCall(h, "POST", "/api/v1/admin/benchmark/start", `{}`); code != http.StatusServiceUnavailable || out["error"] != "worker_not_configured" {
		t.Fatalf("start without worker: %d %v", code, out)
	}
	if len(*records) != 1 || (*records)[0].outcome != "failure" {
		t.Fatalf("a refused start is audited: %+v", *records)
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	h, _ = benchRouter(t, dead.URL, auth.RoleAdmin, &fakeBenchStore{})
	if code, out, _ := benchCall(h, "GET", "/api/v1/admin/benchmark/status", ""); code != http.StatusServiceUnavailable || out["error"] != "worker_unavailable" {
		t.Fatalf("dead worker: %d %v", code, out)
	}
}

func TestBenchmarkAdmin_HistoryComesFromTheStore(t *testing.T) {
	store := &fakeBenchStore{}
	for i := 0; i < 30; i++ {
		store.runs = append(store.runs, worker.BenchStatus{ID: "r", State: worker.BenchStateDone})
	}
	h, _ := benchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin, store)
	code, out, _ := benchCall(h, "GET", "/api/v1/admin/benchmark/history?limit=7", "")
	if runs, _ := out["runs"].([]any); code != 200 || len(runs) != 7 {
		t.Fatalf("history limit: %d %v", code, out)
	}
	code, out, _ = benchCall(h, "GET", "/api/v1/admin/benchmark/history?limit=999", "")
	if runs, _ := out["runs"].([]any); code != 200 || len(runs) != 20 {
		t.Fatalf("out-of-range limit falls back to the default: %d %d", code, len(runs))
	}
}

func TestBenchmarkAdmin_SettingsDefaultsInstallValuesAndSaving(t *testing.T) {
	store := &fakeBenchStore{}
	h, records := benchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin, store)
	_, out, _ := benchCall(h, "GET", "/api/v1/admin/benchmark/settings", "")
	if out["expected_tps"] != float64(0) || out["ingest_path"] != "syslog" || out["sql_profile"] != "simple" {
		t.Fatalf("defaults: %v", out)
	}
	// Values the installer wrote into .env become the starting point ("install").
	t.Setenv("EXPECTED_TPS", "5000")
	t.Setenv("EXPECTED_INGEST_PATH", "KAFKA")
	t.Setenv("EXPECTED_SQL_PROFILE", "heavy")
	_, out, _ = benchCall(h, "GET", "/api/v1/admin/benchmark/settings", "")
	src, _ := out["sources"].(map[string]any)
	if out["expected_tps"] != float64(5000) || out["ingest_path"] != "kafka" || out["sql_profile"] != "heavy" || src["expected_tps"] != "install" {
		t.Fatalf("install values: %v", out)
	}
	// Garbage in .env falls back to the defaults instead of breaking the page.
	t.Setenv("EXPECTED_TPS", "lots")
	t.Setenv("EXPECTED_INGEST_PATH", "carrier-pigeon")
	_, out, _ = benchCall(h, "GET", "/api/v1/admin/benchmark/settings", "")
	if out["expected_tps"] != float64(0) || out["ingest_path"] != "syslog" {
		t.Fatalf("invalid env: %v", out)
	}

	for name, body := range map[string]string{
		"zero":            `{"expected_tps":0,"ingest_path":"syslog","sql_profile":"simple"}`,
		"too many":        `{"expected_tps":2000000,"ingest_path":"syslog","sql_profile":"simple"}`,
		"unknown path":    `{"expected_tps":100,"ingest_path":"smtp","sql_profile":"simple"}`,
		"unknown profile": `{"expected_tps":100,"ingest_path":"syslog","sql_profile":"custom"}`,
		"garbage":         `{"expected_tps":`,
	} {
		if code, out, _ := benchCall(h, "PUT", "/api/v1/admin/benchmark/settings", body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if len(store.settings) != 0 || len(*records) != 0 {
		t.Fatalf("invalid updates must change nothing: %v %v", store.settings, *records)
	}
	code, out, raw := benchCall(h, "PUT", "/api/v1/admin/benchmark/settings", `{"expected_tps":12000,"ingest_path":"Syslog","sql_profile":"HEAVY"}`)
	src, _ = out["sources"].(map[string]any)
	if code != 200 || out["expected_tps"] != float64(12000) || out["ingest_path"] != "syslog" || out["sql_profile"] != "heavy" || src["expected_tps"] != "saved" {
		t.Fatalf("save: %d %s", code, raw)
	}
	if len(*records) != 1 || (*records)[0].action != "benchmark_settings_update" || (*records)[0].outcome != "success" || (*records)[0].details["expected_tps"] != 12000 {
		t.Fatalf("settings audit: %+v", *records)
	}
	// Saved values win over the install values.
	t.Setenv("EXPECTED_TPS", "5000")
	if _, out, _ = benchCall(h, "GET", "/api/v1/admin/benchmark/settings", ""); out["expected_tps"] != float64(12000) {
		t.Fatalf("saved must win: %v", out)
	}
	// An unreadable store still returns usable values.
	store.failLoad = true
	if code, out, _ = benchCall(h, "GET", "/api/v1/admin/benchmark/settings", ""); code != 200 || out["expected_tps"] != float64(5000) {
		t.Fatalf("unreadable store: %d %v", code, out)
	}
}

func finishedRun(id string, results ...worker.BenchProfileResult) worker.BenchStatus {
	fin := time.Date(2026, 10, 18, 9, 0, 0, 0, time.UTC)
	return worker.BenchStatus{ID: id, State: worker.BenchStateDone, FinishedAt: &fin, Results: results, Environment: &worker.BenchEnvironment{WorkerCPULimit: 2}}
}

func TestBenchmarkAdmin_RecommendUsesTheMeasuredCeiling(t *testing.T) {
	store := &fakeBenchStore{runs: []worker.BenchStatus{
		{ID: "failed-newer", State: worker.BenchStateFailed},
		finishedRun("simple-new", worker.BenchProfileResult{Profile: "simple", TPSAvg: 8000, WorkerCPUCores: 1.4}, worker.BenchProfileResult{Profile: "heavy", TPSAvg: 3000}),
		finishedRun("simple-old", worker.BenchProfileResult{Profile: "simple", TPSAvg: 4000}),
	}}
	h, _ := benchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin, store)

	get := func(q string) (int, benchRecommendResponse, string) {
		t.Helper()
		code, _, raw := benchCall(h, "GET", "/api/v1/admin/benchmark/recommend?"+q, "")
		var r benchRecommendResponse
		_ = json.Unmarshal([]byte(raw), &r)
		return code, r, raw
	}
	code, r, raw := get("eps=5000&path=kafka&sql_mix=simple")
	if code != 200 || r.Measured == nil || r.Measured.RunID != "simple-new" || r.Measured.WorkerEPS != 8000 || r.Measured.Source != "benchmark" || r.Measured.WorkerCPULim != 2 {
		t.Fatalf("measured: %d %s", code, raw)
	}
	// The benchmark does not include Kafka consumption: the recommendation uses the measured rate reduced by the pipeline coefficient (8000 x 0.9 = 7200).
	if r.Measured.PipelineFactor != benchPipelineFactor || r.Measured.EffectiveWorkerEPS != 7200 {
		t.Fatalf("pipeline factor: %+v", r.Measured)
	}
	if r.Plan.Confidence != capacity.ConfidenceMeasuredHere || r.Plan.Worker.PerWorkerEPS != 7200 || r.Plan.Worker.Replicas != 1 {
		t.Fatalf("plan must use the derated measured ceiling: %+v", r.Plan.Worker)
	}
	if r.Verdict.State != "meets" || r.Verdict.MeasuredEPS != 7200 || r.Verdict.SafeEPS != 5040 || r.Verdict.Headroom != capacity.DefaultHeadroom() {
		t.Fatalf("verdict: %+v", r.Verdict)
	}
	if r.Plan.Env["WORKER_CPUS"] == "" || r.Plan.Env["CLICKHOUSE_CPUS"] == "" {
		t.Fatalf("env recommendation: %v", r.Plan.Env)
	}
	if r.Plan.Env["REDPANDA_SMP"] != "1" || r.Plan.Env["REDPANDA_MEMORY"] != "2G" {
		t.Fatalf("Redpanda anahtarları .env önerisinde olmalı: %v", r.Plan.Env)
	}

	// Above what one worker sustains with headroom -> scale out, using the same measured number.
	_, r, _ = get("eps=20000&path=kafka&sql_mix=simple")
	if r.Verdict.State != "scale_out" || r.Verdict.WorkersNeeded < 3 || r.Plan.Worker.Replicas != r.Verdict.WorkersNeeded {
		t.Fatalf("scale-out: %+v / %+v", r.Verdict, r.Plan.Worker)
	}
	// The heavy profile uses the heavy measurement.
	_, r, _ = get("eps=1800&sql_mix=heavy") // 3000 x 0,9 x 0,7 = 1890 >= 1800
	if r.Measured == nil || r.Measured.Profile != "heavy" || r.Measured.WorkerEPS != 3000 || r.Measured.EffectiveWorkerEPS != 2700 || r.Verdict.State != "meets" {
		t.Fatalf("heavy: %+v %+v", r.Measured, r.Verdict)
	}
	// An explicit what-if number wins over the stored measurement and is used as given (no derating).
	_, r, _ = get("eps=5000&measured_worker_eps=2000")
	if r.Measured == nil || r.Measured.Source != "manual" || r.Measured.PipelineFactor != 1 || r.Measured.EffectiveWorkerEPS != 2000 || r.Plan.Worker.PerWorkerEPS != 2000 || r.Verdict.State != "scale_out" {
		t.Fatalf("manual: %+v %+v", r.Measured, r.Verdict)
	}
	// Optional knobs reach the plan.
	_, r, _ = get("eps=5000&retention_days=90&buffer_hours=48&headroom=0.5")
	if r.Plan.ClickHouse.RetentionDays != 90 || r.Plan.Redpanda.BufferHours != 48 || r.Plan.Headroom != 0.5 {
		t.Fatalf("knobs: %+v", r.Plan)
	}
	// Invalid input is a 400, never a panic or a silently different plan.
	for _, q := range []string{"", "eps=0", "eps=-5", "eps=abc", "eps=5000&path=smtp", "eps=5000&sql_mix=custom", "eps=5000&headroom=0.99", "eps=5000&retention_days=0", "eps=5000&measured_worker_eps=-1", "eps=NaN", "eps=2000000"} {
		if code, _, raw := get(q); code != http.StatusBadRequest {
			t.Errorf("%q: %d %s", q, code, raw)
		}
	}
}

func TestBenchmarkAdmin_RecommendWithoutAMeasurementSaysSo(t *testing.T) {
	h, _ := benchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin, &fakeBenchStore{})
	code, _, raw := benchCall(h, "GET", "/api/v1/admin/benchmark/recommend?eps=5000", "")
	var r benchRecommendResponse
	_ = json.Unmarshal([]byte(raw), &r)
	if code != 200 || r.Measured != nil || r.Verdict.State != "unknown" || r.Plan.Confidence == capacity.ConfidenceMeasuredHere || r.Plan.Worker.PerWorkerEPS <= 0 {
		t.Fatalf("model-only plan: %d %s", code, raw)
	}
	// The saved target supplies the defaults for path and profile.
	store := &fakeBenchStore{settings: map[string]string{benchKeyPath: "kafka", benchKeyProfile: "heavy"}}
	h, _ = benchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin, store)
	_, _, raw = benchCall(h, "GET", "/api/v1/admin/benchmark/recommend?eps=5000", "")
	_ = json.Unmarshal([]byte(raw), &r)
	if r.Plan.Path != "kafka" || r.Plan.SQLMix != "heavy" {
		t.Fatalf("saved defaults: %s / %s", r.Plan.Path, r.Plan.SQLMix)
	}
}

func TestCountBenchSQL(t *testing.T) {
	if n := countBenchSQL([]string{"SELECT 1", "  ", "-- c", " UPDATE t SET a=1 "}); n != 2 {
		t.Fatalf("count %d", n)
	}
}
