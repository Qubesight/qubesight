// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/coldtier"
	postgresmigrations "github.com/qubesight/control-plane/migrations/postgres"
)

// Late-appearing rows (2.0.138): in lab 2026-12-02 the rows of a restore became visible after the block closed and the day 2026-09-07 was sealed with 2.23 M of its
// 6.46 M rows. These tests need a real ClickHouse + PostgreSQL + locked store (newColdEnv; non-skippable gate: QUBESIGHT_REQUIRE_WORM_TESTS=1).
//
// Principle -> test: automatic completion within the window + persistent record (SealCompletes, AutoRecord); outside the window / a sealed day stays an OPEN violation, is not
// locked by itself (SealedDayStaysOpen, OutsideWindow, Upgrade); administrator approval (Acknowledge*); an error does not stop other days + backoff (HealErrors*);
// the pair key (DuplicateVersions); memory-limited slices (SlicedCompare, DeadlineInterrupted, FamilyUnion); no double transfer: a deleted block
// (PurgedBlock), a crash (Crash*), two runners (TwoRunners); HotDropAllowed (ShortDayBlocksHotDrop, LateBlockOfLastBlock, NewDayLate).

const (
	testActor = "admin-test"
)

func TestColdMergeChunkSplitsBySourceRows(t *testing.T) {
	d := coldMergeDay{Day: "20260907", Rows: []int64{2_000_000, 2_000_000, 100, 3_000_000}}
	for i := range d.Rows {
		d.Sources = append(d.Sources, coldtier.DailySource{Block: time.Unix(int64(i)*600, 0).UTC(), Kind: coldtier.KindLate})
	}
	got, more := coldMergeChunk(d)
	if !more || len(got.Sources) != 1 {
		t.Fatalf("ilk kümede yalnız 2 M'lik kaynak olmalı: %d kaynak more=%v", len(got.Sources), more)
	}
	// Even if a single source exceeds the limit at least one source is taken (progress guarantee).
	one, more := coldMergeChunk(coldMergeDay{Day: "x", Sources: d.Sources[3:], Rows: d.Rows[3:]})
	if more || len(one.Sources) != 1 {
		t.Fatalf("tek büyük kaynak: %d more=%v", len(one.Sources), more)
	}
	small, more := coldMergeChunk(coldMergeDay{Day: "x", Sources: d.Sources[:2], Rows: []int64{10, 20}})
	if more || len(small.Sources) != 2 {
		t.Fatalf("küçük gün tek dosyada kalmalı: %d more=%v", len(small.Sources), more)
	}
	for _, k := range []string{coldtier.KindBlock, coldtier.KindFinal} {
		l := coldtier.LateKind(k)
		if b, late := coldtier.BaseKind(l); b != k || !late || !coldtier.IsBlockKind(l) {
			t.Fatalf("tür eşlemesi: %s -> %s -> %s %v", k, l, b, late)
		}
	}
	if len(coldtier.KindLateFinal) > 8 || len(coldtier.KindLate) > 8 {
		t.Fatal("cold_blocks.kind VARCHAR(8)")
	}
}

// ---- helpers ----

// lateEnv: a test environment sharing the same event day and block. now = day + 72 h (the day has ended, finalisation + margin passed).
type lateEnv struct {
	coldEnv
	old time.Time
	day string
	b   time.Time
}

func newLateEnv(t *testing.T) lateEnv {
	t.Helper()
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	return lateEnv{coldEnv: e, old: old, day: old.Format("20060102"), b: coldtier.BlockStart(old.Add(time.Minute))}
}

func (e lateEnv) setNow(d time.Time) { e.s.now = func() time.Time { return d } }

// lateTestRows: adds n rows to the block's range (received_at) and the given event day.
func (e coldEnv) lateTestRows(t *testing.T, n int, ts, recv time.Time, tag string) []string {
	t.Helper()
	var ids []string
	for i := 0; i < n; i++ {
		id := uuid.NewString()
		ids = append(ids, id)
		e.insert(t, id, "syslog", "Oracle", tag, fmt.Sprintf("SELECT %s %d", tag, i), ts.Add(time.Duration(i)*time.Second), recv)
	}
	return ids
}

func (e coldEnv) hotRows(t *testing.T, day time.Time) int64 {
	t.Helper()
	var n uint64
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT count() FROM global_db_activity_logs WHERE sql_timestamp >= ? AND sql_timestamp < ?`, day, day.Add(24*time.Hour)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return int64(n)
}

// coldRowsOfDay: the row count and unique log_id count of the day's locked files (all daily files + unmerged blocks): the source that reports/dashboards read.
func (e coldEnv) coldRowsOfDay(t *testing.T, day string) (int64, int64) {
	t.Helper()
	files, err := e.s.coldDayFiles(e.ctx, day, day, nil)
	if err != nil || len(files) == 0 {
		t.Fatalf("gün dosyaları: %v %v", files, err)
	}
	cols, err := loadColdColumns(e.ctx, e.s)
	if err != nil {
		t.Fatal(err)
	}
	var n, u uint64
	q := fmt.Sprintf("SELECT count(), uniqExact(log_id) FROM %s SETTINGS %s", coldUnionSource(e.st, files, cols), coldParquetLoose)
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, q).Scan(&n, &u); err != nil {
		t.Fatal(err)
	}
	return int64(n), int64(u)
}

func (e coldEnv) verifyAround(t *testing.T, b time.Time) ColdVerifyRun {
	t.Helper()
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", b.Add(-time.Hour), b.Add(time.Hour))
	if err != nil || run.Error != "" {
		t.Fatalf("doğrulama: %+v %v", run, err)
	}
	return run
}

func (e coldEnv) tick(t *testing.T) {
	t.Helper()
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
}

func (e coldEnv) checkStatus(t *testing.T, day string) string {
	t.Helper()
	var st string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT status FROM cold_day_checks WHERE day = $1`, day).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func (e coldEnv) dayBatches(t *testing.T, day string) (int, int64) {
	t.Helper()
	var n int
	var rows int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*), coalesce(sum(rows), 0) FROM cold_days WHERE day = $1`, day).Scan(&n, &rows); err != nil {
		t.Fatal(err)
	}
	return n, rows
}

// completions: persistent late-row records (excluding the earlier build's records) - count and total rows.
func (e coldEnv) completions(t *testing.T, mode string) (int, int64) {
	t.Helper()
	var n int
	var rows int64
	q := `SELECT count(*), coalesce(sum(rows), 0) FROM cold_late_completions WHERE mode <> 'earlier_build'`
	var args []any
	if mode != "" {
		q = `SELECT count(*), coalesce(sum(rows), 0) FROM cold_late_completions WHERE mode = $1`
		args = []any{mode}
	}
	if err := e.s.db().QueryRowContext(e.ctx, q, args...).Scan(&n, &rows); err != nil {
		t.Fatal(err)
	}
	return n, rows
}

func (e coldEnv) setExportedAt(t *testing.T, kind string, block, at time.Time) {
	t.Helper()
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET exported_at = $3 WHERE block_start = $1 AND kind = $2`, block, kind, at); err != nil {
		t.Fatal(err)
	}
}

func (e coldEnv) resetBackoff(t *testing.T) {
	t.Helper()
	for _, q := range []string{`UPDATE cold_blocks SET heal_tried_at = NULL`, `UPDATE cold_day_checks SET heal_tried_at = NULL, verify_tried_at = NULL`, `UPDATE cold_late_exceptions SET tried_at = NULL`} {
		if _, err := e.s.db().ExecContext(e.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}

func (e coldEnv) openViolations(t *testing.T) []ColdViolation {
	t.Helper()
	vs, err := e.s.Violations(e.ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	return vs
}

// dayDigest / blockDigest: the recorded row-set digest of an open violation (the approval request sends this: expected_digest is MANDATORY).
func (e coldEnv) dayDigestOf(t *testing.T, day string) string {
	t.Helper()
	for _, v := range e.openViolations(t) {
		if v.Kind == "day" && v.BlockStart.UTC().Format("20060102") == day && v.Digest != "" {
			return v.Digest
		}
	}
	t.Fatalf("%s günü için özetli açık ihlal yok: %+v", day, e.openViolations(t))
	return ""
}

func (e coldEnv) blockDigest(t *testing.T, kind string, b time.Time) string {
	t.Helper()
	for _, v := range e.openViolations(t) {
		if v.Kind == kind && v.BlockStart.Equal(b) && v.Digest != "" {
			return v.Digest
		}
	}
	t.Fatalf("%s %s bloğu için özetli açık ihlal yok: %+v", kind, b, e.openViolations(t))
	return ""
}

// complete: administrator approval request (HTTP handler).
func (e coldEnv) complete(role auth.Role, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/coldtier/late/complete", bytes.NewReader(b))
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: testActor, Role: role}))
	rec := httptest.NewRecorder()
	e.a.handleColdLateComplete(rec, r)
	return rec
}

// sealDay: transfer -> verification -> merge until the day is sealed with a single daily file (nothing is written by hand).
func (e lateEnv) sealDay(t *testing.T) {
	t.Helper()
	e.tick(t)
	e.verifyAround(t, e.b)
	e.tick(t)
	if n, _ := e.dayBatches(t, e.day); n < 1 {
		t.Fatalf("hazırlık: gün mühürlenmedi (%d dosya)", n)
	}
	e.verifyAround(t, e.b)
}

// sealedShortDay: a day sealed with 3 rows, then n more rows become visible in the same block (the restore's late parts).
func (e lateEnv) sealedShortDay(t *testing.T, late int) {
	t.Helper()
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.sealDay(t)
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("hazırlık: günlük dosya %d / %d satır", n, rows)
	}
	e.lateTestRows(t, late, e.old.Add(2*time.Hour), e.old.Add(2*time.Minute), "B")
}

// ---- within the window: completion before sealing + persistent record ----

