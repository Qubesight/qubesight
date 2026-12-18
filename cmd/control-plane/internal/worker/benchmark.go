// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/segmentio/kafka-go"
)

// In-product benchmark (Settings -> Benchmark): measures how many events/s ONE worker copy (decode + parse + ClickHouse write, including the materialized views of the summary tables)
// can process in this environment. It does NOT TOUCH real data: the ingest tables in the production database (and the views that feed them) are copied to a temporary database, the real
// ingest path (flushBatch) is run with a connection bound to that database, and the database is dropped at the end. Kafka/Redpanda/Vector are outside this test (see docs/PERFORMANCE.md).

// Benchmark states.
const (
	BenchStateIdle      = "idle"
	BenchStateRunning   = "running"
	BenchStateDone      = "done"
	BenchStateFailed    = "failed"
	BenchStateCancelled = "cancelled"
)

// Profiller.
const (
	BenchProfileSimple = "simple" // short SQL mix
	BenchProfileHeavy  = "heavy"  // long ORM SELECT, bulk INSERT, large IN list, T-SQL
	BenchProfileCustom = "custom" // the user's own SQL samples
)

const (
	benchMinDuration     = 5
	benchMaxDuration     = 60
	benchDefaultDuration = 20
	benchBatchSize       = 5000
	benchMaxProfiles     = 3 // simple, heavy, custom (normalize yinelenenleri eler)
	benchMaxSQLSamples   = 500
	benchMaxSQLBytes     = 1 << 20
	benchRunTimeout      = 8 * time.Minute
	benchMinFreeDisk     = 4 << 30
	benchDBPrefix        = "qubesight_bench_"
	// benchMinBatches: if at least this many batches have not completed when the measurement window ends the window is extended (in slow environments a single batch can take seconds).
	benchMinBatches = 4
)

// benchExtension is the maximum extra time the window can be extended (as long as the duration, at least 20 s, at most 40 s).
func benchExtension(duration int) time.Duration {
	e := time.Duration(duration) * time.Second
	if e < 20*time.Second {
		e = 20 * time.Second
	}
	if e > 40*time.Second {
		e = 40 * time.Second
	}
	return e
}

var benchDBNameRe = regexp.MustCompile(`^` + benchDBPrefix + `[0-9a-f]{8}$`)

// BenchError is a benchmark error with a machine-readable code (the UI translates the code).
type BenchError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *BenchError) Error() string { return e.Message }

func benchErr(code, format string, a ...any) *BenchError {
	return &BenchError{Code: code, Message: fmt.Sprintf(format, a...)}
}

// ErrBenchmarkRunning: a benchmark is already running.
var ErrBenchmarkRunning = benchErr("already_running", "bir benchmark zaten çalışıyor")

// BenchRequest is the benchmark request.
type BenchRequest struct {
	// DurationSeconds is the measurement time per profile (5-60; default 20); warm-up is added separately.
	DurationSeconds int `json:"duration_seconds"`
	// Profiles: simple, heavy, custom (default: simple + heavy).
	Profiles []string `json:"profiles"`
	// SQLSamples are your own SQL samples for the "custom" profile (one statement per line; at most 500 statements, 1 MiB).
	SQLSamples []string `json:"sql_samples,omitempty"`
	// SQLSampleCount is the number of samples normalize counted; the status/history outputs carry only this number instead of the SQL text (which may be sensitive).
	SQLSampleCount int `json:"sql_sample_count,omitempty"`
}

func (r *BenchRequest) normalize() error {
	if r.DurationSeconds == 0 {
		r.DurationSeconds = benchDefaultDuration
	}
	if r.DurationSeconds < benchMinDuration || r.DurationSeconds > benchMaxDuration {
		return benchErr("invalid_request", "ölçüm süresi %d-%d sn olmalı", benchMinDuration, benchMaxDuration)
	}
	if len(r.Profiles) == 0 {
		r.Profiles = []string{BenchProfileSimple, BenchProfileHeavy}
	}
	seen := map[string]bool{}
	var profiles []string
	for _, p := range r.Profiles {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != BenchProfileSimple && p != BenchProfileHeavy && p != BenchProfileCustom {
			return benchErr("invalid_request", "bilinmeyen profil %q", p)
		}
		if !seen[p] {
			seen[p] = true
			profiles = append(profiles, p)
		}
	}
	r.Profiles = profiles
	var samples []string
	total := 0
	for _, l := range r.SQLSamples {
		if l = strings.TrimSpace(l); l == "" || strings.HasPrefix(l, "--") {
			continue
		}
		total += len(l)
		samples = append(samples, l)
	}
	if len(samples) > benchMaxSQLSamples || total > benchMaxSQLBytes {
		return benchErr("invalid_request", "en çok %d SQL ifadesi ve %d bayt verilebilir", benchMaxSQLSamples, benchMaxSQLBytes)
	}
	r.SQLSamples = samples
	r.SQLSampleCount = len(samples)
	if seen[BenchProfileCustom] && len(samples) == 0 {
		return benchErr("invalid_request", "\"custom\" profili için en az bir SQL örneği gerekir")
	}
	if !seen[BenchProfileCustom] {
		r.SQLSamples, r.SQLSampleCount = nil, 0
	}
	return nil
}

