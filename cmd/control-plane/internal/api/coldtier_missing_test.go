// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// "Restore missing days from the archive": a missing day (entirely/partly), running again writes no duplicate rows, a digest mismatch does not load, disk protection rejects,
// the job does not start while the reachability gate is closed. The archive is a sim table (qs_sim_archive), the table/proof/PG are real.

type restoreEnv struct {
	*tblEnv
	used uint64
}

func newRestoreEnv(t *testing.T) *restoreEnv {
	e := newTblEnv(t)
	e.seed()
	archiveSQLHook = fakeS3
	r := &restoreEnv{tblEnv: e, used: 100}
	restoreDiskHook = func(context.Context) (uint64, uint64, bool) { return 1000 << 30, r.used << 30, true }
	t.Cleanup(func() {
		archiveSQLHook, restoreDiskHook = nil, nil
		invalidateMissingCache()
	})
	// The hot window starts in August and the duration is long: the days stay in the window.
	if err := e.s.save(e.ctx, coldtier.Config{Mode: coldtier.ModeExternal, HotDays: 36500, ColdYears: 1, Endpoint: "127.0.0.1:9", Bucket: "b", AccessKey: "a", LiveFinalizeHours: 12}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pg.ExecContext(e.ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, '"202608"'::jsonb, NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, settingColdFloor); err != nil {
		t.Fatal(err)
	}
	e.s.invalidateHotMeta()
	if _, err := e.pg.ExecContext(e.ctx, `DELETE FROM cold_restore_jobs`); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *restoreEnv) tableCount(day string) (final, raw uint64) {
	r.t.Helper()
	rng, _ := tableDayRange(day)
	if err := r.conn.QueryRow(r.ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE "+rng).Scan(&final); err != nil {
		r.t.Fatal(err)
	}
	if err := r.conn.QueryRow(r.ctx, "SELECT count() FROM global_db_activity_logs WHERE "+rng).Scan(&raw); err != nil {
		r.t.Fatal(err)
	}
	return
}

// deleteDayRows deletes rows of one UTC day from the table and PROVES the delete took effect before the test goes on.
// before == "": the whole day; otherwise only the rows of that day earlier than that time of day (UTC), which is a deterministic partial delete
// (the day's fixture has rows both before and after 08:00). It replaces a "cityHash64(log_id) % N = 0" predicate: log_id is a random UUID per run, so that
// predicate could match no row at all (about 0.1% of runs for 17 rows) and leave the fixture unchanged. The day is matched with the same UTC range the code under test uses.
// mutations_sync = 2 should make the mutation synchronous; the test does not rely on it alone: it waits (bounded) until system.mutations reports nothing pending on
// the table and then checks the row count itself.
func (r *restoreEnv) deleteDayRows(day, before string) {
	r.t.Helper()
	rng, err := tableDayRange(day)
	if err != nil {
		r.t.Fatal(err)
	}
	_, rawBefore := r.tableCount(day)
	where := rng
	if before != "" {
		where += " AND sql_timestamp < toDateTime64('" + day[:4] + "-" + day[4:6] + "-" + day[6:8] + " " + before + "', 3, 'UTC')"
	}
	r.exec("ALTER TABLE global_db_activity_logs DELETE WHERE " + where + " SETTINGS mutations_sync = 2")
	dl := time.Now().Add(60 * time.Second)
	for {
		var pending uint64
		if err := r.conn.QueryRow(r.ctx, "SELECT count() FROM system.mutations WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND NOT is_done").Scan(&pending); err != nil {
			r.t.Fatal(err)
		}
		_, raw := r.tableCount(day)
		done := pending == 0 && (before == "" && raw == 0 || before != "" && raw < rawBefore && raw > 0)
		if done {
			return
		}
		if time.Now().After(dl) {
			r.t.Fatalf("fixture: %s silme etkisiz: bekleyen mutasyon %d, satır önce %d sonra %d (before=%q)", day, pending, rawBefore, raw, before)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (r *restoreEnv) archiveCount(day string) uint64 {
	rng, _ := tableDayRange(day)
	var n uint64
	if err := r.conn.QueryRow(r.ctx, "SELECT count() FROM "+simArchive+" WHERE "+rng).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *restoreEnv) waitJob(id int64) *ColdRestoreJob {
	r.t.Helper()
	for dl := time.Now().Add(3 * time.Minute); time.Now().Before(dl); time.Sleep(200 * time.Millisecond) {
		j, err := r.s.loadRestoreJob(r.ctx, id)
		if err != nil {
			r.t.Fatal(err)
		}
		if j.State != "running" {
			return j
		}
	}
	r.t.Fatal("iş bitmedi")
	return nil
}

func TestRestoreMissingDaysEndToEnd(t *testing.T) {
	r := newRestoreEnv(t)
	// 29 Aug entirely, 30 Aug partly missing (deletion in the table).
	r.deleteDayRows("20260829", "")
	r.deleteDayRows("20260830", "08:00:00")
	f30, _ := r.tableCount("20260830")
	a30, a29 := r.archiveCount("20260830"), r.archiveCount("20260829")
	if f30 >= a30 || a29 == 0 {
		t.Fatalf("fixture: 30 Ağu tablo %d arşiv %d", f30, a30)
	}
	plan, err := r.s.MissingDays(r.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	byDay := map[string]missingDay{}
	for _, d := range plan.Days {
		byDay[d.Day] = d
	}
	if d := byDay["2026-08-29"]; d.State != "missing" || !d.Offer || d.MissingRows != int64(a29) {
		t.Fatalf("29 Ağu: %+v", d)
	}
	// Partial day: not presented until the duplicate key is measured (the difference may come from duplicates).
	if d := byDay["2026-08-30"]; d.State != "partial" || d.Offer || !d.Unverified {
		t.Fatalf("30 Ağu ölçülmeden: %+v", d)
	}
	if err := r.s.VerifyDay(r.ctx, "20260830"); err != nil {
		t.Fatal(err)
	}
	plan, _ = r.s.MissingDays(r.ctx, true)
	byDay = map[string]missingDay{}
	for _, d := range plan.Days {
		byDay[d.Day] = d
	}
	if d := byDay["2026-08-30"]; !d.Offer || d.MissingRows != int64(a30-f30) {
		t.Fatalf("30 Ağu ölçülünce: %+v", d)
	}
	if plan.OfferedDays != 2 || plan.Disk.AfterPct <= plan.Disk.BeforePct || plan.Refuse {
		t.Fatalf("plan: %+v", plan)
	}

	// A day that is not selected cannot be loaded.
	if _, err := r.s.StartRestoreMissing(r.ctx, []string{"2026-08-28"}, false, "admin1"); err == nil {
		t.Fatal("eksik olmayan gün yüklenmemeli")
	}
	job, err := r.s.StartRestoreMissing(r.ctx, []string{"2026-08-29", "2026-08-30"}, false, "admin1")
	if err != nil {
		t.Fatal(err)
	}
	if job.StartedBy != "admin1" || len(job.Days) != 2 {
		t.Fatalf("iş: %+v", job)
	}
	done := r.waitJob(job.ID)
	if done.State != "done" {
		t.Fatalf("iş durumu %s: %s", done.State, done.Error)
	}
	for _, d := range []string{"20260829", "20260830"} {
		final, raw := r.tableCount(d)
		if final != r.archiveCount(d) || raw != final {
			t.Fatalf("%s: tablo FINAL %d ham %d arşiv %d", d, final, raw, r.archiveCount(d))
		}
	}
	// The table proof was built: the day is read from the table.
	if p, ok := r.proofOf("20260829"); !ok || !p.proven {
		t.Fatalf("yükleme sonrası kanıt: %+v", p)
	}
	// Running again writes no duplicate rows (low level: reload the same day).
	before29, _ := r.tableCount("20260829")
	if n, _, err := r.s.restoreOneMissingDay(r.ctx, "2026-08-29"); err != nil || n != 0 {
		t.Fatalf("tekrar: n=%d err=%v", n, err)
	}
	if final, raw := r.tableCount("20260829"); final != before29 || raw != before29 {
		t.Fatalf("tekrar çalıştırma satır ekledi: %d/%d, önce %d", final, raw, before29)
	}
	// There is no missing day any more: the same request is rejected.
	if _, err := r.s.StartRestoreMissing(r.ctx, []string{"2026-08-29"}, false, "admin1"); err == nil {
		t.Fatal("yüklenmiş gün yeniden sunulmamalı")
	}
	// Audit: the persistent job record says who started it.
	if cur, _ := r.s.currentRestoreJob(r.ctx); cur == nil || cur.StartedBy != "admin1" || cur.State != "done" || cur.RowsLoaded == 0 {
		t.Fatalf("kalıcı iş: %+v", cur)
	}
}

func TestRestoreMissingRefusals(t *testing.T) {
	r := newRestoreEnv(t)
	r.deleteDayRows("20260831", "")

	// Disk protection: if the load would exceed the limit it is rejected (the preview too).
	r.used = 949 // 94.9%; threshold 95% (the disk protection default), the load exceeds the threshold
	r.s.a.Lifecycle = NewLifecycleService(r.s.a)
	restoreDiskHook = func(context.Context) (uint64, uint64, bool) {
		return 1000 << 30, (949 << 30) + (1 << 29) + (1 << 28), true
	}
	plan, _ := r.s.MissingDays(r.ctx, true)
	if plan.OfferedDays == 0 {
		t.Fatalf("fixture: sunulan gün yok %+v", plan.Days)
	}
	// Enlarge the estimated size: the disk limit is close directly, instead of bytes/row.
	restoreDiskHook = func(context.Context) (uint64, uint64, bool) { return 1 << 20, (1 << 20) - 10, true }
	if _, err := r.s.StartRestoreMissing(r.ctx, []string{"2026-08-31"}, false, "a"); err == nil || !strings.Contains(err.Error(), "reddedildi") {
		t.Fatalf("disk koruması reddetmeli: %v", err)
	}
	if n := countRestoreJobs(t, r); n != 0 {
		t.Fatalf("reddedilen iş yazılmamalı: %d", n)
	}
	restoreDiskHook = func(context.Context) (uint64, uint64, bool) { return 1000 << 30, 100 << 30, true }

	// Digest mismatch: if the recorded digest is corrupt the day is not loaded, no row enters the table, the job stops.
	if _, err := r.pg.ExecContext(r.ctx, `UPDATE cold_days SET digest = '1:0000000000000001:0000000000000001' WHERE day = '20260831'`); err != nil {
		t.Fatal(err)
	}
	r.s.invalidateHotMeta()
	job, err := r.s.StartRestoreMissing(r.ctx, []string{"2026-08-31"}, false, "a")
	if err != nil {
		t.Fatal(err)
	}
	done := r.waitJob(job.ID)
	if done.State != "failed" || !strings.Contains(done.ErrorEN, "does not match") {
		t.Fatalf("özet uyuşmazlığı: %+v", done)
	}
	if final, _ := r.tableCount("20260831"); final != 0 {
		t.Fatalf("uyuşmayan gün yüklendi: %d satır", final)
	}

	// Reachability gate closed: the job does not start.
	r.s.reach.probe = func(context.Context, coldtier.Config) coldtier.Health { return failH(coldtier.ReasonTimeout) }
	cfg, _, _ := r.s.Config(r.ctx)
	r.s.reachCheck(r.ctx, cfg, true)
	makeDue(r.s)
	r.s.reachCheck(r.ctx, cfg, true)
	_, err = r.s.StartRestoreMissing(r.ctx, []string{"2026-08-31"}, false, "a")
	if err == nil || !errors.Is(err, chmem.ErrArchiveUnreachable) {
		t.Fatalf("kapı kapalıyken iş başlamamalı: %v", err)
	}
}

func countRestoreJobs(t *testing.T, r *restoreEnv) int {
	var n int
	if err := r.pg.QueryRowContext(r.ctx, `SELECT count(*) FROM cold_restore_jobs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Archive screen summary: the number of days read from the table/archive, missing days, single-copy warning (only on the product-managed archive, when there is no SFTP).
func TestArchiveSummaryCountsAndSingleCopyWarning(t *testing.T) {
	r := newRestoreEnv(t)
	r.deleteDayRows("20260829", "")
	r.proveAll() // days that can be proven (29 Aug is missing in the table: cannot be proven)
	sum, err := r.s.a.ArchiveSummary(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sum.DaysTotal != 4 || sum.DaysFromTable != 3 || sum.DaysFromArchive != 1 {
		t.Fatalf("günler: toplam %d tablo %d arşiv %d", sum.DaysTotal, sum.DaysFromTable, sum.DaysFromArchive)
	}
	if len(sum.MissingInTable) != 1 || sum.MissingInTable[0].Day != "2026-08-29" || sum.SingleCopy.Days != 1 {
		t.Fatalf("eksik/tek kopya: %+v %+v", sum.MissingInTable, sum.SingleCopy)
	}
	if sum.SingleCopy.Warn {
		t.Fatal("şirket S3'ü (external) için tek kopya uyarısı gösterilmemeli")
	}
	if sum.MoveAnchor == "" || !strings.Contains(sum.Position, "S3") {
		t.Fatalf("konumlandırma: %q %q", sum.Position, sum.MoveAnchor)
	}
	cfg, _, _ := r.s.Config(r.ctx)
	cfg.Mode = coldtier.ModeLocal
	if err := r.s.save(r.ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	invalidateMissingCache()
	sum, err = r.s.a.ArchiveSummary(r.ctx)
	if err != nil || !sum.SingleCopy.Warn || sum.SingleCopy.Text != singleCopyTextTR || sum.SingleCopy.TextEN != singleCopyTextEN {
		t.Fatalf("yönetilen arşivde uyarı: %+v %v", sum.SingleCopy, err)
	}
}

func (r *restoreEnv) setFloor(floor string) {
	r.t.Helper()
	if _, err := r.pg.ExecContext(r.ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, to_jsonb($2::text), NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, settingColdFloor, floor); err != nil {
		r.t.Fatal(err)
	}
	r.s.invalidateHotMeta()
	invalidateMissingCache()
}

// Lab (9 December): the archive summary was reading 260 of 264 days from the table, while the missing-day list showed 226 days as "0 rows in the table": the table count was
// counted only from the hot boundary. Correct: every day's table count is right; a full day below the hot boundary is not in the list, a day missing in the table below the boundary is the information "only in the
// archive by retention" (not counted as missing, there is no load action, the API gives 409); the card, the list and the API give the same count.
func TestMissingDaysBelowHotFloorUseTableTruthAndOfferNothing(t *testing.T) {
	r := newRestoreEnv(t)
	r.setFloor("202609") // 28-31 August are BELOW the hot boundary, all full in the table
	plan, err := r.s.MissingDays(r.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Days) != 0 || plan.MissingN != 0 || plan.OfferedDays != 0 || plan.ArchiveOnlyN != 0 {
		t.Fatalf("tabloda dolu, sınırın altındaki günler listelenmemeli: %+v", plan.Days)
	}
	sum, err := r.s.a.ArchiveSummary(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.MissingInTable) != 0 || sum.MissingDays != 0 || len(sum.ArchiveOnlyByRetention) != 0 || sum.SingleCopy.Days != 0 {
		t.Fatalf("özet: eksik %d, yalnız-arşiv %d, tek kopya %d", len(sum.MissingInTable), len(sum.ArchiveOnlyByRetention), sum.SingleCopy.Days)
	}

	// Delete a day below the boundary from the table: "only in the archive by retention", with the real table count; NOT missing, not presented, not loaded.
	r.deleteDayRows("20260829", "")
	r.deleteDayRows("20260830", "08:00:00")
	f30, _ := r.tableCount("20260830")
	if f30 == 0 || f30 >= r.archiveCount("20260830") {
		t.Fatalf("fixture: 30 Ağu tablo %d arşiv %d", f30, r.archiveCount("20260830"))
	}
	if err := r.s.VerifyDay(r.ctx, "20260830"); err != nil { // the duplicate key was measured: the difference is really missing rows
		t.Fatal(err)
	}
	invalidateMissingCache()
	plan, _ = r.s.MissingDays(r.ctx, true)
	by := map[string]missingDay{}
	for _, d := range plan.Days {
		by[d.Day] = d
	}
	a29, a30 := by["2026-08-29"], by["2026-08-30"]
	if a29.State != "archive_only" || a29.Offer || a29.TableRows != 0 || a29.MissingRows != int64(r.archiveCount("20260829")) {
		t.Fatalf("29 Ağu: %+v", a29)
	}
	if a30.State != "archive_only" || a30.Offer || a30.TableRows != int64(f30) {
		t.Fatalf("30 Ağu: gerçek tablo sayısı %d bekleniyordu: %+v", f30, a30)
	}
	if plan.MissingN != 0 || plan.OfferedDays != 0 || plan.ArchiveOnlyN != 2 || len(plan.Days) != 2 {
		t.Fatalf("plan sayıları: eksik %d sunulan %d yalnız-arşiv %d", plan.MissingN, plan.OfferedDays, plan.ArchiveOnlyN)
	}
	if !strings.Contains(a29.Why, "saklama") || !strings.Contains(a29.WhyEN, "retention") {
		t.Fatalf("iki dilli ipucu: %q / %q", a29.Why, a29.WhyEN)
	}
	sum, _ = r.s.a.ArchiveSummary(r.ctx)
	if len(sum.MissingInTable) != 0 || sum.MissingDays != 0 || len(sum.ArchiveOnlyByRetention) != 2 {
		t.Fatalf("özet: eksik %d (%d), yalnız-arşiv %d", len(sum.MissingInTable), sum.MissingDays, len(sum.ArchiveOnlyByRetention))
	}
	// Loading is rejected: service and HTTP (409).
	if _, err := r.s.StartRestoreMissing(r.ctx, []string{"2026-08-29"}, false, "admin1"); err == nil {
		t.Fatal("sınırın altındaki gün yüklenmemeli")
	}
	if _, err := r.s.StartRestoreMissing(r.ctx, nil, true, "admin1"); err == nil {
		t.Fatal("'hepsini yükle' sınırın altındaki günleri seçmemeli (yüklenecek gün yok)")
	}
	w := httptest.NewRecorder()
	req := withTestUser(httptest.NewRequest("POST", "/api/v1/assurance/coldtier/restore-missing", strings.NewReader(`{"days":["2026-08-29"]}`)), "admin")
	r.s.a.handleColdMissingStart(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("API sınırın altındaki günü reddetmeli (409): %d %s", w.Code, w.Body.String())
	}
	if final, _ := r.tableCount("20260829"); final != 0 {
		t.Fatalf("reddedilen gün tabloya yazıldı: %d", final)
	}

	// When the boundary moves down (August in the hot window) the same two days are really missing: the counts agree.
	r.setFloor("202608")
	plan, _ = r.s.MissingDays(r.ctx, true)
	if plan.MissingN != 2 || plan.OfferedDays != 2 || plan.ArchiveOnlyN != 0 {
		t.Fatalf("pencerede: eksik %d sunulan %d yalnız-arşiv %d", plan.MissingN, plan.OfferedDays, plan.ArchiveOnlyN)
	}
	sum, _ = r.s.a.ArchiveSummary(r.ctx)
	if len(sum.MissingInTable) != plan.MissingN || sum.MissingDays != plan.MissingN || len(sum.ArchiveOnlyByRetention) != 0 {
		t.Fatalf("kart/liste/API ayrışıyor: özet %d/%d, plan %d", len(sum.MissingInTable), sum.MissingDays, plan.MissingN)
	}
}