// Before the day is sealed, rows that appear within the window after the transfer are added to the locked copy: the day is not sealed short (lab: 2.23 M / 6.46 M) and a
// PERSISTENT RECORD remains (automatic, system, row count); also as an object in the locked store.
func TestColdTierSealCompletesRowsThatBecameVisibleAfterExport(t *testing.T) {
	e := newLateEnv(t)
	b := e.b
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	// The first transfer sees only the 3 rows visible until then (replication lag / an ongoing restore); the remaining rows become visible after the block is written.
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	if n, _ := e.blockRows(t, coldtier.KindBlock, b); n != 3 {
		t.Fatalf("ilk aktarım: %d", n)
	}
	e.verifyAround(t, b)
	e.lateTestRows(t, 4, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	// Window: the transfer counts as "now" (exported_at the real clock); within the window.
	e.setExportedAt(t, "blk", b, e.s.now().Add(-time.Hour))

	// Seal round: the day is not merged, the missing rows are written to their own locked file.
	e.tick(t)
	if n, _ := e.dayBatches(t, e.day); n != 0 {
		t.Fatalf("kısa aktarılmış gün mühürlenmemeli (günlük dosya %d)", n)
	}
	var lateRows int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT coalesce(sum(rows), 0) FROM cold_blocks WHERE kind = 'late'`).Scan(&lateRows); err != nil || lateRows != 4 {
		t.Fatalf("tamamlayıcı dosya satırı: %d %v", lateRows, err)
	}
	// PERSISTENT RECORD: automatic, system, 4 rows, day; an object in the locked store.
	if n, rows := e.completions(t, lateModeAuto); n != 1 || rows != 4 {
		t.Fatalf("kalıcı kayıt: %d kayıt %d satır", n, rows)
	}
	var by, key string
	var days pq.StringArray
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT locked_by, object_key, days FROM cold_late_completions WHERE mode = 'auto'`).Scan(&by, &key, &days); err != nil ||
		by != "system" || len(days) != 1 || days[0] != e.day || key == "" {
		t.Fatalf("kayıt alanları: by=%q key=%q days=%v %v", by, key, days, err)
	}
	var obj lateRecordObject
	if ok, err := e.st.GetJSON(e.ctx, key, &obj); err != nil || !ok || obj.Rows != 4 || obj.Mode != lateModeAuto || obj.LockedBy != "system" {
		t.Fatalf("kilitli kayıt nesnesi: %+v %v %v", obj, ok, err)
	}
	if mode, until, err := e.st.Retention(e.ctx, key); err != nil || mode != "COMPLIANCE" || until.Before(time.Now().Add(24*time.Hour)) {
		t.Fatalf("kayıt nesnesi kilitli değil: %s %v %v", mode, until, err)
	}
	if len(auditActions(t, e.a, "cold_late_rows_locked")) != 1 {
		t.Fatal("denetim olayı yok")
	}
	// After verification the day is sealed in full; the locked copy equals the database.
	e.verifyAround(t, b)
	e.tick(t)
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 7 {
		t.Fatalf("günlük dosya: %d dosya, %d satır (beklenen 1 dosya 7 satır)", n, rows)
	}
	run := e.verifyAround(t, b)
	if got, want := e.checkStatus(t, e.day), "ok"; got != want {
		t.Fatalf("gün denetimi %s", got)
	}
	// The verification output shows the late-row record explicitly.
	if run.LateRows != 4 || len(run.LateRecords) != 1 || run.LateRecords[0].Mode != lateModeAuto {
		t.Fatalf("doğrulama çıktısında geç satır kaydı: %+v", run)
	}
	if n, u := e.coldRowsOfDay(t, e.day); n != e.hotRows(t, e.old) || u != 7 {
		t.Fatalf("kilitli kopya %d satır/%d tekil, veritabanı %d", n, u, e.hotRows(t, e.old))
	}
	if _, st := e.blockRows(t, coldtier.KindBlock, b); st != "ok" {
		t.Fatalf("asıl blok durumu %s", st)
	}
	// The original block file was not touched (a single version).
	k := coldtier.DataKey(e.day, b, coldtier.KindBlock)
	if m, err := e.st.ScanStates(e.ctx, k); err != nil || m[k] == nil || m[k].Versions != 1 {
		t.Fatalf("asıl blok dosyası değişmemeli: %+v %v", m[k], err)
	}
	// The persistent record is visible in the status.
	st, err := e.s.Status(e.ctx)
	if err != nil || st.Late.RecordsTotal != 1 || st.Late.RowsTotal != 4 || len(st.Late.Recent) != 1 || st.Late.WindowMinutes != int64(coldLateWindow/time.Minute) {
		t.Fatalf("durum: %+v %v", st.Late, err)
	}
}

// ---- sealed day: not locked by itself, open violation, administrator approval ----

// Rows that become visible later for an already sealed day (lab 2026-09-07: locked 2,232,418, database 6,456,264) are not locked by themselves: they stay an OPEN violation, no error is
// written in any round; if the administrator says "Complete the archive with N rows" the rows are written to separate locked files, added as second daily file(s), and the violation closes only then.
func TestColdTierSealedDayStaysOpenUntilAdministratorCompletesIt(t *testing.T) {
	oldSlice, oldChunk := coldLateSliceRows, coldMergeMaxRows
	coldLateSliceRows, coldMergeMaxRows = 3, 5 // 10 missing rows: 4 slices, a few daily files
	t.Cleanup(func() { coldLateSliceRows, coldMergeMaxRows = oldSlice, oldChunk })
	e := newLateEnv(t)
	if err := e.gm.Repo.Conn.Exec(e.ctx, dashRepairQueueDDL); err != nil {
		t.Fatal(err)
	}
	e.sealedShortDay(t, 10)
	run := e.verifyAround(t, e.b)
	if run.Violations == 0 || e.checkStatus(t, e.day) != "violation" {
		t.Fatalf("kısa mühürlü gün ihlal olarak görünmeli: %+v gün=%s", run, e.checkStatus(t, e.day))
	}
	// The rounds do not LOCK anything by themselves and do not error (new behaviour: no silently taking in).
	for i := 0; i < 4; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		e.resetBackoff(t)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("mühürlü gün kendiliğinden tamamlandı: %d dosya %d satır", n, rows)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("hiçbir kayıt olmamalı: %d", n)
	}
	vs := e.openViolations(t)
	if len(vs) == 0 {
		t.Fatal("açık ihlal olmalı")
	}
	var dv *ColdViolation
	for i := range vs {
		if vs[i].Kind == "day" {
			dv = &vs[i]
		}
	}
	if dv == nil || !dv.Completable || dv.Extra != 10 || dv.Missing != 0 || dv.Modified != 0 {
		t.Fatalf("gün ihlali tamamlanabilir olmalı: %+v", dv)
	}
	st, _ := e.s.Status(e.ctx)
	if st.Late.AwaitingAck < 1 {
		t.Fatalf("onay bekleyen sayısı: %+v", st.Late)
	}

	// Approval: a note is mandatory, administrator only, the row count must match.
	body := map[string]any{"scope": "day", "day": e.day, "expected_rows": 10, "expected_digest": dv.Digest, "note": "restore ithalatının geç parçaları, olay günü doğru"}
	if rec := e.complete(auth.RoleAuditor, body); rec.Code != http.StatusForbidden {
		t.Fatalf("denetçi onaylayamamalı: %d", rec.Code)
	}
	if rec := e.complete(auth.RoleAnalyst, body); rec.Code != http.StatusForbidden {
		t.Fatalf("analist onaylayamamalı: %d", rec.Code)
	}
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 10, "note": " "}); rec.Code != http.StatusBadRequest {
		t.Fatalf("not zorunlu: %d", rec.Code)
	}
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 9, "expected_digest": dv.Digest, "note": "x"}); rec.Code != http.StatusConflict {
		t.Fatalf("satır sayısı eşleşmeli: %d %s", rec.Code, rec.Body.String())
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatal("reddedilen istek kilitlememeli")
	}
	if rec := e.complete(auth.RoleAdmin, body); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.complete(auth.RoleAdmin, body); rec.Code != http.StatusConflict {
		t.Fatalf("aynı onay ikinci kez beklemede olamaz: %d", rec.Code)
	}
	if got := len(auditActions(t, e.a, "cold_late_completion_requested")); got != 1 {
		t.Fatalf("istek denetim olayı: %d", got)
	}
	// The request was given but not yet processed: the violation is STILL open.
	if vs := e.openViolations(t); len(vs) == 0 {
		t.Fatal("ihlal onay isteğiyle kapanmamalı; yalnız kilitleme kapatır")
	}
	// The background round processes: round -> verification -> round ...
	for i := 0; i < 10; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		if _, rows := e.dayBatches(t, e.day); rows == 13 && e.checkStatus(t, e.day) == "ok" {
			break
		}
	}
	n, rows := e.dayBatches(t, e.day)
	if rows != 13 || n < 2 {
		t.Fatalf("günlük dosyalar: %d dosya, %d satır (beklenen toplam 13, ikinci dosya)", n, rows)
	}
	if st := e.checkStatus(t, e.day); st != "ok" {
		t.Fatalf("gün denetimi %s", st)
	}
	if vs := e.openViolations(t); len(vs) != 0 {
		t.Fatalf("onaylı tamamlama sonrası açık ihlal kalmamalı: %+v", vs)
	}
	// PERSISTENT RECORD: 10 rows by the administrator; all tied to the approval request id.
	cn, crows := e.completions(t, lateModeAcknowledged)
	if cn < 2 || crows != 10 {
		t.Fatalf("kalıcı onaylı kayıtlar: %d kayıt %d satır", cn, crows)
	}
	var wrongBy int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_completions WHERE mode = 'acknowledged' AND (locked_by <> $1 OR ack_id IS NULL)`, testActor).Scan(&wrongBy)
	if wrongBy != 0 {
		t.Fatalf("kayıtlar yöneticiye ve isteğe bağlı olmalı: %d", wrongBy)
	}
	var ack ColdLateAck
	if a, err := e.s.loadAck(e.ctx, 1); err != nil || a.Status != "done" || a.Rows != 10 || a.RequestedBy != testActor || a.FinishedAt == nil {
		t.Fatalf("onay isteği: %+v %v", a, err)
	} else {
		ack = *a
	}
	_ = ack
	if len(auditActions(t, e.a, "cold_late_rows_locked")) < 1 {
		t.Fatal("kilitleme denetim olayı yok")
	}
	if len(auditActions(t, e.a, "cold_violation_cleared")) < 1 {
		t.Fatal("ihlalin kapandığı denetim izine yazılmalı")
	}
	if rows, uniq := e.coldRowsOfDay(t, e.day); rows != e.hotRows(t, e.old) || uniq != 13 {
		t.Fatalf("kilitli kopya %d satır/%d tekil, veritabanı %d (eşit olmalı)", rows, uniq, e.hotRows(t, e.old))
	}
	// The locked first daily file was not touched.
	k1 := coldtier.DailyKey(e.day, 1)
	if m, err := e.st.ScanStates(e.ctx, k1); err != nil || m[k1] == nil || m[k1].Versions != 1 {
		t.Fatalf("birinci günlük dosya değişmemeli: %+v %v", m[k1], err)
	}
	// The rebuild of the dashboard summaries (a sequence with late files) was queued once for the day.
	var queued uint64
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT count() FROM dash_repair_queue WHERE day = toDate(?) AND reason = 'cold_late_batch'`, e.old.Format("2006-01-02")).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("özet yeniden kurma kuyruğu: %d %v", queued, err)
	}
	// A new round for a closed day writes nothing (stable).
	before, _ := e.dayBatches(t, e.day)
	e.tick(t)
	if after, _ := e.dayBatches(t, e.day); after != before {
		t.Fatalf("tamamlanmış gün yeniden birleştirildi: %d → %d", before, after)
	}
	// The record is persistent: after the violation closes it is still visible in the status, the verification output and the locked store.
	run = e.verifyAround(t, e.b)
	if run.LateRows != 10 || len(run.LateRecords) != cn {
		t.Fatalf("doğrulama çıktısı: %d satır %d kayıt", run.LateRows, len(run.LateRecords))
	}
	recs, err := e.s.lateRecords(e.ctx, "days @> ARRAY[$1]::text[]", []any{e.day}, 50)
	if err != nil || len(recs) != cn || !recs[0].Sealed {
		t.Fatalf("güne ait kayıtlar: %+v %v", recs, err)
	}
}