// BenchEnvironment is the environment in which the measurement was made.
type BenchEnvironment struct {
	GoVersion             string  `json:"go_version"`
	NumCPU                int     `json:"num_cpu"`
	WorkerCPULimit        float64 `json:"worker_cpu_limit"` // cgroup limit (cores); 0: unlimited/could not be read
	WorkerMemoryLimit     int64   `json:"worker_memory_limit_bytes"`
	ClickHouseVersion     string  `json:"clickhouse_version"`
	ClickHouseCPUs        int     `json:"clickhouse_cpus"`
	ClickHouseMemoryBytes int64   `json:"clickhouse_memory_bytes"`
	DiskFreeBytes         int64   `json:"disk_free_bytes"`
	HostMemoryBytes       int64   `json:"host_memory_bytes"`  // the machine memory the worker sees (Linux /proc/meminfo; 0 if absent)
	BaselineCPUCores      float64 `json:"baseline_cpu_cores"` // the worker's CPU usage before the test (including live ingest)
	TableEngine           string  `json:"table_engine"`
}

// BenchProfileResult is the measurement result of a profile.
type BenchProfileResult struct {
	Profile         string    `json:"profile"`
	Events          int64     `json:"events"`
	Seconds         float64   `json:"seconds"`
	TPSAvg          float64   `json:"tps_avg"`
	TPSMedian       float64   `json:"tps_median"`
	TPSPeak         float64   `json:"tps_peak"`
	BatchP50Ms      float64   `json:"batch_p50_ms"`
	BatchP95Ms      float64   `json:"batch_p95_ms"`
	BatchMaxMs      float64   `json:"batch_max_ms"`
	Batches         int       `json:"batches"` // number of batches completed in the measurement window
	WorkerCPUCores  float64   `json:"worker_cpu_cores"`
	WorkerRSSPeak   int64     `json:"worker_rss_peak_bytes"`
	AvgMessageBytes int       `json:"avg_message_bytes"`
	CHBytesPerEvent float64   `json:"clickhouse_bytes_per_event"`
	CHCPUBusyAvg    float64   `json:"clickhouse_cpu_busy_avg"` // the host CPU usage ClickHouse sees, 0-1
	CHCPUBusyMax    float64   `json:"clickhouse_cpu_busy_max"`
	Series          []float64 `json:"series"`
}

// BenchStatus is a snapshot of the running or last benchmark.
type BenchStatus struct {
	ID           string               `json:"id"`
	State        string               `json:"state"`
	StartedAt    time.Time            `json:"started_at"`
	FinishedAt   *time.Time           `json:"finished_at,omitempty"`
	RequestedBy  string               `json:"requested_by"`
	Request      BenchRequest         `json:"request"`
	Phase        string               `json:"phase"` // preparing | schema | warmup | measuring | cleanup | done
	Profile      string               `json:"profile"`
	ProfileIndex int                  `json:"profile_index"`
	ProfileCount int                  `json:"profile_count"`
	ProgressPct  float64              `json:"progress_pct"`
	LiveTPS      float64              `json:"live_tps"`
	Environment  *BenchEnvironment    `json:"environment,omitempty"`
	Results      []BenchProfileResult `json:"results"`
	Warnings     []string             `json:"warnings"`
	ErrorCode    string               `json:"error_code,omitempty"`
	Error        string               `json:"error,omitempty"`
}

type benchRun struct {
	mu     sync.Mutex
	status BenchStatus
	req    BenchRequest // the full request with SQL samples (the SQL text is not kept in status)
	cancel context.CancelFunc
	total  float64 // total planned seconds (for the progress percentage)
	spent  float64
}

func (r *benchRun) update(f func(s *BenchStatus)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f(&r.status)
}

func (r *benchRun) snapshot() BenchStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.status
	s.Request.SQLSamples = nil // the SQL text is not exposed
	// Empty slices must be [] in JSON, not null (the UI and the stored history expect an array).
	s.Results = append(make([]BenchProfileResult, 0, len(s.Results)), s.Results...)
	s.Warnings = append(make([]string, 0, len(s.Warnings)), s.Warnings...)
	if s.Environment != nil {
		e := *s.Environment
		s.Environment = &e
	}
	if s.FinishedAt != nil {
		t := *s.FinishedAt
		s.FinishedAt = &t
	}
	return s
}

