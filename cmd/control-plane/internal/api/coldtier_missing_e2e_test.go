// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// 2.0.140 lab3: the REAL end-to-end proof of the "load missing days from the archive" job. The lab cannot give this (there is no missing day in the hot window, creating one means deleting logs). Here a single-use
// ClickHouse + PostgreSQL + MinIO with Object Lock: a real transfer, a real daily merge (locked files), a real s3() read (NO sim archive table).
//
// Flow: write a few days -> transfer to the archive and merge into the daily file -> delete one day's rows from the table in the hot window (test data only) -> the list presents the day with the right counts ->
// the job runs -> table count = the archive's unique rows, the table proof is written, that day's report reads from the table -> running again adds 0 rows. Also: a day
// below the hot boundary is not presented, the API (409) rejects it; a day that is not missing is rejected too.
func TestRestoreMissingDayRealArchiveEndToEnd(t *testing.T) {
	base := time.Now().UTC().AddDate(0, -3, 0)
	mDay := func(day int) time.Time { return time.Date(base.Year(), base.Month(), day, 8, 0, 0, 0, time.UTC) }
	prev := time.Date(base.Year(), base.Month(), 1, 8, 0, 0, 0, time.UTC).AddDate(0, -1, 19) // the 20th of the previous month: BELOW the hot boundary
	e := newColdEnv(t, mDay(12).Add(10*24*time.Hour))                                        // moved outside the hot window (7 days): blocks are verified, days merge; the month is still in the window
	restoreDiskHook = func(context.Context) (uint64, uint64, bool) { return 1000 << 30, 100 << 30, true }
	t.Cleanup(func() { restoreDiskHook = nil; invalidateMissingCache() })

	// Fixture: day 10 has 5 rows, day 11 has 7, day 12 has 4; the 20th of the previous month has 3 rows (all real, unique log_id).
	ids := map[string][]string{}
	put := func(ts time.Time, n int) {
		key := ts.Format("20060102")
		for i := 0; i < n; i++ {
			id := uuid.NewString()
			ids[key] = append(ids[key], id)
			e.insert(t, id, "syslog", "Oracle", fmt.Sprintf("u%d", i), fmt.Sprintf("SELECT %d FROM d%s", i, key), ts.Add(time.Duration(i)*time.Minute), ts.Add(time.Duration(i)*time.Minute+30*time.Second))
		}
	}
	put(mDay(10), 5)
	put(mDay(11), 7)
	put(mDay(12), 4)
	put(prev, 3)
	dKey := func(ts time.Time) string { return ts.Format("20060102") }
	dayOK, dayGone, dayLow := dKey(mDay(11)), dKey(mDay(10)), dKey(prev)
	dash := func(k string) string { return k[:4] + "-" + k[4:6] + "-" + k[6:] }

	// Real transfer and daily merge (two rounds: block files, then the daily file once the day is final).
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ { // at most 60 blocks per verification round: until all are verified
		var left int
		if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE verified_at IS NULL`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			break
		}
		if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Violations != 0 || run.Error != "" {
			t.Fatalf("blok doğrulaması: %+v %v", run, err)
		}
	}
	var nDays int
	for i := 0; i < 8 && nDays < 4; i++ { // the day is final + blocks verified: daily merge (a few days per round)
		if err := e.s.tick(e.ctx, e.cfg); err != nil {
			t.Fatal(err)
		}
		_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(DISTINCT day) FROM cold_days`).Scan(&nDays)
	}
	if nDays != 4 {
		t.Fatalf("günlük birleştirme: %d gün (4 bekleniyordu)", nDays)
	}
	// Hot boundary: the fixture's month. The previous month is below the boundary.
	if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb($2::text), NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, settingColdFloor, base.Format("200601")); err != nil {
		t.Fatal(err)
	}
	e.s.invalidateHotMeta()
	invalidateMissingCache()

	// Report/proof infrastructure (a single ColdTierService: coldEnv's).
	tb := &tblEnv{t: t, gm: e.gm, conn: e.gm.Repo.Conn, pg: e.s.db(), s: e.s, ctx: e.ctx}
	tb.gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: tb.pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := tb.gm.ReportCatalog.ImportLegacy(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := tb.gm.ReportCatalog.EnsureStarterTemplates(e.ctx); err != nil {
		t.Fatal(err)
	}
	applyCommandOverrides(nil)
	if !EnsureFlagColumns(e.ctx, tb.conn) {
		t.Fatal("EnsureFlagColumns")
	}
	flagCapCache.Delete(tb.gm)
	var seen tableDecisionSeen
	tb.gm.ColdSource = func(ctx context.Context, from, to time.Time) (string, bool) {
		sub, ok := e.s.SourceSQL(ctx, from, to)
		if d, _ := ctx.Value(tableModeKey{}).(*tableDecision); d != nil {
			seen = tableDecisionSeen{tableDays: len(d.days), archiveDays: d.archiveDays, archiveFiles: d.archiveFiles, rawHasS3: strings.Contains(sub, "s3(")}
		}
		return sub, ok
	}
	t.Cleanup(func() { tb.gm.ColdSource = e.s.SourceSQL; InvalidateReportExecCache() })
	tableCount := func(day string) (final, raw uint64) {
		rng, _ := tableDayRange(day)
		if err := tb.conn.QueryRow(e.ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE "+rng).Scan(&final); err != nil {
			t.Fatal(err)
		}
		if err := tb.conn.QueryRow(e.ctx, "SELECT count() FROM global_db_activity_logs WHERE "+rng).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, d := range []string{dayGone, dayOK, dKey(mDay(12)), dayLow} {
		if f, _ := tableCount(d); f != uint64(len(ids[d])) {
			t.Fatalf("başlangıç: %s tabloda %d satır, %d bekleniyordu", d, f, len(ids[d]))
		}
	}
	// The archive's own count (from the files, with the product's summary reader): the cold_days record and the real s3() read equal the rows written.
	arch, err := e.s.archiveDays(e.ctx, []string{dayOK})
	if err != nil || arch[dayOK] == nil || len(arch[dayOK].cols) == 0 {
		t.Fatalf("arşiv günü: %v", err)
	}
	archN, _, _, err := e.s.archiveRawDigest(e.ctx, dayOK, arch[dayOK].cols)
	if err != nil || archN != uint64(len(ids[dayOK])) {
		t.Fatalf("arşiv dosyalarındaki satır %d (%v), %d bekleniyordu", archN, err, len(ids[dayOK]))
	}

	// Test data is deleted: day 11 in the hot window (the EXPECTED missing day) and the day below the boundary.
	for _, d := range []string{dayOK, dayLow} {
		if err := tb.conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE toYYYYMMDD(sql_timestamp) = "+d+" SETTINGS mutations_sync = 2"); err != nil {
			t.Fatal(err)
		}
	}
	invalidateMissingCache()

	// 1) List: only day 11 is presented, with the right counts; the day below the boundary is "only in the archive by retention", not counted as missing.
	plan, err := e.s.MissingDays(e.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]missingDay{}
	for _, d := range plan.Days {
		by[d.Day] = d
	}
	if d := by[dash(dayOK)]; d.State != "missing" || !d.Offer || d.ArchiveRows != 7 || d.TableRows != 0 || d.MissingRows != 7 {
		t.Fatalf("11. gün: %+v", d)
	}
	if d := by[dash(dayLow)]; d.State != "archive_only" || d.Offer || d.ArchiveRows != 3 || d.TableRows != 0 {
		t.Fatalf("sınırın altındaki gün: %+v", d)
	}
	if _, listed := by[dash(dayGone)]; listed || plan.MissingN != 1 || plan.OfferedDays != 1 || plan.OfferedRows != 7 || plan.ArchiveOnlyN != 1 {
		t.Fatalf("liste sayıları: eksik %d sunulan %d satır %d yalnız-arşiv %d", plan.MissingN, plan.OfferedDays, plan.OfferedRows, plan.ArchiveOnlyN)
	}
	sum, err := e.a.ArchiveSummary(e.ctx)
	if err != nil || sum.MissingDays != 1 || len(sum.MissingInTable) != 1 || len(sum.ArchiveOnlyByRetention) != 1 {
		t.Fatalf("kart/özet: %+v %v", sum, err)
	}
	dayReport := func() (int, tableDecisionSeen) {
		seen = tableDecisionSeen{}
		clearReportCaches()
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "Tüm Aktivite (Özet)",
			"from_date": mDay(11).Format("2006-01-02") + "T00:00:00Z", "to_date": mDay(11).AddDate(0, 0, 1).Format("2006-01-02") + "T00:00:00Z",
			"fetch_size": 100, "index_from": 1, "parameters": map[string]any{}, "progressive": false, "count_only": false})
		rw := httptest.NewRecorder()
		tb.gm.GuardiumReportsExecuteHandler(rw, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var rep tblResult
		if err := json.Unmarshal(rw.Body.Bytes(), &rep); err != nil {
			t.Fatalf("rapor: %v %.300s", err, rw.Body.String())
		}
		return len(rep.Data), seen
	}
	if n, _ := dayReport(); n != 0 {
		t.Fatalf("silinen günün raporu (sıcak tablo) boş olmalı, %d satır", n)
	}
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		e.a.handleColdMissingStart(w, withTestUser(httptest.NewRequest("POST", "/api/v1/assurance/coldtier/restore-missing", strings.NewReader(body)), "admin"))
		return w
	}
	// 2) The day below the boundary and the day that is not missing: the API rejects (409), no row is written to the table.
	for _, d := range []string{dash(dayLow), dash(dayGone)} {
		if w := post(`{"days":["` + d + `"]}`); w.Code != http.StatusConflict {
			t.Fatalf("%s: 409 bekleniyordu: %d %s", d, w.Code, w.Body.String())
		}
	}
	if f, _ := tableCount(dayLow); f != 0 {
		t.Fatalf("sınırın altındaki gün tabloya yazıldı: %d", f)
	}

	// 3) Job: day 11 is loaded.
	w := post(`{"days":["` + dash(dayOK) + `"]}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("başlatma: %d %s", w.Code, w.Body.String())
	}
	var job ColdRestoreJob
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	var done *ColdRestoreJob
	for dl := time.Now().Add(4 * time.Minute); time.Now().Before(dl); time.Sleep(250 * time.Millisecond) {
		j, err := e.s.loadRestoreJob(e.ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if j.State != "running" {
			done = j
			break
		}
	}
	if done == nil || done.State != "done" || done.RowsLoaded != 7 || len(done.Days) != 1 || done.Days[0].State != "done" || done.StartedBy != "u-admin" {
		t.Fatalf("iş: %+v", done)
	}
	// Table = the archive's unique rows (count and the full log_id set), no duplicate rows.
	final, raw := tableCount(dayOK)
	if final != archN || raw != final {
		t.Fatalf("tablo FINAL %d ham %d, arşiv %d", final, raw, archN)
	}
	rows, err := tb.conn.Query(e.ctx, "SELECT toString(log_id) FROM global_db_activity_logs FINAL WHERE toYYYYMMDD(sql_timestamp) = "+dayOK)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			got = append(got, id)
		}
	}
	rows.Close()
	want := append([]string(nil), ids[dayOK]...)
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("log_id kümesi arşivdekiyle aynı değil:\n tablo %v\n arşiv %v", got, want)
	}
	// The proof row was written (the job proves its own day: table FINAL digest = deduplicated archive digest).
	if p, ok := tb.proofOf(dayOK); !ok || !p.proven {
		t.Fatalf("kanıt: %+v", p)
	}
	// 4) That day's report now reads from the table: the day is in the hot window, the report reads only the hot table (no archive file) and 7 rows come (it was 0 before the load).
	bumpTableGen()
	tb.tick()
	if n, src := dayReport(); n != 7 || src.rawHasS3 || src.archiveDays != 0 || src.archiveFiles {
		t.Fatalf("11. günün raporu %d satır döndü (7 bekleniyordu), arşiv dosyası okunmamalı: %+v", n, src)
	}

	// 5) Again: the day is no longer presented (API 409), a low-level reload adds 0 rows, the raw count does not change, the proof stays.
	invalidateMissingCache()
	if w := post(`{"days":["` + dash(dayOK) + `"]}`); w.Code != http.StatusConflict {
		t.Fatalf("yüklenmiş gün yeniden sunulmamalı (409): %d", w.Code)
	}
	if p2, err := e.s.MissingDays(e.ctx, true); err != nil || p2.MissingN != 0 || p2.OfferedDays != 0 || p2.ArchiveOnlyN != 1 {
		t.Fatalf("yükleme sonrası liste: %+v %v", p2, err)
	}
	tday, _ := time.Parse("20060102", dayOK)
	rr, err := e.s.rehydrate(e.ctx, tday, rehydrateOpts{to: tday, floor: floorKeep})
	if err != nil {
		t.Fatal(err)
	}
	if f2, r2 := tableCount(dayOK); f2 != archN || r2 != archN || rr.Rows != 0 {
		t.Fatalf("tekrar çalıştırma satır ekledi: yazılan %d, FINAL %d, ham %d", rr.Rows, f2, r2)
	}
	if n, _, err := e.s.restoreOneMissingDay(e.ctx, dash(dayOK)); err != nil || n != 0 {
		t.Fatalf("tekrar (iş adımı): n=%d err=%v", n, err)
	}
	_ = coldtier.KindBlock
}