// Rows OUTSIDE the window (past the block transfer window) are not locked even on an unsealed day: the day waits, the violation stays open; completed after administrator approval.
func TestColdTierOutsideWindowRowsRemainAViolation(t *testing.T) {
	e := newLateEnv(t)
	b := e.b
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, b)
	// The block was transferred 5 hours ago (the window is 3 hours); then 2 rows with a back-dated stamp are added (a fake insert or a very late part).
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", b, e.s.now().Add(-5*time.Hour))
	e.lateTestRows(t, 2, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "FORGED")
	for i := 0; i < 3; i++ {
		e.tick(t) // no error: a waiting day is not an error
		e.verifyAround(t, b)
		e.resetBackoff(t)
	}
	if n, _ := e.dayBatches(t, e.day); n != 0 {
		t.Fatalf("pencere dışı satırlı gün mühürlenmemeli: %d dosya", n)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("pencere dışı satır kilitlenmemeli: %d kayıt", n)
	}
	var viol int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE status = 'violation' AND kind = 'blk'`).Scan(&viol)
	if viol != 1 {
		t.Fatalf("asıl blok ihlalli kalmalı: %d", viol)
	}
	vs := e.openViolations(t)
	if len(vs) == 0 || !vs[0].Completable || vs[0].Extra != 2 {
		t.Fatalf("açık ihlal: %+v", vs)
	}
	// The wait reason is visible in the status.
	st, _ := e.s.Status(e.ctx)
	held := false
	for _, is := range st.Late.Issues {
		if is.Hold && strings.Contains(is.MessageEN, "acknowledgement") && strings.Contains(is.Message, "onay") && is.MessageEN != is.Message {
			held = true
		}
	}
	if !held {
		t.Fatalf("bekleme nedeni durumda görünmeli: %+v", st.Late.Issues)
	}
	// The administrator approves in block scope -> locked -> the day is sealed.
	rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "block", "block_start": b.Format(time.RFC3339), "kind": "blk", "expected_rows": 2, "expected_digest": e.blockDigest(t, "blk", b), "note": "sahte değil: bilinen geç ithalat"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 8; i++ {
		e.tick(t)
		e.verifyAround(t, b)
		if n, rows := e.dayBatches(t, e.day); n >= 1 && rows == 5 {
			break
		}
	}
	if n, rows := e.dayBatches(t, e.day); n < 1 || rows != 5 {
		t.Fatalf("gün tam mühürlenmeli: %d dosya %d satır", n, rows)
	}
	if n, rows := e.completions(t, lateModeAcknowledged); n != 1 || rows != 2 {
		t.Fatalf("onaylı kayıt: %d / %d", n, rows)
	}
	if vs := e.openViolations(t); len(vs) != 0 {
		t.Fatalf("ihlal onaydan sonra kapanmalı: %+v", vs)
	}
}

// If there are MORE rows than the approved row count (the data changed after the approval) the job fails and no row is locked.
func TestColdTierAcknowledgeFailsWhenRowsChangedAfterConfirmation(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 2, "expected_digest": e.dayDigestOf(t, e.day), "note": "onay"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	e.lateTestRows(t, 3, e.old.Add(3*time.Hour), e.old.Add(3*time.Minute), "MORE") // extra rows arriving after the approval
	if err := e.s.tick(e.ctx, e.cfg); err == nil || !strings.Contains(locOfErr(err).EN, "not the approved one") {
		t.Fatalf("başarısızlık turda görünmeli: %v", err)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("onaylanandan fazlası kilitlenmemeli: %d", n)
	}
	a, err := e.s.loadAck(e.ctx, 1)
	if err != nil || a.Status != "failed" || !strings.Contains(a.ErrorEN, "not the approved one") || strings.Contains(a.Error, "not the approved one") {
		t.Fatalf("istek başarısız olmalı (iki dilde): %+v %v", a, err)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("gün değişmemeli: %d %d", n, rows)
	}
	if len(auditActions(t, e.a, "cold_late_completion_failed")) != 1 {
		t.Fatal("başarısızlık denetim izine yazılmalı")
	}
}

// A violation containing deleted/changed rows cannot be completed by this path.
func TestColdTierAcknowledgeRejectsMissingOrModifiedViolations(t *testing.T) {
	e := newLateEnv(t)
	ids := e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.tick(t)
	e.verifyAround(t, e.b)
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE log_id = toUUID(?) SETTINGS mutations_sync = 2`, ids[0]); err != nil {
		t.Fatal(err)
	}
	e.verifyAround(t, e.b)
	vs := e.openViolations(t)
	if len(vs) == 0 || vs[0].Missing != 1 || vs[0].Completable {
		t.Fatalf("silinmiş satır tamamlanabilir olmamalı: %+v", vs)
	}
	rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "block", "block_start": e.b.Format(time.RFC3339), "kind": "blk", "expected_rows": 1, "expected_digest": "x", "note": "x"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("422 bekleniyordu: %d %s", rec.Code, rec.Body.String())
	}
}

// ---- upgrade ----

// On upgrade NONE of the existing historical violations (added-only rows on sealed days) is locked by itself and no repeating error is written in the rounds.
func TestColdTierUpgradeKeepsHistoricalViolationsOpen(t *testing.T) {
	e := newLateEnv(t)
	// Historical state: the day was sealed with 3 rows; there are added-only rows since an old transfer; the block is violating and old (outside the window).
	e.sealedShortDay(t, 4)
	e.verifyAround(t, e.b)
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-400*time.Hour))
	for i := 0; i < 5; i++ {
		if err := e.s.tick(e.ctx, e.cfg); err != nil {
			t.Fatalf("tur %d: yinelenen hata olmamalı: %v", i, err)
		}
		e.verifyAround(t, e.b)
		e.resetBackoff(t)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("tarihsel ihlaller kendiliğinden kilitlenmemeli: %d kayıt", n)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("gün değişmemeli: %d %d", n, rows)
	}
	if vs := e.openViolations(t); len(vs) == 0 {
		t.Fatal("ihlaller açık kalmalı")
	}
	st, _ := e.s.Status(e.ctx)
	for _, is := range st.Late.Issues {
		if !is.Hold {
			t.Fatalf("hata kaydı olmamalı: %+v", is)
		}
	}
}

