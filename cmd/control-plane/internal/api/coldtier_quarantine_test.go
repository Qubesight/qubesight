// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"

	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/lifecycle"
)

// Tests of the locked quarantine and the third review's (coldtier-review3.md) fixes F1..F12; all run with a real PostgreSQL + ClickHouse + MinIO with Object Lock
// (non-skippable gate: QUBESIGHT_REQUIRE_WORM_TESTS=1). Principle -> test:
//   F1 rows are not lost (locked quarantine, restore does not load, download administrator only + audit, drop archive-or-quarantine): Quarantine{RowsAreKept,Restore,Download,HotDrop}*
//   F2 content enters the digest, expected_digest mandatory: QuarantineExpectedDigest*, QuarantineContentSwap*, TupleDigestCoversContent
//   F3 empty block, set shrinks/partition drops, supersede, totals, accept/complete mutual exclusion: Quarantine{EmptyBlock,SetShrinks,Supersede,Totals,Exclusive}*
//   F4 if it cannot be written to the locked store the decision is not valid: QuarantineWormFailure*
//   F6/F7/F8/F9/F10/F11/F12: DayScopedHeal*, VerifyBlockStaged*, Slice*, VoidKeepsPending*, HealErrorOfMerged*, ExceptionListIsExact*
//   rolling upgrade and the last check before dropping: VersionGate*, PreDrop*

func (e lateEnv) dayViolation(t *testing.T) ColdViolation {
	t.Helper()
	for _, v := range e.openViolations(t) {
		if v.Kind == "day" {
			return v
		}
	}
	t.Fatalf("açık gün ihlali yok: %+v", e.openViolations(t))
	return ColdViolation{}
}

func (e lateEnv) acceptBody(v ColdViolation, note string) map[string]any {
	return map[string]any{"day": e.day, "expected_rows": v.Extra, "expected_digest": v.Digest, "note": note, "confirm": true}
}

// forgedAccepted: two fake rows outside the window + the administrator's decision (pending).
func (e lateEnv) forgedAccepted(t *testing.T) ColdViolation {
	t.Helper()
	e.outOfWindowForged(t)
	v := e.dayViolation(t)
	if rec := e.accept(auth.RoleAdmin, e.acceptBody(v, "test satırları")); rec.Code != http.StatusCreated {
		t.Fatalf("karar: %d %s", rec.Code, rec.Body.String())
	}
	return v
}

// forgedSealed: the state where the decision was made and the quarantine locked, the day sealed and verified.
func (e lateEnv) forgedSealed(t *testing.T) ColdViolation {
	t.Helper()
	v := e.forgedAccepted(t)
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 1); got != exStateSealed {
		t.Fatalf("karar mühürlü olmalı: %s", got)
	}
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "ok" {
		t.Fatalf("gün ok olmalı: %s", got)
	}
	return v
}

func (e coldEnv) hotUsers(t *testing.T, user string) int64 {
	t.Helper()
	var n uint64
	if err := e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT count() FROM global_db_activity_logs WHERE db_user = ?`, user).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return int64(n)
}

func (e coldEnv) idsOf(t *testing.T, user string) []string {
	t.Helper()
	rows, err := e.gm.Repo.Conn.Query(e.ctx, `SELECT toString(log_id) FROM global_db_activity_logs WHERE db_user = ? ORDER BY 1`, user)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func (e coldEnv) quarantineIDs(t *testing.T, id int64) []string {
	t.Helper()
	xs, err := e.s.lateExceptions(e.ctx, "id = $1", []any{id}, 1, false)
	if err != nil || len(xs) != 1 {
		t.Fatalf("karar #%d: %v", id, err)
	}
	cols, _ := loadColdColumns(e.ctx, e.s)
	var keys []string
	for _, f := range xs[0].Files {
		keys = append(keys, f.Key)
	}
	rows, err := e.gm.Repo.Conn.Query(e.ctx, fmt.Sprintf("SELECT toString(toUUID(log_id)) FROM %s ORDER BY 1 SETTINGS %s", coldUnionSource(e.st, keys, cols), coldParquetLoose))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

func errBody(rec *httptest.ResponseRecorder) (tr, en string) {
	var b struct {
		Detail   string `json:"detail"`
		DetailEN string `json:"detail_en"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	return b.Detail, b.DetailEN
}

// ---- F1: rows are not lost ----

// Scenario A (the legitimate rows of a split node land on an unsealed day with an old received_at, the administrator says "Seal without N rows") and the real exit: the rows stay in the locked quarantine,
// even if the hot month is dropped (the partition is really dropped) the rows stay in quarantine; the archive record (daily file) does NOT contain them.
func TestColdTierQuarantineRowsAreKeptEvenWhenTheHotMonthIsDropped(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
	forged := e.idsOf(t, "FORGED")
	if len(forged) != 2 {
		t.Fatalf("hazırlık: %v", forged)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("arşiv kaydı yalnız 3 satır taşımalı (sahte satırlar günlük dosyaya girmez): %d dosya %d satır", n, rows)
	}
	month := e.old.Format("200601")
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, month); !okd {
		t.Fatalf("her sıcak satır arşivde ya da mühürlü karantinada: düşürme izinli olmalı: %s", why)
	}
	if err := e.gm.Repo.Conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ID '"+month+"'"); err != nil {
		t.Fatal(err)
	}
	if e.hotUsers(t, "FORGED") != 0 {
		t.Fatal("bölüm düşmeliydi")
	}
	if got := e.quarantineIDs(t, 1); strings.Join(got, ",") != strings.Join(forged, ",") {
		t.Fatalf("satırlar sıcak ay düşünce de karantinada durmalı: %v / %v", got, forged)
	}
	// Verification after the dropped month: the rows are not a violation anywhere (quarantine stays, the archive record is whole).
	e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "ok" && got != "cold_only" {
		t.Fatalf("düşen aydan sonra gün durumu: %s", got)
	}
	if vs := e.openViolations(t); len(vs) != 0 {
		t.Fatalf("açık ihlal kalmamalı: %+v", vs)
	}
}