// BenchmarkManager manages the benchmark: at most one run at a time; its status can be queried, it can be cancelled; the results are stored in ClickHouse.
type BenchmarkManager struct {
	conn   driver.Conn
	prodDB string
	// openBench opens a connection bound to the isolated database (can be replaced in tests).
	openBench func(database string) (driver.Conn, error)
	// onTempDB is called when the name of the temporary database is chosen (tests use it for leak checks).
	onTempDB func(name string)

	mu  sync.Mutex
	cur *benchRun
}

// NewBenchmarkManager: conn is the production connection (schema discovery, temporary database creation, history); prodDB the production database name; openBench opens the isolated connection.
func NewBenchmarkManager(conn driver.Conn, prodDB string, openBench func(database string) (driver.Conn, error)) *BenchmarkManager {
	return &BenchmarkManager{conn: conn, prodDB: prodDB, openBench: openBench}
}

// Status returns the running or last benchmark; idle if none has ever run.
func (m *BenchmarkManager) Status() BenchStatus {
	m.mu.Lock()
	cur := m.cur
	m.mu.Unlock()
	if cur == nil {
		return BenchStatus{State: BenchStateIdle, Results: []BenchProfileResult{}, Warnings: []string{}}
	}
	return cur.snapshot()
}

// Cancel cancels the running benchmark; false if none is running.
func (m *BenchmarkManager) Cancel() bool {
	m.mu.Lock()
	cur := m.cur
	m.mu.Unlock()
	if cur == nil {
		return false
	}
	cur.mu.Lock()
	running := cur.status.State == BenchStateRunning
	cancel := cur.cancel
	cur.mu.Unlock()
	if running && cancel != nil {
		cancel()
	}
	return running
}

func randomBenchID() string {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b)
}

// Start starts the benchmark in the background; if one is already running it returns ErrBenchmarkRunning.
func (m *BenchmarkManager) Start(req BenchRequest, requestedBy string) (BenchStatus, error) {
	if err := req.normalize(); err != nil {
		return BenchStatus{}, err
	}
	m.mu.Lock()
	// m.cur is read under the lock; after the lock is released another Start may replace it.
	if cur := m.cur; cur != nil {
		cur.mu.Lock()
		running := cur.status.State == BenchStateRunning
		cur.mu.Unlock()
		if running {
			m.mu.Unlock()
			return cur.snapshot(), ErrBenchmarkRunning
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), benchRunTimeout)
	run := &benchRun{cancel: cancel, req: req}
	run.status = BenchStatus{
		ID: randomBenchID(), State: BenchStateRunning, StartedAt: time.Now().UTC(), RequestedBy: requestedBy, Request: req, Phase: "preparing",
		ProfileCount: len(req.Profiles), Results: []BenchProfileResult{}, Warnings: []string{},
	}
	for range req.Profiles {
		run.total += float64(req.DurationSeconds) + benchWarmup(req.DurationSeconds).Seconds()
	}
	run.total += 6 // margin for schema copy + cleanup
	m.cur = run
	m.mu.Unlock()
	go m.execute(ctx, cancel, run)
	return run.snapshot(), nil
}

// benchWarmup is the warm-up time not counted in the measurement (so that connections, caches and ClickHouse parts warm up).
func benchWarmup(duration int) time.Duration {
	w := duration / 3
	if w > 3 {
		w = 3
	}
	if w < 1 {
		w = 1
	}
	return time.Duration(w) * time.Second
}

// dropBenchDatabase drops the temporary database. When the setup is cancelled the CREATE TABLE on the server can continue even if the client
// stops waiting; DROP then returns 219
// ("New table appeared in database being dropped"). In that case it is retried at short
// intervals, otherwise the database is left behind.
func dropBenchDatabase(ctx context.Context, conn driver.Conn, db string) error {
	var err error
	for attempt := 0; attempt < 10; attempt++ {
		if err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+db+" SYNC"); err == nil {
			return nil
		}
		var ex *clickhouse.Exception
		if !errors.As(err, &ex) || ex.Code != 219 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt+1) * 200 * time.Millisecond):
		}
	}
	return err
}