// The late rows the earlier build locked (lab: 13 files, 4,223,846 rows) are turned in the migration into an "earlier build locked automatically" record (no new locking).
func TestColdTierMigrationBackfillsEarlierBuildLateRecords(t *testing.T) {
	e := newLateEnv(t)
	db := e.s.db()
	base := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	total := int64(0)
	for i := 1; i <= 13; i++ {
		rows := int64(300_000 + i*1000)
		total += rows
		if _, err := db.ExecContext(e.ctx, `INSERT INTO cold_blocks (block_start, kind, rows, days, digest, exported_at, status) VALUES ($1, 'late', $2, '{20260907}', 'd', $3, 'ok')`,
			base.Add(time.Duration(i)*time.Millisecond), rows, base.Add(12*time.Minute+time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	// The backfill section (088) of the migration script is run.
	sqlText := readMigration(t, "088_cold_late_rows.sql")
	a := strings.Index(sqlText, "WITH lb AS")
	b := strings.Index(sqlText, "DO $$")
	if a < 0 || b < 0 {
		t.Fatal("geri doldurma bölümü bulunamadı")
	}
	if _, err := db.ExecContext(e.ctx, `DELETE FROM cold_late_completions; DELETE FROM cold_late_slots`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(e.ctx, sqlText[a:b]); err != nil {
		t.Fatal(err)
	}
	var n int
	var rows int64
	var mode, by string
	var at time.Time
	var days pq.StringArray
	if err := db.QueryRowContext(e.ctx, `SELECT count(*), sum(rows), min(mode), min(locked_by), min(locked_at), (SELECT days FROM cold_late_completions LIMIT 1) FROM cold_late_completions`).Scan(&n, &rows, &mode, &by, &at, &days); err != nil {
		t.Fatal(err)
	}
	if n != 1 || rows != total || mode != lateModeEarlier || by != "earlier build" || !at.Equal(base.Add(12*time.Minute+time.Second)) || len(days) != 1 || days[0] != "20260907" {
		t.Fatalf("önceki derleme kaydı: n=%d rows=%d (beklenen %d) mode=%s by=%s at=%v days=%v", n, rows, total, mode, by, at, days)
	}
	var slots int
	_ = db.QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_slots WHERE state = 'committed'`).Scan(&slots)
	if slots != 13 {
		t.Fatalf("yuvalar: %d", slots)
	}
	// A second run does not produce a duplicate record.
	if _, err := db.ExecContext(e.ctx, sqlText[a:b]); err != nil {
		t.Fatal(err)
	}
	_ = db.QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_completions`).Scan(&n)
	if n != 1 {
		t.Fatalf("yinelenen kayıt: %d", n)
	}
	// Visible in the status and the verification output.
	recs, err := e.s.lateRecords(e.ctx, "", nil, 10)
	if err != nil || len(recs) != 1 || recs[0].Mode != lateModeEarlier || recs[0].Rows != total {
		t.Fatalf("kayıtlar: %+v %v", recs, err)
	}
}

// ---- concurrency / copying ----

// While a slow INSERT is running (restore shape: received_at = query start, parts become visible while the statement runs) the transfer does not take the block that reaches it; when the write
// ends the block is transferred in full. Deterministic: the write is awaited to appear in system.processes (if it does not appear the test FAILS, it is not skipped).
func TestColdTierDoesNotExportBlockWhileSlowInsertIsInFlight(t *testing.T) {
	realNow := time.Now().UTC()
	e := newColdEnv(t, realNow.Add(30*time.Minute)) // clock: the current block has closed and the transfer margin has passed
	month := realNow.AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	const total = 600 // a write lasting longer than 6 s (sleepEachRow 10 ms/row)
	ins := fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, server_ip, db_user, sql_query, request_type, source, product)
		SELECT generateUUIDv4(), now64(3), 'x', toDateTime64('%s', 3) + toIntervalSecond(number), '10.0.0.1', '10.0.0.9', 'RESTORE', 'SELECT 1', 'DB_SQL', 'restore:test', 'Oracle'
		FROM numbers(%d) WHERE sleepEachRow(0.01) = 0
		SETTINGS max_block_size = 50, max_insert_block_size = 50, min_insert_block_size_rows = 50, min_insert_block_size_bytes = 0, max_threads = 1`,
		old.Format("2006-01-02 15:04:05"), total)
	var wg sync.WaitGroup
	wg.Add(1)
	var insErr error
	go func() {
		defer wg.Done()
		insErr = e.gm.Repo.Conn.Exec(context.Background(), ins)
	}()
	// The write's continuing is awaited deterministically: the INSERT appears in system.processes.
	deadline := time.Now().Add(30 * time.Second)
	running := false
	for time.Now().Before(deadline) {
		if f, ok, _ := e.gm.insertFloor(e.ctx); ok && f > 0 {
			running = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !running {
		wg.Wait()
		t.Fatalf("süren yazım system.processes'te görünmedi (yazım hatası %v)", insErr)
	}
	var b time.Time
	// The write's start: the boundary block (wait until the first part becomes visible; the boundary itself is independent of the rows).
	if f, _, _ := e.gm.insertFloor(e.ctx); f > 0 {
		b = coldtier.BlockStart(time.UnixMilli(f).UTC())
	}
	e.tick(t) // while the write continues
	var recorded int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE kind = 'blk' AND block_start >= $1 AND rows > 0`, b).Scan(&recorded); err != nil || recorded != 0 {
		wg.Wait()
		t.Fatalf("yazım sürerken blok aktarıldı (kısa blok): %d kayıt %v", recorded, err)
	}
	// The wait reason is visible in the status and in the alarm text.
	st, err := e.s.Status(e.ctx)
	if err != nil || st.Late.Hold == nil || !strings.Contains(st.Late.Hold.ReasonEN, "insert") {
		wg.Wait()
		t.Fatalf("bekleme nedeni durumda görünmeli: %+v %v", st.Late.Hold, err)
	}
	wg.Wait()
	if insErr != nil {
		t.Fatal(insErr)
	}
	e.tick(t) // the write ended
	if n, _ := e.blockRows(t, coldtier.KindBlock, b); n != total {
		t.Fatalf("blok tam aktarılmalı: %d / %d", n, total)
	}
	if h := e.s.loadFloorHold(e.ctx); h != nil {
		t.Fatalf("bekleme bitince temizlenmeli: %+v", h)
	}
	e.verifyAround(t, b)
	if _, st := e.blockRows(t, coldtier.KindBlock, b); st != "ok" {
		t.Fatalf("blok durumu %s", st)
	}
	var viol int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE status = 'violation'`).Scan(&viol); err != nil || viol != 0 {
		t.Fatalf("ihlal: %d %v", viol, err)
	}
}

// Parts from the replication queue / from the peer node (coldFloorTestHook: a real queue cannot be set up on a single-node CH) hold the transfer; the reason is visible in the status and in the
// text of the transfer-delay alarm.
func TestColdTierReplicationFloorHoldsExportAndShowsReason(t *testing.T) {
	e := newLateEnv(t)
	b := e.b
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	// Parts from the peer node reach the start of the block.
	coldFloorTestHook = func() (time.Time, ColdHold, bool) {
		return b.Add(2 * time.Minute), ColdHold{Scope: "replicated parts", Reason: "replikasyon kuyruğunda 7 parça gecikiyor", ReasonEN: "7 parts are lagging in the replication queue"}, true
	}
	t.Cleanup(func() { coldFloorTestHook = nil })
	e.tick(t)
	var n int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE kind = 'blk' AND rows > 0 AND block_start >= $1`, b).Scan(&n)
	if n != 0 {
		t.Fatalf("kuyruk sınırı bloğu bekletmeli: %d blok aktarıldı", n)
	}
	st, err := e.s.Status(e.ctx)
	if err != nil || st.Late.Hold == nil || st.Late.Hold.ReasonEN != "7 parts are lagging in the replication queue" || !st.Late.Hold.Block.Equal(b) {
		t.Fatalf("durum: %+v %v", st.Late.Hold, err)
	}
	// Alarm: a new wait (an ordinary replication part download) does NOT open an alarm; a wait lasting longer than ~10 minutes opens an alarm with the reason text.
	for _, m := range evalLagMatches(t, e.coldEnv) {
		if m.Fingerprint == "cold_lag|hold" {
			t.Fatalf("yeni bekleme alarm açmamalı: %+v", m)
		}
	}
	e.backdateHold(t, coldHoldAlarmAfter+time.Minute)
	res := evalLagMatches(t, e.coldEnv)
	found := false
	for _, m := range res {
		if m.Fingerprint == "cold_lag|hold" && strings.Contains(m.SummaryEN, "7 parts are") && strings.Contains(m.Summary, "7 parça") {
			found = true
		}
	}
	if !found {
		t.Fatalf("alarm nedeni göstermeli: %+v", res)
	}
	// When the wait is lifted the block is transferred in full.
	coldFloorTestHook = nil
	e.tick(t)
	if n, _ := e.blockRows(t, coldtier.KindBlock, b); n != 3 {
		t.Fatalf("bekleme sonrası aktarım: %d", n)
	}
	if h := e.s.loadFloorHold(e.ctx); h != nil {
		t.Fatalf("temizlenmeli: %+v", h)
	}
}