// Restore (loading back from the archive) does NOT load quarantine by default: only the archive record returns.
func TestColdTierQuarantineIsNotLoadedByRestoreFromArchive(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
	month := e.old.Format("200601")
	if err := e.gm.Repo.Conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ID '"+month+"'"); err != nil {
		t.Fatal(err)
	}
	if e.hotRows(t, e.old) != 0 {
		t.Fatal("hazırlık: bölüm düşmeli")
	}
	rep, err := e.s.RehydrateRange(e.ctx, e.old.Add(-24*time.Hour), e.old.Add(24*time.Hour), nil)
	if err != nil {
		t.Fatalf("geri yükleme: %v %+v", err, rep)
	}
	if got := e.hotUsers(t, "A"); got != 3 {
		t.Fatalf("arşiv kaydı geri gelmeli (3 satır): %d (%+v)", got, rep)
	}
	if got := e.hotUsers(t, "FORGED"); got != 0 {
		t.Fatalf("karantina geri yüklemeyle sıcak tabloya YÜKLENMEMELİ: %d satır döndü", got)
	}
	if got := e.quarantineIDs(t, 1); len(got) != 2 {
		t.Fatalf("karantina yerinde durmalı: %v", got)
	}
}

// Return from disaster: even if the PostgreSQL record is lost the decision comes back from the manifest in the locked store with its OWN id and sealed; quarantine still counts as "known".
func TestColdTierQuarantineSurvivesACatalogRebuild(t *testing.T) {
	e := newLateEnv(t)
	e.forgedSealed(t)
	before, _ := e.s.lateExceptions(e.ctx, "", nil, 10, false)
	if len(before) != 1 {
		t.Fatal("hazırlık")
	}
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_late_exceptions`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CatalogCatchUp(e.ctx); err != nil {
		t.Fatal(err)
	}
	after, _ := e.s.lateExceptions(e.ctx, "", nil, 10, false)
	if len(after) != 1 || after[0].ID != before[0].ID || after[0].State != exStateSealed || after[0].Digest != before[0].Digest || after[0].Rows != 2 || len(after[0].Files) != 1 ||
		after[0].DecidedBy != testActor || after[0].Note == "" || after[0].Scope != "day" || after[0].Day != e.day {
		t.Fatalf("geri yazılan karar: %+v (önce %+v)", after, before)
	}
	// The sequence was advanced: a new decision does not reuse an existing id.
	var next int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT nextval(pg_get_serial_sequence('cold_late_exceptions', 'id'))`).Scan(&next); err != nil || next <= before[0].ID {
		t.Fatalf("sıra ilerletilmeli: %d %v", next, err)
	}
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "ok" {
		t.Fatalf("geri yazılan karar satırları hâlâ bilinen saymalı: %s", got)
	}
}

// Quarantine download is administrator only; every download is written to the audit trail; a pending decision cannot be downloaded.
func TestColdTierQuarantineDownloadIsAdminOnlyAndAudited(t *testing.T) {
	e := newLateEnv(t)
	e.forgedAccepted(t)
	get := func(role auth.Role, id, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/assurance/coldtier/late/exceptions/"+id+"/rows"+query, nil)
		r.SetPathValue("id", id)
		r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: testActor, Role: role}))
		rec := httptest.NewRecorder()
		e.a.handleColdQuarantineDownload(rec, r)
		return rec
	}
	if rec := get(auth.RoleAdmin, "1", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("bekleyen (kilitli olmayan) karantina indirilemez: %d", rec.Code)
	}
	e.resetBackoff(t)
	e.tick(t)
	for _, role := range []auth.Role{auth.RoleAuditor, auth.RoleAnalyst} {
		if rec := get(role, "1", ""); rec.Code != http.StatusForbidden {
			t.Fatalf("%s indiremez: %d", role, rec.Code)
		}
	}
	if len(auditActions(t, e.a, "cold_late_quarantine_downloaded")) != 0 {
		t.Fatal("reddedilen istek denetim olayı üretmemeli (indirme olmadı)")
	}
	rec := get(auth.RoleAdmin, "1", "")
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusOK || len(body) < 8 || string(body[:4]) != "PAR1" || rec.Header().Get("X-Quarantine-Parts") != "1" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "quarantine-1-part1.parquet") {
		t.Fatalf("yönetici indirmesi: %d %d bayt %v", rec.Code, len(body), rec.Header())
	}
	if got := len(auditActions(t, e.a, "cold_late_quarantine_downloaded")); got != 1 {
		t.Fatalf("her indirme denetim izine yazılmalı: %d", got)
	}
	for _, c := range []struct{ id, q string }{{"1", "?part=2"}, {"99", ""}, {"abc", ""}, {"1", "?part=0"}} {
		if rec := get(auth.RoleAdmin, c.id, c.q); rec.Code < 400 {
			t.Fatalf("%s%s reddedilmeli: %d", c.id, c.q, rec.Code)
		}
	}
}

// Dropping a hot month ONLY if every hot row is in the archive or in sealed quarantine: (a) if the quarantine object is hidden/deleted it is not dropped, (b) a row added after the decision blocks the drop even if
// the day check still appears "ok" (even if hot_mod_at is bypassed): row-by-row re-proof.
func TestColdTierHotDropNeedsArchiveOrQuarantineCoverage(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e0 := newColdEnvMode(t, old.Add(72*time.Hour), "GOVERNANCE")
	e := lateEnv{coldEnv: e0, old: old, day: old.Format("20060102"), b: coldtier.BlockStart(old.Add(time.Minute))}
	e.stopMerges(t)
	e.forgedSealed(t)
	m := e.old.Format("200601")
	if err := e.s.preDropCheck(e.ctx, e.cfg, m); err != nil {
		t.Fatalf("hazırlık: %v", err)
	}
	// (b) one more row after the decision; the day check record is shown "ok" and hot_mod_at in the future (bypass).
	e.lateTestRows(t, 1, e.old.Add(2*time.Hour), e.old.Add(3*time.Minute), "LATER")
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_day_checks SET status = 'ok', hot_mod_at = NOW() + interval '1 hour' WHERE day = $1`, e.day); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET status = 'ok', violation = NULL`); err != nil {
		t.Fatal(err)
	}
	if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, m); !okd {
		t.Fatal("hazırlık: gün denetimi atlatıldı, ucuz denetim geçmeli")
	}
	err := e.s.preDropCheck(e.ctx, e.cfg, m)
	if err == nil || !strings.Contains(err.Error(), "ne arşivde ne mühürlü karantinada") {
		t.Fatalf("karardan sonra eklenen satır DROP öncesi satır satır kanıtla yakalanmalı: %v", err)
	}
	if en := coldTextEN(strings.Split(err.Error(), " (")[0]); !strings.Contains(en, "neither in the archive nor in a sealed quarantine") {
		t.Fatalf("neden iki dilde olmalı: %q", en)
	}
	// A failed check is remembered for 10 minutes (so that the per-minute round does not repeat the expensive proof).
	if err := e.s.preDropCheck(e.ctx, e.cfg, m); err == nil || !strings.Contains(err.Error(), "10 dakika sonra") {
		t.Fatalf("başarısız denetim hatırlanmalı: %v", err)
	}
	e.s.dropFailedAt = nil
	// (a) the fake row is deleted, the quarantine file is really deleted (GOVERNANCE: the lock is bypassed): an unreadable quarantine blocks the drop.
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'LATER' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	if err := e.s.preDropCheck(e.ctx, e.cfg, m); err != nil {
		t.Fatalf("fazladan satır gidince düşürme yeniden izinli olmalı: %v", err)
	}
	removeAllVersions(t, e, quarantineFileKey(1, 1))
	err = e.s.preDropCheck(e.ctx, e.cfg, m)
	if err == nil || !strings.Contains(err.Error(), "karantina okunamadı") {
		t.Fatalf("karantina nesnesi yoksa ay düşmemeli: %v", err)
	}
}

