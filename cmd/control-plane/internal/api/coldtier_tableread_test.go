// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Tests of reading an archive day from the table (coldtier_tableread.go). The archive is imitated on a real ClickHouse with the "qs_sim_archive" table (no Parquet/MinIO):
// the s3() calls in the union SourceSQL produces are converted to this table (with a day filter); the proof job, digest and fingerprint logic are real.

const simArchive = "qs_sim_archive"

var s3CallRe = regexp.MustCompile(`s3\('([^']*)',\n'[^']*', '[^']*', 'Parquet', '(?:[^'\\]|\\.)*'\)`)
var dayInPatternRe = regexp.MustCompile(`d=(\d{8})`)

// fakeS3 converts the s3() calls in SourceSQL's output to the sim archive (the day filter from the days in the file pattern).
func fakeS3(sub string) string {
	return s3CallRe.ReplaceAllStringFunc(sub, func(call string) string {
		m := s3CallRe.FindStringSubmatch(call)
		var days []string
		for _, d := range dayInPatternRe.FindAllStringSubmatch(m[1], -1) {
			days = append(days, d[1])
		}
		return "(SELECT * FROM " + simArchive + " WHERE toYYYYMMDD(sql_timestamp, 'UTC') IN (" + strings.Join(days, ",") + "))"
	})
}

type tblEnv struct {
	t    *testing.T
	gm   *GuardiumManager
	conn clickhouse.Conn
	pg   *sql.DB
	s    *ColdTierService
	ctx  context.Context
	cols []coldCol
	days []string // archived days
	cut  string
	last tableDecisionSeen
}

type tableDecisionSeen struct {
	tableDays    int
	archiveDays  int
	archiveFiles bool
	rawHasS3     bool
}

func newTblEnv(t *testing.T) *tblEnv {
	t.Helper()
	// The proof queue is shared process-wide: leftovers of earlier tests (day sets in another package, a sleeping worker) must not corrupt this test's
	// "days queued" count. The test starts with its own empty queue (the assertions stay as they are).
	resetProveQueue()
	gm, conn := testGM(t)
	return newTblEnvOn(t, gm, conn, testutil.Postgres(t))
}

// newTblEnvOn: newTblEnv set up on the given admin/connection/PG (in two-node tests the second node shares the same PG).
func newTblEnvOn(t *testing.T, gm *GuardiumManager, conn clickhouse.Conn, pg *sql.DB) *tblEnv {
	t.Helper()
	ctx := context.Background()
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := gm.ReportCatalog.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ReportCatalog.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	applyCommandOverrides(nil)
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("EnsureFlagColumns")
	}
	flagCapCache.Delete(gm)
	a := NewAssurance(gm)
	s := a.ColdTier
	reachForceUp(s) // this test family runs with fake endpoints and ClickHouse hooks: the reachability gate counts as open
	e := &tblEnv{t: t, gm: gm, conn: conn, pg: pg, s: s, ctx: ctx, cut: "2026-09-01 00:00:00"}
	if err := s.save(ctx, coldtier.Config{Mode: coldtier.ModeExternal, HotDays: 7, ColdYears: 1, Endpoint: "127.0.0.1:9", Bucket: "b", AccessKey: "a", LiveFinalizeHours: 12}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, '"202609"'::jsonb, NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, settingColdFloor); err != nil {
		t.Fatal(err)
	}
	tableReadCache.Lock()
	tableReadCache.at = time.Time{}
	tableReadCache.Unlock()
	t.Cleanup(func() {
		proofArchiveRKeyHook = nil
		gm.ColdSource, gm.ColdPrune = nil, nil
		InvalidateReportExecCache()
		dayVerifyState.Lock()
		dayVerifyState.proveQueued = map[string]bool{}
		dayVerifyState.Unlock()
	})
	proofArchiveRKeyHook = func(ctx context.Context, _ *ColdTierService, day string) (string, error) {
		rng, err := tableDayRange(day)
		if err != nil {
			return "", err
		}
		var n, sum, x uint64
		err = conn.QueryRow(ctx, archiveRKeySQL("(SELECT * FROM "+simArchive+" WHERE "+rng+")")).Scan(&n, &sum, &x)
		return fmtDigest(n, sum, x), err
	}
	gm.ColdSource = func(ctx context.Context, from, to time.Time) (string, bool) {
		sub, ok := s.SourceSQL(ctx, from, to)
		if d, _ := ctx.Value(tableModeKey{}).(*tableDecision); d != nil {
			e.last = tableDecisionSeen{tableDays: len(d.days), archiveDays: d.archiveDays, archiveFiles: d.archiveFiles, rawHasS3: strings.Contains(sub, "s3(")}
		}
		return fakeS3(sub), ok
	}
	gm.ColdPrune = nil
	return e
}

func (e *tblEnv) exec(q string, args ...any) {
	e.t.Helper()
	if err := e.conn.Exec(e.ctx, q, args...); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
}

// seed: flag fixture rows and boundary events for each day from 28 Aug to 3 Sep; then the days older than the hot boundary (1 Sep) are written to the sim archive.
func (e *tblEnv) seed() {
	e.t.Helper()
	var evs []testEvent
	for dayIdx, day := range []string{"2026-08-28", "2026-08-29", "2026-08-30", "2026-08-31", "2026-09-01", "2026-09-02", "2026-09-03"} {
		n := 0
		for i, r := range flagRows {
			if r.source != "live" && r.source != "native_audit" && r.source != "cloudwatch" && r.source != "das" {
				continue
			}
			n++
			ts := fmt.Sprintf("%s %02d:%02d:%02d", day, 1+n%22, (i*7)%60, (dayIdx*13+i)%60)
			evs = append(evs, testEvent{ts: ts, reqType: []string{"DB_SQL", "DB_ACCESS", "EXCEPTION", "SESSION_CONNECT", "SESSION_DISCONNECT"}[i%5], user: fmt.Sprintf("u%c", 'a'+i%6), ip: "10.0.0.1",
				verb: r.verb, sql: r.sql, objects: r.objects, succeeded: r.succeeded, errText: r.errText, sessionID: fmt.Sprintf("S%c", 'a'+i%4), source: r.source})
		}
	}
	e.seedRows(evs)
	e.seedArchive(true)
}

