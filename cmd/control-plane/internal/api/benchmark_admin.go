// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capacity"
	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/worker"
)

// Settings > Benchmark: measures this environment's average events/s (TPS) rate and recommends an environment for the target rate.
//
// The control-plane authenticates the administrator (administrator only), writes every operation to the self-audit and forwards the job that runs the measurement to its worker with the internal service token
// (the measurement is in the worker: the resource limits of the real ingest path apply there). The history is read directly from ClickHouse; the live state comes from the worker.
// The expected TPS (target) comes from the wizard at install (.env: EXPECTED_TPS, EXPECTED_INGEST_PATH, EXPECTED_SQL_PROFILE); it can be changed here and is stored in ClickHouse.

// benchPipelineFactor is the coefficient that converts the rate the benchmark measured into the real worker ceiling within the pipeline (Kafka consumer included): the benchmark does not include reading from Kafka and
// offset handling. On the lab server the benchmark was compared with an end-to-end load test (PERF-02) on the same hardware: short SQL 8,184 <-> 9,317-9,541 (ratio 0.87),
// heavy SQL 3,325 <-> 3,509-3,655 (ratio 0.93); the average is ~0.9. The recommendation is reduced by this much only for a benchmark measurement (a number given by hand is used as it is).
const benchPipelineFactor = 0.90

const (
	benchKeyTPS     = "benchmark_expected_tps"
	benchKeyPath    = "benchmark_ingest_path"
	benchKeyProfile = "benchmark_sql_profile"
	benchMaxTPS     = 1_000_000
	benchBodyMax    = 2 << 20
)

var errBenchWorkerRejected = errors.New("the worker rejected the control plane's service token")

// benchStore is where the benchmark settings and history are stored (ClickHouse in production; a fake in tests).
type benchStore interface {
	LoadSettings(ctx context.Context) (map[string]string, error)
	SaveSettings(ctx context.Context, kv map[string]string) error
	History(ctx context.Context, limit int) ([]worker.BenchStatus, error)
}

// chBenchStore: the benchmark settings are in the PostgreSQL general settings (benchmark_settings, key -> value); the measurement history is in ClickHouse.
type chBenchStore struct {
	conn driver.Conn
	pg   func() *sql.DB
}

const settingBenchmark = "benchmark_settings"

func (s *chBenchStore) LoadSettings(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	pg := s.pg()
	if pg == nil {
		return nil, errNoConfigDB
	}
	var raw []byte
	err := pg.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingBenchmark).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// SaveSettings writes the given keys merged with the saved settings (in a single transaction, with a row lock).