// ---- F2: content enters the digest, expected_digest is mandatory ----

func TestColdTierTupleDigestCoversContent(t *testing.T) {
	e := newLateEnv(t)
	id := "11111111-1111-4111-8111-111111111111"
	recv := e.old.Add(time.Minute)
	e.insert(t, id, "syslog", "Oracle", "U", "SELECT 1", e.old, recv)
	cond := "log_id = toUUID('" + id + "')"
	a, err := e.s.unlockedStats(e.ctx, cond, nil, "")
	if err != nil || a.N != 1 {
		t.Fatalf("özet: %+v %v", a, err)
	}
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE log_id = toUUID(?) SETTINGS mutations_sync = 2`, id); err != nil {
		t.Fatal(err)
	}
	e.insert(t, id, "syslog", "Oracle", "U", "SELECT 2", e.old, recv) // the same identity (log_id, received_at), different content
	b, err := e.s.unlockedStats(e.ctx, cond, nil, "")
	if err != nil || b.N != 1 {
		t.Fatalf("özet: %+v %v", b, err)
	}
	if a.tupleDigest == b.tupleDigest {
		t.Fatalf("aynı anahtarlı ama farklı içerikli satır özeti DEĞİŞTİRMELİ: %s", a.String())
	}
}

func TestColdTierExpectedDigestIsMandatoryAndMismatchSaysDigestMismatch(t *testing.T) {
	e := newLateEnv(t)
	e.outOfWindowForged(t)
	v := e.dayViolation(t)
	dayBody := func(m map[string]any) map[string]any { // complete body
		out := map[string]any{"scope": "day", "day": e.day, "expected_rows": v.Extra, "note": "n"}
		for k, val := range m {
			out[k] = val
		}
		return out
	}
	// Missing expected_digest: both handlers 400.
	if rec := e.accept(auth.RoleAdmin, map[string]any{"day": e.day, "expected_rows": v.Extra, "note": "n", "confirm": true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("accept: expected_digest zorunlu: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.complete(auth.RoleAdmin, dayBody(nil)); rec.Code != http.StatusBadRequest {
		t.Fatalf("complete: expected_digest zorunlu: %d %s", rec.Code, rec.Body.String())
	}
	// Wrong digest: 409 and the message says "digest mismatch" (not a row-count mismatch).
	bad := "2:0000000000000001:0000000000000002"
	rec := e.accept(auth.RoleAdmin, map[string]any{"day": e.day, "expected_rows": v.Extra, "expected_digest": bad, "note": "n", "confirm": true})
	tr, en := errBody(rec)
	if rec.Code != http.StatusConflict || !strings.Contains(en, "digest mismatch") || !strings.Contains(tr, "özet uyuşmuyor") || strings.Contains(en, "row count") {
		t.Fatalf("accept özet uyuşmazlığı: %d tr=%q en=%q", rec.Code, tr, en)
	}
	rec = e.complete(auth.RoleAdmin, dayBody(map[string]any{"expected_digest": bad}))
	tr, en = errBody(rec)
	if rec.Code != http.StatusConflict || !strings.Contains(en, "digest mismatch") || !strings.Contains(tr, "özet uyuşmuyor") {
		t.Fatalf("complete özet uyuşmazlığı: %d tr=%q en=%q", rec.Code, tr, en)
	}
	// Correct digest but wrong count: a separate message.
	rec = e.accept(auth.RoleAdmin, map[string]any{"day": e.day, "expected_rows": v.Extra + 1, "expected_digest": v.Digest, "note": "n", "confirm": true})
	tr, en = errBody(rec)
	if rec.Code != http.StatusConflict || !strings.Contains(en, "row count mismatch") || !strings.Contains(tr, "satır sayısı uyuşmuyor") {
		t.Fatalf("satır sayısı uyuşmazlığı: %d tr=%q en=%q", rec.Code, tr, en)
	}
	if e.exceptionCount(t) != 0 {
		t.Fatal("reddedilen istekler karar bırakmamalı")
	}
}

// swapForged rewrites the fake rows with the same identity (log_id, received_at) but DIFFERENT content (delete + reinsert).
func (e lateEnv) swapForged(t *testing.T) {
	t.Helper()
	type r struct {
		id      string
		ts, rcv time.Time
	}
	rows, err := e.gm.Repo.Conn.Query(e.ctx, `SELECT toString(log_id), sql_timestamp, received_at FROM global_db_activity_logs WHERE db_user = 'FORGED' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	var list []r
	for rows.Next() {
		var x r
		if err := rows.Scan(&x.id, &x.ts, &x.rcv); err != nil {
			t.Fatal(err)
		}
		list = append(list, x)
	}
	rows.Close()
	if len(list) != 2 {
		t.Fatalf("takas hazırlığı: %d satır", len(list))
	}
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'FORGED' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		e.insert(t, x.id, "syslog", "Oracle", "FORGED", "SELECT SWAPPED CONTENT", x.ts, x.rcv)
	}
}

