// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/chmirror"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
	"github.com/segmentio/kafka-go"
)

// Benchmark tests against a real ClickHouse: the "production" database is a single-use test database (main table + summary tables and views + quarantine queue).

type benchFixture struct {
	conn   driver.Conn
	prodDB string
	mgr    *BenchmarkManager
	open   func(database string) (driver.Conn, error)

	mu    sync.Mutex
	temps []string // temporary database names chosen by the manager
}

func benchTestOpener() func(database string) (driver.Conn, error) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	user := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_USER")
	if user == "" {
		user = "default"
	}
	pass := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")
	return func(database string) (driver.Conn, error) {
		return chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: database, Username: user, Password: pass}, DialTimeout: 3 * time.Second})
	}
}

func newBenchFixture(t *testing.T) *benchFixture {
	t.Helper()
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var prodDB string
	if err := conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&prodDB); err != nil {
		t.Fatal(err)
	}
	if err := (&db.ClickHouseRepo{Conn: conn}).EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `CREATE TABLE unparsed_logs_queue (log_id UUID DEFAULT generateUUIDv4(), event_time DateTime64(3), source String, raw_payload String)
		ENGINE = MergeTree() PARTITION BY toYYYYMM(event_time) ORDER BY event_time`); err != nil {
		t.Fatal(err)
	}
	f := &benchFixture{conn: conn, prodDB: prodDB, open: benchTestOpener()}
	f.mgr = NewBenchmarkManager(conn, prodDB, f.open)
	f.mgr.onTempDB = func(name string) {
		f.mu.Lock()
		f.temps = append(f.temps, name)
		f.mu.Unlock()
	}
	// So that no temporary database is left even if a verification fails (runs before testutil's cleanup).
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		f.mgr.Cancel()
		f.waitIdle(30 * time.Second)
		for _, name := range f.tempNames() {
			_ = conn.Exec(cctx, "DROP DATABASE IF EXISTS "+name+" SYNC")
		}
	})
	return f
}

func (f *benchFixture) tempNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.temps...)
}

func (f *benchFixture) waitIdle(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && f.mgr.Status().State == BenchStateRunning {
		time.Sleep(100 * time.Millisecond)
	}
}

func (f *benchFixture) waitFinished(t *testing.T, timeout time.Duration) BenchStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s := f.mgr.Status(); s.State != BenchStateRunning {
			return s
		}
		time.Sleep(200 * time.Millisecond)
	}
	f.mgr.Cancel()
	t.Fatalf("benchmark %v içinde bitmedi: %+v", timeout, f.mgr.Status())
	return BenchStatus{}
}