func (m *BenchmarkManager) execute(ctx context.Context, cancel context.CancelFunc, run *benchRun) {
	defer cancel()
	var benchDB string
	var benchConn driver.Conn
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		run.update(func(s *BenchStatus) { s.Phase = "cleanup" })
		if benchConn != nil {
			_ = benchConn.Close()
		}
		if benchDB != "" {
			cctx, ccancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer ccancel()
			if err := dropBenchDatabase(cctx, m.conn, benchDB); err != nil {
				log.Printf("[benchmark] could not delete the temporary database (%s): %v", benchDB, err)
				run.update(func(s *BenchStatus) {
					s.Warnings = append(s.Warnings, fmt.Sprintf("temp_db_not_dropped:%s", benchDB))
				})
			}
		}
	}
	finish := func(state, code, msg string) {
		cleanup()
		now := time.Now().UTC()
		seal := func(s *BenchStatus) {
			s.State, s.ErrorCode, s.Error, s.FinishedAt = state, code, msg, &now
			s.Phase, s.LiveTPS = "done", 0
			if state == BenchStateDone {
				s.ProgressPct = 100
			}
		}
		// It is not declared "done" before it is written to history: when the UI sees the finish and reads the history the run is there.
		final := run.snapshot()
		seal(&final)
		m.persist(final)
		run.update(seal)
	}
	// Cancellation can come at any stage (preparation, schema copy, measurement): that stage's error must not show a job cut by the user's request as "failed".
	fail := func(code, msg string) {
		if errors.Is(ctx.Err(), context.Canceled) {
			finish(BenchStateCancelled, "cancelled", "benchmarktan vazgeçildi")
			return
		}
		finish(BenchStateFailed, code, msg)
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[benchmark] unexpected error: %v", r)
			finish(BenchStateFailed, "internal", fmt.Sprintf("beklenmeyen hata: %v", r))
		}
	}()

	env, err := m.probeEnvironment(ctx)
	if err != nil {
		fail(benchCode(err, "clickhouse_unavailable"), err.Error())
		return
	}
	run.update(func(s *BenchStatus) { s.Environment = env })
	if env.DiskFreeBytes > 0 && env.DiskFreeBytes < benchMinFreeDisk {
		fail("insufficient_disk", fmt.Sprintf("ClickHouse diskinde yeterli boş alan yok (%d MiB < %d MiB)", env.DiskFreeBytes>>20, int64(benchMinFreeDisk)>>20))
		return
	}
	warns := benchEnvWarnings(env)
	run.update(func(s *BenchStatus) { s.Warnings = append(s.Warnings, warns...) })

	// Isolated schema.
	run.update(func(s *BenchStatus) { s.Phase = "schema" })
	m.dropStaleDatabases(ctx)
	benchDB = benchDBPrefix + randomBenchID()
	if m.onTempDB != nil {
		m.onTempDB(benchDB)
	}
	baseTables, _, err := m.cloneSchema(ctx, benchDB)
	if err != nil {
		fail(benchCode(err, "schema_clone_failed"), err.Error())
		return
	}
	benchConn, err = m.openBench(benchDB)
	if err != nil {
		fail("clickhouse_unavailable", fmt.Sprintf("yalıtılmış bağlantı açılamadı: %v", err))
		return
	}
	if err := benchConn.Ping(ctx); err != nil {
		fail("clickhouse_unavailable", fmt.Sprintf("yalıtılmış bağlantı yanıt vermiyor: %v", err))
		return
	}

	req := run.req
	for i, profile := range req.Profiles {
		if ctx.Err() != nil {
			break
		}
		run.update(func(s *BenchStatus) { s.Profile, s.ProfileIndex = profile, i+1 })
		res, perr := m.measureProfile(ctx, run, profile, req, benchConn, benchDB, baseTables, i == len(req.Profiles)-1)
		if perr != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				break
			}
			fail(benchCode(perr, "insert_failed"), perr.Error())
			return
		}
		run.update(func(s *BenchStatus) {
			s.Results = append(s.Results, res)
			s.Warnings = append(s.Warnings, benchResultWarnings(env, res)...)
		})
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		finish(BenchStateCancelled, "cancelled", "benchmarktan vazgeçildi")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		finish(BenchStateFailed, "timeout", "benchmark zaman aşımına uğradı")
	default:
		finish(BenchStateDone, "", "")
	}
}

func benchCode(err error, fallback string) string {
	var be *BenchError
	if errors.As(err, &be) {
		return be.Code
	}
	return fallback
}

// benchEnvWarnings: environment conditions that affect the reliability of the measurement (the UI translates the code).
func benchEnvWarnings(env *BenchEnvironment) []string {
	var w []string
	if env.BaselineCPUCores > 0.3 {
		w = append(w, fmt.Sprintf("live_ingest_active:%.2f", env.BaselineCPUCores))
	}
	if env.WorkerCPULimit > 0 && env.WorkerCPULimit < 1 {
		w = append(w, fmt.Sprintf("worker_cpu_below_one:%.2f", env.WorkerCPULimit))
	}
	if strings.Contains(strings.ToLower(env.TableEngine), "replicated") {
		w = append(w, "replicated_engine")
	}
	return w
}