// If between the decision and the sealing the rows are replaced with the same keys but other content the decision is REFUSED: nothing is put into quarantine, the day is not sealed, the month is not dropped.
func TestColdTierQuarantineContentSwapWithSameKeysIsRefused(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedAccepted(t)
	e.swapForged(t)
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 1); got != exStateRefused {
		t.Fatalf("içeriği değişmiş küme için karar reddedilmeli: %s", got)
	}
	var tr, en string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT last_error, last_error_en FROM cold_late_exceptions WHERE id = 1`).Scan(&tr, &en)
	if !strings.Contains(en, "row set changed after the decision") || !strings.Contains(tr, "satır kümesi karardan sonra değişti") {
		t.Fatalf("ret nedeni iki dilde: %q / %q", tr, en)
	}
	if ok, _ := e.st.Exists(e.ctx, quarantineManifestKey(1)); ok {
		t.Fatal("reddedilen karar için kilitli depoya hiçbir şey yazılmamalı")
	}
	if n, _ := e.dayBatches(t, e.day); n != 0 {
		t.Fatal("gün mühürlenmemeli")
	}
	if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, e.old.Format("200601")); okd {
		t.Fatal("ay düşmemeli")
	}
	if len(auditActions(t, e.a, "cold_late_quarantine_refused")) != 1 {
		t.Fatal("ret denetim izine yazılmalı")
	}
	if tot := e.s.exceptionTotals(e.ctx); tot.ActiveRows != 0 || tot.InvalidCount != 1 {
		t.Fatalf("toplamlar: %+v", tot)
	}
}

// For the same: the "Complete the archive with N rows" approval: since the content swap is not the same as the approved set it is REJECTED, nothing is locked.
func TestColdTierAckContentSwapWithSameKeysIsRefused(t *testing.T) {
	e := newLateEnv(t)
	e.outOfWindowForged(t)
	v := e.dayViolation(t)
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": v.Extra, "expected_digest": v.Digest, "note": "onay"}); rec.Code != http.StatusAccepted {
		t.Fatalf("onay: %d %s", rec.Code, rec.Body.String())
	}
	e.swapForged(t)
	e.resetBackoff(t)
	_ = e.s.tick(e.ctx, e.cfg)
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("içeriği değişen satırlar kilitlenmemeli: %d kayıt", n)
	}
	var st, en string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT status, error_en FROM cold_late_acks ORDER BY id DESC LIMIT 1`).Scan(&st, &en)
	if st != "failed" || !strings.Contains(en, "not the approved one") {
		t.Fatalf("onay başarısız olmalı: %s %q", st, en)
	}
}

// ---- F4: if it cannot be written to the locked store the decision is not valid ----

func TestColdTierQuarantineWormFailureMeansTheDecisionIsNotHonoured(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedAccepted(t)
	e.resetBackoff(t)
	notHonoured := func(when string) {
		t.Helper()
		if got := e.exceptionState(t, 1); got != exStatePending {
			t.Fatalf("%s: karar bekleyen kalmalı: %s", when, got)
		}
		if n, _ := e.dayBatches(t, e.day); n != 0 {
			t.Fatalf("%s: gün mühürlenmemeli", when)
		}
		if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, e.old.Format("200601")); okd {
			t.Fatalf("%s: ay düşmemeli", when)
		}
		if got := e.checkStatus(t, e.day); got != "violation" {
			t.Fatalf("%s: ihlal açık kalmalı: %s", when, got)
		}
		st, _ := e.s.Status(e.ctx)
		if st.Late.PendingExceptions != 1 || st.Late.ExceptionRows != 0 || st.Late.PendingExceptionRows != 2 {
			t.Fatalf("%s: durum bekleyen kararı göstermeli, geçerli satır 0: %+v", when, st.Late)
		}
	}
	// 1) the record (manifest) cannot be written to the locked store.
	lateTestHook = func(stage string) error {
		if stage == "quarantine-manifest" {
			return errors.New("object store is down")
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	if err := e.s.tick(e.ctx, e.cfg); err == nil {
		t.Fatal("tur hatası bildirilmeli")
	}
	notHonoured("manifest yazılamadı")
	var tr, en string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT last_error, last_error_en FROM cold_late_exceptions WHERE id = 1`).Scan(&tr, &en)
	if !strings.Contains(en, "could not be quarantined") || !strings.Contains(tr, "karantinaya alınamadı") {
		t.Fatalf("hata iki dilde kayda yazılmalı: %q / %q", tr, en)
	}
	// 2) the lock cannot be extended (the file and manifest were written but the long lock could not be set): the decision is still not valid.
	lateTestHook = func(stage string) error {
		if stage == "quarantine-lock" {
			return errors.New("lock refused")
		}
		return nil
	}
	e.resetBackoff(t)
	if err := e.s.tick(e.ctx, e.cfg); err == nil {
		t.Fatal("tur hatası bildirilmeli")
	}
	notHonoured("kilit uzatılamadı")
	// 3) the store is really unreachable (a dead port): nothing can be written, the decision waits.
	lateTestHook = nil
	dead := e.cfg
	dead.Endpoint = "127.0.0.1:1"
	stDead, err := coldtier.Open(dead)
	if err != nil {
		t.Fatal(err)
	}
	exDead, err := newColdExporter(e.ctx, e.s, dead, stDead)
	if err != nil {
		t.Fatal(err)
	}
	e.resetBackoff(t) // a failed attempt is backed off for 10 minutes (M2): this step skips the backoff and tries the dead store
	if err := exDead.sealPendingExceptions(e.ctx); err == nil {
		t.Fatal("erişilemeyen depoda mühürleme başarısız olmalı")
	}
	notHonoured("depo erişilemez")
	// 4) when the store comes back the half-finished operation is completed where it left off (the manifest was already written): the decision becomes valid, the day is sealed.
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 1); got != exStateSealed {
		t.Fatalf("depo dönünce karar mühürlenmeli: %s", got)
	}
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 3 {
		t.Fatalf("gün mühürlenmeli: %d dosya %d satır", n, rows)
	}
	if n, _ := e.quarantineContent(t, 1); n != 2 {
		t.Fatalf("karantina: %d satır", n)
	}
}

// ---- F3 ----

// (a) rows added later into the range of a block transferred empty + (scenario B) a day with no locked file at all: a single decision closes both the block violation and the day violation; the rows stay in quarantine.
func TestColdTierQuarantineClearsTheEmptyBlockViolationAndTheDayWithoutLockedFiles(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.lateTestRows(t, 2, e.old.Add(30*time.Minute), e.old.Add(31*time.Minute), "A2")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	emptyBlock := coldtier.BlockStart(e.old.Add(15 * time.Minute))
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, false); err != nil {
		t.Fatal(err)
	}
	// Rows of an event day (two days before) that has NO locked file at all are added to the empty block.
	otherDay := e.old.Add(-48 * time.Hour)
	otherKey := otherDay.Format("20060102")
	e.lateTestRows(t, 2, otherDay, emptyBlock.Add(3*time.Minute), "NODAY")
	time.Sleep(1100 * time.Millisecond)
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, true); err != nil {
		t.Fatal(err)
	}
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	ex.recordDayViolation(e.ctx, otherKey)
	bv := e.blockDigest(t, "blk", emptyBlock)
	if e.checkStatus(t, otherKey) != "violation" {
		t.Fatalf("kilitli dosyası olmayan gün ihlalli olmalı: %s", e.checkStatus(t, otherKey))
	}
	if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, otherDay.Format("200601")); okd {
		t.Fatal("boş blok ihlali ayı bloke etmeli")
	}
	// A single decision (block scope): both the empty block's and the day's violation close.
	rec := e.accept(auth.RoleAdmin, map[string]any{"scope": "block", "block_start": emptyBlock.Format(time.RFC3339), "kind": "blk", "expected_rows": 2, "expected_digest": bv, "note": "boş blok", "confirm": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("blok kararı: %d %s", rec.Code, rec.Body.String())
	}
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 1); got != exStateSealed {
		t.Fatalf("karar mühürlenmeli: %s", got)
	}
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, true); err != nil {
		t.Fatal(err)
	}
	ex.recordDayViolation(e.ctx, otherKey)
	if _, st := e.blockRows(t, coldtier.KindBlock, emptyBlock); st != "ok" {
		t.Fatalf("boş bloğun ihlali karantinayla kapanmalı: %s", st)
	}
	if got := e.checkStatus(t, otherKey); got != "ok" {
		t.Fatalf("hiç kilitli dosyası olmayan günün satırları da karantinada: gün ok olmalı: %s", got)
	}
	if got := e.quarantineIDs(t, 1); len(got) != 2 {
		t.Fatalf("satırlar karantinada: %v", got)
	}
	if e.hotUsers(t, "NODAY") != 2 {
		t.Fatal("satırlar sıcak tabloda durmalı (silinmemeli)")
	}
	var detail string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT detail FROM cold_day_checks WHERE day = $1`, otherKey).Scan(&detail)
	if !strings.Contains(detail, "karantinada") || !strings.Contains(coldTextEN(detail), "locked quarantine") {
		t.Fatalf("günün kaydı karantinayı iki dilde söylemeli: %q / %q", detail, coldTextEN(detail))
	}
}

