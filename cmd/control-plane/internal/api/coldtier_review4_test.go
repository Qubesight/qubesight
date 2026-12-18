// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/backup"
	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Tests of the fourth review's (coldtier-review4.md) fixes; all run with a real PostgreSQL + ClickHouse + MinIO with Object Lock (non-skippable gate).
// Finding -> test:
//   H1 (replica check)         coldtier_dropguard_test.go
//   H2 (version gate)          coldtier_gate_h2_test.go
//   M1 SFTP quarantine copy     TestColdTierOffsiteCopiesQuarantineAndLateRecordsEncrypted
//   M2 withdrawal / backoff / catalog conflict / legacy   TestColdTierWithdraw*, TestColdTierDecisionBackoff*, TestColdTierCatalog*, TestColdTierLegacy*
//   M3 >31 event days           TestColdTierBlockQuarantineKeepsEveryEventDay
//   M4 pinned versions          TestColdTierQuarantine{DeleteMarker,ReplacedVersion,Download,Sweep}*
//   L1 partial file             TestColdTierPartialSliceOfTheApprovedSetIsCheckedBeforeTheManifest
//   L2 atomic mutual exclusion  TestColdTierAcceptAndCompleteAreAtomic*, TestColdTierBlockAndDayDecisionsExcludeEachOther
//   L3 lock target              TestColdTierQuarantineLockMeetsTheRetentionTarget
//   L4 synchronous audit        TestColdTierQuarantineDownloadNeedsADurableAuditRecord
//   L5 verification starvation  TestColdTierVerifyBacksOffDaysThatKeepFailing
//   L6 note, oldest, download   TestColdTierSupersedeNoteIsBilingual, TestColdTierSealsTheOldestPendingDecisionsFirst

func (e coldEnv) rawMinio(t *testing.T) *minio.Client {
	t.Helper()
	cl, err := minio.New(e.cfg.Endpoint, &minio.Options{Creds: credentials.NewStaticV4(e.cfg.AccessKey, e.cfg.SecretKey, ""), Region: e.cfg.Region})
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

func (e coldEnv) quarantineFile(t *testing.T, id int64) ColdQuarantineFile {
	t.Helper()
	xs, err := e.s.lateExceptions(e.ctx, "id = $1", []any{id}, 1, false)
	if err != nil || len(xs) != 1 || len(xs[0].Files) == 0 {
		t.Fatalf("karar #%d dosyası: %v %v", id, xs, err)
	}
	return xs[0].Files[0]
}

func (e coldEnv) download(role auth.Role, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/assurance/coldtier/late/exceptions/"+id+"/rows", nil)
	r.SetPathValue("id", id)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: testActor, Role: role}))
	rec := httptest.NewRecorder()
	e.a.handleColdQuarantineDownload(rec, r)
	return rec
}

func (e coldEnv) withdraw(role auth.Role, id string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/coldtier/late/exceptions/"+id+"/withdraw", bytes.NewReader(b))
	r.SetPathValue("id", id)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: testActor, Role: role}))
	rec := httptest.NewRecorder()
	e.a.handleColdExceptionWithdraw(rec, r)
	return rec
}

// ---- M4: pinned versions ----

// stopMerges keeps the test table's parts as they are. The drop check compares the partition's newest part change
// (system.parts.modification_time, whole seconds) with the second the day verification started; a ClickHouse background merge of the test's few
// one-row parts that lands between the last verification and the drop check (it does, roughly 10-20 s after the inserts) legitimately makes the day
// "stale" (the "not verified since the last data change" error). These tests are about the quarantine file, not about merges.
func (e coldEnv) stopMerges(t *testing.T) {
	t.Helper()
	if err := e.gm.Repo.Conn.Exec(e.ctx, `SYSTEM STOP MERGES `+coldActivityTbl); err != nil {
		t.Fatal(err)
	}
	if e.merges != nil {
		*e.merges = true
	}
	// The setting outlives the test on the shared server: switch merges back on so later tests see normal behaviour.
	t.Cleanup(func() {
		_ = e.gm.Repo.Conn.Exec(context.WithoutCancel(e.ctx), `SYSTEM START MERGES `+coldActivityTbl)
	})
}

// mutate runs a mutation (ALTER TABLE ... DELETE / UPDATE ...) on the test table. ClickHouse executes mutations in the merge pool, so SYSTEM STOP MERGES stops them too:
// a synchronous mutation (mutations_sync = 1 or 2) issued while merges are stopped is accepted, never runs, and the server waits for it until the client's read
// timeout (300 s; lab, December 14: five cold-tier tests failed after 303-308 s since stopMerges was added to them). So when stopMerges was called, merges are on only for the
// statement and stopped again afterwards. A merge of the test's few parts in that short window cannot hide the change the test makes (the mutation rewrites those parts anyway).
func (e coldEnv) mutate(t *testing.T, q string, args ...any) error {
	t.Helper()
	if e.merges == nil || !*e.merges {
		return e.gm.Repo.Conn.Exec(e.ctx, q, args...)
	}
	bg := context.WithoutCancel(e.ctx)
	if err := e.gm.Repo.Conn.Exec(bg, `SYSTEM START MERGES `+coldActivityTbl); err != nil {
		return err
	}
	defer func() { _ = e.gm.Repo.Conn.Exec(bg, `SYSTEM STOP MERGES `+coldActivityTbl) }()
	return e.gm.Repo.Conn.Exec(e.ctx, q, args...)
}