func (f *benchFixture) dbExists(t *testing.T, name string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var n uint64
	if err := f.conn.QueryRow(ctx, "SELECT count() FROM system.databases WHERE name = ?", name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// prodRows is the row count of all MergeTree tables in the production database (excluding the history table): the benchmark must not change them.
func (f *benchFixture) prodRows(t *testing.T) map[string]uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rows, err := f.conn.Query(ctx, "SELECT name FROM system.tables WHERE database = ? AND engine LIKE '%MergeTree' AND name != 'qubesight_benchmark_runs'", f.prodDB)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		names = append(names, name)
	}
	rows.Close()
	out := map[string]uint64{}
	for _, name := range names {
		var n uint64
		if err := f.conn.QueryRow(ctx, "SELECT count() FROM "+f.prodDB+"."+name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[name] = n
	}
	return out
}

func TestBenchmarkMeasuresInIsolationAndLeavesNoTrace(t *testing.T) {
	f := newBenchFixture(t)
	before := f.prodRows(t)
	for _, want := range []string{"global_db_activity_logs", "unparsed_logs_queue", "activity_event_states_v2", "activity_dim_states_v2"} {
		if _, ok := before[want]; !ok {
			t.Fatalf("test şeması eksik: %s yok (%v)", want, before)
		}
	}
	const secretSQL = "SELECT secret_col FROM payroll_secret WHERE id = 1"
	started, err := f.mgr.Start(BenchRequest{DurationSeconds: 5, Profiles: []string{"simple", "custom"}, SQLSamples: []string{secretSQL, "UPDATE payroll_secret SET secret_col = 2 WHERE id = 3"}}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if started.State != BenchStateRunning || started.Request.SQLSamples != nil || started.Request.SQLSampleCount != 2 || started.ProfileCount != 2 {
		t.Fatalf("başlangıç durumu: %+v", started)
	}
	// While running, a second start is rejected and returns the status of the running run.
	again, err := f.mgr.Start(BenchRequest{}, "other")
	if !errors.Is(err, ErrBenchmarkRunning) || again.ID != started.ID {
		t.Fatalf("ikinci başlatma: %v (%s ≠ %s)", err, again.ID, started.ID)
	}

	final := f.waitFinished(t, 150*time.Second)
	if final.State != BenchStateDone {
		t.Fatalf("durum %s (%s: %s), uyarılar %v", final.State, final.ErrorCode, final.Error, final.Warnings)
	}
	if final.Phase != "done" || final.FinishedAt == nil || final.ProgressPct != 100 || final.LiveTPS != 0 || final.RequestedBy != "tester" {
		t.Fatalf("bitiş alanları: %+v", final)
	}
	if env := final.Environment; env == nil || env.ClickHouseVersion == "" || !strings.Contains(env.TableEngine, "MergeTree") || env.NumCPU <= 0 {
		t.Fatalf("ortam: %+v", final.Environment)
	}
	if len(final.Results) != 2 || final.Results[0].Profile != "simple" || final.Results[1].Profile != "custom" {
		t.Fatalf("sonuçlar: %+v", final.Results)
	}
	for _, r := range final.Results {
		if r.Events < 2*benchBatchSize || r.TPSAvg <= 0 || r.TPSMedian <= 0 || r.TPSPeak <= 0 || r.Seconds <= 0 || len(r.Series) == 0 {
			t.Errorf("%s: ölçüm eksik: %+v", r.Profile, r)
		}
		// The batch count must be consistent with the event count (each batch is benchBatchSize events); if the count were zero the user would always see the "few batches" warning.
		if r.Batches < 2 || r.Events != int64(r.Batches)*benchBatchSize {
			t.Errorf("%s: toplu iş sayısı %d, olay %d", r.Profile, r.Batches, r.Events)
		}
		if r.BatchP95Ms < r.BatchP50Ms || r.BatchMaxMs < r.BatchP95Ms || r.AvgMessageBytes < 300 || r.CHBytesPerEvent <= 0 || r.WorkerCPUCores <= 0 {
			t.Errorf("%s: gecikme/boyut/CPU alanları: %+v", r.Profile, r)
		}
		t.Logf("%s: %.0f olay/sn ort., medyan %.0f, tepe %.0f; toplu iş p50 %.0f ms p95 %.0f ms; worker %.2f çekirdek; %.0f B/olay; %d olay / %.1f sn",
			r.Profile, r.TPSAvg, r.TPSMedian, r.TPSPeak, r.BatchP50Ms, r.BatchP95Ms, r.WorkerCPUCores, r.CHBytesPerEvent, r.Events, r.Seconds)
	}

	// Production data did not change; the temporary database was dropped.
	if after := f.prodRows(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("benchmark üretim tablolarını değiştirdi: %v → %v", before, after)
	}
	temps := f.tempNames()
	if len(temps) != 1 || !benchDBNameRe.MatchString(temps[0]) {
		t.Fatalf("geçici veritabanları: %v", temps)
	}
	if f.dbExists(t, temps[0]) {
		t.Fatalf("geçici veritabanı %s silinmedi", temps[0])
	}

	// History: it must have been written at the end; the user's SQL is found neither in the status nor in the history.
	hctx, hcancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer hcancel()
	hist, err := f.mgr.History(hctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 1 || hist[0].ID != final.ID || hist[0].State != BenchStateDone || len(hist[0].Results) != 2 {
		t.Fatalf("geçmiş: %+v", hist)
	}
	for name, v := range map[string]any{"durum": final, "geçmiş": hist} {
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "payroll_secret") || strings.Contains(string(b), "secret_col") {
			t.Fatalf("%s kullanıcının SQL metnini taşıyor", name)
		}
	}
	// It can be restarted when the job is done (it does not return to idle with the previous run's results; the final state is visible).
	if s := f.mgr.Status(); s.ID != final.ID || s.State != BenchStateDone {
		t.Fatalf("son durum korunmalı: %+v", s)
	}
}

func TestBenchmarkCancelDropsTheTemporaryDatabase(t *testing.T) {
	f := newBenchFixture(t)
	before := f.prodRows(t)
	if _, err := f.mgr.Start(BenchRequest{DurationSeconds: 40, Profiles: []string{"simple"}}, "tester"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if p := f.mgr.Status().Phase; p == "warmup" || p == "measuring" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if p := f.mgr.Status().Phase; p != "warmup" && p != "measuring" {
		t.Fatalf("ölçüm başlamadı, aşama %q", p)
	}
	if !f.mgr.Cancel() {
		t.Fatal("çalışan benchmark iptal edilemedi")
	}
	started := time.Now()
	final := f.waitFinished(t, 40*time.Second)
	if final.State != BenchStateCancelled || final.ErrorCode != "cancelled" || final.FinishedAt == nil {
		t.Fatalf("iptal sonrası durum: %+v", final)
	}
	if took := time.Since(started); took > 20*time.Second {
		t.Errorf("iptalin etkisi %v sürdü", took)
	}
	if f.mgr.Cancel() {
		t.Error("bitmiş koşu ikinci kez iptal edilmemeli")
	}
	temps := f.tempNames()
	if len(temps) != 1 || f.dbExists(t, temps[0]) {
		t.Fatalf("geçici veritabanı silinmeli: %v", temps)
	}
	if after := f.prodRows(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("üretim tabloları değişti: %v → %v", before, after)
	}
	hctx, hcancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer hcancel()
	if hist, err := f.mgr.History(hctx, 5); err != nil || len(hist) != 1 || hist[0].State != BenchStateCancelled {
		t.Fatalf("iptal edilen koşu geçmişte olmalı: %v %+v", err, hist)
	}
	// A new run can be started after cancellation.
	if _, err := f.mgr.Start(BenchRequest{DurationSeconds: 5, Profiles: []string{"simple"}}, "tester"); err != nil {
		t.Fatalf("iptalden sonra başlatılamadı: %v", err)
	}
	f.mgr.Cancel()
	f.waitFinished(t, 40*time.Second)
}

// Cancellation can also come in the preparation/schema stage (the user presses Cancel right after Start): the result must be "cancelled", not "failed", and no temporary database must be left.
func TestBenchmarkCancelDuringSetupIsCancelledNotFailed(t *testing.T) {
	f := newBenchFixture(t)
	before := f.prodRows(t)
	for _, phase := range []string{"preparing", "schema"} {
		if _, err := f.mgr.Start(BenchRequest{DurationSeconds: 30, Profiles: []string{"simple"}}, "tester"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) && f.mgr.Status().Phase != phase {
			time.Sleep(20 * time.Millisecond)
		}
		if got := f.mgr.Status().Phase; got != phase {
			t.Logf("aşama %q yakalanamadı (%q); iptal yine de sınanır", phase, got)
		}
		if !f.mgr.Cancel() {
			t.Fatalf("%s: iptal edilemedi", phase)
		}
		final := f.waitFinished(t, 40*time.Second)
		if final.State != BenchStateCancelled || final.ErrorCode != "cancelled" {
			t.Fatalf("%s aşamasında iptal: durum %s (%s: %s)", phase, final.State, final.ErrorCode, final.Error)
		}
	}
	for _, name := range f.tempNames() {
		if f.dbExists(t, name) {
			t.Fatalf("geçici veritabanı %s silinmeli", name)
		}
	}
	if after := f.prodRows(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("üretim tabloları değişti: %v → %v", before, after)
	}
}

// If a view in the ingest path references a table that is not copied (JOIN) isolation cannot be ensured: the run must stop before starting, with a clear error code.
func TestBenchmarkRefusesWhenTheIngestPathCannotBeIsolated(t *testing.T) {
	f := newBenchFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, ddl := range []string{
		"CREATE TABLE bench_dim (k String) ENGINE = MergeTree ORDER BY k",
		"CREATE TABLE bench_tgt (log_id UUID) ENGINE = MergeTree ORDER BY log_id",
		"CREATE MATERIALIZED VIEW bench_mv TO bench_tgt AS SELECT a.log_id AS log_id FROM global_db_activity_logs AS a LEFT JOIN bench_dim AS d ON d.k = a.log_source",
	} {
		if err := f.conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.mgr.Start(BenchRequest{DurationSeconds: 5, Profiles: []string{"simple"}}, "tester"); err != nil {
		t.Fatal(err)
	}
	final := f.waitFinished(t, 60*time.Second)
	if final.State != BenchStateFailed || final.ErrorCode != "schema_isolation_failed" || len(final.Results) != 0 {
		t.Fatalf("yalıtılamayan şema reddedilmeli: %+v", final)
	}
	temps := f.tempNames()
	if len(temps) != 1 || f.dbExists(t, temps[0]) {
		t.Fatalf("geçici veritabanı silinmeli: %v", temps)
	}
}

// A direct test of cloneSchema: the views fire in the isolated database, and nothing is written to the summary tables in production.
func TestBenchCloneSchemaFiresViewsOnlyInsideTheIsolatedDatabase(t *testing.T) {
	f := newBenchFixture(t)
	before := f.prodRows(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	benchDB := benchDBPrefix + "deadbeef"
	t.Cleanup(func() {
		dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dcancel()
		_ = f.conn.Exec(dctx, "DROP DATABASE IF EXISTS "+benchDB+" SYNC")
	})
	base, mvs, err := f.mgr.cloneSchema(ctx, benchDB)
	if err != nil {
		t.Fatal(err)
	}
	wantBase := map[string]bool{"global_db_activity_logs": true, "unparsed_logs_queue": true, "activity_event_states_v2": true, "activity_dim_states_v2": true}
	if len(base) != len(wantBase) {
		t.Fatalf("veri tabloları %v", base)
	}
	for _, n := range base {
		if !wantBase[n] {
			t.Fatalf("beklenmeyen veri tablosu %s (%v)", n, base)
		}
	}
	if len(mvs) != 2 {
		t.Fatalf("görünümler %v", mvs)
	}

	bc, err := f.open(benchDB)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()
	w := &IngestionWorker{chConn: bc, filebeatEnabled: true, isolated: true}
	pool, err := newBenchPool(NewBenchGenerator(7, "bench", nil, false, nil, ""), 1<<20, 64, 512, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var batch []RawLog
	for i := 0; i < 700; i++ {
		batch = w.appendDecoded(batch, kafka.Message{Topic: "raw-db-logs", Value: pool.Next()})
	}
	if len(batch) != 700 {
		t.Fatalf("ileti çözülemedi: %d", len(batch))
	}
	if err := w.flushBatch(ctx, batch, nil); err != nil {
		t.Fatal(err)
	}
	var main, ev, dim uint64
	for q, dst := range map[string]*uint64{
		"SELECT count() FROM global_db_activity_logs":  &main,
		"SELECT count() FROM activity_event_states_v2": &ev,
		"SELECT count() FROM activity_dim_states_v2":   &dim,
	} {
		if err := bc.QueryRow(ctx, q).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if main != 700 || ev == 0 || dim == 0 {
		t.Fatalf("yalıtılmış veritabanında ana tablo %d, olay özeti %d, boyut özeti %d", main, ev, dim)
	}
	if after := f.prodRows(t); !reflect.DeepEqual(before, after) {
		t.Fatalf("görünümler üretim tablolarına yazdı: %v → %v", before, after)
	}
	// Invalid names and the production database itself are rejected.
	for _, bad := range []string{f.prodDB, "default", "qubesight_bench_ZZZZZZZZ", "qubesight_bench_1234567", ""} {
		if _, _, err := f.mgr.cloneSchema(ctx, bad); err == nil {
			t.Errorf("%q adlı geçici veritabanı kabul edildi", bad)
		}
	}
}

// End to end through the HTTP layer: start -> second start 409 (with the running run's status) -> status polling -> history -> cancel when idle.
func TestBenchmarkHTTPFlow(t *testing.T) {
	f := newBenchFixture(t)
	mux := http.NewServeMux()
	f.mgr.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, st := call("POST", "/api/v1/worker/benchmark/start", `{"duration_seconds":5,"profiles":["simple"],"requested_by":"admin"}`)
	if code != http.StatusAccepted || st["state"] != "running" || st["requested_by"] != "admin" {
		t.Fatalf("başlat: %d %v", code, st)
	}
	id, _ := st["id"].(string)
	code, conflict := call("POST", "/api/v1/worker/benchmark/start", `{}`)
	running, _ := conflict["status"].(map[string]any)
	if code != http.StatusConflict || conflict["error"] != "already_running" || running["id"] != id {
		t.Fatalf("ikinci başlatma: %d %v", code, conflict)
	}
	deadline := time.Now().Add(150 * time.Second)
	var final map[string]any
	for time.Now().Before(deadline) {
		if _, s := call("GET", "/api/v1/worker/benchmark/status", ""); s["state"] != "running" {
			final = s
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if final == nil || final["state"] != "done" {
		t.Fatalf("son durum: %v", final)
	}
	results, _ := final["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("sonuçlar: %v", final["results"])
	}
	if code, hist := call("GET", "/api/v1/worker/benchmark/history?limit=3", ""); code != 200 {
		t.Fatalf("geçmiş: %d %v", code, hist)
	} else if runs, _ := hist["runs"].([]any); len(runs) != 1 {
		t.Fatalf("geçmiş koşuları: %v", hist)
	}
	if code, out := call("POST", "/api/v1/worker/benchmark/cancel", ""); code != 200 || out["cancelled"] != false {
		t.Fatalf("bitmiş koşuyu iptal: %d %v", code, out)
	}
}