// (b) after a sealed decision the set shrinks (a row is deleted / a merge eliminates it): no violation, the drop is allowed; the quarantine stays in the record.
func TestColdTierQuarantineSetShrinksWithoutReopeningTheViolation(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
	ids := e.idsOf(t, "FORGED")
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE log_id = toUUID(?) SETTINGS mutations_sync = 2`, ids[0]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if got := e.checkStatus(t, e.day); got != "ok" {
		t.Fatalf("küçülen küme ihlal açmamalı: %s", got)
	}
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, e.old.Format("200601")); !okd {
		t.Fatalf("küçülen küme düşürmeyi engellememeli: %s", why)
	}
	if got := e.quarantineIDs(t, 1); len(got) != 2 {
		t.Fatalf("karantina kayıtta kalmalı: %v", got)
	}
}

// (d) "complete" and "take into the archive" cannot wait together for the same day (409).
func TestColdTierAcceptAndCompleteAreMutuallyExclusiveForTheSameDay(t *testing.T) {
	// complete is pending first -> accept 409
	e := newLateEnv(t)
	e.outOfWindowForged(t)
	v := e.dayViolation(t)
	if rec := e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": v.Extra, "expected_digest": v.Digest, "note": "tamamla"}); rec.Code != http.StatusAccepted {
		t.Fatalf("tamamla: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.accept(auth.RoleAdmin, e.acceptBody(v, "kabul")); rec.Code != http.StatusConflict {
		t.Fatalf("bekleyen tamamla varken kabul 409 olmalı: %d %s", rec.Code, rec.Body.String())
	}
	// accept is pending first -> complete 409
	e2 := newLateEnv(t)
	v2 := e2.forgedAccepted(t)
	rec := e2.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e2.day, "expected_rows": v2.Extra, "expected_digest": v2.Digest, "note": "tamamla"})
	tr, en := errBody(rec)
	if rec.Code != http.StatusConflict || !strings.Contains(en, "cannot be pending together") || tr == "" {
		t.Fatalf("bekleyen kabul varken tamamla 409 olmalı: %d tr=%q en=%q", rec.Code, tr, en)
	}
	// after the decision is sealed complete is free for new rows (the decision covers only its own set).
	e2.resetBackoff(t)
	e2.tick(t)
	e2.lateTestRows(t, 1, e2.old.Add(3*time.Hour), e2.old.Add(3*time.Minute), "MORE")
	time.Sleep(1100 * time.Millisecond)
	e2.verifyAround(t, e2.b)
	v3 := e2.dayViolation(t)
	if v3.Extra != 1 {
		t.Fatalf("yalnız fark ihlal olmalı: %+v", v3)
	}
	if rec := e2.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e2.day, "expected_rows": 1, "expected_digest": v3.Digest, "note": "tamamla"}); rec.Code != http.StatusAccepted {
		t.Fatalf("mühürlü karardan sonra yeni satır için tamamla serbest olmalı: %d %s", rec.Code, rec.Body.String())
	}
}

// ---- F6/F7/F8/F9/F10 ----

func TestColdTierSliceCountFollowsTheLockedSideNotTheScope(t *testing.T) {
	old := coldCompareSliceRows
	coldCompareSliceRows = 1000
	t.Cleanup(func() { coldCompareSliceRows = old })
	ctx := context.Background()
	if got := slicesFor(ctx, 3); got != 1 {
		t.Fatalf("ipucu yok: 3 satır = 1 dilim: %d", got)
	}
	if got := slicesFor(withLockedRows(ctx, 4003), 3); got != 5 {
		t.Fatalf("kilitli taraf 4003 satırsa 3 satırlık kapsam da 5 dilim kullanmalı: %d", got)
	}
	if got := slicesFor(withLockedRows(ctx, 10), 5000); got != 5 {
		t.Fatalf("büyük sıcak kapsam: %d", got)
	}
}

// F7: while verifying a block the sealed daily files are not touched (the family file is enough); only if there are candidate (extra) rows are those days' files read too. Reads are counted from system.query_log
// (queries containing the daily file path): the unstaged old read used to read all the day's files at every verification.
func TestColdTierVerifyBlockDoesNotReadSealedDayFilesWhenNothingIsUnlocked(t *testing.T) {
	e := newLateEnv(t)
	for i := 0; i < 6; i++ {
		e.bulkRows(t, 1000, e.old.Add(time.Duration(i)*time.Second), e.old.Add(time.Duration(i*10)*time.Minute), 590, fmt.Sprintf("D%d", i))
	}
	e.setNow(e.old.Add(72 * time.Hour))
	e.sealDay(t)
	if n, rows := e.dayBatches(t, e.day); n != 1 || rows != 6000 {
		t.Fatalf("hazırlık: %d dosya %d satır", n, rows)
	}
	blk := coldtier.BlockStart(e.old.Add(20*time.Minute + time.Second))
	st, _ := coldtier.Open(e.cfg)
	cols, _ := loadColdColumns(e.ctx, e.s)
	dailyReads := func(since time.Time) uint64 {
		t.Helper()
		if err := e.gm.Repo.Conn.Exec(e.ctx, `SYSTEM FLUSH LOGS`); err != nil {
			t.Fatal(err)
		}
		var n uint64
		if err := e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND event_time >= ? AND position(query, 'daily/v1/') > 0 AND position(query, 'system.query_log') = 0`, since).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var chNow time.Time
	time.Sleep(1100 * time.Millisecond) // let the earlier queries (sealing) have ended in an earlier second: event_time has second resolution
	_ = e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT now()`).Scan(&chNow)
	status, _, viol, err := e.s.verifyBlock(e.ctx, st, coldBlockRow{Block: blk, Kind: "blk", Rows: 1000, Days: []string{e.day}, Cols: cols}, "000000")
	if err != nil || status != "ok" || viol != nil {
		t.Fatalf("mühürlü günün bloğu doğrulanmalı: %s %+v %v", status, viol, err)
	}
	if n := dailyReads(chNow); n != 0 {
		t.Fatalf("kilitsiz satır yokken günlük dosyalar OKUNMAMALI: %d sorgu", n)
	}
	// If there are candidate (extra) rows the daily files are read too and the row is found as a violation.
	e.lateTestRows(t, 1, e.old.Add(3*time.Hour), blk.Add(2*time.Minute), "EXTRA")
	time.Sleep(1100 * time.Millisecond)
	_ = e.gm.Repo.Conn.QueryRow(e.ctx, `SELECT now()`).Scan(&chNow)
	status, _, viol, err = e.s.verifyBlock(e.ctx, st, coldBlockRow{Block: blk, Kind: "blk", Rows: 1000, Days: []string{e.day}, Cols: cols}, "000000")
	if err != nil || status != "violation" || viol == nil || viol.Extra != 1 {
		t.Fatalf("aday satır ihlal olmalı: %s %+v %v", status, viol, err)
	}
	if n := dailyReads(chNow); n == 0 {
		t.Fatal("aday satır varsa günlük dosyalar okunmalı (aksi halde ihlal yanlış çıkardı)")
	}
}

// F8: if the file covers the whole remainder its digest must equal the approved remainder; if between the check and the write the rows change with the same key and other content the manifest and record are NOT WRITTEN.
func TestColdTierSliceThatCoversTheWholeRemainderIsComparedBeforeTheManifest(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 2)
	e.verifyAround(t, e.b)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	us, err := ex.blockUnlockedStats(e.ctx, lateScope{Kind: "blk", Block: e.b})
	if err != nil || us.N != 2 {
		t.Fatalf("hazırlık: %+v %v", us, err)
	}
	swapped := false
	lateTestHook = func(stage string) error {
		if stage != "before-insert" || swapped {
			return nil
		}
		swapped = true
		// The check (build) passed; right before the write the rows are rewritten with the same key and other content.
		rows, err := e.gm.Repo.Conn.Query(e.ctx, `SELECT toString(log_id), sql_timestamp, received_at FROM global_db_activity_logs WHERE db_user = 'B'`)
		if err != nil {
			return err
		}
		type r struct {
			id      string
			ts, rcv time.Time
		}
		var list []r
		for rows.Next() {
			var x r
			_ = rows.Scan(&x.id, &x.ts, &x.rcv)
			list = append(list, x)
		}
		rows.Close()
		if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'B' SETTINGS mutations_sync = 2`); err != nil {
			return err
		}
		for _, x := range list {
			e.insert(t, x.id, "syslog", "Oracle", "B", "SELECT SWAPPED", x.ts, x.rcv)
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	budget, expect := int64(2), us.tupleDigest
	_, err = ex.healBlockOpts(e.ctx, lateScope{Kind: "blk", Block: e.b}, healOpts{Mode: lateModeAcknowledged, Actor: testActor, Note: "F8", Budget: &budget, Expect: &expect, Deadline: time.Now().Add(time.Minute)})
	if err == nil || !strings.Contains(locOfErr(err).EN, "not the approved set") {
		t.Fatalf("özet uyuşmazlığı reddedilmeli: %v", err)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("hiçbir kalıcı kayıt yazılmamalı: %d", n)
	}
	var late int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE kind = 'late'`).Scan(&late)
	if late != 0 {
		t.Fatalf("hiçbir geç dosya kaydedilmemeli: %d", late)
	}
}

// F9: if an old runner writes its manifest after the slot check, right AFTER the invalidation, that manifest is also covered with an empty record (void_pending stays until the slot gets old).
func TestColdTierVoidKeepsPendingSoALateStaleManifestIsStillTombstoned(t *testing.T) {
	e := newLateEnv(t)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	off1, err := ex.reserveLateSlot(e.ctx, e.b, "late")
	if err != nil {
		t.Fatal(err)
	}
	// When a new slot is reserved the first is abandoned and invalidated (there is no manifest yet: void_pending MUST STAY).
	if _, err := ex.reserveLateSlot(e.ctx, e.b, "late"); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT void_pending FROM cold_late_slots WHERE base_start = $1 AND late_kind = 'late' AND off_ms = $2`, e.b, off1).Scan(&pending); err != nil || !pending {
		t.Fatalf("manifest yokken void_pending kalmalı: %v %v", pending, err)
	}
	// The old runner writes its manifest now.
	lb := e.b.Add(time.Duration(off1) * time.Millisecond)
	stale := coldtier.Manifest{Version: 1, Kind: "late", BlockStart: lb, BlockEnd: lb.Add(coldtier.BlockDur), Rows: 7, Days: []string{e.day}, Digest: "stale", ExportedAt: time.Now().UTC(), Node: "old"}
	mk := coldtier.ManifestKey(lb, "late")
	if err := e.st.PutJSON(e.ctx, mk, stale); err != nil {
		t.Fatal(err)
	}
	ex.retryVoids(e.ctx)
	var cur coldtier.Manifest
	if found, err := e.st.GetJSON(e.ctx, mk, &cur); err != nil || !found || cur.Rows != 0 || cur.Digest != "abandoned" {
		t.Fatalf("geç yazılan eski manifest boş kayıtla örtülmeli: %+v %v %v", cur, found, err)
	}
	// The catalog rebuild does not record rows from this slot.
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_blocks`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CatalogCatchUp(e.ctx); err != nil {
		t.Fatal(err)
	}
	var rows int64
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT coalesce(sum(rows), 0) FROM cold_blocks WHERE kind = 'late'`).Scan(&rows)
	if rows != 0 {
		t.Fatalf("katalog terk edilen yuvanın satırını kaydetmemeli: %d", rows)
	}
}