// backdateHold moves the start of the recorded transfer wait back by d.
func (e coldEnv) backdateHold(t *testing.T, d time.Duration) {
	t.Helper()
	h := e.s.loadFloorHold(e.ctx)
	if h == nil {
		t.Fatal("bekleme kaydı yok")
	}
	h.Since = e.s.now().Add(-d)
	b, _ := json.Marshal(h)
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE system_settings SET value = $2::jsonb WHERE key = $1`, settingColdHold, string(b)); err != nil {
		t.Fatal(err)
	}
}

// evalLagMatches returns the matches of the "lag" alarm check.
func evalLagMatches(t *testing.T, e coldEnv) []Match {
	t.Helper()
	st, err := e.s.Status(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return coldLagMatches(e.s, st, 60*time.Minute)
}

// When two runners (two nodes, or old and new after a failover) write late files to the same block the file numbers do not collide and the same row is not written twice;
// a runner that lost the lock (Alive fails) writes nothing at all.
func TestColdTierTwoRunnersNeverOverlap(t *testing.T) {
	oldSlice := coldLateSliceRows
	coldLateSliceRows = 2
	t.Cleanup(func() { coldLateSliceRows = oldSlice })
	e := newLateEnv(t)
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 9, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))

	st, err := coldtier.Open(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(node string) *coldExporter {
		ex, err := newColdExporter(e.ctx, e.s, e.cfg, st)
		if err != nil {
			t.Fatal(err)
		}
		ex.node = node
		return ex
	}
	// Slot reservation is concurrent: different numbers.
	var wg sync.WaitGroup
	offs := make([]int, 6)
	errs := make([]error, 6)
	for i := range offs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			offs[i], errs[i] = mk(fmt.Sprintf("n%d", i)).reserveLateSlot(e.ctx, e.b, coldtier.KindLate)
		}(i)
	}
	wg.Wait()
	seen := map[int]bool{}
	ok := 0
	for i, o := range offs {
		if errs[i] == nil {
			if seen[o] {
				t.Fatalf("aynı numara iki çalıştırıcıya verildi: %d", o)
			}
			seen[o] = true
			ok++
		}
	}
	if ok == 0 {
		t.Fatalf("hiç yuva ayrılamadı: %v", errs)
	}
	// Two successive runners complete the same block: the second sees what the first wrote; the total rows 9, no duplicates.
	r1, err := mk("node-a").healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute))
	if err != nil || r1.Written != 9 {
		t.Fatalf("birinci: %+v %v", r1, err)
	}
	r2, err := mk("node-b").healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute))
	if err != nil || r2.Written != 0 {
		t.Fatalf("ikinci çalıştırıcı yeniden yazmamalı: %+v %v", r2, err)
	}
	var lateRows, uniq uint64
	files := []string{}
	rows, _ := e.s.db().QueryContext(e.ctx, `SELECT block_start, days FROM cold_blocks WHERE kind = 'late' AND rows > 0`)
	for rows.Next() {
		var bs time.Time
		var ds pq.StringArray
		_ = rows.Scan(&bs, &ds)
		files = append(files, coldFilesGlob("late", bs.UTC(), []string(ds)))
	}
	rows.Close()
	cols, _ := loadColdColumns(e.ctx, e.s)
	q := fmt.Sprintf("SELECT count(), uniqExact(log_id, received_at) FROM %s SETTINGS %s", coldUnionSource(st, files, cols), coldParquetLoose)
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, q).Scan(&lateRows, &uniq); err != nil || lateRows != 9 || uniq != 9 {
		t.Fatalf("geç dosyalarda %d satır %d tekil (9/9 beklenir) %v", lateRows, uniq, err)
	}
	// Fencing: a runner that lost the lock does not write.
	e.lateTestRows(t, 2, e.old.Add(2*time.Hour), e.old.Add(3*time.Minute), "C")
	pg := e.s.db()
	fl, got, err := clusterTryLockFenced(e.ctx, pg, lockColdTier+99)
	if err != nil || !got {
		t.Fatalf("kilit: %v %v", got, err)
	}
	var pid int
	if err := fl.conn.QueryRowContext(e.ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.ExecContext(e.ctx, `SELECT pg_terminate_backend($1)`, pid); err != nil {
		t.Fatal(err)
	}
	lost := mk("node-lost")
	lost.lock = fl
	if aerr := lost.alive(e.ctx); aerr == nil {
		t.Fatal("kilidi yitiren çalıştırıcı Alive geçmemeli")
	}
	before, _ := e.completions(t, "")
	if _, err := lost.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute)); err == nil {
		t.Fatal("kilidini yitiren çalıştırıcı yazmamalı")
	}
	if after, _ := e.completions(t, ""); after != before {
		t.Fatalf("kilitsiz çalıştırıcı kayıt yazdı: %d → %d", before, after)
	}
}

// ---- error paths ----

// A day's completion/sealing error does NOT STOP the sealing of other days; the error is written to the record, visible in the status and the alarm with its reason; the backoff
// is applied in SQL before LIMIT (many faulty days do not starve a healthy day).
func TestColdTierHealErrorDoesNotStopOtherDaysAndIsVisible(t *testing.T) {
	e := newLateEnv(t)
	day2 := e.old.AddDate(0, 0, 1)
	d2 := day2.Format("20060102")
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.lateTestRows(t, 3, day2, day2.Add(time.Minute), "B")
	e.setNow(e.old.Add(100 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.verifyAround(t, coldtier.BlockStart(day2.Add(time.Minute)))
	calls := map[string]int{}
	lateTestHook = func(stage string) error {
		if strings.HasPrefix(stage, "preseal:") {
			calls[stage]++
			if stage == "preseal:"+e.day {
				return errors.New("injected comparison failure")
			}
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	err := e.s.tick(e.ctx, e.cfg)
	if err == nil || !strings.Contains(err.Error(), "injected comparison failure") {
		t.Fatalf("tur hatayı bildirmeli: %v", err)
	}
	if n, _ := e.dayBatches(t, d2); n != 1 {
		t.Fatalf("diğer gün mühürlenmeliydi: %d", n)
	}
	if n, _ := e.dayBatches(t, e.day); n != 0 {
		t.Fatalf("hatalı gün mühürlenmemeli: %d", n)
	}
	// Error record + status.
	var msg string
	var tried *time.Time
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT heal_error, heal_tried_at FROM cold_day_checks WHERE day = $1`, e.day).Scan(&msg, &tried); err != nil || !strings.Contains(msg, "injected") || tried == nil {
		t.Fatalf("hata kaydı: %q %v %v", msg, tried, err)
	}
	st, _ := e.s.Status(e.ctx)
	found := false
	for _, is := range st.Late.Issues {
		if is.Scope == "day" && is.ID == e.day && !is.Hold && strings.Contains(is.Message, "injected") {
			found = true
		}
	}
	if !found {
		t.Fatalf("hata durumda görünmeli: %+v", st.Late.Issues)
	}
	al := coldLagMatches(e.s, st, time.Hour)
	foundAlarm := false
	for _, m := range al {
		if strings.HasPrefix(m.Fingerprint, "cold_lag|heal|day|"+e.day) && strings.Contains(m.SummaryEN, "injected") {
			foundAlarm = true
		}
	}
	if !foundAlarm {
		t.Fatalf("alarm nedeniyle görünmeli: %+v", al)
	}
	// Backoff: the same day is not retried within 10 minutes.
	c0 := calls["preseal:"+e.day]
	_ = e.s.tick(e.ctx, e.cfg)
	if calls["preseal:"+e.day] != c0 {
		t.Fatalf("geri çekilme: hatalı gün yeniden denendi (%d → %d)", c0, calls["preseal:"+e.day])
	}
	// When the time passes and the error is gone the day is sealed, the error record is cleared.
	lateTestHook = nil
	e.setNow(e.s.now().Add(coldHealRetry + time.Minute))
	e.tick(t)
	if n, _ := e.dayBatches(t, e.day); n != 1 {
		t.Fatalf("hata kalkınca gün mühürlenmeli: %d", n)
	}
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT heal_error FROM cold_day_checks WHERE day = $1`, e.day).Scan(&msg)
	if msg != "" {
		t.Fatalf("hata kaydı temizlenmeli: %q", msg)
	}
}

// Block completion error: three faulty blocks do not starve the fourth (the attempt time is applied in SQL before LIMIT); the round does not stop.
func TestColdTierFailingBlocksDoNotStarveOthers(t *testing.T) {
	e := newLateEnv(t)
	var blocks []time.Time
	for i := 0; i < 4; i++ {
		ts := e.old.Add(time.Duration(i*10) * time.Minute)
		blocks = append(blocks, coldtier.BlockStart(ts.Add(time.Minute)))
		e.lateTestRows(t, 2, ts, ts.Add(time.Minute), fmt.Sprintf("A%d", i))
	}
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	for _, b := range blocks {
		e.verifyAround(t, b)
	}
	for i, b := range blocks {
		ts := e.old.Add(time.Duration(i*10) * time.Minute)
		e.lateTestRows(t, 1, ts.Add(time.Hour), b.Add(5*time.Minute), fmt.Sprintf("L%d", i))
	}
	// Within the window after each block transfer.
	for _, b := range blocks {
		e.setExportedAt(t, "blk", b, e.s.now().Add(-time.Hour))
	}
	e.verifyAround(t, blocks[0].Add(time.Hour))
	failing := map[string]bool{}
	for _, b := range blocks[:3] {
		failing["heal:blk-"+b.Format(time.RFC3339)] = true
	}
	tried := map[string]int{}
	lateTestHook = func(stage string) error {
		if strings.HasPrefix(stage, "heal:") {
			tried[stage]++
			if failing[stage] {
				return errors.New("injected heal failure")
			}
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	if err := e.s.tick(e.ctx, e.cfg); err == nil {
		t.Fatal("hata bildirilmeli")
	}
	// The second round (before the backoff expires): the first three are eliminated BEFORE LIMIT; the fourth is completed.
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatalf("ikinci tur: %v", err)
	}
	if n, _ := e.completions(t, lateModeAuto); n != 1 {
		t.Fatalf("dördüncü blok tamamlanmalıydı: %d kayıt", n)
	}
	for _, b := range blocks[:3] {
		if tried["heal:blk-"+b.Format(time.RFC3339)] != 1 {
			t.Fatalf("hatalı blok %s yeniden denendi: %d", b, tried["heal:blk-"+b.Format(time.RFC3339)])
		}
	}
	st, _ := e.s.Status(e.ctx)
	errCount := 0
	for _, is := range st.Late.Issues {
		if is.Scope == "block" && !is.Hold {
			errCount++
		}
	}
	if errCount != 3 {
		t.Fatalf("üç hata durumda görünmeli: %+v", st.Late.Issues)
	}
}

// ---- types / multi-day / versions / slices ----

// The late rows of Guardium live (fin) blocks are written to latef files and appear as fin in a separate record.
func TestColdTierLateRowsOfFinKindUseLatefFiles(t *testing.T) {
	e := newLateEnv(t)
	live := func(n int, ts, recv time.Time, tag string) {
		for i := 0; i < n; i++ {
			e.insert(t, uuid.NewString(), "kafka:raw-db-logs", "Guardium", tag, fmt.Sprintf("SELECT %s %d", tag, i), ts.Add(time.Duration(i)*time.Second), recv)
		}
	}
	live(2, e.old, e.old.Add(time.Minute), "G")
	e.setNow(e.old.Add(72 * time.Hour))
	e.tick(t)
	if n, _ := e.blockRows(t, coldtier.KindFinal, e.b); n != 2 {
		t.Fatalf("fin blok: %d", n)
	}
	e.verifyAround(t, e.b)
	live(3, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "GL")
	e.setExportedAt(t, "fin", e.b, e.s.now().Add(-time.Hour))
	e.verifyAround(t, e.b)
	for i := 0; i < 4; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		if n, _ := e.dayBatches(t, e.day); n >= 1 {
			break
		}
	}
	var lf int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT coalesce(sum(rows), 0) FROM cold_blocks WHERE kind = 'latef'`).Scan(&lf); err != nil || lf != 3 {
		t.Fatalf("latef satırı: %d %v", lf, err)
	}
	var kind string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT kind FROM cold_late_completions`).Scan(&kind); err != nil || kind != "fin" {
		t.Fatalf("kayıt türü: %q %v", kind, err)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 5 {
		t.Fatalf("günlük dosya: %d / %d", n, rows)
	}
	if got := e.checkStatus(t, e.day); got != "ok" {
		t.Fatalf("gün: %s", got)
	}
}

// A block spanning several event days: the late rows are written to the right day for each day; both days are sealed in full.
func TestColdTierMultiDayBlockLateRows(t *testing.T) {
	e := newLateEnv(t)
	d1 := e.old
	d2 := e.old.AddDate(0, 0, 1)
	key2 := d2.Format("20060102")
	e.lateTestRows(t, 2, d1, e.old.Add(time.Minute), "A")
	e.lateTestRows(t, 2, d2, e.old.Add(time.Minute), "B")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 3, d1.Add(time.Hour), e.old.Add(2*time.Minute), "A2")
	e.lateTestRows(t, 4, d2.Add(time.Hour), e.old.Add(2*time.Minute), "B2")
	e.setNow(e.old.Add(100 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	for i := 0; i < 6; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		e.resetBackoff(t)
		if a, _ := e.dayBatches(t, e.day); a >= 1 {
			if b, _ := e.dayBatches(t, key2); b >= 1 {
				break
			}
		}
	}
	for day, want := range map[string]int64{e.day: 5, key2: 6} {
		if _, rows := e.dayBatches(t, day); rows != want {
			t.Fatalf("%s günlük dosya satırı %d, beklenen %d", day, rows, want)
		}
	}
	var nDays int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(DISTINCT d) FROM cold_late_completions, unnest(days) d`).Scan(&nDays); err != nil || nDays != 2 {
		t.Fatalf("kayıtların günleri: %d %v", nDays, err)
	}
	if rows, _ := e.coldRowsOfDay(t, e.day); rows != e.hotRows(t, d1) {
		t.Fatalf("gün1 kilitli %d ≠ sıcak %d", rows, e.hotRows(t, d1))
	}
	if rows, _ := e.coldRowsOfDay(t, key2); rows != e.hotRows(t, d2) {
		t.Fatalf("gün2 kilitli %d ≠ sıcak %d", rows, e.hotRows(t, d2))
	}
}