// If a delete marker is put on the quarantine's rows.parquet verification falls into ERROR, the pre-DROP check does not drop the month; when the maintenance round removes the marker everything is fixed.
func TestColdTierQuarantineDeleteMarkerMakesVerificationErrorAndDropRefused(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
	month := e.old.Format("200601")
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err != nil {
		t.Fatalf("hazırlık: %v", err)
	}
	f := e.quarantineFile(t, 1)
	if f.Version == "" || f.ReadVersion == "" {
		t.Fatalf("mühürlenirken sürüm sabitlenmeli: %+v", f)
	}
	var mv string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT manifest_version FROM cold_late_exceptions WHERE id = 1`).Scan(&mv)
	if mv == "" {
		t.Fatal("manifest sürümü PostgreSQL'de sabitlenmeli")
	}
	if err := e.rawMinio(t).RemoveObject(e.ctx, e.cfg.Bucket, f.Key, minio.RemoveObjectOptions{}); err != nil { // delete marker (allowed in a locked bucket)
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", e.b.Add(-time.Hour), e.b.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if run.Error == "" {
		t.Fatalf("silme işaretli karantinayla doğrulama HATAYA düşmeli (sessizce geçmemeli): %+v", run)
	}
	var fails int
	var detail string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT verify_fails, detail FROM cold_day_checks WHERE day = $1`, e.day).Scan(&fails, &detail)
	if fails < 1 || !strings.Contains(detail, "doğrulanamadı") {
		t.Fatalf("gün hata kaydı ve geri çekilme sayacı: %d %q", fails, detail)
	}
	// L5: a day that errors enters the backoff: it is not selected again in the next scheduled round.
	if ds, _ := e.s.daysToVerify(e.ctx, time.Time{}, time.Time{}, true); strIn4(ds, e.day) {
		t.Fatalf("hata veren gün hemen yeniden seçilmemeli: %v", ds)
	}
	err = e.s.preDropCheck(e.ctx, e.cfg, month)
	if err == nil || !strings.Contains(err.Error(), "karantina") {
		t.Fatalf("silme işaretli karantinayla ay DÜŞMEMELİ: %v", err)
	}
	// The maintenance round removes the marker (sweepStore also scans the late-exceptions/ prefix): verification and drop pass again.
	if err := e.s.sweepStore(e.ctx, e.st); err != nil {
		t.Fatal(err)
	}
	e.resetBackoff(t)
	e.s.mu.Lock()
	e.s.dropFailedAt = nil
	e.s.mu.Unlock()
	if run, err = e.s.Verify(e.ctx, e.cfg, "manual", "test", e.b.Add(-time.Hour), e.b.Add(time.Hour)); err != nil || run.Error != "" {
		t.Fatalf("işaret kalkınca doğrulama geçmeli: %+v %v", run, err)
	}
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err != nil {
		t.Fatalf("işaret kalkınca düşürme izinli olmalı: %v", err)
	}
	var ev int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_store_events WHERE object_key = $1 AND kind = 'hidden'`, f.Key).Scan(&ev)
	if ev != 1 {
		t.Fatalf("müdahale (gizleme) kaydedilmeli: %d", ev)
	}
}

// If a new version is written over a quarantine file (the same key, different content): verification errors and the month is not dropped; download gives the PINNED version; the maintenance round puts the original version on top again.
func TestColdTierQuarantineReplacedVersionIsDetectedDownloadReadsPinnedAndSweepRestores(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
	month := e.old.Format("200601")
	f := e.quarantineFile(t, 1)
	orig := e.download(auth.RoleAdmin, "1")
	origBody, _ := io.ReadAll(orig.Body)
	if orig.Code != http.StatusOK || len(origBody) < 8 || string(origBody[:4]) != "PAR1" {
		t.Fatalf("hazırlık indirme: %d", orig.Code)
	}
	junk := []byte("this is not the quarantine file")
	if _, err := e.rawMinio(t).PutObject(e.ctx, e.cfg.Bucket, f.Key, bytes.NewReader(junk), int64(len(junk)), minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", e.b.Add(-time.Hour), e.b.Add(time.Hour))
	if err != nil || !strings.Contains(run.Error, "new version") && !strings.Contains(run.Error, "yeni bir sürüm") {
		t.Fatalf("üstüne yazılmış karantina doğrulamayı HATAYA düşürmeli: %+v %v", run, err)
	}
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err == nil {
		t.Fatal("üstüne yazılmış karantinayla ay DÜŞMEMELİ")
	}
	// Download reads the original (pinned) version, not the garbage written over it.
	dl := e.download(auth.RoleAdmin, "1")
	body, _ := io.ReadAll(dl.Body)
	if dl.Code != http.StatusOK || !bytes.Equal(body, origBody) {
		t.Fatalf("indirme sabitlenen sürümü vermeli: %d %d bayt (asıl %d bayt)", dl.Code, len(body), len(origBody))
	}
	// Maintenance: the original version is copied to the top again, its lock extended; the event is recorded.
	if err := e.s.sweepStore(e.ctx, e.st); err != nil {
		t.Fatal(err)
	}
	f2 := e.quarantineFile(t, 1)
	if f2.Version != f.Version || f2.ReadVersion == f.ReadVersion {
		t.Fatalf("asıl sürüm korunmalı, okunan sürüm yenilenmeli: önce %+v sonra %+v", f, f2)
	}
	e.resetBackoff(t)
	e.s.mu.Lock()
	e.s.dropFailedAt = nil
	e.s.mu.Unlock()
	if run, err = e.s.Verify(e.ctx, e.cfg, "manual", "test", e.b.Add(-time.Hour), e.b.Add(time.Hour)); err != nil || run.Error != "" {
		t.Fatalf("geri getirilince doğrulama geçmeli: %+v %v", run, err)
	}
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err != nil {
		t.Fatalf("geri getirilince düşürme izinli olmalı: %v", err)
	}
	var ev int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_store_events WHERE object_key = $1 AND kind = 'overwritten'`, f.Key).Scan(&ev)
	if ev != 1 {
		t.Fatalf("müdahale (üstüne yazma) kaydedilmeli: %d", ev)
	}
	if mode, until, err := e.st.RetentionOf(e.ctx, f.Key, ""); err != nil || mode != "COMPLIANCE" || until.Before(e.cfg.DailyRetainUntil(time.Now()).Add(-5*time.Minute)) {
		t.Fatalf("geri getirilen sürüm uzun süre kilitli olmalı: %s %v %v", mode, until, err)
	}
}