// F10: the old heal_error of a merged/deleted block does not appear in the status and alarm list.
func TestColdTierHealErrorOfAMergedOrPurgedBlockIsNotListed(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 3, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET heal_error = 'eski hata', heal_error_en = 'old error' WHERE kind = 'blk' AND block_start = $1`, e.b); err != nil {
		t.Fatal(err)
	}
	issues := func() int {
		n := 0
		for _, is := range e.s.lateInfo(e.ctx).Issues {
			if is.Scope == "block" {
				n++
			}
		}
		return n
	}
	if issues() != 1 {
		t.Fatalf("birleşmemiş bloğun hatası listelenmeli: %d", issues())
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET merged_days = days WHERE kind = 'blk' AND block_start = $1`, e.b); err != nil {
		t.Fatal(err)
	}
	if issues() != 0 {
		t.Fatalf("birleşmiş bloğun eski hatası listelenmemeli: %d", issues())
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET merged_days = '{}', purged_at = NOW() WHERE kind = 'blk' AND block_start = $1`, e.b); err != nil {
		t.Fatal(err)
	}
	if issues() != 0 {
		t.Fatalf("silinmiş bloğun eski hatası listelenmemeli: %d", issues())
	}
}

// ---- rolling upgrade: version gate ----

func TestColdTierVersionCompare(t *testing.T) {
	for _, c := range []struct {
		a, b    string
		unknown bool
		want    bool
	}{
		{"2.0.137", "2.0.138", false, true}, {"2.0.138", "2.0.138", false, false}, {"2.0.139", "2.0.138", false, false}, {"2.1.0", "2.0.999", false, false},
		{"2.0.138-rc1", "2.0.138", false, false}, {"v2.0.9", "2.0.10", false, true}, {"dev", "2.0.138", false, false}, {"dev-c874a23f", "2.0.138", false, false}, {"dev-c874a23f-dirty", "2.0.138", false, false}, {"", "2.0.138", true, true}, {"dev", "2.0.138", true, true},
	} {
		if got := versionBelow(c.a, c.b, c.unknown); got != c.want {
			t.Errorf("versionBelow(%q, %q, %v) = %v, beklenen %v", c.a, c.b, c.unknown, got, c.want)
		}
	}
}

func (e coldEnv) beat(t *testing.T, id, version string, at time.Time) {
	t.Helper()
	raw, _ := json.Marshal(coldRunnerBeat{ID: id, Kind: runnerControlPlane, Node: id, Host: id, Version: version, At: at.UTC()})
	if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, settingColdRunnerPrefix+id, string(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestColdTierVersionGateSkipsOldNodesAndMixedVersionRounds(t *testing.T) {
	e := newLateEnv(t)
	now := e.s.now()
	e.s.ident = &coldRunnerIdent{ID: "self", Kind: runnerControlPlane, Version: "2.0.137"}
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	var lv time.Time
	// 1) no node has raised the schema gate: the gate is the code's minimum version (2.0.138); this node is 2.0.137 -> skipped, no block is transferred, the reason is in the status.
	e.s.runOnce(e.ctx, &lv)
	if n := e.s.mustCount(t, e.ctx, `SELECT count(*) FROM cold_blocks`); n != 0 {
		t.Fatalf("eski sürümlü düğüm tur çalıştırmamalı: %d blok", n)
	}
	st, _ := e.s.Status(e.ctx)
	if st.Gate == nil || st.Gate.Required != coldTierMinVersion || st.Gate.Running != "2.0.137" || !strings.Contains(st.Gate.ReasonEN, "older than the minimum version") || st.Gate.Reason == "" {
		t.Fatalf("durum atlama nedenini iki dilde göstermeli: %+v", st.Gate)
	}
	// 2) this node is current but there is another node with a fresh heartbeat and an old version: the round waits and says whom it is waiting for.
	e.s.ident = &coldRunnerIdent{ID: "self", Kind: runnerControlPlane, Version: coldTierMinVersion}
	e.beat(t, "node-old", "2.0.137", e.s.now())
	e.s.runOnce(e.ctx, &lv)
	if n := e.s.mustCount(t, e.ctx, `SELECT count(*) FROM cold_blocks`); n != 0 {
		t.Fatalf("karışık sürümde tur çalışmamalı: %d blok", n)
	}
	st, _ = e.s.Status(e.ctx)
	if st.Gate == nil || len(st.Gate.WaitingOn) != 1 || !strings.Contains(st.Gate.WaitingOn[0], "node-old@2.0.137") || !strings.Contains(st.Gate.ReasonEN, "older-version node") {
		t.Fatalf("karışık sürüm nedeni: %+v", st.Gate)
	}
	// 3) the old node's heartbeat window (15 min) has passed: the round runs, the gate rises to this version, the skip state is deleted.
	e.beat(t, "node-old", "2.0.137", e.s.now().Add(-coldGateOldNodeWindow-time.Minute))
	e.s.runOnce(e.ctx, &lv)
	if n := e.s.mustCount(t, e.ctx, `SELECT count(*) FROM cold_blocks`); n == 0 {
		t.Fatal("eski düğümün kalp atışı bayatlayınca tur çalışmalı")
	}
	var raw string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT value->>'min_version' FROM system_settings WHERE key = $1`, settingColdGate).Scan(&raw); err != nil || raw != coldTierMinVersion {
		t.Fatalf("kapı yükselmeli: %q %v", raw, err)
	}
	if st, _ = e.s.Status(e.ctx); st.Gate != nil {
		t.Fatalf("atlama durumu silinmeli: %+v", st.Gate)
	}
	// 4) if the gate has been raised to a higher version this (older) node is skipped and the gate NEVER goes down.
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE system_settings SET value = jsonb_build_object('min_version', '2.0.200') WHERE key = $1`, settingColdGate); err != nil {
		t.Fatal(err)
	}
	e.s.runOnce(e.ctx, &lv)
	if st, _ = e.s.Status(e.ctx); st.Gate == nil || st.Gate.Required != "2.0.200" {
		t.Fatalf("yükseltilmiş kapıda eski düğüm atlanmalı: %+v", st.Gate)
	}
	_ = now
}

func (s *ColdTierService) mustCount(t *testing.T, ctx context.Context, q string) int {
	t.Helper()
	var n int
	if err := s.db().QueryRowContext(ctx, q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ---- the last check before dropping ----

func TestColdTierPreDropRefusesAndDropsOnlyAfterTheFinalCheck(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	month := e.old.Format("200601")
	ls := NewLifecycleService(e.a)
	ls.coldConfig = func(context.Context) coldtier.Config { return e.cfg }
	p := lifecycle.Partition{Table: coldActivityTbl, ID: month, Rows: 2}
	refuse := true
	peers := replicaPeers{Total: 2, Active: 2}
	ls.preDrop = func(_ context.Context, _ coldtier.Config, m string) (replicaPeers, error) {
		if m != month {
			t.Errorf("ay %s", m)
		}
		if refuse {
			return replicaPeers{}, errors.New("replica not in sync")
		}
		return peers, nil
	}
	if err := ls.drop(e.ctx, p, "hot_tier", 50, "test"); err == nil || !strings.Contains(err.Error(), "bölüm düşürülmedi") {
		t.Fatalf("son denetim geçmezse düşürülmemeli: %v", err)
	}
	if e.hotRows(t, e.old) != 2 {
		t.Fatal("satırlar yerinde kalmalı")
	}
	refuse = false
	// N2: the peer replica is down (1/2 active): the drop is NOT REFUSED, the record (lifecycle log) says in two languages that the peer was unreachable.
	peers = replicaPeers{Total: 2, Active: 1}
	if err := ls.drop(e.ctx, p, "hot_tier", 50, "test"); err != nil {
		t.Fatal(err)
	}
	if e.hotRows(t, e.old) != 0 {
		t.Fatal("son denetim geçince bölüm düşmeli")
	}
	evs := auditActions(t, e.a, "storage_partition_deleted")
	if len(evs) != 1 {
		t.Fatalf("düşürme denetim izine yazılmalı: %d kayıt", len(evs))
	}
	d := evs[0].Details
	detail, _ := d["detail"].(string)
	detailEN, _ := d["detail_en"].(string)
	if d["peer_unreachable"] != true || !strings.Contains(detail, "eş replika ulaşılamıyordu (1/2 etkin)") || !strings.Contains(detailEN, "the peer replica was unreachable (1 of 2 active)") {
		t.Fatalf("düşürme kaydı eşin ulaşılamadığını iki dilde söylemeli: %+v", d)
	}
	// The production check: on an unreplicated table replica sync is skipped, HotDropAllowed runs again (it refuses if there are untransferred rows).
	if _, err := e.s.syncReplicasForDrop(e.ctx, month); err != nil {
		t.Fatalf("çoğaltılmamış tabloda eşitleme gerekmez: %v", err)
	}
	e.lateTestRows(t, 1, e.old, e.old.Add(time.Minute), "N")
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err == nil {
		t.Fatal("aktarılmamış satır varken üretim denetimi reddetmeli")
	}
}

// ---- verification order after the upgrade ----

// Days with EMPTY hot_mod_at (all of them after the upgrade) are verified OLDEST day first, without waiting for the rotation.
func TestColdTierDaysWithoutHotModAtAreVerifiedOldestFirst(t *testing.T) {
	e := newLateEnv(t)
	for i := 0; i < 25; i++ {
		d := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("20060102")
		if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_day_checks (day, status, verified_at, hot_mod_at) VALUES ($1, 'ok', NOW() - ($2 || ' hours')::interval, NULL)`, d, fmt.Sprint(25-i)); err != nil {
			t.Fatal(err)
		}
	}
	// Even in a non-rotating (rotate=false) round the OLDEST 10 days with empty hot_mod_at come.
	days, err := e.s.daysToVerify(e.ctx, time.Time{}, time.Time{}, false)
	if err != nil || len(days) != 10 || days[0] != "20260101" || days[9] != "20260110" {
		t.Fatalf("en eski 10 gün bekleniyordu: %v %v", days, err)
	}
	days, _ = e.s.daysToVerify(e.ctx, time.Time{}, time.Time{}, true)
	if len(days) < 10 || days[0] != "20260101" {
		t.Fatalf("dönen turda da en eski gün önce: %v", days)
	}
}