func benchResultWarnings(env *BenchEnvironment, r BenchProfileResult) []string {
	var w []string
	if r.Batches < benchMinBatches {
		w = append(w, fmt.Sprintf("few_batches:%s:%d", r.Profile, r.Batches))
	}
	limit := env.WorkerCPULimit
	if limit <= 0 {
		limit = float64(env.NumCPU)
	}
	if limit > 0 && r.WorkerCPUCores >= 0.9*limit && limit <= 2 {
		w = append(w, fmt.Sprintf("worker_cpu_bound:%s:%.2f:%.2f", r.Profile, r.WorkerCPUCores, limit))
	}
	if env.WorkerMemoryLimit > 0 && float64(r.WorkerRSSPeak) >= 0.85*float64(env.WorkerMemoryLimit) {
		w = append(w, fmt.Sprintf("worker_memory_high:%s:%d:%d", r.Profile, r.WorkerRSSPeak>>20, env.WorkerMemoryLimit>>20))
	}
	return w
}

// probeEnvironment: environment information and prerequisites (ClickHouse access, table engine, free disk).
func (m *BenchmarkManager) probeEnvironment(ctx context.Context) (*BenchEnvironment, error) {
	env := &BenchEnvironment{GoVersion: runtime.Version(), NumCPU: runtime.NumCPU(), WorkerCPULimit: benchCgroupCPULimit(), WorkerMemoryLimit: benchCgroupMemoryLimit(), HostMemoryBytes: benchHostMemoryBytes()}
	if err := m.conn.QueryRow(ctx, "SELECT version()").Scan(&env.ClickHouseVersion); err != nil {
		return nil, benchErr("clickhouse_unavailable", "ClickHouse'a ulaşılamıyor: %v", err)
	}
	var engine string
	if err := m.conn.QueryRow(ctx, "SELECT engine FROM system.tables WHERE database = ? AND name = 'global_db_activity_logs'", m.prodDB).Scan(&engine); err != nil {
		return nil, benchErr("schema_missing", "%s.global_db_activity_logs tablosu bulunamadı: %v", m.prodDB, err)
	}
	env.TableEngine = engine
	// In a cluster (Replicated*) the measurement is done on the temporary copy with a local engine (benchLocalEngine): this server's ingest rate is measured, the replication
	// load to the replicas does not enter the measurement (warning: replicated_engine). A Distributed table is not part of this product's schema.
	if strings.Contains(engine, "Distributed") {
		return nil, benchErr("unsupported_engine", "benchmark Distributed tablolarla çalışmaz (tablo motoru: %s)", engine)
	}
	var cpus uint64
	if err := m.conn.QueryRow(ctx, "SELECT count() FROM system.asynchronous_metrics WHERE metric LIKE 'OSUserTimeCPU%'").Scan(&cpus); err == nil {
		env.ClickHouseCPUs = int(cpus)
	}
	// ClickHouse 26.8 folds the per-core metrics (OSUserTimeCPU0, OSUserTimeCPU1, ...) into one Map metric, so the count above becomes 1 on a many-core
	// host. A count of one therefore falls back to the server's own thread default (the number of cores it sees), which every version answers.
	if cpus <= 1 {
		var threads uint64
		if err := m.conn.QueryRow(ctx, "SELECT toUInt64(getSetting('max_threads'))").Scan(&threads); err == nil && threads > cpus {
			env.ClickHouseCPUs = int(threads)
		}
	}
	var memTotal, cgTotal float64
	_ = m.conn.QueryRow(ctx, "SELECT value FROM system.asynchronous_metrics WHERE metric = 'OSMemoryTotal'").Scan(&memTotal)
	_ = m.conn.QueryRow(ctx, "SELECT value FROM system.asynchronous_metrics WHERE metric = 'CGroupMemoryTotal'").Scan(&cgTotal)
	switch {
	case cgTotal > 0 && cgTotal < 1<<60 && (memTotal == 0 || cgTotal < memTotal):
		env.ClickHouseMemoryBytes = int64(cgTotal)
	default:
		env.ClickHouseMemoryBytes = int64(memTotal)
	}
	var free uint64
	if err := m.conn.QueryRow(ctx, "SELECT free_space FROM system.disks WHERE name = 'default'").Scan(&free); err == nil && free < 1<<62 {
		env.DiskFreeBytes = int64(free)
	}
	// Live ingest CPU: this process's CPU usage over 2 s.
	c0, t0 := benchProcessCPUSeconds(), time.Now()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	if dt := time.Since(t0).Seconds(); dt > 0 {
		env.BaselineCPUCores = (benchProcessCPUSeconds() - c0) / dt
	}
	return env, nil
}