// A NEW version (newer received_at) of the same log_id that appears later counts as "added" even if the locked file has the old version (pair key); within the window
// both versions stay locked; on a sealed day it stays as an open violation.
func TestColdTierNewerVersionOfExportedLogIdIsNotIgnored(t *testing.T) {
	e := newLateEnv(t)
	id := uuid.NewString()
	e.insert(t, id, "syslog", "Oracle", "V", "SELECT v", e.old, e.old.Add(time.Minute))
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	// The same identity is rewritten with a newer received_at in the same block range (restore / enrichment).
	e.insert(t, id, "syslog", "Oracle", "V", "SELECT v", e.old, e.old.Add(5*time.Minute))
	run := e.verifyAround(t, e.b)
	if run.Violations != 1 {
		t.Fatalf("yeni sürüm 'eklenmiş' görülmeli (eski kod log_id'ye bakıp yutardı): %+v", run)
	}
	vs := e.openViolations(t)
	if len(vs) != 1 || vs[0].Extra != 1 || vs[0].Missing != 0 {
		t.Fatalf("ihlal: %+v", vs)
	}
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	for i := 0; i < 5; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		e.resetBackoff(t)
		if n, _ := e.dayBatches(t, e.day); n >= 1 {
			break
		}
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 2 {
		t.Fatalf("iki sürüm de kilitli olmalı: %d dosya %d satır", n, rows)
	}
	if n, _ := e.completions(t, lateModeAuto); n != 1 {
		t.Fatalf("kayıt: %d", n)
	}
	// Sealed day: the new version stays an open violation (the locked file has the old version, not the new).
	e.insert(t, id, "syslog", "Oracle", "V", "SELECT v", e.old, e.old.Add(7*time.Minute))
	for i := 0; i < 3; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		e.resetBackoff(t)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 2 {
		t.Fatalf("mühürlü gün kendiliğinden değişmemeli: %d / %d", n, rows)
	}
	if e.checkStatus(t, e.day) != "violation" {
		t.Fatalf("mühürlü günde yeni sürüm açık ihlal olmalı: %s", e.checkStatus(t, e.day))
	}
}

// Sliced comparison (P > 1): the count and samples are the same as the single-slice result.
func TestColdTierSlicedCompareMatchesSingleSlice(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 5, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.lateTestRows(t, 11, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	b, _ := e.s.blockFamilySource(e.ctx, e.st, coldBlockRow{Block: e.b, Kind: "blk", Days: []string{e.day}})
	cond, args := coldBlockCond("blk", e.b)
	oldSlice := coldCompareSliceRows
	t.Cleanup(func() { coldCompareSliceRows = oldSlice })
	coldCompareSliceRows = 1_000_000
	one, err := e.s.countUnlocked(e.ctx, cond, args, b)
	if err != nil || one != 11 {
		t.Fatalf("tek dilim: %d %v", one, err)
	}
	coldCompareSliceRows = 2 // 16 rows -> 8 slices
	if p := coldPartsFor(16); p != 8 {
		t.Fatalf("dilim sayısı %d", p)
	}
	many, err := e.s.countUnlocked(e.ctx, cond, args, b)
	if err != nil || many != 11 {
		t.Fatalf("8 dilim: %d %v", many, err)
	}
	groups, err := e.s.groupUnlocked(e.ctx, cond, args, b, "toString(db_user)")
	if err != nil || groups["B"] != 11 || len(groups) != 1 {
		t.Fatalf("gruplama: %v %v", groups, err)
	}
	samples, err := e.s.extraSamples(e.ctx, nil, cond, args, b)
	if err != nil || len(samples) != 11 {
		t.Fatalf("örnekler: %d %v", len(samples), err)
	}
}

// A run that hit the slice limit/time continues next round where it left off; no duplicate rows.
func TestColdTierDeadlineInterruptedSliceRunResumes(t *testing.T) {
	oldSlice := coldLateSliceRows
	coldLateSliceRows = 2
	t.Cleanup(func() { coldLateSliceRows = oldSlice })
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 9, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	st, _ := coldtier.Open(e.cfg)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, st)
	total := int64(0)
	runs := 0
	for ; runs < 10 && total < 9; runs++ {
		// The time has run out: it stops after the first slice.
		res, err := ex.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(-time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if res.Complete && total+res.Written < 9 {
			t.Fatalf("tamamlandı ama satır eksik: %d+%d", total, res.Written)
		}
		if runs == 0 && res.Complete {
			t.Fatalf("ilk çalışma yarıda kalmalıydı: %+v", res)
		}
		total += res.Written
	}
	if total != 9 {
		t.Fatalf("toplam yazılan %d (beklenen 9; yinelenen/eksik)", total)
	}
	if runs < 3 {
		t.Fatalf("birden çok çalışma gerekirdi: %d", runs)
	}
	us, err := ex.blockUnlockedStats(e.ctx, lateScope{Kind: "blk", Block: e.b})
	if err != nil || us.N != 0 {
		t.Fatalf("kalan kilitsiz: %d %v", us.N, err)
	}
}

// The family union does not grow with the slice count: hundreds of late files are gathered in a SINGLE s3() pattern (max_query_size).
func TestColdTierFamilyUnionStaysCompactWith300LateFiles(t *testing.T) {
	e := newLateEnv(t)
	for i := 1; i <= 300; i++ {
		if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_blocks (block_start, kind, rows, days, digest, status) VALUES ($1, 'late', 1, '{20260907,20260908}', 'd', 'ok')`,
			e.b.Add(time.Duration(i)*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	cols, _ := loadColdColumns(e.ctx, e.s)
	src, err := e.s.lockedSourceFor(e.ctx, e.st, lateScope{Kind: "blk", Block: e.b}, nil, cols)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(src, "s3('"); n != 1 {
		t.Fatalf("tek s3() kalıbı bekleniyordu: %d", n)
	}
	if len(src) > 200_000 {
		t.Fatalf("birleşim çok uzun: %d bayt", len(src))
	}
}

// ---- deleted block / crash ----

// An approved late row for a day sealed months ago whose block files were deleted (purged): the deleted files are never consulted, the rows are not written twice.
func TestColdTierPurgedOriginalBlockIsNeverReadOrDuplicated(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e0 := newColdEnvMode(t, old.Add(72*time.Hour), "GOVERNANCE")
	e := lateEnv{coldEnv: e0, old: old, day: old.Format("20060102"), b: coldtier.BlockStart(old.Add(time.Minute))}
	e.sealedShortDay(t, 5)
	e.verifyAround(t, e.b)
	// The original block file is really deleted (GOVERNANCE: the lock is bypassed) and the record becomes purged: its rows are in the daily file.
	purgeKey := coldtier.DataKey(e.day, e.b, coldtier.KindBlock)
	removeAllVersions(t, e, purgeKey)
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET purged_at = NOW() WHERE kind = 'blk' AND block_start = $1`, e.b); err != nil {
		t.Fatal(err)
	}
	if ok, _ := e.st.Exists(e.ctx, purgeKey); ok {
		t.Fatal("blok dosyası silinmiş olmalı")
	}
	e.verifyAround(t, e.b) // a purged block is not verified; the day verification is from the daily file
	e.resetBackoff(t)
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 5, "expected_digest": e.dayDigestOf(t, e.day), "note": "restore ithalatı"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 8; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		if _, rows := e.dayBatches(t, e.day); rows == 8 && e.checkStatus(t, e.day) == "ok" {
			break
		}
	}
	if _, rows := e.dayBatches(t, e.day); rows != 8 {
		t.Fatalf("günlük dosyalar toplam %d satır (beklenen 8: yinelenen yok)", rows)
	}
	if rows, uniq := e.coldRowsOfDay(t, e.day); rows != 8 || uniq != 8 || rows != e.hotRows(t, e.old) {
		t.Fatalf("kilitli kopya %d / %d tekil, sıcak %d", rows, uniq, e.hotRows(t, e.old))
	}
	if n, rows := e.completions(t, lateModeAcknowledged); n != 1 || rows != 5 {
		t.Fatalf("kayıt: %d / %d", n, rows)
	}
}