// sweepStore also scans the decision record (late-exceptions/.../manifest.json) and the late-row records (late-records/): the marker of a hidden object is removed.
func TestColdTierSweepScansQuarantineAndLateRecordPrefixes(t *testing.T) {
	e := newLateEnv(t)
	e.forgedSealed(t)
	mkey := quarantineManifestKey(1)
	if err := e.rawMinio(t).RemoveObject(e.ctx, e.cfg.Bucket, mkey, minio.RemoveObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	const rkey = lateRecordPrefix + "991.json"
	if err := e.st.PutJSON(e.ctx, rkey, map[string]any{"id": 991}); err != nil {
		t.Fatal(err)
	}
	if err := e.rawMinio(t).RemoveObject(e.ctx, e.cfg.Bucket, rkey, minio.RemoveObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := e.st.Exists(e.ctx, mkey); ok {
		t.Fatal("hazırlık: manifest gizlenmeli")
	}
	if err := e.s.sweepStore(e.ctx, e.st); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{mkey, rkey} {
		if ok, err := e.st.Exists(e.ctx, k); err != nil || !ok {
			t.Fatalf("%s: işaret kaldırılmalı, nesne yeniden görünmeli: %v %v", k, ok, err)
		}
	}
	var n int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_store_events WHERE kind = 'hidden' AND object_key IN ($1, $2)`, mkey, rkey).Scan(&n)
	if n != 2 {
		t.Fatalf("iki müdahale kaydedilmeli: %d", n)
	}
}

// ---- M3 ----

// More than 31 event days in a block-scoped quarantine: all the days are in the index (the old limit dropped the trailing days, the rows of those days would look like an open violation).
func TestColdTierBlockQuarantineKeepsEveryEventDay(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.lateTestRows(t, 2, e.old.Add(30*time.Minute), e.old.Add(31*time.Minute), "A2")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	emptyBlock := coldtier.BlockStart(e.old.Add(15 * time.Minute))
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, false); err != nil {
		t.Fatal(err)
	}
	const nDays = 40
	for i := 1; i <= nDays; i++ {
		e.lateTestRows(t, 1, e.old.AddDate(0, 0, -i), emptyBlock.Add(3*time.Minute), "MANYDAYS")
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, true); err != nil {
		t.Fatal(err)
	}
	bv := e.blockDigest(t, "blk", emptyBlock)
	rec := e.accept(auth.RoleAdmin, map[string]any{"scope": "block", "block_start": emptyBlock.Format(time.RFC3339), "kind": "blk", "expected_rows": nDays, "expected_digest": bv, "note": "40 gün", "confirm": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("blok kararı: %d %s", rec.Code, rec.Body.String())
	}
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 1); got != exStateSealed {
		t.Fatalf("karar mühürlenmeli: %s", got)
	}
	xs, _ := e.s.lateExceptions(e.ctx, "id = 1", nil, 1, false)
	if len(xs) != 1 || len(xs[0].Days) != nDays {
		t.Fatalf("bütün %d olay günü dizinde olmalı: %d gün", nDays, len(xs[0].Days))
	}
	last := e.old.AddDate(0, 0, -1).Format("20060102") // the day at the END of the sorted list would have dropped at the old limit
	first := e.old.AddDate(0, 0, -nDays).Format("20060102")
	for _, d := range []string{first, last} {
		if ks, err := e.s.quarantineKeys(e.ctx, quarantineFilter{Day: d}); err != nil || len(ks) != 1 {
			t.Fatalf("%s günü karantina dizininde: %v %v", d, ks, err)
		}
	}
}

// ---- M2 ----

// A pending decision can be withdrawn by the administrator: administrator only, a note and approval are mandatory, written to the audit trail; the violation stays open and a decision can be made again; a sealed decision cannot be withdrawn.
func TestColdTierWithdrawPendingDecisionIsAuditedAndFreesTheScope(t *testing.T) {
	e := newLateEnv(t)
	v := e.forgedAccepted(t)
	if rec := e.withdraw(auth.RoleAuditor, "1", map[string]any{"note": "x", "confirm": true}); rec.Code != http.StatusForbidden {
		t.Fatalf("yalnız yönetici: %d", rec.Code)
	}
	if rec := e.withdraw(auth.RoleAdmin, "1", map[string]any{"confirm": true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("not zorunlu: %d", rec.Code)
	}
	if rec := e.withdraw(auth.RoleAdmin, "1", map[string]any{"note": "x"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("onay zorunlu: %d", rec.Code)
	}
	if rec := e.withdraw(auth.RoleAdmin, "99", map[string]any{"note": "x", "confirm": true}); rec.Code != http.StatusNotFound {
		t.Fatalf("olmayan karar: %d", rec.Code)
	}
	if n := e.s.pendingExceptionsBlockMonth(e.ctx, e.day, e.day, e.old.Add(-24*time.Hour), e.old.Add(24*time.Hour)); n != 1 {
		t.Fatalf("hazırlık: bekleyen karar ayı bloke etmeli: %d", n)
	}
	rec := e.withdraw(auth.RoleAdmin, "1", map[string]any{"note": "yanlış satır kümesi", "confirm": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("geri çekme: %d %s", rec.Code, rec.Body.String())
	}
	if got := e.exceptionState(t, 1); got != exStateWithdrawn {
		t.Fatalf("durum: %s", got)
	}
	var by, note string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT withdrawn_by, withdrawn_note FROM cold_late_exceptions WHERE id = 1`).Scan(&by, &note)
	if by != testActor || note != "yanlış satır kümesi" {
		t.Fatalf("geri çekme kaydı: %q %q", by, note)
	}
	evs := auditActions(t, e.a, "cold_late_exception_withdrawn")
	if len(evs) != 1 || evs[0].Actor != testActor {
		t.Fatalf("denetim olayı: %+v", evs)
	}
	if n := e.s.pendingExceptionsBlockMonth(e.ctx, e.day, e.day, e.old.Add(-24*time.Hour), e.old.Add(24*time.Hour)); n != 0 {
		t.Fatalf("geri çekilen karar ayı bloke etmemeli: %d", n)
	}
	// A decision can be made again for the same set (the unique index does not count the withdrawn decision) and it is sealed; a sealed decision cannot be withdrawn.
	if rec := e.accept(auth.RoleAdmin, e.acceptBody(v, "yeniden")); rec.Code != http.StatusCreated {
		t.Fatalf("yeniden karar: %d %s", rec.Code, rec.Body.String())
	}
	e.resetBackoff(t)
	e.tick(t)
	if got := e.exceptionState(t, 2); got != exStateSealed {
		t.Fatalf("yeni karar mühürlenmeli: %s", got)
	}
	if rec := e.withdraw(auth.RoleAdmin, "2", map[string]any{"note": "x", "confirm": true}); rec.Code != http.StatusConflict {
		t.Fatalf("mühürlü karar geri çekilemez: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.withdraw(auth.RoleAdmin, "1", map[string]any{"note": "x", "confirm": true}); rec.Code != http.StatusConflict {
		t.Fatalf("geri çekilmiş karar yeniden geri çekilemez: %d", rec.Code)
	}
}

// A failed decision is backed off for 10 minutes (tried_at); when the time passes it is retried.
func TestColdTierDecisionBackoffUsesTriedAt(t *testing.T) {
	e := newLateEnv(t)
	e.forgedAccepted(t)
	e.resetBackoff(t)
	var calls int
	lateTestHook = func(stage string) error {
		if stage == "quarantine-manifest" {
			calls++
			return fmt.Errorf("object store is down")
		}
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	if err := e.s.tick(e.ctx, e.cfg); err == nil || calls != 1 {
		t.Fatalf("ilk deneme: %v (çağrı %d)", err, calls)
	}
	for i := 0; i < 3; i++ { // per-minute rounds: not retried for the duration of the backoff
		e.setNow(e.s.now().Add(time.Minute))
		_ = e.s.tick(e.ctx, e.cfg)
	}
	if calls != 1 {
		t.Fatalf("10 dakika dolmadan yeniden denenmemeli: %d çağrı", calls)
	}
	xs, _ := e.s.lateExceptions(e.ctx, "id = 1", nil, 1, false)
	if len(xs) != 1 || xs[0].TriedAt == nil || xs[0].RetryAfter == nil || !xs[0].RetryAfter.After(*xs[0].TriedAt) || xs[0].Error == "" {
		t.Fatalf("durum deneme zamanını ve sonraki denemeyi göstermeli: %+v", xs)
	}
	st, _ := e.s.Status(e.ctx)
	found := false
	for _, is := range st.Late.Issues {
		if is.Scope == "decision" && is.ID == "#1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("karantinaya alınamayan karar durumda hata olarak görünmeli: %+v", st.Late.Issues)
	}
	e.setNow(e.s.now().Add(coldDecisionBackoff))
	_ = e.s.tick(e.ctx, e.cfg)
	if calls != 2 {
		t.Fatalf("geri çekilme dolunca yeniden denenmeli: %d çağrı", calls)
	}
}

// PostgreSQL returned from an old backup and a decision id was reused: the new (pending) decision is not written over #1 in the locked store, it is moved to a new id and sealed; the decision in the store comes back from the catalog.
func TestColdTierRestoredOlderBackupThenNewDecisionDoesNotLoopOnTheCollidingId(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
	var d1 string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT digest FROM cold_late_exceptions WHERE id = 1`).Scan(&d1)
	// Return from an old backup: the decision record and the sequence are gone.
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_late_exceptions`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db().ExecContext(e.ctx, `SELECT setval(pg_get_serial_sequence('cold_late_exceptions', 'id'), 1, false)`); err != nil {
		t.Fatal(err)
	}
	// The first rows in quarantine left the hot table (usual: merge / partition drop); before the catalog catches up one more row appears and the decision takes the id #1.
	if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE db_user = 'FORGED' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	e.lateTestRows(t, 1, e.old.Add(90*time.Minute), e.old.Add(3*time.Minute), "FORGED2")
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	var v ColdViolation
	for _, x := range e.openViolations(t) {
		if x.Kind == "day" {
			v = x
		}
	}
	if v.Extra == 0 {
		t.Fatalf("hazırlık: yeni ihlal beklenir: %+v", e.openViolations(t))
	}
	if rec := e.accept(auth.RoleAdmin, e.acceptBody(v, "kimlik çakışması")); rec.Code != http.StatusCreated {
		t.Fatalf("karar: %d %s", rec.Code, rec.Body.String())
	}
	if got := e.exceptionState(t, 1); got != exStatePending {
		t.Fatalf("hazırlık: yeni karar #1 kimliğini yeniden kullanmalı: %s", got)
	}
	for i := 0; i < 4; i++ { // a few rounds: no error loop, the decision is sealed with the new id
		e.resetBackoff(t)
		_ = e.s.tick(e.ctx, e.cfg)
	}
	xs, _ := e.s.lateExceptions(e.ctx, "", nil, 10, false)
	if len(xs) != 2 {
		t.Fatalf("iki karar olmalı (depodaki #1 geri geldi + taşınan yeni karar): %+v", xs)
	}
	var old, moved *ColdLateException
	for i := range xs {
		if xs[i].ID == 1 {
			old = &xs[i]
		} else {
			moved = &xs[i]
		}
	}
	if old == nil || moved == nil || old.State != exStateSealed || old.Digest != d1 || moved.State != exStateSealed || moved.Digest == d1 || moved.Error != "" || moved.ID <= 1 {
		t.Fatalf("depodaki karar #1 mühürlü geri gelmeli, yeni karar yeni kimlikle mühürlenmeli: %+v", xs)
	}
	if len(auditActions(t, e.a, "cold_late_exception_rekeyed")) == 0 {
		t.Fatal("kimlik taşıma denetim izine yazılmalı")
	}
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, e.old.Format("200601")); !okd {
		t.Fatalf("iki karar da mühürlü: ay engellenmemeli: %s", why)
	}
}

// Two SEALED decisions with the same id and different digests: not silently skipped, the conflict is recorded and is visible in the status + alarm.
func TestColdTierCatalogReportsSameIdDifferentDigestConflict(t *testing.T) {
	e := newLateEnv(t)
	e.forgedSealed(t)
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_late_exceptions SET digest = '9:deadbeef:cafe' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CatalogCatchUp(e.ctx); err != nil {
		t.Fatal(err)
	}
	st, _ := e.s.Status(e.ctx)
	if len(st.Late.CatalogConflicts) != 1 || st.Late.CatalogConflicts[0].ExceptionID != 1 || st.Late.CatalogConflicts[0].PGDigest != "9:deadbeef:cafe" {
		t.Fatalf("çakışma durumda görünmeli: %+v", st.Late.CatalogConflicts)
	}
	found := false
	for _, m := range coldLagMatches(e.s, st, time.Hour) {
		if m.Fingerprint == "cold_lag|catalog_conflict|1" && m.TitleEN != "" && m.SummaryEN != "" && strings.Contains(m.SummaryEN, "different row sets") {
			found = true
		}
	}
	if !found {
		t.Fatal("alarm iki dilde çakışmayı söylemeli")
	}
	if len(auditActions(t, e.a, "cold_catalog_conflict")) != 1 {
		t.Fatal("çakışma denetim izine yazılmalı (bir kez)")
	}
	// The second catalog round does not record/duplicate the same conflict again.
	_, _ = e.s.CatalogCatchUp(e.ctx)
	if st2, _ := e.s.Status(e.ctx); len(st2.Late.CatalogConflicts) != 1 || len(auditActions(t, e.a, "cold_catalog_conflict")) != 1 {
		t.Fatalf("çakışma tek kayıtta kalmalı: %+v", st2.Late.CatalogConflicts)
	}
}

// 089's quarantine-less (legacy) decision does not block the month forever: the administrator withdraws it, or when the same day is decided again and sealed it is withdrawn automatically.
func TestColdTierLegacyDecisionDoesNotBlockItsMonthForever(t *testing.T) {
	e := newLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
	month := e.old.Format("200601")
	insertLegacy := func() int64 {
		var id int64
		if err := e.s.db().QueryRowContext(e.ctx, `INSERT INTO cold_late_exceptions (day, rows, digest, decided_by, note, violation, scope, state) VALUES ($1, 2, '2:1:1', 'eski', 'legacy', '{}'::jsonb, 'day', 'legacy') RETURNING id`, e.day).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// 1) the administrator withdraws
	id := insertLegacy()
	if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, month); okd {
		t.Fatal("legacy karar ayı bloke etmeli")
	}
	if rec := e.withdraw(auth.RoleAdmin, fmt.Sprint(id), map[string]any{"note": "eski karar", "confirm": true}); rec.Code != http.StatusOK {
		t.Fatalf("legacy karar geri çekilebilmeli: %d %s", rec.Code, rec.Body.String())
	}
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, month); !okd {
		t.Fatalf("geri çekilince ay engellenmemeli: %s", why)
	}
	// 2) decision again: when a new decision for the same day is sealed the legacy record is withdrawn automatically
	id2 := insertLegacy()
	if okd, _ := e.s.HotDropAllowed(e.ctx, e.cfg, month); okd {
		t.Fatal("ikinci legacy karar da bloke etmeli")
	}
	e.lateTestRows(t, 1, e.old.Add(100*time.Minute), e.old.Add(3*time.Minute), "FORGED3")
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	var v ColdViolation
	for _, x := range e.openViolations(t) {
		if x.Kind == "day" {
			v = x
		}
	}
	if rec := e.accept(auth.RoleAdmin, e.acceptBody(v, "yeniden karar")); rec.Code != http.StatusCreated {
		t.Fatalf("yeniden karar: %d %s", rec.Code, rec.Body.String())
	}
	e.resetBackoff(t)
	e.tick(t)
	var st string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT state FROM cold_late_exceptions WHERE id = $1`, id2).Scan(&st)
	if st != exStateWithdrawn {
		t.Fatalf("yeniden karar mühürlenince legacy kayıt geri çekilmeli: %s", st)
	}
	time.Sleep(1100 * time.Millisecond)
	e.verifyAround(t, e.b)
	if okd, why := e.s.HotDropAllowed(e.ctx, e.cfg, month); !okd {
		t.Fatalf("yeniden karardan sonra ay engellenmemeli: %s", why)
	}
}

// ---- L1 ----

// The approved set is {A,B,C}; between the check and the insert B,C are deleted and X is added: the file {A,X} (2 rows) does not cover the whole remainder but contains an unapproved row: it is rejected before the manifest is written.
func TestColdTierPartialSliceOfTheApprovedSetIsCheckedBeforeTheManifest(t *testing.T) {
	e := newLateEnv(t)
	e.sealedShortDay(t, 3)
	e.verifyAround(t, e.b)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	us, err := ex.blockUnlockedStats(e.ctx, lateScope{Kind: "blk", Block: e.b})
	if err != nil || us.N != 3 {
		t.Fatalf("hazırlık: %+v %v", us, err)
	}
	ids := e.idsOf(t, "B")
	if len(ids) != 3 {
		t.Fatalf("hazırlık: %v", ids)
	}
	swapped := false
	lateTestHook = func(stage string) error {
		if stage != "before-insert" || swapped {
			return nil
		}
		swapped = true
		// The check (build) passed; right before the write B2 and B3 are deleted, the unapproved X is added.
		if err := e.mutate(t, `ALTER TABLE global_db_activity_logs DELETE WHERE log_id IN (toUUID(?), toUUID(?)) SETTINGS mutations_sync = 2`, ids[1], ids[2]); err != nil {
			return err
		}
		e.insert(t, uuid.NewString(), "syslog", "Oracle", "X", "SELECT UNAPPROVED", e.old.Add(2*time.Hour+time.Minute), e.old.Add(2*time.Minute+time.Second))
		return nil
	}
	t.Cleanup(func() { lateTestHook = nil })
	budget, expect := int64(3), us.tupleDigest
	_, err = ex.healBlockOpts(e.ctx, lateScope{Kind: "blk", Block: e.b}, healOpts{Mode: lateModeAcknowledged, Actor: testActor, Note: "L1", Budget: &budget, Expect: &expect, Deadline: time.Now().Add(time.Minute)})
	if err == nil || !strings.Contains(locOfErr(err).EN, "not the approved set minus the file") {
		t.Fatalf("kısmi dosya onaylanan kümeyle karşılaştırılıp reddedilmeli: %v", err)
	}
	if n, _ := e.completions(t, ""); n != 0 {
		t.Fatalf("hiçbir kalıcı kayıt yazılmamalı: %d", n)
	}
	var late int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE kind = 'late'`).Scan(&late)
	if late != 0 {
		t.Fatalf("hiçbir geç dosya kaydedilmemeli: %d", late)
	}
	// Counter-example: if there is no change the same approval (with a partial slice too) passes; the remaining set matches the expected exactly.
}