// dropStaleDatabases: drops the temporary databases left over from a crashed benchmark (older than 30 min; so as not to disturb another copy's running test).
func (m *BenchmarkManager) dropStaleDatabases(ctx context.Context) {
	rows, err := m.conn.Query(ctx, "SELECT database, max(metadata_modification_time) AS last FROM system.tables WHERE startsWith(database, 'qubesight_bench_') GROUP BY database")
	if err != nil {
		return
	}
	defer rows.Close()
	var stale []string
	for rows.Next() {
		var name string
		var last time.Time
		if err := rows.Scan(&name, &last); err == nil && benchDBNameRe.MatchString(name) && time.Since(last) > 30*time.Minute {
			stale = append(stale, name)
		}
	}
	for _, name := range stale {
		if err := m.conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" SYNC"); err == nil {
			log.Printf("[benchmark] old temporary database deleted: %s", name)
		}
	}
}

// cloneSchema copies the tables of the ingest path (the main table, the quarantine queue, the target tables and views of the materialized views) to benchDB and verifies isolation.
// It returns separately the names of the tables and materialized views that carry data.
func (m *BenchmarkManager) cloneSchema(ctx context.Context, benchDB string) (baseNames, mvList []string, err error) {
	if !benchDBNameRe.MatchString(benchDB) || benchDB == m.prodDB {
		return nil, nil, benchErr("internal", "geçersiz geçici veritabanı adı")
	}
	ddlOf := func(name string) (ddl, engine string, deps []string, err error) {
		err = m.conn.QueryRow(ctx, "SELECT create_table_query, engine, dependencies_table FROM system.tables WHERE database = ? AND name = ?", m.prodDB, name).Scan(&ddl, &engine, &deps)
		return
	}
	mainDDL, _, mvNames, derr := ddlOf("global_db_activity_logs")
	err = derr
	if err != nil {
		return nil, nil, benchErr("schema_missing", "global_db_activity_logs şeması okunamadı: %v", err)
	}
	baseNames = []string{"global_db_activity_logs"}
	baseDDL := map[string]string{"global_db_activity_logs": mainDDL}
	if ddl, _, _, err := ddlOf("unparsed_logs_queue"); err == nil {
		baseNames = append(baseNames, "unparsed_logs_queue")
		baseDDL["unparsed_logs_queue"] = ddl
	}
	mvDDL := map[string]string{}
	for _, mv := range mvNames {
		ddl, engine, _, err := ddlOf(mv)
		if err != nil || engine != "MaterializedView" {
			continue
		}
		target := benchMVTargetTable(ddl)
		if target == "" {
			return nil, nil, benchErr("schema_clone_failed", "%s görünümünün hedef tablosu çözülemedi", mv)
		}
		if _, dup := baseDDL[target]; !dup {
			tddl, _, _, err := ddlOf(target)
			if err != nil {
				return nil, nil, benchErr("schema_clone_failed", "%s hedef tablosu okunamadı: %v", target, err)
			}
			baseNames = append(baseNames, target)
			baseDDL[target] = tddl
		}
		mvList = append(mvList, mv)
		mvDDL[mv] = ddl
	}
	all := append(append([]string(nil), baseNames...), mvList...)

	if err := m.conn.Exec(ctx, "CREATE DATABASE "+benchDB); err != nil {
		return nil, nil, benchErr("create_database_denied", "geçici veritabanı oluşturulamadı (CREATE DATABASE yetkisi gerekir): %v", err)
	}
	for _, name := range append(append([]string(nil), baseNames...), mvList...) {
		src := baseDDL[name]
		if src == "" {
			src = mvDDL[name]
		}
		ddl, err := benchRewriteDDL(src, m.prodDB, benchDB, all)
		if err != nil {
			return nil, nil, benchErr("schema_isolation_failed", "%s: %v", name, err)
		}
		if err := m.conn.Exec(ctx, ddl); err != nil {
			return nil, nil, benchErr("schema_clone_failed", "%s kopyalanamadı: %v", name, err)
		}
	}
	// Verification: no statement in the isolated database must reference the production database.
	rows, err := m.conn.Query(ctx, "SELECT name, create_table_query FROM system.tables WHERE database = ?", benchDB)
	if err != nil {
		return nil, nil, benchErr("schema_clone_failed", "kopyalanan şema doğrulanamadı: %v", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			return nil, nil, benchErr("schema_clone_failed", "kopyalanan şema okunamadı: %v", err)
		}
		if err := benchAssertIsolated(ddl, m.prodDB); err != nil {
			return nil, nil, benchErr("schema_isolation_failed", "%s: %v", name, err)
		}
		n++
	}
	if n != len(all) {
		return nil, nil, benchErr("schema_clone_failed", "beklenen %d tablo yerine %d tablo kopyalandı", len(all), n)
	}
	return baseNames, mvList, nil
}