func removeAllVersions(t *testing.T, e lateEnv, key string) {
	t.Helper()
	cl := e.rawClient(t)
	for o := range cl.ListObjects(e.ctx, e.cfg.Bucket, listWithVersions(key)) {
		if o.Err != nil {
			t.Fatal(o.Err)
		}
		if o.Key != key {
			continue
		}
		if err := cl.RemoveObject(e.ctx, e.cfg.Bucket, key, removeBypass(o.VersionID)); err != nil {
			t.Fatal(err)
		}
	}
}

// Crash: file written / manifest written / no PostgreSQL record. On retry a single recorded late file, no duplicate rows, the old manifest invalid (the catalog setup
// does not record it).
func TestColdTierCrashBetweenFileManifestAndRecordIsIdempotent(t *testing.T) {
	ran := 0
	for _, stage := range []string{"after-file", "after-manifest", "before-commit"} {
		stage := stage
		t.Run(stage, func(t *testing.T) {
			e := newLateEnv(t)
			ran++
			e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
			e.setNow(e.old.Add(3 * time.Hour))
			e.tick(t)
			e.verifyAround(t, e.b)
			e.lateTestRows(t, 5, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
			e.setNow(e.old.Add(72 * time.Hour))
			e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
			st, _ := coldtier.Open(e.cfg)
			ex, _ := newColdExporter(e.ctx, e.s, e.cfg, st)
			crashed := false
			lateTestHook = func(s string) error {
				if s == stage && !crashed {
					crashed = true
					return errors.New("injected crash")
				}
				return nil
			}
			t.Cleanup(func() { lateTestHook = nil })
			if _, err := ex.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute)); err == nil {
				t.Fatal("çökme bildirilmeli")
			}
			if n, _ := e.completions(t, ""); n != 0 {
				t.Fatalf("yarım yazım kayıt bırakmamalı: %d", n)
			}
			// Retry (a new runner): the slot is abandoned, a new key is used.
			lateTestHook = nil
			res, err := ex.healBlock(e.ctx, lateScope{Kind: "blk", Block: e.b}, lateModeAuto, 0, "system", 0, time.Now().Add(time.Minute))
			if err != nil || res.Written != 5 {
				t.Fatalf("yeniden deneme: %+v %v", res, err)
			}
			var reg int64
			var lateBlocks int
			if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*), coalesce(sum(rows), 0) FROM cold_blocks WHERE kind = 'late'`).Scan(&lateBlocks, &reg); err != nil || lateBlocks != 1 || reg != 5 {
				t.Fatalf("kayıtlı geç dosya: %d dosya %d satır", lateBlocks, reg)
			}
			var abandoned int
			_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_slots WHERE state = 'abandoned'`).Scan(&abandoned)
			if abandoned != 1 {
				t.Fatalf("terk edilen yuva: %d", abandoned)
			}
			// The sum of the LATEST versions of all late manifests in the store: the row count the catalog setup will see.
			keys, err := e.st.List(e.ctx, "manifests/v1/", 0)
			if err != nil {
				t.Fatal(err)
			}
			var sum uint64
			for _, k := range keys {
				kind, _, ok := parseBlockManifestKey(k)
				if !ok || kind != "late" {
					continue
				}
				var m coldtier.Manifest
				if found, err := e.st.GetJSON(e.ctx, k, &m); err != nil || !found {
					t.Fatalf("manifest: %v %v", found, err)
				}
				sum += m.Rows
			}
			if sum != 5 {
				t.Fatalf("katalog kurulumunun göreceği geç satır %d (beklenen 5: eski manifest geçersiz olmalı)", sum)
			}
			// The day is complete: unique rows = hot.
			for i := 0; i < 5; i++ {
				e.verifyAround(t, e.b)
				e.tick(t)
				if n, _ := e.dayBatches(t, e.day); n >= 1 {
					break
				}
			}
			if rows, uniq := e.coldRowsOfDay(t, e.day); rows != 7 || uniq != 7 {
				t.Fatalf("gün: %d / %d tekil", rows, uniq)
			}
		})
	}
	// If all the subtests were skipped (no service) the parent test counts as skipped, NOT PASS; under QUBESIGHT_REQUIRE_WORM_TESTS=1 the subtests already fail.
	if ran == 0 {
		t.Skip("no subtest ran: the WORM services were not available (NOT RUN)")
	}
}

// A "writing" slot left from a dead runner is cleaned up and its manifest invalidated (even if there is no retry).
func TestColdTierReapsStaleSlotsAndVoidsTheirManifests(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	st, _ := coldtier.Open(e.cfg)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, st)
	off, err := ex.reserveLateSlot(e.ctx, e.b, coldtier.KindLate)
	if err != nil {
		t.Fatal(err)
	}
	lb := e.b.Add(time.Duration(off) * time.Millisecond)
	m := coldtier.Manifest{Version: 1, Kind: "late", BlockStart: lb, BlockEnd: lb.Add(coldtier.BlockDur), Rows: 99, Days: []string{e.day}, Digest: "x"}
	if err := e.st.PutJSON(e.ctx, coldtier.ManifestKey(lb, "late"), m); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_late_slots SET reserved_at = NOW() - interval '2 hours' WHERE state = 'writing'`); err != nil {
		t.Fatal(err)
	}
	if err := ex.reapLateSlots(e.ctx); err != nil {
		t.Fatal(err)
	}
	var got coldtier.Manifest
	if ok, err := e.st.GetJSON(e.ctx, coldtier.ManifestKey(lb, "late"), &got); err != nil || !ok || got.Rows != 0 || got.Digest != "abandoned" {
		t.Fatalf("manifest geçersiz kılınmalı: %+v %v %v", got, ok, err)
	}
}

// ---- test helpers ----

func readMigration(t *testing.T, name string) string {
	t.Helper()
	raw, err := postgresmigrations.MigrationFS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (e coldEnv) rawClient(t *testing.T) *minio.Client {
	t.Helper()
	cl, err := minio.New(e.cfg.Endpoint, &minio.Options{Creds: credentials.NewStaticV4(e.cfg.AccessKey, e.cfg.SecretKey, ""), Region: e.cfg.Region})
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

func listWithVersions(key string) minio.ListObjectsOptions {
	return minio.ListObjectsOptions{Prefix: key, WithVersions: true}
}

func removeBypass(version string) minio.RemoveObjectOptions {
	return minio.RemoveObjectOptions{VersionID: version, GovernanceBypass: true}
}

// ---- HotDropAllowed: a short / unverified day is never dropped ----

// A short sealed day (rows not in the locked copy) PREVENTS dropping from the hot tier: first as unverified (not verified since the partition's last modification),
// then as an open violation; it allows only after approved completion + verification.
func TestColdTierShortDayBlocksHotDrop(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	part := e.old.Format("200601")
	e.sealedShortDay(t, 4)
	// Setup: the drop passes for a 3-row day (no late rows yet): there are 7 rows in the hot table but 4 were added later -> must be blocked immediately.
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); ok || why == "" {
		t.Fatalf("doğrulanmamış (bayat) gün düşürmeyi engellemeli: %v %q", ok, why)
	}
	// Verification finds the violation: an open violation.
	e.verifyAround(t, e.b)
	if e.checkStatus(t, e.day) != "violation" {
		t.Fatal("ihlal bekleniyordu")
	}
	ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part)
	if ok || !strings.Contains(why, "ihlalli") {
		t.Fatalf("ihlalli gün düşürmeyi engellemeli: %v %q", ok, why)
	}
	// The status screen shows the block too.
	if hi := e.s.hotInfo(e.ctx, e.cfg); hi.Blocked == "" && hi.NextDrop != "" {
		t.Fatalf("hotInfo engeli göstermeli: %+v", hi)
	}
	// Approved completion -> verification -> allowed.
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": 4, "expected_digest": e.dayDigestOf(t, e.day), "note": "tamamla"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 8; i++ {
		e.tick(t)
		e.verifyAround(t, e.b)
		if _, rows := e.dayBatches(t, e.day); rows == 7 && e.checkStatus(t, e.day) == "ok" {
			break
		}
	}
	e.verifyAround(t, e.b)
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); !ok {
		t.Fatalf("tamamlanıp doğrulanan gün düşürülebilmeli: %s", why)
	}
}

// If a new part (a late row) later arrives in the partition the previous "ok" verification counts as stale: the drop is blocked until the day is re-verified.
func TestColdTierHotDropWaitsForReverificationAfterNewPart(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	part := e.old.Format("200601")
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	// The verification's start is rounded to the second and a part in the same second counts as "stale" (the safe direction): on a fast machine the whole setup can fit in the same second.
	time.Sleep(1100 * time.Millisecond)
	e.sealDay(t)
	e.verifyAround(t, e.b)
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); !ok {
		t.Fatalf("taze doğrulanmış ay düşürülebilmeli: %s", why)
	}
	// Another row (the same partition, a new part): modification_time advances.
	time.Sleep(1100 * time.Millisecond)
	e.lateTestRows(t, 1, e.old.Add(5*time.Hour), e.old.Add(3*time.Minute), "X")
	ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part)
	if ok {
		t.Fatalf("yeni parçadan sonra doğrulanmamış gün düşürmeyi engellemeli: %q", why)
	}
}

// While the last block's late file (block_start = block start + N ms) is not yet verified the drop is blocked (the old code cut the range at the block start).
func TestColdTierLateBlockOfLastBlockBlocksHotDropUntilVerified(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	part := e.old.Format("200601")
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 3, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.tick(t) // within the window: the late file is written (unverified, unmerged)
	var pending int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE kind = 'late' AND status = 'pending' AND rows > 0`).Scan(&pending)
	if pending != 1 {
		t.Fatalf("geç dosya bekleniyordu: %d", pending)
	}
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); ok {
		t.Fatalf("doğrulanmamış geç dosya düşürmeyi engellemeli: %q", why)
	}
	for i := 0; i < 4; i++ {
		e.verifyAround(t, e.b)
		e.tick(t)
	}
	e.verifyAround(t, e.b)
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); !ok {
		t.Fatalf("doğrulanıp birleşen geç dosya düşürmeyi engellememeli: %s", why)
	}
}