func (s *chBenchStore) SaveSettings(ctx context.Context, kv map[string]string) error {
	pg := s.pg()
	if pg == nil {
		return errNoConfigDB
	}
	b, _ := json.Marshal(kv)
	_, err := pg.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = system_settings.value || EXCLUDED.value, updated_at = NOW()`, settingBenchmark, string(b))
	return err
}

func (s *chBenchStore) History(ctx context.Context, limit int) ([]worker.BenchStatus, error) {
	return worker.LoadBenchHistory(ctx, s.conn, limit)
}

type benchmarkAdmin struct {
	a      *Assurance
	store  benchStore
	client *http.Client
	// audit writes the self-audit record (can be replaced in tests).
	audit func(r *http.Request, action, outcome, targetID string, details map[string]any)
}

// RegisterBenchmarkRoutes sets up the administrator-only benchmark API under /api/v1/admin/benchmark.
// (Everything under /api/v1/admin/ is open only to the administrator in auth.Decide too; RequireRole is the second lock.)
func (a *Assurance) RegisterBenchmarkRoutes(mux *http.ServeMux) {
	b := &benchmarkAdmin{a: a, client: &http.Client{Timeout: 30 * time.Second}}
	if a.GM != nil && a.GM.Repo != nil && a.GM.Repo.Conn != nil {
		b.store = &chBenchStore{conn: a.GM.Repo.Conn, pg: a.GM.getDB}
	}
	b.audit = func(r *http.Request, action, outcome, targetID string, details map[string]any) {
		if a.Audit == nil {
			return
		}
		if details == nil {
			details = map[string]any{}
		}
		details["operator"] = operatorOf(r)
		a.auditReq(r, AuditCatSystem, action, outcome, "benchmark", targetID, details)
	}
	b.register(mux)
}

func (b *benchmarkAdmin) register(mux *http.ServeMux) {
	admin := func(h http.HandlerFunc) http.Handler { return auth.RequireRole(auth.RoleAdmin)(h) }
	mux.Handle("GET /api/v1/admin/benchmark/status", admin(b.status))
	mux.Handle("POST /api/v1/admin/benchmark/start", admin(b.start))
	mux.Handle("POST /api/v1/admin/benchmark/cancel", admin(b.cancel))
	mux.Handle("GET /api/v1/admin/benchmark/history", admin(b.history))
	mux.Handle("GET /api/v1/admin/benchmark/recommend", admin(b.recommend))
	mux.Handle("GET /api/v1/admin/benchmark/settings", admin(b.getSettings))
	mux.Handle("PUT /api/v1/admin/benchmark/settings", admin(b.putSettings))
}

type benchAPIError struct {
	Code    string `json:"error"`
	Message string `json:"message"`
	// MessageEN is the English of Message (the UI already shows the error code in its own language; this field is for other clients).
	MessageEN string `json:"message_en,omitempty"`
}

func benchFail(w http.ResponseWriter, status int, code string, msg Loc) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, benchAPIError{Code: code, Message: msg.TR, MessageEN: msg.EN})
}

func benchOK(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, v)
}

func (b *benchmarkAdmin) writeAudit(r *http.Request, action, outcome, targetID string, details map[string]any) {
	if b.audit != nil {
		b.audit(r, action, outcome, targetID, details)
	}
}

// ---- worker bridge ----

func (b *benchmarkAdmin) callWorker(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := workerRequest(ctx, method, path, rd)
	if err != nil {
		return 0, nil, err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// A configuration error (INTERNAL_API_TOKEN mismatch), not an expired session: forwarding the 401 would force the UI to log the administrator out.
		return 0, nil, errBenchWorkerRejected
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, data, err
}

func (b *benchmarkAdmin) workerUnavailable(w http.ResponseWriter, err error) {
	code, msg := "worker_unavailable", L("işleme worker'ına ulaşılamıyor / the processing worker is not reachable", "the processing worker is not reachable")
	switch {
	case errors.Is(err, errNoWorkerURL):
		code, msg = "worker_not_configured", L("bu kurulumda worker adresi tanımlı değil (WORKER_URL) / WORKER_URL is not set", "WORKER_URL is not set on this installation")
	case errors.Is(err, errBenchWorkerRejected):
		code, msg = "worker_rejected", L("worker, control-plane'in servis belirtecini reddetti (INTERNAL_API_TOKEN) / the worker rejected the service token", "the worker rejected the control-plane service token (INTERNAL_API_TOKEN)")
	}
	benchFail(w, http.StatusServiceUnavailable, code, msg)
}

func (b *benchmarkAdmin) relay(w http.ResponseWriter, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// The worker writes Turkish ("bir benchmark zaten çalışıyor", "benchmark iptal edildi"): the response is completed to a bilingual pair (2.0.133 rehearsal finding).
	var v any
	if json.Unmarshal(data, &v) == nil {
		if out, err := json.Marshal(autoPairBody(v)); err == nil {
			_, _ = w.Write(append(out, '\n'))
			return
		}
	}
	_, _ = w.Write(data)
}

func (b *benchmarkAdmin) status(w http.ResponseWriter, r *http.Request) {
	status, data, err := b.callWorker(r.Context(), http.MethodGet, "/api/v1/worker/benchmark/status", nil)
	if err != nil {
		b.workerUnavailable(w, err)
		return
	}
	b.relay(w, status, data)
}

// countBenchSQL is the number of real SQL samples in the request (only this count, not the SQL text, is written to the self-audit).
func countBenchSQL(samples []string) int {
	n := 0
	for _, l := range samples {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "--") {
			n++
		}
	}
	return n
}

func (b *benchmarkAdmin) start(w http.ResponseWriter, r *http.Request) {
	var req worker.BenchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, benchBodyMax))
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		benchFail(w, http.StatusBadRequest, "invalid_request", L("istek gövdesi çözülemedi", "the request body is not valid JSON"))
		return
	}
	details := map[string]any{"duration_seconds": req.DurationSeconds, "profiles": req.Profiles, "sql_sample_count": countBenchSQL(req.SQLSamples)}
	payload, _ := json.Marshal(struct {
		worker.BenchRequest
		RequestedBy string `json:"requested_by"`
	}{req, operatorOf(r)})
	status, data, err := b.callWorker(r.Context(), http.MethodPost, "/api/v1/worker/benchmark/start", payload)
	if err != nil {
		details["error"] = "worker_unavailable"
		b.writeAudit(r, "benchmark_start", "failure", "", details)
		b.workerUnavailable(w, err)
		return
	}
	var reply struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(data, &reply)
	if status == http.StatusAccepted {
		b.writeAudit(r, "benchmark_start", "success", reply.ID, details)
	} else {
		details["error"] = reply.Error
		b.writeAudit(r, "benchmark_start", "failure", "", details)
	}
	b.relay(w, status, data)
}

func (b *benchmarkAdmin) cancel(w http.ResponseWriter, r *http.Request) {
	status, data, err := b.callWorker(r.Context(), http.MethodPost, "/api/v1/worker/benchmark/cancel", nil)
	if err != nil {
		b.writeAudit(r, "benchmark_cancel", "failure", "", map[string]any{"error": "worker_unavailable"})
		b.workerUnavailable(w, err)
		return
	}
	var reply struct {
		Cancelled bool `json:"cancelled"`
	}
	_ = json.Unmarshal(data, &reply)
	outcome := "success"
	if status != http.StatusOK || !reply.Cancelled {
		outcome = "failure"
	}
	b.writeAudit(r, "benchmark_cancel", outcome, "", map[string]any{"cancelled": reply.Cancelled})
	b.relay(w, status, data)
}

func (b *benchmarkAdmin) history(w http.ResponseWriter, r *http.Request) {
	if b.store == nil {
		benchFail(w, http.StatusServiceUnavailable, "clickhouse_unavailable", L("benchmark geçmişi okunamadı", "benchmark history could not be read"))
		return
	}
	limit := queryInt(r, "limit", 20)
	if limit < 1 || limit > 50 {
		limit = 20
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	runs, err := b.store.History(ctx, limit)
	if err != nil {
		benchFail(w, http.StatusServiceUnavailable, "clickhouse_unavailable", L("benchmark geçmişi okunamadı", "benchmark history could not be read"))
		return
	}
	benchOK(w, http.StatusOK, map[string]any{"runs": runs})
}

// ---- expected TPS (target) settings ----

type benchSettingsView struct {
	ExpectedTPS int    `json:"expected_tps"` // 0: not defined
	IngestPath  string `json:"ingest_path"`  // syslog | kafka
	SQLProfile  string `json:"sql_profile"`  // simple | heavy
	// Sources: where each field comes from: saved (saved from Settings) | install (the value asked at install) | default
	Sources map[string]string `json:"sources"`
}

func validBenchTPS(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	return n, err == nil && n >= 1 && n <= benchMaxTPS
}

func validBenchPath(s string) bool { return s == capacity.PathSyslog || s == capacity.PathKafka }

func validBenchProfile(s string) bool { return s == capacity.MixSimple || s == capacity.MixHeavy }

// resolveBenchSettings: the saved value, if none the .env value from install, if none the default.
func resolveBenchSettings(saved map[string]string) benchSettingsView {
	v := benchSettingsView{IngestPath: capacity.PathSyslog, SQLProfile: capacity.MixSimple,
		Sources: map[string]string{"expected_tps": "default", "ingest_path": "default", "sql_profile": "default"}}
	pick := func(field, savedKey, envKey string, set func(string) bool) {
		if x := strings.TrimSpace(saved[savedKey]); x != "" && set(x) {
			v.Sources[field] = "saved"
			return
		}
		if x := strings.TrimSpace(os.Getenv(envKey)); x != "" && set(x) {
			v.Sources[field] = "install"
		}
	}
	pick("expected_tps", benchKeyTPS, "EXPECTED_TPS", func(x string) bool {
		n, ok := validBenchTPS(x)
		if ok {
			v.ExpectedTPS = n
		}
		return ok
	})
	pick("ingest_path", benchKeyPath, "EXPECTED_INGEST_PATH", func(x string) bool {
		x = strings.ToLower(x)
		if validBenchPath(x) {
			v.IngestPath = x
			return true
		}
		return false
	})
	pick("sql_profile", benchKeyProfile, "EXPECTED_SQL_PROFILE", func(x string) bool {
		x = strings.ToLower(x)
		if validBenchProfile(x) {
			v.SQLProfile = x
			return true
		}
		return false
	})
	return v
}

func (b *benchmarkAdmin) loadSettings(ctx context.Context) (benchSettingsView, error) {
	if b.store == nil {
		return resolveBenchSettings(nil), nil
	}
	saved, err := b.store.LoadSettings(ctx)
	if err != nil {
		return resolveBenchSettings(nil), err
	}
	return resolveBenchSettings(saved), nil
}

func (b *benchmarkAdmin) getSettings(w http.ResponseWriter, r *http.Request) {
	v, err := b.loadSettings(r.Context())
	if err != nil {
		// Even if the setting cannot be read the env/default values return; the UI keeps working.
		v.Sources["error"] = "settings_unreadable"
	}
	benchOK(w, http.StatusOK, v)
}

func (b *benchmarkAdmin) putSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ExpectedTPS int    `json:"expected_tps"`
		IngestPath  string `json:"ingest_path"`
		SQLProfile  string `json:"sql_profile"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		benchFail(w, http.StatusBadRequest, "invalid_request", L("istek gövdesi çözülemedi", "the request body could not be parsed"))
		return
	}
	body.IngestPath = strings.ToLower(strings.TrimSpace(body.IngestPath))
	body.SQLProfile = strings.ToLower(strings.TrimSpace(body.SQLProfile))
	switch {
	case body.ExpectedTPS < 1 || body.ExpectedTPS > benchMaxTPS:
		benchFail(w, http.StatusBadRequest, "invalid_tps", L("beklenen TPS 1 ile "+strconv.Itoa(benchMaxTPS)+" arasında olmalı", "expected TPS must be between 1 and "+strconv.Itoa(benchMaxTPS)))
		return
	case !validBenchPath(body.IngestPath):
		benchFail(w, http.StatusBadRequest, "invalid_path", L("alım yolu syslog ya da kafka olmalı", "the ingest path must be syslog or kafka"))
		return
	case !validBenchProfile(body.SQLProfile):
		benchFail(w, http.StatusBadRequest, "invalid_profile", L("SQL profili simple ya da heavy olmalı", "the SQL profile must be simple or heavy"))
		return
	}
	if b.store == nil {
		benchFail(w, http.StatusServiceUnavailable, "clickhouse_unavailable", L("ayarlar kaydedilemedi", "settings could not be saved"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	details := map[string]any{"expected_tps": body.ExpectedTPS, "ingest_path": body.IngestPath, "sql_profile": body.SQLProfile}
	if err := b.store.SaveSettings(ctx, map[string]string{
		benchKeyTPS: strconv.Itoa(body.ExpectedTPS), benchKeyPath: body.IngestPath, benchKeyProfile: body.SQLProfile,
	}); err != nil {
		b.writeAudit(r, "benchmark_settings_update", "failure", "", details)
		benchFail(w, http.StatusServiceUnavailable, "clickhouse_unavailable", L("ayarlar kaydedilemedi", "settings could not be saved"))
		return
	}
	b.writeAudit(r, "benchmark_settings_update", "success", "", details)
	v, _ := b.loadSettings(ctx)
	benchOK(w, http.StatusOK, v)
}

// ---- recommendation ----

// benchMeasured is the measurement the recommendation is based on.
type benchMeasured struct {
	Source    string  `json:"source"` // benchmark (the last successful measurement) | manual (given in the request)
	WorkerEPS float64 `json:"worker_eps"`
	// PipelineFactor and EffectiveWorkerEPS: the per-worker ceiling used in the recommendation (the benchmark measurement x the coefficient; for a number given by hand the coefficient is 1).
	PipelineFactor     float64    `json:"pipeline_factor"`
	EffectiveWorkerEPS float64    `json:"effective_worker_eps"`
	Profile            string     `json:"profile,omitempty"`
	RunID              string     `json:"run_id,omitempty"`
	FinishedAt         *time.Time `json:"finished_at,omitempty"`
	WorkerCPUUsed      float64    `json:"worker_cpu_cores,omitempty"`
	WorkerCPULim       float64    `json:"worker_cpu_limit,omitempty"`
}

type benchVerdict struct {
	// State: unknown (no measurement) | meets (as it is meets the target with the margin) | scale_out (resources/replicas must be increased for the target)
	State       string  `json:"state"`
	TargetEPS   float64 `json:"target_eps"`
	MeasuredEPS float64 `json:"measured_eps"` // the per-worker ceiling used in the recommendation (the benchmark measurement x the coefficient)
	// CurrentEPS: the capacity of the pipeline (its narrowest layer) as it is; SafeEPS: x (1 - margin), i.e. the rate that can be sustained safely; Bottleneck: worker | vector
	CurrentEPS    float64 `json:"current_eps"`
	SafeEPS       float64 `json:"safe_eps"`
	Bottleneck    string  `json:"bottleneck"`
	WorkersNeeded int     `json:"workers_needed"`
	Headroom      float64 `json:"headroom"`
}

type benchRecommendResponse struct {
	Plan     capacity.Plan  `json:"plan"`
	Measured *benchMeasured `json:"measured,omitempty"`
	Verdict  benchVerdict   `json:"verdict"`
	// Current: the capacity as it is (the current environment); Gaps: per component what is now / what is required for the target and what to increase.
	Current benchCurrent `json:"current"`
	Gaps    []benchGap   `json:"gaps"`
	// Disk: the disk need and retention at this load (the same setting as Settings > Data Lifecycle).
	Disk benchDisk `json:"disk"`
}

// benchDisk is the ClickHouse disk need at the target load. If RetentionDays is 0 retention is unlimited: the required total disk is undefined; instead
// it shows how many days the current free disk will last and what the disk protection will do when the disk fills.
type benchDisk struct {
	RetentionDays         int     `json:"retention_days"`
	RetentionSource       string  `json:"retention_source"` // lifecycle | request
	PerDayBytes           float64 `json:"per_day_bytes"`
	NeedBytes             float64 `json:"need_bytes"` // RetentionDays > 0 ise (%25 pay dahil)
	FreeBytes             float64 `json:"free_bytes"`
	TotalBytes            float64 `json:"total_bytes"`
	DaysFit               float64 `json:"days_fit"` // free disk / daily need (up to the protection threshold)
	GuardEnabled          bool    `json:"guard_enabled"`
	GuardThresholdPercent int     `json:"guard_threshold_percent"`
	GuardAction           string  `json:"guard_action"`
}

func qFloat(q url.Values, key string, lo, hi float64) (float64, bool, bool) {
	s := strings.TrimSpace(q.Get(key))
	if s == "" {
		return 0, false, true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < lo || v > hi {
		return 0, true, false
	}
	return v, true, true
}

func (b *benchmarkAdmin) recommend(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	eps, present, ok := qFloat(q, "eps", 1, benchMaxTPS)
	if !present || !ok {
		benchFail(w, http.StatusBadRequest, "invalid_tps", L("eps 1 ile "+strconv.Itoa(benchMaxTPS)+" arasında olmalı", "eps must be between 1 and "+strconv.Itoa(benchMaxTPS)))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	saved, _ := b.loadSettings(ctx)
	path := strings.ToLower(strings.TrimSpace(q.Get("path")))
	if path == "" {
		path = saved.IngestPath
	}
	mix := strings.ToLower(strings.TrimSpace(q.Get("sql_mix")))
	if mix == "" {
		mix = saved.SQLProfile
	}
	if !validBenchPath(path) || !validBenchProfile(mix) {
		benchFail(w, http.StatusBadRequest, "invalid_request", L("path syslog|kafka, sql_mix simple|heavy olmalı", "path must be syslog|kafka and sql_mix simple|heavy"))
		return
	}
	in := capacity.Input{EPS: eps, Path: path, SQLMix: mix}
	var bad string
	numeric := func(key string, lo, hi float64, set func(float64)) {
		v, present, ok := qFloat(q, key, lo, hi)
		switch {
		case !ok:
			bad = key
		case present:
			set(v)
		}
	}
	numeric("headroom", 0.05, 0.9, func(v float64) { in.Headroom = v })
	retentionSource := "request"
	numeric("retention_days", 1, 3650, func(v float64) { in.RetentionDays = int(v) })
	var lc lifecycle.Config
	if b.a != nil && b.a.Lifecycle != nil {
		lc = b.a.Lifecycle.Config(ctx)
	} else {
		lc = lifecycle.Default()
	}
	if strings.TrimSpace(q.Get("retention_days")) == "" {
		in.RetentionDays, retentionSource = lc.RetentionDays, "lifecycle" // 0 = unlimited
	}
	numeric("buffer_hours", 1, 720, func(v float64) { in.BufferHours = v })
	manual, hasManual, manualOK := qFloat(q, "measured_worker_eps", 1, 10_000_000)
	if !manualOK {
		bad = "measured_worker_eps"
	}
	if bad != "" {
		benchFail(w, http.StatusBadRequest, "invalid_request", L(bad+" geçersiz", "invalid "+bad))
		return
	}

	var runs []worker.BenchStatus
	if b.store != nil {
		runs, _ = b.store.History(ctx, 20)
	}
	var measured *benchMeasured
	switch {
	case hasManual:
		measured = &benchMeasured{Source: "manual", WorkerEPS: manual, PipelineFactor: 1}
	case b.store != nil:
		measured = measuredFromRuns(runs, mix)
	}
	if measured != nil {
		measured.EffectiveWorkerEPS = math.Round(measured.WorkerEPS*measured.PipelineFactor*10) / 10
		in.MeasuredWorkerEPS = measured.EffectiveWorkerEPS
	}
	plan := capacity.Recommend(in)
	// Redpanda's compose keys (REDPANDA_SMP/REDPANDA_MEMORY) are not in the model's .env output; they are added here so that the ".env values" block in the UI is complete.
	if plan.Env == nil {
		plan.Env = map[string]string{}
	}
	plan.Env["REDPANDA_SMP"] = strconv.Itoa(plan.Redpanda.SMP)
	plan.Env["REDPANDA_MEMORY"] = strconv.Itoa(int(math.Ceil(plan.Redpanda.RAMGiB))) + "G"
	now := currentNow(runs)
	current := buildCurrent(now, measured, path)
	verdict := benchVerdict{State: "unknown", TargetEPS: eps, Headroom: plan.Headroom}
	if measured != nil {
		verdict.MeasuredEPS = measured.EffectiveWorkerEPS
		verdict.WorkersNeeded = plan.Worker.Replicas
	}
	if current.PipelineEPS > 0 {
		verdict.CurrentEPS = current.PipelineEPS
		verdict.Bottleneck = current.Bottleneck
		verdict.SafeEPS = math.Round(current.PipelineEPS*(1-plan.Headroom)*10) / 10
		if eps <= verdict.SafeEPS {
			verdict.State = "meets"
		} else {
			verdict.State = "scale_out"
		}
	}
	disk := benchDisk{RetentionDays: in.RetentionDays, RetentionSource: retentionSource, PerDayBytes: plan.ClickHouse.DiskPerDayBytes, FreeBytes: now.CHDiskFree,
		GuardEnabled: lc.DiskGuard.Enabled, GuardThresholdPercent: lc.DiskGuard.ThresholdPercent, GuardAction: lc.DiskGuard.Action}
	if b.a != nil && b.a.Lifecycle != nil {
		if st := b.a.Lifecycle.Status(); st.TotalBytes > 0 { // the control-plane's minute measurement is more current than the one at the benchmark moment
			disk.FreeBytes, disk.TotalBytes = float64(st.FreeBytes), float64(st.TotalBytes)
		}
	}
	if in.RetentionDays > 0 {
		disk.NeedBytes = plan.ClickHouse.DiskTotalBytes
	}
	if disk.PerDayBytes > 0 && disk.FreeBytes > 0 {
		usable := disk.FreeBytes
		if disk.TotalBytes > 0 && lc.DiskGuard.Enabled { // the part up to the protection threshold
			usable = disk.FreeBytes - disk.TotalBytes*float64(100-lc.DiskGuard.ThresholdPercent)/100
		}
		if usable < 0 {
			usable = 0
		}
		disk.DaysFit = math.Round(usable/disk.PerDayBytes*10) / 10
	}
	gaps := benchGaps(plan, now)
	if in.RetentionDays == 0 {
		// With unlimited retention there is no "required disk": the disk row makes no comparison (the UI shows the daily need and how many days it will last).
		for i := range gaps {
			if gaps[i].Component == "clickhouse" && gaps[i].Resource == "disk" {
				gaps[i].Need, gaps[i].Delta, gaps[i].Status = 0, 0, "unlimited"
			}
		}
	}
	benchOK(w, http.StatusOK, benchRecommendResponse{Plan: plan, Measured: measured, Verdict: verdict, Current: current, Gaps: gaps, Disk: disk})
}

// measuredFromRuns: the last successful measurement of the requested profile (the first match from new to old); nil if none.
func measuredFromRuns(runs []worker.BenchStatus, profile string) *benchMeasured {
	for _, run := range runs {
		if run.State != worker.BenchStateDone {
			continue
		}
		for _, res := range run.Results {
			if res.Profile != profile || res.TPSAvg <= 0 {
				continue
			}
			m := &benchMeasured{Source: "benchmark", WorkerEPS: res.TPSAvg, PipelineFactor: benchPipelineFactor, Profile: profile, RunID: run.ID, FinishedAt: run.FinishedAt, WorkerCPUUsed: res.WorkerCPUCores}
			if run.Environment != nil {
				m.WorkerCPULim = run.Environment.WorkerCPULimit
			}
			return m
		}
	}
	return nil
}