// measureProfile runs a profile for the warm-up + measurement time.
func (m *BenchmarkManager) measureProfile(ctx context.Context, run *benchRun, profile string, req BenchRequest, benchConn driver.Conn, benchDB string, tables []string, last bool) (BenchProfileResult, error) {
	var lines []string
	if profile == BenchProfileCustom {
		lines = req.SQLSamples
	}
	gen := NewBenchGenerator(time.Now().UnixNano(), "bench", nil, profile == BenchProfileHeavy, lines, "")
	pool, err := newBenchPool(gen, 12<<20, 512, 8192, time.Now())
	if err != nil {
		return BenchProfileResult{}, benchErr("internal", "ileti havuzu kurulamadı: %v", err)
	}
	w := &IngestionWorker{chConn: benchConn, filebeatEnabled: true, isolated: true}
	warm := benchWarmup(req.DurationSeconds)
	measure := time.Duration(req.DurationSeconds) * time.Second
	start := time.Now()
	measureStart := start.Add(warm)
	end := measureStart.Add(measure)
	hardEnd := end.Add(benchExtension(req.DurationSeconds))

	// The host CPU usage ClickHouse sees and this process's memory peak, sampled once a second in the measurement window.
	var chBusy []float64
	var rssPeak int64
	samplerDone := make(chan struct{})
	samplerCtx, stopSampler := context.WithCancel(ctx)
	go func() {
		defer close(samplerDone)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-samplerCtx.Done():
				return
			case now := <-t.C:
				if now.Before(measureStart) {
					continue
				}
				var user, sys float64
				e1 := m.conn.QueryRow(samplerCtx, "SELECT value FROM system.asynchronous_metrics WHERE metric = 'OSUserTimeNormalized'").Scan(&user)
				e2 := m.conn.QueryRow(samplerCtx, "SELECT value FROM system.asynchronous_metrics WHERE metric = 'OSSystemTimeNormalized'").Scan(&sys)
				if e1 == nil && e2 == nil {
					// The normalized metric is in the 0-1 range; in a CPU-limited container the whole host's usage divided by the limited core count can exceed 1.
					chBusy = append(chBusy, math.Min(1, math.Max(0, user+sys)))
				}
			}
		}
	}()
	var stopOnce sync.Once
	stopSamplerAndWait := func() { stopOnce.Do(func() { stopSampler(); <-samplerDone }) }
	defer stopSamplerAndWait()

	var flushes []benchFlush
	var cpu0 float64
	var cpuT0 time.Time
	batch := make([]RawLog, 0, benchBatchSize)
	phase := "warmup"
	run.update(func(s *BenchStatus) { s.Phase = phase })
	measuring := false
	for {
		if now := time.Now(); now.After(hardEnd) || (!now.Before(end) && len(flushes) >= benchMinBatches) {
			break
		}
		if err := ctx.Err(); err != nil {
			return BenchProfileResult{}, err
		}
		batch = batch[:0]
		for len(batch) < benchBatchSize {
			batch = w.appendDecoded(batch, kafka.Message{Topic: "raw-db-logs", Value: pool.Next()})
		}
		fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		t0 := time.Now()
		err := w.flushBatch(fctx, batch, nil)
		cancel()
		lat := time.Since(t0)
		if err != nil {
			if ctx.Err() != nil {
				return BenchProfileResult{}, ctx.Err()
			}
			return BenchProfileResult{}, benchErr("insert_failed", "ClickHouse'a yazma başarısız: %v", err)
		}
		done := time.Now()
		if !measuring && done.After(measureStart) {
			measuring, phase = true, "measuring"
			cpu0, cpuT0 = benchProcessCPUSeconds(), done
			run.update(func(s *BenchStatus) { s.Phase = phase })
		}
		if measuring {
			flushes = append(flushes, benchFlush{at: done, events: len(batch), latency: lat})
			if rss := benchProcessRSSBytes(); rss > rssPeak {
				rssPeak = rss
			}
		}
		live := 0.0
		if n := len(flushes); n >= 2 {
			from := n - 4
			if from < 0 {
				from = 0
			}
			ev := 0
			for _, f := range flushes[from+1:] {
				ev += f.events
			}
			if dt := flushes[n-1].at.Sub(flushes[from].at).Seconds(); dt > 0 {
				live = float64(ev) / dt
			}
		} else if dt := done.Sub(start).Seconds(); dt > 0 && !measuring {
			live = float64(len(batch)) / dt
		}
		elapsed := time.Since(start).Seconds()
		run.update(func(s *BenchStatus) {
			s.LiveTPS = live
			spent := run.spent + elapsed
			if run.total > 0 {
				s.ProgressPct = 100 * spent / run.total
				if s.ProgressPct > 99 {
					s.ProgressPct = 99
				}
			}
		})
	}
	stopSamplerAndWait()
	cpuCores := 0.0
	if len(flushes) > 0 {
		if dt := flushes[len(flushes)-1].at.Sub(cpuT0).Seconds(); dt > 0 {
			cpuCores = (benchProcessCPUSeconds() - cpu0) / dt
		}
	}
	stats := benchSummarize(flushes)
	res := BenchProfileResult{
		Profile: profile, Events: stats.Events, Batches: len(flushes), Seconds: round1Bench(stats.Seconds), TPSAvg: round1Bench(stats.TPSAvg), TPSMedian: round1Bench(stats.TPSMedian), TPSPeak: round1Bench(stats.TPSPeak),
		BatchP50Ms: round1Bench(stats.P50ms), BatchP95Ms: round1Bench(stats.P95ms), BatchMaxMs: round1Bench(stats.MaxMs), WorkerCPUCores: round2Bench(cpuCores),
		WorkerRSSPeak: rssPeak, AvgMessageBytes: pool.avg, Series: stats.Series,
	}
	for i := range res.Series {
		res.Series[i] = round1Bench(res.Series[i])
	}
	if n := len(chBusy); n > 0 {
		sum, mx := 0.0, 0.0
		for _, v := range chBusy {
			sum += v
			if v > mx {
				mx = v
			}
		}
		res.CHCPUBusyAvg, res.CHCPUBusyMax = round2Bench(sum/float64(n)), round2Bench(mx)
	}
	// Disk bytes per event (main table + summary tables + quarantine queue), then clean up for the next profile.
	var bytes, rows uint64
	if err := benchConn.QueryRow(ctx, "SELECT sum(bytes_on_disk), sumIf(rows, table = 'global_db_activity_logs') FROM system.parts WHERE database = ? AND active", benchDB).Scan(&bytes, &rows); err == nil && rows > 0 {
		res.CHBytesPerEvent = round1Bench(float64(bytes) / float64(rows))
	}
	run.mu.Lock()
	run.spent += time.Since(start).Seconds()
	run.mu.Unlock()
	if !last {
		for _, t := range tables {
			_ = m.conn.Exec(ctx, "TRUNCATE TABLE IF EXISTS "+benchDB+"."+t)
		}
	}
	if len(flushes) < 2 {
		return res, benchErr("too_slow", "ölçüm penceresinde yalnızca %d toplu iş tamamlandı (en az 2 gerekir; ortam çok yavaş ya da meşgul)", len(flushes))
	}
	return res, nil
}