// If a row of a NEW event day appears later in an empty/merged block (that day has no day-check record) the drop is blocked, the day is put in the verification queue and appears as an open violation
// (completable); after approval the day enters the locked copy.
func TestColdTierNewEventDayAppearingLateBlocksDropAndIsCompletable(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	part := e.old.Format("200601")
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.sealDay(t)
	e.verifyAround(t, e.b)
	dayC := e.old.AddDate(0, 0, 1)
	keyC := dayC.Format("20060102")
	e.lateTestRows(t, 2, dayC, e.old.Add(2*time.Minute), "NEWDAY") // the same block range, a never-seen event day
	ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part)
	if ok || !strings.Contains(why, "kilitli kayıt yok") {
		t.Fatalf("kayıtsız olay günü düşürmeyi engellemeli: %v %q", ok, why)
	}
	var st string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT status FROM cold_day_checks WHERE day = $1`, keyC).Scan(&st); err != nil || st != "pending" {
		t.Fatalf("gün doğrulama sırasına alınmalı: %q %v", st, err)
	}
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{})
	if err != nil || run.Violations < 1 {
		t.Fatalf("doğrulama: %+v %v", run, err)
	}
	vs := e.openViolations(t)
	var dv *ColdViolation
	for i := range vs {
		if vs[i].Kind == "day" && vs[i].BlockStart.Format("20060102") == keyC {
			dv = &vs[i]
		}
	}
	if dv == nil || dv.Extra != 2 || !dv.Completable {
		t.Fatalf("yeni gün ihlali: %+v", vs)
	}
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": keyC, "expected_rows": 2, "expected_digest": e.dayDigestOf(t, keyC), "note": "yeni gün satırları"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 10; i++ {
		e.tick(t)
		_, _ = e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{})
		if n, rows := e.dayBatches(t, keyC); n >= 1 && rows == 2 && e.checkStatus(t, keyC) == "ok" {
			break
		}
	}
	if n, rows := e.dayBatches(t, keyC); n != 1 || rows != 2 || e.checkStatus(t, keyC) != "ok" {
		t.Fatalf("yeni gün tamamlanmalı: %d dosya %d satır durum %s", n, rows, e.checkStatus(t, keyC))
	}
}

// ---- rebuild of dashboard summaries ----

// A large day with no late row or earlier sealed day (even if split into several daily files) does NOT queue a summary rebuild.
func TestColdTierRollupRebuildNotQueuedForPlainLargeDay(t *testing.T) {
	oldChunk := coldMergeMaxRows
	coldMergeMaxRows = 2
	t.Cleanup(func() { coldMergeMaxRows = oldChunk })
	e := newLateEnv(t)
	if err := e.gm.Repo.Conn.Exec(e.ctx, dashRepairQueueDDL); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		ts := e.old.Add(time.Duration(i*10) * time.Minute)
		e.lateTestRows(t, 1, ts, ts.Add(time.Minute), fmt.Sprintf("P%d", i))
	}
	e.setNow(e.old.Add(72 * time.Hour))
	for i := 0; i < 6; i++ {
		e.tick(t)
		e.verifyAround(t, e.b.Add(time.Hour))
	}
	n, rows := e.dayBatches(t, e.day)
	if n < 2 || rows != 5 {
		t.Fatalf("büyük gün birkaç dosyaya bölünmeli: %d dosya %d satır", n, rows)
	}
	var queued uint64
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT count() FROM dash_repair_queue WHERE reason = 'cold_late_batch'`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("özet yeniden kurma kuyruğa yazılmamalı: %d %v", queued, err)
	}
	// If a new normal block arrives while the day is already sealed (a new sequence) it is queued.
	// A normal new block: the same event day, received_at AFTER the previous transfer boundary (not a late row).
	e.lateTestRows(t, 1, e.old.Add(6*time.Hour), e.old.Add(73*time.Hour), "NEWSERIES")
	e.setNow(e.old.Add(100 * time.Hour))
	for i := 0; i < 6; i++ {
		e.tick(t)
		e.verifyAround(t, coldtier.BlockStart(e.old.Add(73*time.Hour)))
	}
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT count() FROM dash_repair_queue WHERE reason = 'cold_late_batch'`).Scan(&queued); err != nil || queued == 0 {
		t.Fatalf("daha önce mühürlenmiş güne eklenen dizi kuyruğa yazılmalı: %d %v", queued, err)
	}
}

// The queue key is the day in ClickHouse's SERVER time zone (toDate(toDateTime(...)) uses the server zone; all the server days that the UTC day covers are queued). The CI server is UTC:
// in that case a single day, the UTC day, is queued. (The session time zone cannot be changed with the driver; a different zone is the definition of the expression.)
func TestColdTierRollupQueueUsesServerTimezoneDays(t *testing.T) {
	e := newLateEnv(t)
	if err := e.gm.Repo.Conn.Exec(e.ctx, dashRepairQueueDDL); err != nil {
		t.Fatal(err)
	}
	e.s.enqueueDashRepair(e.ctx, e.day, "tz_test")
	rows, err := e.gm.Repo.Conn.Query(e.ctx, `SELECT toString(day) FROM dash_repair_queue WHERE reason = 'tz_test' ORDER BY day`)
	if err != nil {
		t.Fatal(err)
	}
	var days []string
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		days = append(days, d)
	}
	rows.Close()
	if len(days) != 1 || days[0] != e.old.Format("2006-01-02") {
		t.Fatalf("UTC sunucuda UTC gün yazılmalı: %v", days)
	}
}

// ---- cluster boundary ----

// When a cluster definition exists clusterAllReplicas is tried; if a replica is unreachable/authentication fails only this node is read and the scope text says so (no silent swallowing).
func TestColdTierInsertFloorFallsBackToThisNodeAndSaysSo(t *testing.T) {
	gm, _ := testGM(t)
	t.Setenv("QUBESIGHT_CH_CLUSTER", "default")
	procSrcCache.Delete(gm)
	t.Cleanup(func() { procSrcCache.Delete(gm) })
	_, _, scope := gm.insertFloor(context.Background())
	if !strings.Contains(scope, "this node only") && !strings.Contains(scope, " of cluster default") {
		t.Fatalf("kapsam metni: %q", scope)
	}
	t.Setenv("QUBESIGHT_CH_CLUSTER", "no-such-cluster")
	procSrcCache.Delete(gm)
	if _, _, scope := gm.insertFloor(context.Background()); scope != "this node only" {
		t.Fatalf("kümesiz kapsam: %q", scope)
	}
}

// ---- s3() and a deleted key (runtime question 1) ----

// How does ClickHouse s3() read a key absent from the locked store (deleted/lock expired) as a single key and in the {a,b} form? The behaviour is recorded; the product code never consults deleted
// files (PurgedOriginalBlock test), this test documents why that is mandatory.
func TestColdS3MissingKeyBehaviourIsRecorded(t *testing.T) {
	e := newLateEnv(t)
	st := e.st
	probe := func(key string) string {
		var n uint64
		q := fmt.Sprintf("SELECT count() FROM %s", s3FuncFor(st, key, "x UInt8"))
		if err := e.gm.Repo.Conn.QueryRow(e.ctx, q).Scan(&n); err != nil {
			return "error: " + trunc(err.Error(), 160)
		}
		return fmt.Sprintf("count=%d", n)
	}
	key := "probes/v1/s3-missing-" + uuid.NewString()[:8] + ".parquet"
	if err := e.gm.Repo.Conn.Exec(e.ctx, "INSERT INTO FUNCTION "+s3FuncFor(st, key, "x UInt8")+" SELECT 1 SETTINGS s3_truncate_on_insert = 1"); err != nil {
		t.Fatal(err)
	}
	gone := "probes/v1/s3-missing-gone-" + uuid.NewString()[:8] + ".parquet"
	single := probe(gone)
	pair := probe(coldtier.BraceKeys("", []string{key[:len(key)-len(".parquet")], gone[:len(gone)-len(".parquet")]}, ".parquet"))
	star := probe("probes/v1/s3-nomatch-*/none.parquet")
	t.Logf("s3() tek eksik anahtar: %s", single)
	t.Logf("s3() {var,yok}: %s", pair)
	t.Logf("s3() eşleşmeyen glob: %s", star)
	// To catch changes between versions: a missing single key errors (does not return empty); the {present,absent} form errors or reads only the present one - in either case, because the product does
	// not consult a deleted key, correctness is not affected, but it must be known that neither produces "silently missing rows".
	if !strings.HasPrefix(single, "error") && single != "count=0" {
		t.Fatalf("beklenmeyen tek anahtar davranışı: %s", single)
	}
	if !strings.HasPrefix(pair, "error") && pair != "count=1" {
		t.Fatalf("beklenmeyen {a,b} davranışı: %s", pair)
	}
}

// Catalog completion on return from disaster: the late-row record objects in the locked store are written back to PostgreSQL; the persistent record is not lost with the backup.
func TestColdCatalogCatchUpRestoresLateRecords(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	e.verifyAround(t, e.b)
	e.lateTestRows(t, 3, e.old.Add(time.Hour), e.old.Add(2*time.Minute), "B")
	e.setNow(e.old.Add(72 * time.Hour))
	e.setExportedAt(t, "blk", e.b, e.s.now().Add(-time.Hour))
	e.tick(t)
	if n, rows := e.completions(t, lateModeAuto); n != 1 || rows != 3 {
		t.Fatalf("kayıt: %d / %d", n, rows)
	}
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_late_completions`); err != nil {
		t.Fatal(err)
	}
	rep, err := e.s.CatalogCatchUp(e.ctx)
	if err != nil || rep.LateRecords != 1 {
		t.Fatalf("katalog: %+v %v", rep, err)
	}
	recs, err := e.s.lateRecords(e.ctx, "", nil, 10)
	if err != nil || len(recs) != 1 || recs[0].Rows != 3 || recs[0].Mode != lateModeAuto || recs[0].LockedBy != "system" || !recs[0].Sealed {
		t.Fatalf("geri yazılan kayıt: %+v %v", recs, err)
	}
	if rep2, err := e.s.CatalogCatchUp(e.ctx); err != nil || rep2.LateRecords != 0 {
		t.Fatalf("ikinci çalıştırma yinelenmemeli: %+v %v", rep2, err)
	}
}