// ---- L2 ----

// Accept and complete arrive at the same time: exactly one is accepted (atomic), the others 409.
func TestColdTierAcceptAndCompleteAreAtomicUnderConcurrency(t *testing.T) {
	e := newLateEnv(t)
	e.outOfWindowForged(t)
	v := e.dayViolation(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	var mu sync.Mutex
	codes := map[int]int{}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			var rec *httptest.ResponseRecorder
			if i%2 == 0 {
				rec = e.accept(auth.RoleAdmin, e.acceptBody(v, "kabul"))
			} else {
				rec = e.complete(auth.RoleAdmin, map[string]any{"scope": "day", "day": e.day, "expected_rows": v.Extra, "expected_digest": v.Digest, "note": "tamamla"})
			}
			mu.Lock()
			codes[rec.Code]++
			mu.Unlock()
		}(i)
	}
	close(start)
	wg.Wait()
	var acks, excs int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_acks WHERE status IN ('requested', 'running')`).Scan(&acks)
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_exceptions WHERE state = 'pending'`).Scan(&excs)
	if acks+excs != 1 {
		t.Fatalf("aynı gün için tam olarak BİR bekleyen karar olmalı: onay %d, kabul %d (yanıtlar %v)", acks, excs, codes)
	}
	if codes[http.StatusCreated]+codes[http.StatusAccepted] != 1 || codes[http.StatusConflict] != 11 {
		t.Fatalf("1 kabul + 11 çakışma beklenir: %v", codes)
	}
}