func round1Bench(x float64) float64 { return math.Round(x*10) / 10 }

func round2Bench(x float64) float64 { return math.Round(x*100) / 100 }

// ---- persistence (history) ----

const benchHistoryDDL = `CREATE TABLE IF NOT EXISTS qubesight_benchmark_runs (
	id String,
	started_at DateTime64(3),
	finished_at DateTime64(3),
	state LowCardinality(String),
	requested_by String,
	result String
) ENGINE = ReplacingMergeTree(finished_at) ORDER BY id`

// persist writes the finished run to the history table (a failed write does not break the run).
func (m *BenchmarkManager) persist(s BenchStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := m.conn.Exec(ctx, benchHistoryDDL); err != nil {
		log.Printf("[benchmark] could not create the history table: %v", err)
		return
	}
	body, err := json.Marshal(s)
	if err != nil {
		return
	}
	fin := time.Now().UTC()
	if s.FinishedAt != nil {
		fin = *s.FinishedAt
	}
	if err := m.conn.Exec(ctx, "INSERT INTO qubesight_benchmark_runs (id, started_at, finished_at, state, requested_by, result) VALUES (?, ?, ?, ?, ?, ?)",
		s.ID, s.StartedAt, fin, s.State, s.RequestedBy, string(body)); err != nil {
		log.Printf("[benchmark] could not write to the history: %v", err)
	}
}

// History returns the latest runs (newest first); empty if the table does not exist.
func (m *BenchmarkManager) History(ctx context.Context, limit int) ([]BenchStatus, error) {
	return LoadBenchHistory(ctx, m.conn, limit)
}

// LoadBenchHistory reads the latest runs (newest first) from the history table; if the table does not exist yet it creates it and returns empty. The control-plane reads the history directly from here
// (the worker need not be up); the status is only in the worker.
func LoadBenchHistory(ctx context.Context, conn driver.Conn, limit int) ([]BenchStatus, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if err := conn.Exec(ctx, benchHistoryDDL); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, "SELECT result FROM qubesight_benchmark_runs FINAL ORDER BY started_at DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []BenchStatus{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var s BenchStatus
		if json.Unmarshal([]byte(raw), &s) == nil {
			out = append(out, s)
		}
	}
	return out, nil
}