// seedRows: writes the fixture rows and the day boundary events, merges the parts.
func (e *tblEnv) seedRows(evs []testEvent) {
	e.t.Helper()
	insertEvents(e.t, e.conn, evs)
	// Day boundary events (00:00:00.000 and 23:59:59.999).
	for i, ts := range []string{"2026-08-29 00:00:00.000", "2026-08-29 23:59:59.999", "2026-08-30 00:00:00.000", "2026-08-31 23:59:59.999", "2026-09-01 00:00:00.000"} {
		e.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
			VALUES (generateUUIDv4(), now64(3) - toIntervalSecond(?), ?, 'DB_SQL', 'edge', '10.0.0.2', 'SELECT', 'select 1 /* edge */', 'live')`, 600+i, ts)
	}
	// The parts are merged into a single part: so that a background merge does not change the fingerprint after the proof (old months are in reality already merged).
	e.exec("OPTIMIZE TABLE global_db_activity_logs FINAL")
}

// seedArchive: writes the days older than the hot boundary to this node's sim archive table; sealPG: the days' cold_days record (PG, shared between nodes) is also written.
func (e *tblEnv) seedArchive(sealPG bool) {
	e.t.Helper()
	e.exec("CREATE TABLE " + simArchive + " AS global_db_activity_logs ENGINE = MergeTree ORDER BY (sql_timestamp, log_id)")
	cols, err := loadColdColumnsUncached(e.ctx, e.s)
	if err != nil {
		e.t.Fatal(err)
	}
	e.cols = cols
	list := coldColumnList(cols)
	e.exec("INSERT INTO " + simArchive + " (" + list + ") SELECT " + list + " FROM global_db_activity_logs FINAL WHERE sql_timestamp < toDateTime64('" + e.cut + "', 3, 'UTC')")
	e.days = []string{"20260828", "20260829", "20260830", "20260831"}
	if sealPG {
		for _, d := range e.days {
			e.sealDay(d)
		}
	}
}

// sealDay: the cold_days record of the sim archive's day (in the digest form the transfer wrote).
func (e *tblEnv) sealDay(day string) {
	e.t.Helper()
	rng, _ := tableDayRange(day)
	var n, sum, x uint64
	q := "SELECT count(), sum(h), groupBitXor(h) FROM (SELECT " + coldRowHash(e.cols) + " AS h FROM " + simArchive + " WHERE " + rng + ")"
	if err := e.conn.QueryRow(e.ctx, q).Scan(&n, &sum, &x); err != nil {
		e.t.Fatal(err)
	}
	colsJSON, _ := json.Marshal(e.cols)
	if _, err := e.pg.ExecContext(e.ctx, `INSERT INTO cold_days (day, batch, data_key, rows, digest, columns) VALUES ($1, 1, $2, $3, $4, $5::jsonb)
		ON CONFLICT (day, batch) DO UPDATE SET rows = EXCLUDED.rows, digest = EXCLUDED.digest, columns = EXCLUDED.columns`,
		day, "daily/v1/d="+day+"/day-1.parquet", int64(n), fmtDigest(n, sum, x), string(colsJSON)); err != nil {
		e.t.Fatal(err)
	}
}

// tick: one round of the watcher (called directly in tests).
func (e *tblEnv) tick() { e.t.Helper(); e.s.tableWatchTick(e.ctx) }

// proveAll: proves all the days and runs a watcher round (the view is refreshed).
func (e *tblEnv) proveAll() {
	e.t.Helper()
	for _, d := range e.days {
		if err := e.s.ProveDay(e.ctx, d); err != nil {
			e.t.Fatalf("ProveDay %s: %v", d, err)
		}
	}
	bumpTableGen()
	e.tick()
}

func (e *tblEnv) proofOf(day string) (tableProofRow, bool) {
	e.t.Helper()
	m, err := e.s.loadProofs(e.ctx, e.s.tableStateNow(e.ctx, true).node, []string{day})
	if err != nil {
		e.t.Fatal(err)
	}
	r, ok := m[day]
	return r, ok
}

type tblResult struct {
	Data   []map[string]any `json:"data"`
	Total  any              `json:"total_count"`
	Err    string           `json:"error"`
	Status string           `json:"status"`
}

func (e *tblEnv) run(name string, params map[string]any, countOnly, progressive bool) tblResult {
	e.t.Helper()
	body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": name,
		"from_date": "2026-08-20T00:00:00Z", "to_date": "2026-09-10T00:00:00Z",
		"fetch_size": 100, "index_from": 1, "parameters": params, "progressive": progressive, "count_only": countOnly}
	b, _ := json.Marshal(body)
	clearReportCaches() // caches drop but the table generation does not change (the watcher view stays valid)
	for attempt := 0; ; attempt++ {
		w := httptest.NewRecorder()
		e.gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out tblResult
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			e.t.Fatalf("%s: %v %.300s", name, err, w.Body.String())
		}
		if !countOnly || out.Status != "pending" || attempt >= 80 {
			return out
		}
		time.Sleep(150 * time.Millisecond)
	}
}

type tblJob struct {
	name   string
	params map[string]any
}

func tblJobs() []tblJob {
	var jobs []tblJob
	for i, defs := range [][]ReportDefinition{starterReportTemplates(), defaultAuditReportTemplates()} {
		for _, d := range defs {
			params := map[string]any{}
			for _, sp := range d.SavedParams {
				params[sp.Key] = sp.Value
			}
			name := d.Name
			if i == 1 {
				name = "Tüm Aktivite (Özet)"
			}
			jobs = append(jobs, tblJob{name, params})
		}
	}
	for _, kv := range [][2]string{{"command_class", "=SELECT"}, {"command_class", "~^(DDL|DML)$"}, {"outcome", "=failed"}, {"sql_query", `~\S`}, {"objects", "~."}, {"user", "=edge"}} {
		jobs = append(jobs, tblJob{"Tüm Aktivite (Özet)", map[string]any{kv[0]: kv[1]}})
	}
	jobs = append(jobs, tblJob{"Hatalar ve Başarısız İşlemler", map[string]any{"outcome": "=failed"}})
	return jobs
}

// snapshot: runs all the jobs (page, staged, count-only).
func (e *tblEnv) snapshot(jobs []tblJob) [][3]tblResult {
	out := make([][3]tblResult, len(jobs))
	for i, j := range jobs {
		out[i][0] = e.run(j.name, j.params, false, false)
		out[i][1] = e.run(j.name, j.params, false, true)
		out[i][2] = e.run(j.name, j.params, true, false)
	}
	return out
}

func compareSnapshots(t *testing.T, label string, jobs []tblJob, base, got [][3]tblResult) {
	t.Helper()
	kinds := []string{"sayfa", "aşamalı", "sayım"}
	for i, j := range jobs {
		for k := 0; k < 3; k++ {
			b, g := base[i][k], got[i][k]
			if b.Err != "" {
				continue // the base also errors: not this test's subject
			}
			if g.Err != "" {
				t.Errorf("[%s] %s %v %s: hata: %.300s", label, j.name, j.params, kinds[k], g.Err)
				continue
			}
			if k == 2 {
				if !reflect.DeepEqual(b.Total, g.Total) {
					t.Errorf("[%s] %s %v sayım: taban %v, bu %v", label, j.name, j.params, b.Total, g.Total)
				}
				continue
			}
			if len(b.Data) != len(g.Data) || (len(g.Data) > 0 && !reflect.DeepEqual(b.Data, g.Data)) || !reflect.DeepEqual(b.Total, g.Total) {
				t.Errorf("[%s] %s %v %s: arşivden farklı:\n arşiv %d satır (%v)\n bu    %d satır (%v)", label, j.name, j.params, kinds[k], len(b.Data), b.Total, len(g.Data), g.Total)
			}
		}
	}
}

// TestTableReadEquivalence: while the same data sits in the table and in the (imitated) archive the page / staged / count-only results are the same in three modes for every starting pattern:
// all-archive (today's), all-table (all archive days proven) and mixed (some days from the table, some from the archive).
func TestTableReadEquivalence(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	jobs := tblJobs()

	// 1) All-archive: no proof (no day proven) -> today's behaviour.
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	base := e.snapshot(jobs)
	if e.last.tableDays != 0 || !e.last.rawHasS3 {
		t.Fatalf("kapatma anahtarı kapalıyken tablodan okundu: %+v", e.last)
	}
	hasRows := false
	for i, j := range jobs {
		if j.name == "Tüm Aktivite (Özet)" && len(base[i][0].Data) > 0 {
			hasRows = true
		}
	}
	if !hasRows {
		t.Fatal("fixture satır vermedi")
	}
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}

	// 2) Switch on but no proof: still the archive (an unproven day is not read from the table), the days enter the proof queue in the watcher round.
	e.tick()
	got := e.snapshot(jobs[:3])
	if e.last.tableDays != 0 || !e.last.archiveFiles {
		t.Fatalf("kanıtsız gün tablodan okundu: %+v", e.last)
	}
	compareSnapshots(t, "kanıtsız", jobs[:3], base[:3], got)
	dayVerifyState.Lock()
	queued := len(dayVerifyState.proveQueued)
	dayVerifyState.Unlock()
	if queued != len(e.days) {
		t.Errorf("kanıtsız günler kuyruğa yazılmalı: %d, beklenen %d", queued, len(e.days))
	}

	// 3) Hep-tablo.
	e.proveAll()
	for _, d := range e.days {
		if r, ok := e.proofOf(d); !ok || !r.proven {
			t.Fatalf("%s kanıtlanmalıydı: %+v", d, r)
		}
	}
	allTable := e.snapshot(jobs)
	if e.last.tableDays != len(e.days) || e.last.archiveDays != 0 || e.last.rawHasS3 {
		t.Fatalf("hep-tablo kipinde arşiv dosyası okundu: %+v", e.last)
	}
	compareSnapshots(t, "hep-tablo", jobs, base, allTable)

	// 4) Mixed: two days unproven (from the archive), two from the table.
	for _, d := range []string{"20260829", "20260831"} {
		e.s.InvalidateTableProofs(e.ctx, d)
	}
	// The product's own invalidation takes effect INSTANTLY (does not wait for a round): the view generation went stale, everything is read from the archive.
	e.snapshot(jobs[:1])
	if e.last.tableDays != 0 || e.last.archiveDays != 4 || !e.last.archiveFiles {
		t.Fatalf("geçersiz kılma tur beklemeden etkili olmalı: %+v", e.last)
	}
	e.tick()
	mixed := e.snapshot(jobs)
	if e.last.tableDays != 2 || e.last.archiveDays != 2 || !e.last.archiveFiles {
		t.Fatalf("karışık kipte gün dağılımı: %+v", e.last)
	}
	compareSnapshots(t, "karışık", jobs, base, mixed)
}

// TestTableReadStaleProofFallsBackToArchive: when a single row is deleted in a proven day's table (mutation) or its partition is dropped the next query reads that day from the archive,
// the result is complete (including the row in the archive) and the proof is invalid; re-proving reports that it does not match the archive.
func TestTableReadStaleProofFallsBackToArchive(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	jobs := tblJobs()[:4]
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	base := e.snapshot(jobs)
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	e.proveAll()
	if got := e.snapshot(jobs); e.last.tableDays != 4 {
		t.Fatalf("başlangıçta hep-tablo olmalı: %+v", e.last)
	} else {
		compareSnapshots(t, "başlangıç", jobs, base, got)
	}

	// Deletion: one row from 30 Aug.
	e.exec("ALTER TABLE global_db_activity_logs DELETE WHERE sql_timestamp >= '2026-08-30 00:00:00' AND sql_timestamp < '2026-08-31 00:00:00' AND db_user = 'ua' SETTINGS mutations_sync = 2")
	var left uint64
	if err := e.conn.QueryRow(e.ctx, "SELECT count() FROM global_db_activity_logs WHERE sql_timestamp >= '2026-08-30 00:00:00' AND sql_timestamp < '2026-08-31 00:00:00'").Scan(&left); err != nil {
		t.Fatal(err)
	}
	var arch uint64
	if err := e.conn.QueryRow(e.ctx, "SELECT count() FROM "+simArchive+" WHERE sql_timestamp >= '2026-08-30 00:00:00' AND sql_timestamp < '2026-08-31 00:00:00'").Scan(&arch); err != nil {
		t.Fatal(err)
	}
	if left >= arch {
		t.Fatalf("silme çalışmadı: tablo %d arşiv %d", left, arch)
	}
	// Accepted trade-off: a non-product deletion is not noticed until the watcher round comes (at most ~60 s); the table is still served.
	e.snapshot(jobs[:1])
	if e.last.tableDays != 4 {
		t.Fatalf("tur öncesi görüntü hâlâ tablo kipinde olmalı (belgelenmiş pencere): %+v", e.last)
	}
	// After a watcher round: the fingerprint is per partition (month), the August partition changed, so ALL of August's archive days are read from the archive until they are re-proven.
	e.tick()
	got := e.snapshot(jobs)
	if e.last.tableDays != 0 || e.last.archiveDays != 4 || !e.last.archiveFiles {
		t.Fatalf("bölüm değişince hiçbir gün tablodan okunmamalı: %+v", e.last)
	}
	compareSnapshots(t, "silme", jobs, base, got)
	// Re-proof: the day with the deleted row does not match the archive, the other three days match (the table is re-proven with its new parts).
	e.proveAll()
	if r, _ := e.proofOf("20260830"); r.proven || !strings.Contains(r.reason, "tutmuyor") {
		t.Fatalf("silinen gün yeniden kanıtlanmamalı: %+v", r)
	}
	for _, d := range []string{"20260828", "20260829", "20260831"} {
		if r, _ := e.proofOf(d); !r.proven {
			t.Fatalf("%s yeniden kanıtlanmalı: %+v", d, r)
		}
	}
	got = e.snapshot(jobs)
	if e.last.tableDays != 3 || e.last.archiveDays != 1 || !e.last.archiveFiles {
		t.Fatalf("silinen gün arşivden, öbürleri tablodan okunmalı: %+v", e.last)
	}
	compareSnapshots(t, "silme-yeniden-kanıt", jobs, base, got)

	// Partition drop: all of August leaves the table; the archive stays complete.
	e.exec("ALTER TABLE global_db_activity_logs DROP PARTITION '202608'")
	e.tick()
	got = e.snapshot(jobs)
	if e.last.tableDays != 0 || e.last.archiveDays != 4 || !e.last.archiveFiles {
		t.Fatalf("bölüm düşünce hepsi arşivden okunmalı: %+v", e.last)
	}
	compareSnapshots(t, "bölüm düşürme", jobs, base, got)
}

// TestTableReadRestoreCasesKeepArchive: while a Guardium restore job is running and on a day where a restore row was added to the table the table is not used (today's behaviour).
func TestTableReadRestoreCasesKeepArchive(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	jobs := tblJobs()[:3]
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	base := e.snapshot(jobs)
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	if e.snapshot(jobs); e.last.tableDays != 4 {
		t.Fatalf("başlangıç: %+v", e.last)
	}

	// While the restore job is running: no day is read from the table.
	if _, err := e.pg.ExecContext(e.ctx, `INSERT INTO background_jobs (id, type, status, lease_expires_at) VALUES ('tbl-test-restore', 'restore', 'running', NOW() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	e.tick()
	got := e.snapshot(jobs)
	if e.last.tableDays != 0 || !e.last.archiveFiles {
		t.Fatalf("restore sürerken tablodan okundu: %+v", e.last)
	}
	compareSnapshots(t, "restore-sürerken", jobs, base, got)
	if _, err := e.pg.ExecContext(e.ctx, `DELETE FROM background_jobs WHERE id = 'tbl-test-restore'`); err != nil {
		t.Fatal(err)
	}
	e.tick()

	// A restore row (partial restore): a row with source='restore:x' is added to 29 Aug; the part set changes, the partition's days are read from the archive.
	e.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, verb, sql_query, source)
		VALUES (generateUUIDv4(), now64(3), '2026-08-29 05:05:05', 'DB_SQL', 'restored', 'SELECT', 'select 2', 'restore:x')`)
	InvalidateReportExecCache() // the restore path increases the generation after writing data: the archive without waiting for a round
	e.snapshot(jobs[:1])
	if e.last.tableDays != 0 || e.last.archiveDays != 4 {
		t.Fatalf("kuşak artınca tur beklemeden arşivden okunmalı: %+v", e.last)
	}
	e.tick()
	e.snapshot(jobs[:1])
	// Round 14: the new part's time range intersects only 29 Aug; only that day becomes unverified (the other days of the same partition continue to be read from the table).
	if e.last.tableDays != 3 || e.last.archiveDays != 1 {
		t.Fatalf("restore satırı eklenen gün arşivden, bölümün öbür günleri tablodan okunmalı: %+v", e.last)
	}
	if days, _ := e.s.tableDaysFor("20260828", "20260831", nil); days["20260829"] {
		t.Fatalf("restore satırı eklenen gün tablodan okunmamalı: %v", days)
	}
	e.proveAll()
	e.snapshot(jobs[:1])
	if e.last.tableDays != 3 || e.last.archiveDays != 1 {
		t.Fatalf("yeniden kanıttan sonra yalnız restore satırı eklenen gün arşivden okunmalı: %+v", e.last)
	}
	got = e.snapshot(jobs)
	compareSnapshots(t, "restore-satırı", jobs, base, got)
}

// TestTableProofRejectsDuplicateVersionsAndExtraColumns: a day with a duplicate version in the archive and a day with a non-default value in a column absent from the archive is not proven.
func TestTableProofRejectsDuplicateVersionsAndExtraColumns(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	// 28 Aug: an old version of the same key is added to the archive (restore duplication); since the digest is not FINAL there are 2 rows in the archive, 1 in the table.
	list := coldColumnList(e.cols)
	e.exec("INSERT INTO " + simArchive + " (" + list + ") SELECT " + list + " FROM " + simArchive + " WHERE sql_timestamp >= '2026-08-28 00:00:00' AND sql_timestamp < '2026-08-29 00:00:00' LIMIT 1")
	e.sealDay("20260828")
	if err := e.s.ProveDay(e.ctx, "20260828"); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.proofOf("20260828"); r.proven {
		t.Fatalf("yinelenen sürümlü gün kanıtlanmamalı: %+v", r)
	}
	// 29 Aug: a column not in the archive's column list (the schema widened later) differs from the default in the table.
	trimmed := make([]coldCol, 0, len(e.cols))
	for _, c := range e.cols {
		if c.Name != "event_count" {
			trimmed = append(trimmed, c)
		}
	}
	rng, _ := tableDayRange("20260829")
	var n, sum, x uint64
	if err := e.conn.QueryRow(e.ctx, "SELECT count(), sum(h), groupBitXor(h) FROM (SELECT "+coldRowHash(trimmed)+" AS h FROM "+simArchive+" WHERE "+rng+")").Scan(&n, &sum, &x); err != nil {
		t.Fatal(err)
	}
	colsJSON, _ := json.Marshal(trimmed)
	if _, err := e.pg.ExecContext(e.ctx, `UPDATE cold_days SET digest = $2, columns = $3::jsonb WHERE day = $1`, "20260829", fmtDigest(n, sum, x), string(colsJSON)); err != nil {
		t.Fatal(err)
	}
	if err := e.s.ProveDay(e.ctx, "20260829"); err != nil {
		t.Fatal(err)
	}
	// event_count in the table is DEFAULT 1 (the archive reads the missing column as 0): different.
	if r, _ := e.proofOf("20260829"); r.proven || !strings.Contains(r.reason, "varsayılandan") {
		t.Fatalf("arşivde olmayan sütunda fark: kanıtlanmamalı: %+v", r)
	}
	// received_at difference: if received_at changes in the sim archive (same content) no proof is built.
	e.exec("ALTER TABLE " + simArchive + " UPDATE received_at = received_at + 5 WHERE sql_timestamp >= '2026-08-30 00:00:00' AND sql_timestamp < '2026-08-31 00:00:00' SETTINGS mutations_sync = 2")
	e.sealDay("20260830") // the content digest does not look at received_at: it stays equal, only the received_at digest separates
	if err := e.s.ProveDay(e.ctx, "20260830"); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.proofOf("20260830"); r.proven || !strings.Contains(r.reason, "received_at") {
		t.Fatalf("received_at farkı: kanıtlanmamalı: %+v", r)
	}
	// The untouched day is proven.
	if err := e.s.ProveDay(e.ctx, "20260831"); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.proofOf("20260831"); !r.proven {
		t.Fatalf("temiz gün kanıtlanmalı: %+v", r)
	}
}

// TestTableStateBlocksOnPendingMutation: while there is no finished mutation no day is read from the table.
func TestTableStateBlocksOnPendingMutation(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	if st := e.s.tableStateNow(e.ctx, true); !st.ok {
		t.Fatalf("durum uygun olmalı: %+v", st)
	}
	e.exec("SYSTEM STOP MERGES global_db_activity_logs")
	t.Cleanup(func() { _ = e.conn.Exec(context.Background(), "SYSTEM START MERGES global_db_activity_logs") })
	e.exec("ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'zzz-nobody'")
	st := e.s.tableStateNow(e.ctx, true)
	if st.ok || !strings.Contains(st.why, "mutasyon") {
		t.Fatalf("süren mutasyonda durum uygunsuz olmalı: %+v", st)
	}
	e.tick()
	days, ok := e.s.tableDaysFor("20260827", "20260901", nil)
	if ok || len(days) != 0 {
		t.Fatalf("süren mutasyonda gün tablodan okunmamalı: %v", days)
	}
}

// ---- birim testleri ----

func TestPartitionIDsOfDayAndFingerprint(t *testing.T) {
	if got := partitionIDsOfDay("20260831", time.UTC); !reflect.DeepEqual(got, []string{"202608"}) {
		t.Errorf("UTC: %v", got)
	}
	ist := time.FixedZone("TRT", 3*3600)
	if got := partitionIDsOfDay("20260831", ist); !reflect.DeepEqual(got, []string{"202608", "202609"}) {
		t.Errorf("UTC+3 ayın son günü iki bölüme düşer: %v", got)
	}
	if got := partitionIDsOfDay("20260830", ist); !reflect.DeepEqual(got, []string{"202608"}) {
		t.Errorf("UTC+3 ay ortası tek bölüm: %v", got)
	}
	if partitionIDsOfDay("bozuk", time.UTC) != nil {
		t.Error("bozuk gün")
	}
	fps := map[string]string{"202608": "a", "202609": "b"}
	f1 := dayFingerprint(fps, []string{"202608", "202609"})
	fps["202609"] = "c"
	if f2 := dayFingerprint(fps, []string{"202608", "202609"}); f1 == f2 {
		t.Error("bölüm parmak izi değişince gün parmak izi değişmeli")
	}
	if dayFingerprint(fps, []string{"202608"}) != "202608=a;" {
		t.Error("yalnız günün bölümleri")
	}
	if dayFingerprint(map[string]string{}, []string{"202608"}) != "202608=-;" {
		t.Error("düşürülmüş bölüm '-' olmalı (kayıtlı parmak izinden farklı)")
	}
}

func TestReplicasAgree(t *testing.T) {
	ok := replicaRow{totalReplicas: 2, activeReplicas: 2}
	if !replicasAgree(ok) {
		t.Fatal("uyumlu")
	}
	for name, mut := range map[string]func(r *replicaRow){
		"salt okunur": func(r *replicaRow) { r.readonly = 1 }, "oturum": func(r *replicaRow) { r.sessionExpired = 1 },
		"kuyruk": func(r *replicaRow) { r.queue = 1 }, "ekleme": func(r *replicaRow) { r.inserts = 1 }, "birleştirme": func(r *replicaRow) { r.merges = 1 },
		"mutasyon": func(r *replicaRow) { r.muts = 1 }, "gecikme": func(r *replicaRow) { r.absoluteDelay = 1 },
		"eş kapalı": func(r *replicaRow) { r.activeReplicas = 1 }, "replika yok": func(r *replicaRow) { r.totalReplicas, r.activeReplicas = 0, 0 },
	} {
		r := ok
		mut(&r)
		if replicasAgree(r) {
			t.Errorf("%s: uyumlu sayılmamalı", name)
		}
	}
}

func TestTableSectionAndDaysMinus(t *testing.T) {
	sec := tableSection(flagUnionHot(), "2026-09-01 00:00:00", map[string]bool{"20260828": true, "20260829": true, "20260831": true})
	if !coldSubSelectsFlags(sec) {
		t.Error("tablo kolu bayrak sütunlarını açıkça seçmeli (B1)")
	}
	for _, want := range []string{"FROM global_db_activity_logs FINAL", "sql_timestamp < toDateTime64('2026-09-01 00:00:00', 3, 'UTC')",
		"sql_timestamp >= toDateTime64('2026-08-28 00:00:00', 3, 'UTC') AND sql_timestamp < toDateTime64('2026-08-30 00:00:00', 3, 'UTC')",
		"sql_timestamp >= toDateTime64('2026-08-31 00:00:00', 3, 'UTC') AND sql_timestamp < toDateTime64('2026-09-01 00:00:00', 3, 'UTC')"} {
		if !strings.Contains(sec, want) {
			t.Errorf("tablo kolunda yok: %s\n%s", want, sec)
		}
	}
	got := daysMinus([]string{"a", "b", "c"}, map[string]bool{"b": true})
	if !reflect.DeepEqual(got, map[string]bool{"a": true, "c": true}) {
		t.Errorf("daysMinus: %v", got)
	}
}

// TestTableModeSubKeepsHotOnlyAndColdOnlySplit: the table arm stays in the union's "cold" half: the hot-only context reads the rows newer than the hot boundary, the cold-only context
// (table arm + archive arm) reads all the rows older than the boundary; in a union read only from the table the archive is not counted "used".
func TestTableModeSubKeepsHotOnlyAndColdOnlySplit(t *testing.T) {
	hot := "SELECT *" + flagUnionHot() + " FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64('2026-09-01 00:00:00', 3, 'UTC')"
	tbl := tableSection(flagUnionHot(), "2026-09-01 00:00:00", map[string]bool{"20260829": true})
	cold := "SELECT a" + flagUnionCold() + " FROM x WHERE 1"
	sub := hot + coldHotSep + tbl + coldHotSep + cold
	if !coldSubSelectsFlags(sub) {
		t.Fatal("üç kollu birleşim bayrakları seçmeli")
	}
	st := &coldQueryState{sub: sub, hotSub: hot}
	ctx := context.WithValue(context.Background(), coldQueryKey{}, st)
	hctx, ok := hotOnlyContext(ctx)
	if !ok || hctx.Value(coldQueryKey{}).(*coldQueryState).sub != hot {
		t.Error("yalnız-sıcak bağlam yalnız sıcak kolu okumalı")
	}
	cctx, ok := coldOnlyContext(ctx)
	if !ok || cctx.Value(coldQueryKey{}).(*coldQueryState).sub != tbl+coldHotSep+cold {
		t.Error("yalnız-soğuk bağlam tablo kolu + arşiv kolunu okumalı")
	}
	// A union read only from the table: the archive was not used.
	st2 := &coldQueryState{sub: hot + coldHotSep + tbl, hotSub: hot, tableOnly: true}
	ctx2 := context.WithValue(context.Background(), coldQueryKey{}, st2)
	c2, _ := coldOnlyContext(ctx2)
	_ = coldSQL(c2, "SELECT count() FROM global_db_activity_logs FINAL")
	_ = coldSQL(ctx2, "SELECT count() FROM global_db_activity_logs FINAL")
	if coldUsed(ctx2) {
		t.Error("yalnız tablodan okunan birleşimde cold_source (arşiv okundu) bildirilmemeli")
	}
	st3 := &coldQueryState{sub: sub, hotSub: hot}
	ctx3 := context.WithValue(context.Background(), coldQueryKey{}, st3)
	_ = coldSQL(ctx3, "SELECT count() FROM global_db_activity_logs FINAL")
	if !coldUsed(ctx3) {
		t.Error("arşiv kolu varken cold_source bildirilmeli")
	}
}

func TestTableReadKillSwitchDefaultOn(t *testing.T) {
	gm, _ := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	s := NewAssurance(gm).ColdTier
	tableReadCache.Lock()
	tableReadCache.at = time.Time{}
	tableReadCache.Unlock()
	ctx := context.Background()
	if !s.tableReadEnabled(ctx) {
		t.Fatal("ayar yokken özellik açık olmalı")
	}
	if err := s.SetTableReadEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	if s.tableReadEnabled(ctx) {
		t.Fatal("ayar false iken kapalı olmalı")
	}
	if err := s.SetTableReadEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if !s.tableReadEnabled(ctx) {
		t.Fatal("yeniden açılmalı")
	}
}

// TestReproofReusesArchiveDigest: when the proof is invalidated (the fingerprint changed) the re-proof does not read the archive files again: the archive's received_at digest
// is kept as long as the signature does not change.
func TestReproofReusesArchiveDigest(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	proofArchiveRKeyHook = func(context.Context, *ColdTierService, string) (string, error) {
		return "", fmt.Errorf("arşiv yeniden okunmamalıydı")
	}
	e.s.InvalidateTableProofs(e.ctx, "20260829")
	if r, _ := e.proofOf("20260829"); r.proven {
		t.Fatal("geçersiz kılınan kanıt kullanılmamalı")
	}
	if err := e.s.ProveDay(e.ctx, "20260829"); err != nil {
		t.Fatalf("yeniden kanıt arşivi okumamalı: %v", err)
	}
	if r, _ := e.proofOf("20260829"); !r.proven {
		t.Fatalf("yeniden kanıtlanmalı: %+v", r)
	}
	// If the archive signature changes (a day sealed again) the proof is invalid and the archive digest is read again.
	if _, err := e.pg.ExecContext(e.ctx, `UPDATE cold_days SET digest = digest || 'x' WHERE day = '20260829'`); err != nil {
		t.Fatal(err)
	}
	e.tick()
	days, ok := e.s.tableDaysFor("20260828", "20260831", nil)
	if !ok || days["20260829"] || !days["20260828"] {
		t.Fatalf("imzası değişen gün tablodan okunmamalı: %v", days)
	}
}

// TestProveWorkerStepProvesQueuedDays: the worker step (proveNext) proves the queued days starting from the newest; it builds no proof while the kill switch is off.
func TestProveWorkerStepProvesQueuedDays(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	dayVerifyState.Lock()
	dayVerifyState.proveQueued = map[string]bool{"20260828": true, "20260831": true}
	dayVerifyState.Unlock()
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	if !e.s.proveNext() { // the newest day (31 Aug) leaves the queue but the switch is off: no proof
		t.Fatal("kuyrukta iş vardı")
	}
	if _, ok := e.proofOf("20260831"); ok {
		t.Fatal("kapatma anahtarı kapalıyken kanıt kurulmamalı")
	}
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	if !e.s.proveNext() {
		t.Fatal("ikinci gün işlenmeli")
	}
	if r, ok := e.proofOf("20260828"); !ok || !r.proven {
		t.Fatalf("28 Ağu kanıtlanmalı: %+v", r)
	}
	if e.s.proveNext() {
		t.Fatal("kuyruk boş olmalı")
	}
}

func init() { tableProofSweepFirst = time.Hour } // tests: so that the background scan does not run by itself

func resetProveQueue() {
	dayVerifyState.Lock()
	dayVerifyState.proveQueued = map[string]bool{}
	dayVerifyState.running = false // an earlier test's worker that sleeps for 1 hour may have left it "running": this test starts its own worker
	dayVerifyState.Unlock()
}

func proveQueueLen() int {
	dayVerifyState.Lock()
	defer dayVerifyState.Unlock()
	return len(dayVerifyState.proveQueued)
}

// TestProveAtExportAndSweepQueueDays: after export the day is queued immediately and the worker writes the proof without a query; the startup scan queues unproven/stale days,
// not the proven ones; nothing enters the queue while the kill switch is off.
func TestProveAtExportAndSweepQueueDays(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	oldDelay, oldPause := dayVerifyStartDelay, dayVerifyPause
	dayVerifyStartDelay, dayVerifyPause = 0, 0
	t.Cleanup(func() { dayVerifyStartDelay, dayVerifyPause = oldDelay, oldPause; resetProveQueue() })
	resetProveQueue()
	_ = e.s.SetTableReadEnabled(e.ctx, true)
	for _, d := range e.days {
		if _, ok := e.proofOf(d); ok {
			t.Fatalf("%s: kanıt kendiliğinden var", d)
		}
	}
	// 1) The export point: a single day is queued, the worker proves without a query.
	e.s.ProveAfterExport(e.days[0])
	deadline := time.Now().Add(60 * time.Second)
	for {
		if r, ok := e.proofOf(e.days[0]); ok && r.proven {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dışa aktarım sonrası kanıt satırı oluşmadı")
		}
		time.Sleep(200 * time.Millisecond)
	}
	// 2) Startup scan: only unproven days (the other three) are queued; a proven day is not queued.
	if n := e.s.QueueUnprovenDays(e.ctx); n != len(e.days)-1 {
		t.Fatalf("tarama %d gün yazdı, beklenen %d", n, len(e.days)-1)
	}
	deadline = time.Now().Add(120 * time.Second)
	for {
		all := true
		for _, d := range e.days {
			if r, ok := e.proofOf(d); !ok || !r.proven {
				all = false
			}
		}
		if all {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tarama sonrası bütün günler kanıtlanmadı")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if n := e.s.QueueUnprovenDays(e.ctx); n != 0 {
		t.Fatalf("hepsi kanıtlıyken tarama %d gün yazdı", n)
	}
	// 3a) An explicitly invalidated proof: the scan queues it immediately.
	if _, err := e.pg.ExecContext(e.ctx, `UPDATE cold_day_table_proof SET tbl_fp = 'invalidated', proven = FALSE WHERE day = $1`, e.days[1]); err != nil {
		t.Fatal(err)
	}
	if n := e.s.QueueUnprovenDays(e.ctx); n != 1 {
		t.Fatalf("geçersiz kılınmış gün için tarama %d gün yazdı, beklenen 1", n)
	}
	for proveQueueLen() > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	waitProven := func(day string) {
		t.Helper()
		for dl := time.Now().Add(60 * time.Second); time.Now().Before(dl); time.Sleep(100 * time.Millisecond) {
			if r, ok := e.proofOf(day); ok && r.proven && r.fp != "x" && r.fp != "invalidated" {
				return
			}
		}
		t.Fatalf("%s yeniden kanıtlanmadı", day)
	}
	waitProven(e.days[1])
	// 3b) Only the fingerprint differs (same signature, version): the scan does not touch; the watcher queues it when it sees the same new fingerprint in two consecutive rounds.
	if _, err := e.pg.ExecContext(e.ctx, `UPDATE cold_day_table_proof SET tbl_fp = 'x' WHERE day = $1`, e.days[1]); err != nil {
		t.Fatal(err)
	}
	if n := e.s.QueueUnprovenDays(e.ctx); n != 0 {
		t.Fatalf("yalnız parmak izi farklı gün için tarama %d gün yazdı, beklenen 0 (gözcüye bırakılır)", n)
	}
	e.tick() // first observation: not written
	time.Sleep(700 * time.Millisecond)
	if r, _ := e.proofOf(e.days[1]); r.fp != "x" {
		t.Fatal("tek turluk parmak izi farkı kaydı değiştirmemeliydi")
	}
	e.tick() // second consecutive observation: re-proof
	waitProven(e.days[1])
	// 4) The kill switch is off: nothing enters the queue.
	deadline = time.Now().Add(60 * time.Second)
	for proveQueueLen() > 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.s.SetTableReadEnabled(e.ctx, true) })
	if _, err := e.pg.ExecContext(e.ctx, `DELETE FROM cold_day_table_proof`); err != nil {
		t.Fatal(err)
	}
	if n := e.s.QueueUnprovenDays(e.ctx); n != 0 {
		t.Fatalf("kapatma anahtarı kapalıyken tarama %d gün yazdı", n)
	}
	e.s.ProveAfterExport(e.days[2])
	if q := proveQueueLen(); q != 0 {
		t.Fatalf("kapatma anahtarı kapalıyken kuyrukta %d gün var", q)
	}
}

// chNow: the ClickHouse clock (the same clock as query_log).
func (e *tblEnv) chNow() time.Time {
	e.t.Helper()
	var t time.Time
	if err := e.conn.QueryRow(e.ctx, "SELECT now64(6)").Scan(&t); err != nil {
		e.t.Fatal(err)
	}
	return t
}

// sysStmtCount: the number of queries finished since the start that touched system.parts / system.mutations / system.replicas (system.query_log).
func (e *tblEnv) sysStmtCount(since time.Time, table string) uint64 {
	e.t.Helper()
	e.exec("SYSTEM FLUSH LOGS")
	var n uint64
	q := "SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND event_time_microseconds > fromUnixTimestamp64Micro(toInt64(?)) AND current_database = currentDatabase() AND query LIKE '%" + table + "%' AND query NOT LIKE '%system.query_log%'"
	if err := e.conn.QueryRow(e.ctx, q, since.UnixMicro()).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// TestTableReadRequestIssuesNoStateQueries: a report request in table mode does not ask ClickHouse for system.parts / system.mutations / system.replicas (the view is in memory);
// a watcher round asks for one system.parts total + one system.mutations count (the table is not replicated: no replica query).
func TestTableReadRequestIssuesNoStateQueries(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	e.tick() // the round after the identity cache has warmed up
	// Watcher round cost.
	t0 := e.chNow()
	e.tick()
	if n := e.sysStmtCount(t0, "toUnixTimestamp(min_time)"); n != 1 {
		t.Errorf("tur başına system.parts sorgusu %d, beklenen 1", n)
	}
	if n := e.sysStmtCount(t0, "FROM system.mutations"); n != 1 {
		t.Errorf("tur başına system.mutations sorgusu %d, beklenen 1", n)
	}
	if n := e.sysStmtCount(t0, "FROM system.replicas"); n != 0 {
		t.Errorf("çoğaltılmamış tabloda system.replicas sorgusu %d, beklenen 0", n)
	}
	// Request cost: zero.
	t1 := e.chNow()
	jobs := tblJobs()[:3]
	e.snapshot(jobs)
	if e.last.tableDays != len(e.days) {
		t.Fatalf("istekler tablo kipinde olmalı: %+v", e.last)
	}
	for _, tb := range []string{"toUnixTimestamp(min_time)", "FROM system.mutations", "FROM system.replicas"} {
		if n := e.sysStmtCount(t1, tb); n != 0 {
			t.Errorf("rapor isteği durum sorgusu çalıştırdı (%s): %d", tb, n)
		}
	}
}

// TestTableReadStaleOrMissingSnapshotUsesArchive: if there is no view or it is older than ~3 min (the watcher is stuck) table mode is off for that request; the kill switch also deletes the view.
func TestTableReadStaleOrMissingSnapshotUsesArchive(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	jobs := tblJobs()[:3]
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	base := e.snapshot(jobs)
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.snapshot(jobs[:1])
	if e.last.tableDays != len(e.days) {
		t.Fatalf("taze görüntüyle tablo kipi: %+v", e.last)
	}
	// Old view.
	old := *e.s.tblSnap.Load()
	old.at = time.Now().Add(-tableSnapMaxAge - time.Second)
	e.s.tblSnap.Store(&old)
	got := e.snapshot(jobs)
	if e.last.tableDays != 0 || !e.last.archiveFiles {
		t.Fatalf("eski görüntüyle arşivden okunmalı: %+v", e.last)
	}
	compareSnapshots(t, "eski-görüntü", jobs, base, got)
	// No view.
	e.s.tblSnap.Store(nil)
	e.snapshot(jobs[:1])
	if e.last.tableDays != 0 || !e.last.archiveFiles {
		t.Fatalf("görüntü yokken arşivden okunmalı: %+v", e.last)
	}
	// Round again: it comes back; when the switch closes the round deletes the view.
	e.tick()
	e.snapshot(jobs[:1])
	if e.last.tableDays != len(e.days) {
		t.Fatalf("tur sonrası tablo kipi: %+v", e.last)
	}
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if e.s.tblSnap.Load() != nil {
		t.Fatal("anahtar kapalıyken tur görüntüyü silmeli")
	}
	_ = e.s.SetTableReadEnabled(e.ctx, true)
}

// TestTableReadProductPathsInvalidateImmediately: the product's own data-changing paths (partition drop, rollback record, cache drop after restore)
// turn table mode off without waiting for a round; when a partition drop really deletes data from the table the result is complete.
func TestTableReadProductPathsInvalidateImmediately(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	jobs := tblJobs()[:3]
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	base := e.snapshot(jobs)
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	for name, fn := range map[string]func(){
		"bölüm geçersiz kılma": func() { e.s.InvalidateTableProofsMonth(e.ctx, "202608") },
		"gün geçersiz kılma":   func() { e.s.InvalidateTableProofs(e.ctx, "20260829") },
		"önbellek düşürme":     func() { InvalidateReportExecCache() },
		"kuşak artırma":        func() { bumpTableGen() },
	} {
		e.tick()
		e.snapshot(jobs[:1])
		if e.last.tableDays != len(e.days) {
			t.Fatalf("%s öncesi tablo kipi olmalı: %+v", name, e.last)
		}
		fn()
		got := e.snapshot(jobs) // TUR YOK
		if e.last.tableDays != 0 || !e.last.archiveFiles {
			t.Fatalf("%s: tur beklemeden arşivden okunmalı: %+v", name, e.last)
		}
		compareSnapshots(t, name, jobs, base, got)
		e.proveAll() // re-proof for the next sub-state
	}
	// Partition drop (product path: first invalidation, then the drop): the result is complete.
	e.s.InvalidateTableProofsMonth(e.ctx, "202608")
	e.exec("ALTER TABLE global_db_activity_logs DROP PARTITION '202608'")
	got := e.snapshot(jobs)
	if e.last.tableDays != 0 {
		t.Fatalf("düşürme sonrası arşivden okunmalı: %+v", e.last)
	}
	compareSnapshots(t, "ürün-düşürme", jobs, base, got)
}

// rawRun: the raw response map of a report call (source object tests).
func (e *tblEnv) rawRun(name string, fetch int, sortOrder string, countOnly bool) map[string]any {
	e.t.Helper()
	body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": name,
		"from_date": "2026-08-20T00:00:00Z", "to_date": "2026-09-10T00:00:00Z", "fetch_size": fetch, "index_from": 1,
		"parameters": map[string]any{}, "sort_column": "sql_timestamp", "sort_order": sortOrder, "count_only": countOnly}
	b, _ := json.Marshal(body)
	clearReportCaches()
	for attempt := 0; ; attempt++ {
		w := httptest.NewRecorder()
		e.gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			e.t.Fatalf("%s: %v %.300s", name, err, w.Body.String())
		}
		if !countOnly || out["status"] != "pending" || attempt >= 80 {
			return out
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func srcOf(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	s, ok := resp["source"].(map[string]any)
	if !ok {
		t.Fatalf("yanıtta source yok: %v", resp)
	}
	return s
}

func wantSource(t *testing.T, label string, got map[string]any, live, arch float64, read, pending bool, from string) {
	t.Helper()
	if got["live_days"] != live || got["archive_days"] != arch || got["archive_read"] != read || got["archive_pending"] != pending || got["live_from"] != from {
		t.Errorf("%s: source = %v; beklenen live_days=%v archive_days=%v archive_read=%v archive_pending=%v live_from=%q", label, got, live, arch, read, pending, from)
	}
}

// TestReportSourceObject: the response's source object is correct on every path: all-archive, mixed, all-live, hot-only first page (archive_pending) and count.
func TestReportSourceObject(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	const name = "Tüm Aktivite (Özet)"
	// Range 20 Aug - 10 Sep; hot boundary 1 Sep (1-10 Sep = 10 days); archive days 28-31 Aug.
	// All-archive (no proof), the first page does not fill: the cold arm is read.
	e.tick()
	r := e.rawRun(name, 1000, "DESC", false)
	wantSource(t, "hep-arşiv", srcOf(t, r), 10, 4, true, false, "2026-09-01")
	if r["cold_source"] != true {
		t.Error("eski cold_source bayrağı korunmalı")
	}
	// All-live.
	e.proveAll()
	wantSource(t, "hep-canlı", srcOf(t, e.rawRun(name, 1000, "DESC", false)), 14, 0, false, false, "2026-08-28")
	if _, has := e.rawRun(name, 1000, "DESC", false)["cold_source"]; has {
		t.Error("arşiv okunmadıysa cold_source yazılmamalı")
	}
	// Mixed.
	e.s.InvalidateTableProofs(e.ctx, "20260829")
	e.s.InvalidateTableProofs(e.ctx, "20260831")
	e.tick()
	wantSource(t, "karışık", srcOf(t, e.rawRun(name, 1000, "DESC", false)), 12, 2, true, false, "2026-09-01")
	// Hot-only first page: the page fills with hot rows, the old days have not been searched yet.
	e.proveAll()
	r = e.rawRun(name, 2, "DESC", false)
	if d, _ := r["data"].([]any); len(d) != 2 {
		t.Fatalf("ilk sayfa sıcak satırlarla dolmalıydı: %d satır", len(d))
	}
	wantSource(t, "yalnız-sıcak-sayfa", srcOf(t, r), 10, 0, false, true, "2026-09-01")
	// Ascending order: the first page fills with the cold arm (from the table), the hot side was not searched; the cold arm ran, there is no archive file.
	r = e.rawRun(name, 2, "ASC", false)
	if s := srcOf(t, r); s["archive_read"] != false || s["archive_days"] != float64(0) {
		t.Errorf("artan sıralama (hep-canlı): %v", s)
	}
	// Count.
	wantSource(t, "sayım-canlı", srcOf(t, e.rawRun(name, 100, "DESC", true)), 14, 0, false, false, "2026-08-28")
	e.s.InvalidateTableProofs(e.ctx, "20260829")
	e.s.InvalidateTableProofs(e.ctx, "20260831")
	e.tick()
	wantSource(t, "sayım-karışık", srcOf(t, e.rawRun(name, 100, "DESC", true)), 12, 2, true, false, "2026-09-01")
}

// TestPartitionFingerprintMergeRobust: the partition fingerprint is robust against a background merge (OPTIMIZE ... FINAL does not change it) but changes on every real change:
// insert, ALTER UPDATE, ALTER DELETE, lightweight delete, partition drop; a merge that eliminates a duplicate key (the row total drops) changes it too (the day is re-proven).
func TestPartitionFingerprintMergeRobust(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	fp := func(part string) string {
		t.Helper()
		st := e.s.tableStateUncached(e.ctx)
		if !st.ok {
			t.Fatalf("tablo durumu uygun değil: %s", st.why)
		}
		return st.fps[part]
	}
	ins := func(n int, ts string) {
		for i := 0; i < n; i++ {
			e.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, verb, sql_query, source)
				VALUES (generateUUIDv4(), now64(3), ?, 'DB_SQL', 'fpuser', 'SELECT', 'select 3', 'live')`, ts)
		}
	}
	changed := func(label, before string) string {
		t.Helper()
		now := fp("202608")
		if now == before {
			t.Errorf("%s: parmak izi değişmeliydi (%s)", label, now)
		}
		return now
	}
	same := func(label, before string) {
		t.Helper()
		if now := fp("202608"); now != before {
			t.Errorf("%s: parmak izi DEĞİŞMEMELİYDİ\n önce %s\n sonra %s", label, before, now)
		}
	}
	f0 := fp("202608")
	sep0 := fp("202609")

	// Insert (separate parts) -> changes; merge -> does not change.
	ins(1, "2026-08-10 10:00:00")
	ins(1, "2026-08-10 10:00:01")
	f1 := changed("ekleme", f0)
	e.exec("OPTIMIZE TABLE global_db_activity_logs PARTITION ID '202608' FINAL")
	same("birleştirme (OPTIMIZE FINAL)", f1)
	if fp("202609") != sep0 {
		t.Error("başka bölümün parmak izi değişmemeli")
	}

	// ALTER UPDATE (the row count the same): changes; after a merge: still the same (the mutation trace is not erased by the merge).
	e.exec("ALTER TABLE global_db_activity_logs UPDATE db_user = 'fpupd' WHERE db_user = 'fpuser' AND sql_timestamp = '2026-08-10 10:00:00' SETTINGS mutations_sync = 2")
	f2 := changed("ALTER UPDATE", f1)
	e.exec("OPTIMIZE TABLE global_db_activity_logs PARTITION ID '202608' FINAL")
	same("UPDATE sonrası birleştirme", f2)
	if fp("202609") == sep0 {
		t.Error("bölüm belirtmeyen UPDATE bütün bölümlerin izini değiştirmeli (satır sayısı aynı kalsa da içerik değişebilir)")
	}
	sep0 = fp("202609")

	// ALTER DELETE: changes; the same after the merge.
	e.exec("ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'fpupd' SETTINGS mutations_sync = 2")
	f3 := changed("ALTER DELETE", f2)
	e.exec("OPTIMIZE TABLE global_db_activity_logs PARTITION ID '202608' FINAL")
	same("DELETE sonrası birleştirme", f3)

	if fp("202609") != sep0 {
		t.Error("Ağustos satırlarını silen DELETE Eylül'ün parmak izini değiştirmemeli")
	}
	// A DELETE that deletes no row does not change the content: the fingerprint stays the same (live copy deletions do not drop the proof of old partitions).
	e.exec("ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'zzz-nobody' SETTINGS mutations_sync = 2")
	same("satır silmeyen DELETE", f3)
	f3b := f3
	// A partition-specific mutation (IN PARTITION; flag backfill) changes only that partition's trace.
	e.exec("ALTER TABLE global_db_activity_logs MATERIALIZE COLUMN has_sql IN PARTITION ID '202609' SETTINGS mutations_sync = 2")
	if fp("202609") == sep0 {
		t.Error("IN PARTITION mutasyonu o bölümün izini değiştirmeli")
	}
	same("başka bölümün IN PARTITION mutasyonu", f3b)

	// Hafif silme (DELETE FROM).
	ins(1, "2026-08-10 11:00:00")
	f4 := changed("ekleme-2", f3b)
	e.exec("DELETE FROM global_db_activity_logs WHERE db_user = 'fpuser' AND sql_timestamp = '2026-08-10 11:00:00' SETTINGS mutations_sync = 2")
	f5 := changed("hafif silme", f4)
	e.exec("OPTIMIZE TABLE global_db_activity_logs PARTITION ID '202608' FINAL")
	// A merge physically discards a masked (lightweight-deleted) row: the row total drops, the fingerprint changes (re-proof even if the content is the same; a documented trade-off).
	changed("hafif silme sonrası birleştirme (satır fiziksel atılır)", f5)
	f5 = fp("202608")

	// A merge that eliminates a duplicate key: a new version of the same key is added (the content in FINAL turns to the new version), the merge eliminates the row.
	list := coldColumnList(e.cols)
	e.exec("INSERT INTO global_db_activity_logs (" + list + ") SELECT " + list + " FROM global_db_activity_logs FINAL WHERE sql_timestamp >= '2026-08-29 00:00:00' AND sql_timestamp < '2026-08-29 00:00:01' LIMIT 1")
	f6 := changed("yinelenen sürüm eklendi", f5)
	e.exec("OPTIMIZE TABLE global_db_activity_logs PARTITION ID '202608' FINAL")
	changed("yinelenen anahtarı eleyen birleştirme (satır toplamı düşer: yeniden kanıt)", f6)

	// Partition drop: changes (the partition is gone).
	e.exec("ALTER TABLE global_db_activity_logs DROP PARTITION '202608'")
	if fp("202608") == f6 {
		t.Error("bölüm düşürme: parmak izi değişmeliydi")
	}
}