// A block-scoped decision and a day-scoped decision exclude each other on intersecting event days (in both directions).
func TestColdTierBlockAndDayDecisionsExcludeEachOther(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.lateTestRows(t, 2, e.old.Add(30*time.Minute), e.old.Add(31*time.Minute), "A2")
	e.setNow(e.old.Add(3 * time.Hour))
	e.tick(t)
	emptyBlock := coldtier.BlockStart(e.old.Add(15 * time.Minute))
	if _, err := e.s.verifyScheduled(e.ctx, e.cfg, false); err != nil {
		t.Fatal(err)
	}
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
	var dv ColdViolation
	for _, x := range e.openViolations(t) {
		if x.Kind == "day" && x.BlockStart.UTC().Format("20060102") == otherKey {
			dv = x
		}
	}
	if dv.Digest == "" {
		t.Fatalf("hazırlık: gün ihlali yok: %+v", e.openViolations(t))
	}
	blockBody := map[string]any{"scope": "block", "block_start": emptyBlock.Format(time.RFC3339), "kind": "blk", "expected_rows": 2, "expected_digest": bv, "note": "blok", "confirm": true}
	dayBody := map[string]any{"scope": "day", "day": otherKey, "expected_rows": dv.Extra, "expected_digest": dv.Digest, "note": "gün"}
	// 1) while a pending BLOCK decision exists the DAY completion of the same days is 409.
	if rec := e.accept(auth.RoleAdmin, blockBody); rec.Code != http.StatusCreated {
		t.Fatalf("blok kararı: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.complete(auth.RoleAdmin, dayBody); rec.Code != http.StatusConflict {
		t.Fatalf("bekleyen blok kararı varken gün tamamlaması 409 olmalı: %d %s", rec.Code, rec.Body.String())
	}
	// 2) when the block decision is withdrawn the day completion is accepted; this time, while a DAY completion is pending, the same block's decision is 409.
	if rec := e.withdraw(auth.RoleAdmin, "1", map[string]any{"note": "yöntem değişti", "confirm": true}); rec.Code != http.StatusOK {
		t.Fatalf("geri çekme: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.complete(auth.RoleAdmin, dayBody); rec.Code != http.StatusAccepted {
		t.Fatalf("gün tamamlaması: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.accept(auth.RoleAdmin, blockBody); rec.Code != http.StatusConflict {
		t.Fatalf("bekleyen gün tamamlaması varken blok kararı 409 olmalı: %d %s", rec.Code, rec.Body.String())
	}
}

// ---- L3 ----

// The lock of the quarantine objects (the pinned version) is equal to or later than the daily files' target (ColdYears); "any date in the future" is not enough.
func TestColdTierQuarantineLockMeetsTheRetentionTarget(t *testing.T) {
	e := newLateEnv(t)
	e.forgedSealed(t)
	target := e.cfg.DailyRetainUntil(time.Now())
	f := e.quarantineFile(t, 1)
	for _, c := range []struct{ key, ver string }{{f.Key, f.Version}, {quarantineManifestKey(1), ""}} {
		mode, until, err := e.st.RetentionOf(e.ctx, c.key, c.ver)
		if err != nil || mode != "COMPLIANCE" || until.Before(target.Add(-5*time.Minute)) {
			t.Fatalf("%s: kilit hedefin (%s) altında: %s %s %v", c.key, target.Format(time.RFC3339), mode, until.Format(time.RFC3339), err)
		}
	}
}

// ---- L4 ----

// If the audit record cannot be written durably the quarantine file is not given (synchronous write, there is an error path); if it can be written, the record is durable BEFORE the download.
func TestColdTierQuarantineDownloadNeedsADurableAuditRecord(t *testing.T) {
	e := newLateEnv(t)
	e.forgedSealed(t)
	rec := e.download(auth.RoleAdmin, "1")
	if rec.Code != http.StatusOK {
		t.Fatalf("hazırlık: %d", rec.Code)
	}
	// Because the record is written SYNCHRONOUSLY it is visible without waiting for Flush.
	evs, _, err := e.a.Audit.List(e.ctx, AuditFilter{Actions: []string{"cold_late_quarantine_downloaded"}, Limit: 10})
	if err != nil || len(evs) != 1 || evs[0].Actor != testActor {
		t.Fatalf("indirme denetim kaydı eşzamanlı yazılmalı: %+v %v", evs, err)
	}
	real := e.a.Audit.db
	e.a.Audit.db = func() *sql.DB { return nil }
	t.Cleanup(func() { e.a.Audit.db = real })
	rec = e.download(auth.RoleAdmin, "1")
	if rec.Code != http.StatusServiceUnavailable || rec.Body.Len() > 2000 || strings.HasPrefix(rec.Body.String(), "PAR1") {
		t.Fatalf("denetim yazılamazken dosya VERİLMEMELİ: %d (%d bayt)", rec.Code, rec.Body.Len())
	}
	tr, en := errBody(rec)
	if tr == "" || en == "" || strings.EqualFold(tr, en) {
		t.Fatalf("hata iki dilde olmalı: %q / %q", tr, en)
	}
	e.a.Audit.db = real
	if got := len(auditActions(t, e.a, "cold_late_quarantine_downloaded")); got != 1 {
		t.Fatalf("reddedilen indirme kayıt üretmemeli: %d", got)
	}
}

// ---- L5 ----

// Days that keep erroring are skipped with exponential backoff: the oldest ten erroring days are not reselected every round and do not starve the following days.
func TestColdTierVerifyBacksOffDaysThatKeepFailing(t *testing.T) {
	e := newLateEnv(t)
	ins := func(day string, fails int, tried bool) {
		var tr any
		if tried {
			tr = e.s.now().Add(-time.Minute)
		}
		if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_day_checks (day, status, detail, verify_fails, verify_tried_at) VALUES ($1, 'pending', '', $2, $3)`, day, fails, tr); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 10; i++ {
		ins(fmt.Sprintf("2020010%d", i%10), 3, true)
		_ = i
	}
	// 10 days are erroring (tried 1 min ago): all except the seventh and eighth days are in backoff; the "2020011x" new days
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_day_checks`); err != nil {
		t.Fatal(err)
	}
	var failing []string
	for i := 1; i <= 12; i++ {
		d := fmt.Sprintf("202001%02d", i)
		ins(d, 3, true)
		failing = append(failing, d)
	}
	ins("20200201", 0, false) // not in backoff, a day never tried
	ins("20200202", 0, false)
	got, err := e.s.daysToVerify(e.ctx, time.Time{}, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "20200201,20200202" {
		t.Fatalf("hata veren günler atlanıp sıradaki günler seçilmeli: %v", got)
	}
	// When the backoff (fails=3 -> 300 s x 8 = 40 min) expires it is selected again.
	e.setNow(e.s.now().Add(41 * time.Minute))
	got, _ = e.s.daysToVerify(e.ctx, time.Time{}, time.Time{}, false)
	if !strIn4(got, "20200101") {
		t.Fatalf("geri çekilme dolunca hata veren gün yeniden seçilmeli: %v", got)
	}
	// Upper bound 6 hours: a day with many errors is tried once every 6 hours.
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_day_checks SET verify_fails = 30, verify_tried_at = $1`, e.s.now().Add(-5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ = e.s.daysToVerify(e.ctx, time.Time{}, time.Time{}, false); len(got) != 0 {
		t.Fatalf("5 saat önce denenen gün 6 saat dolmadan seçilmemeli: %v", got)
	}
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_day_checks SET verify_tried_at = $1`, e.s.now().Add(-7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ = e.s.daysToVerify(e.ctx, time.Time{}, time.Time{}, false); len(got) != 10 {
		t.Fatalf("6 saat dolunca seçilir (turda en çok 10): %d", len(got))
	}
	_ = failing
}

func strIn4(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// N4: supersedeArchived first verifies the pinned versions. While another (empty) version is written over the quarantine file the decision is NOT superseded; when the original version is back (maintenance round) it is.
func TestColdTierSupersedeChecksQuarantinePinsFirst(t *testing.T) {
	e := newLateEnv(t)
	e.forgedSealed(t)
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	build := func(ctx context.Context) (sliceBuild, error) { return sliceBuild{Cond: "db_user = 'FORGED'"}, nil }
	if sl, err := ex.writeLateSlice(e.ctx, lateScope{Kind: "blk", Block: e.b}, build, writeOpts{Mode: lateModeAcknowledged, Actor: testActor, Note: "sonradan arşivlendi"}); err != nil || sl == nil || sl.Rows != 2 {
		t.Fatalf("geç dosya: %+v %v", sl, err)
	}
	f := e.quarantineFile(t, 1)
	// An EMPTY version is written over the quarantine file (a new version is allowed in a locked bucket): the old code would count the empty set as "all in the archive" and supersede the decision.
	ins := fmt.Sprintf("INSERT INTO FUNCTION %s SELECT %s FROM %s WHERE 0 SETTINGS s3_truncate_on_insert = 1", ex.s3Func(f.Key, ""), coldExportSelect(ex.cols), coldActivityTbl)
	if err := e.a.GM.Repo.Conn.Exec(e.ctx, ins); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	cols, err := loadColdColumns(e.ctx, e.s)
	if err != nil {
		t.Fatal(err)
	}
	e.s.supersedeArchived(e.ctx, e.st, cols)
	xs, _ := e.s.lateExceptions(e.ctx, "", nil, 10, false)
	if len(xs) != 1 || xs[0].Superseded {
		t.Fatalf("üstüne başka sürüm yazılmış karantina dosyasıyla karar süpersede EDİLMEMELİ: %+v", xs)
	}
	if err := e.s.sweepStore(e.ctx, e.st); err != nil { // the maintenance round copies the original version to the top again
		t.Fatal(err)
	}
	e.s.supersedeArchived(e.ctx, e.st, cols)
	xs, _ = e.s.lateExceptions(e.ctx, "", nil, 10, false)
	if len(xs) != 1 || !xs[0].Superseded {
		t.Fatalf("asıl sürüm geri gelince karar süpersede edilmeli: %+v", xs)
	}
}

// ---- L6 ----

func TestColdTierSupersedeNoteIsBilingual(t *testing.T) {
	e := newLateEnv(t)
	e.forgedSealed(t)
	// The earlier build's English-only note also returns in two languages.
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_late_exceptions SET superseded_at = NOW(), superseded_note = $1 WHERE id = 1`, supersedeNoteEN); err != nil {
		t.Fatal(err)
	}
	xs, _ := e.s.lateExceptions(e.ctx, "id = 1", nil, 1, false)
	if len(xs) != 1 || xs[0].SupersededNote != supersedeNoteTR || xs[0].SupersededNoteEN != supersedeNoteEN || xs[0].SupersededNote == xs[0].SupersededNoteEN {
		t.Fatalf("not iki dilde olmalı: %+v", xs)
	}
	// The note written by the new build (Turkish) too.
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_late_exceptions SET superseded_note = $1 WHERE id = 1`, supersedeNoteTR); err != nil {
		t.Fatal(err)
	}
	xs, _ = e.s.lateExceptions(e.ctx, "id = 1", nil, 1, false)
	if xs[0].SupersededNote != supersedeNoteTR || xs[0].SupersededNoteEN != supersedeNoteEN {
		t.Fatalf("not iki dilde olmalı: %+v", xs)
	}
}

// sealPendingExceptions starts from the OLDEST pending decisions: with 25 pending decisions the newest 5 are skipped in this round (it used to take the newest 20, the old ones would starve).
func TestColdTierSealsTheOldestPendingDecisionsFirst(t *testing.T) {
	e := newLateEnv(t)
	for i := 1; i <= 25; i++ {
		day := fmt.Sprintf("2099%04d", i)
		if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_late_exceptions (day, rows, digest, decided_by, decided_at, note, violation, scope, scope_key, state)
			VALUES ($1::text, 1, '1:1:1', 'x', NOW() - ($2::int * interval '1 minute'), 'n', '{}'::jsonb, 'day', 'day|' || $1::text, 'pending')`, day, 100-i); err != nil {
			t.Fatal(err)
		}
	}
	ex, _ := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	_ = ex.sealPendingExceptions(e.ctx)
	var touched, untouchedNewest int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_exceptions WHERE state <> 'pending' OR tried_at IS NOT NULL`).Scan(&touched)
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_late_exceptions WHERE state = 'pending' AND tried_at IS NULL AND day >= '20990021'`).Scan(&untouchedNewest)
	if touched != 20 || untouchedNewest != 5 {
		t.Fatalf("en eski 20 karar işlenmeli, en yeni 5 kalmalı: işlenen %d, dokunulmayan en yeni %d", touched, untouchedNewest)
	}
}

// ---- M1 ----

// SFTP backup location: sealed quarantine objects (rows.parquet + manifest.json, from the pinned version) and late-row records are copied encrypted; restore does not load them as logs/; the second round does not rewrite.
func TestColdTierOffsiteCopiesQuarantineAndLateRecordsEncrypted(t *testing.T) {
	testCHHTTP(t)
	e := newLateEnv(t)
	e.forgedSealed(t)
	// A late-row persistent record (earlier build): the round writes to the locked store.
	if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_late_completions (block_start, kind, days, mode, rows, locked_at, locked_by, late_blocks, note)
		VALUES ($1, 'blk', ARRAY[$2], 'earlier_build', 12, $3, 'earlier build', '[]'::jsonb, 'earlier build record')`, e.b, e.day, e.old.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.tick(t)
	var rkey string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT object_key FROM cold_late_completions WHERE mode = 'earlier_build'`).Scan(&rkey); err != nil || rkey == "" {
		t.Fatalf("hazırlık: kayıt nesnesi: %q %v", rkey, err)
	}
	b := e.a.Backup
	srv := sftptest.Start(t, "yedekci", "sftp-parolasi")
	cfg := sftpBackupConfig(t, b, srv)
	st, err := b.OffsiteLogsTick(e.ctx, true)
	if err != nil || st.Source != "cold" {
		t.Fatalf("log kopyası turu: %+v %v", st, err)
	}
	if st.AuxFiles != 3 {
		t.Fatalf("rows.parquet + manifest.json + kayıt = 3 yardımcı dosya beklenir: %+v", st)
	}
	dest, err := b.backupDestination(e.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	read := func(key string) []byte {
		t.Helper()
		rc, err := dest.Get(e.ctx, key)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		defer rc.Close()
		var plain io.Reader
		keys := b.readKeys(e.ctx)
		raw, _ := io.ReadAll(rc)
		for _, k := range keys {
			if p, err := backup.Decrypt(bytes.NewReader(raw), k); err == nil {
				if out, err := io.ReadAll(p); err == nil {
					return out
				}
			}
		}
		_ = plain
		t.Fatalf("%s: yedek anahtarıyla açılamadı (şifreli olmalı ve açılabilmeli)", key)
		return nil
	}
	rows := read(destQuarantineDir + "1/rows.parquet.qsb")
	if len(rows) < 8 || string(rows[:4]) != "PAR1" {
		t.Fatalf("karantina dosyası şifresiz açılınca Parquet olmalı: %d bayt", len(rows))
	}
	var man quarantineManifest
	if err := json.Unmarshal(read(destQuarantineDir+"1/manifest.json.qsb"), &man); err != nil || man.ID != 1 || man.Rows != 2 || len(man.Files) != 1 || man.Files[0].Version == "" {
		t.Fatalf("manifest: %+v %v", man, err)
	}
	var rec lateRecordObject
	if err := json.Unmarshal(read(destRecordsDir+strings.TrimPrefix(rkey, lateRecordPrefix)+".qsb"), &rec); err != nil || rec.Mode != lateModeEarlier || rec.Rows != 12 {
		t.Fatalf("geç satır kaydı: %+v %v", rec, err)
	}
	// Encrypted: the raw bytes do not start with the Parquet signature.
	if rc, err := dest.Get(e.ctx, destQuarantineDir+"1/rows.parquet.qsb"); err == nil {
		raw, _ := io.ReadAll(rc)
		rc.Close()
		if bytes.HasPrefix(raw, []byte("PAR1")) || bytes.Contains(raw, []byte("PAR1")) && len(raw) < 100 {
			t.Fatal("SFTP'deki karantina kopyası ŞİFRESİZ")
		}
	}
	// Restore (logs/) does NOT load quarantine.
	objs, _ := dest.List(e.ctx, destLogsDir)
	for _, o := range objs {
		if strings.Contains(o.Key, "quarantine") || strings.Contains(o.Key, "records") {
			t.Fatalf("karantina logs/ altına yazılmamalı: %s", o.Key)
		}
	}
	// Second round: does not rewrite.
	var before time.Time
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT max(copied_at) FROM backup_aux_copies`).Scan(&before)
	st2, err := b.OffsiteLogsTick(e.ctx, true)
	var after time.Time
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT max(copied_at) FROM backup_aux_copies`).Scan(&after)
	if err != nil || st2.AuxFiles != 3 || !after.Equal(before) {
		t.Fatalf("kopyalanmış nesne yeniden yazılmamalı: %+v %v (%s → %s)", st2, err, before, after)
	}
	// A quarantine file written over: the SFTP copy is taken from the pinned version (for a new decision added later too).
}
