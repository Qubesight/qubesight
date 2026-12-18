// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupdest/sftptest"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// N3: write-back from the quarantine / record copies on SFTP when the locked store is lost (backup_offsite_aux_restore.go). The lab lock mode is GOVERNANCE so that the test can really "lose" the store
// (deletion with bypass); the product lock is COMPLIANCE and cannot be deleted this way.
func newGovernanceLateEnv(t *testing.T) lateEnv {
	t.Helper()
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnvMode(t, old.Add(72*time.Hour), "GOVERNANCE")
	return lateEnv{coldEnv: e, old: old, day: old.Format("20060102"), b: coldtier.BlockStart(old.Add(time.Minute))}
}

// loseQuarantineObjects: destroys the quarantine objects, the decision record and the persistent late row records (with all their versions) in the locked store = the store was lost.
func loseQuarantineObjects(t *testing.T, e lateEnv, recordKey string) {
	t.Helper()
	for _, k := range []string{quarantineFileKey(1, 1), quarantineManifestKey(1), recordKey} {
		removeAllVersions(t, e, k)
	}
}

func TestColdTierQuarantineAndRecordsRestoredFromTheSFTPCopyAfterLosingTheStore(t *testing.T) {
	testCHHTTP(t)
	e := newGovernanceLateEnv(t)
	e.stopMerges(t)
	e.forgedSealed(t)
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
	if st, err := b.OffsiteLogsTick(e.ctx, true); err != nil || st.AuxFiles != 3 {
		t.Fatalf("SFTP kopyası (rows + manifest + kayıt = 3): %+v %v", st, err)
	}
	dest, err := b.backupDestination(e.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	month := e.old.Format("200601")
	before := e.quarantineFile(t, 1)
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err != nil {
		t.Fatalf("hazırlık: depo sağlamken ay düşürülebilir olmalı: %v", err)
	}

	// On a sound store the write-back touches nothing.
	if rep, err := b.restoreOffsiteAux(e.ctx, dest, b.readKeys(e.ctx)); err != nil || rep.Intact != 1 || rep.Files+rep.Manifests+rep.Records != 0 || len(rep.Failed) != 0 {
		t.Fatalf("sağlam depoda dokunulmamalı: %+v %v", rep, err)
	}

	// THE STORE WAS LOST: PostgreSQL still says 'sealed'.
	loseQuarantineObjects(t, e, rkey)
	e.s.mu.Lock()
	e.s.dropFailedAt = nil
	e.s.mu.Unlock()
	if err := checkQuarantinePins(e.ctx, e.st, []ColdQuarantineFile{before}); err == nil {
		t.Fatal("hazırlık: depo yitirilince sabitlenen sürüm okunamamalı")
	}
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err == nil || !strings.Contains(err.Error(), "karantina") {
		t.Fatalf("depo yitirilince ay düşürülmemeli (karantina nesneleri okunamıyor): %v", err)
	}

	// WRITE-BACK
	rep, err := b.restoreOffsiteAux(e.ctx, dest, b.readKeys(e.ctx))
	if err != nil || len(rep.Failed) != 0 || rep.Files != 1 || rep.Manifests != 1 || rep.Records != 1 || rep.Decisions != 1 {
		t.Fatalf("geri yazma: %+v %v", rep, err)
	}
	after := e.quarantineFile(t, 1)
	if after.Version == "" || after.Version == before.Version || after.ReadVersion != after.Version {
		t.Fatalf("sürüm yeniden sabitlenmeli: önce %q sonra %+v", before.Version, after)
	}
	if err := checkQuarantinePins(e.ctx, e.st, []ColdQuarantineFile{after}); err != nil {
		t.Fatalf("yeni sürümle sürüm denetimi geçmeli: %v", err)
	}
	// Lock: up to the target of the daily files (ColdYears), file + record + late row record.
	target := e.cfg.DailyRetainUntil(time.Now())
	for k, v := range map[string]string{after.Key: after.Version, quarantineManifestKey(1): ""} {
		if mode, until, err := e.st.RetentionOf(e.ctx, k, v); err != nil || mode == "" || until.Before(target) {
			t.Errorf("%s: kilit %q %s hedeften (%s) kısa: %v", k, mode, until, target, err)
		}
	}
	if mode, until, err := e.st.RetentionOf(e.ctx, rkey, ""); err != nil || mode == "" || until.Before(target) {
		t.Errorf("geç satır kaydının kilidi: %q %s %v", mode, until, err)
	}
	// The decision record carries the new versions and is the same as in PostgreSQL.
	var man quarantineManifest
	if found, err := e.st.GetJSON(e.ctx, quarantineManifestKey(1), &man); err != nil || !found || len(man.Files) != 1 || man.Files[0].Version != after.Version || man.Digest == "" {
		t.Fatalf("kayıt: %+v %v %v", man, found, err)
	}
	var pgMver string
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT manifest_version FROM cold_late_exceptions WHERE id = 1`).Scan(&pgMver)
	if lv, _ := e.st.LatestVersion(e.ctx, quarantineManifestKey(1)); pgMver == "" || pgMver != lv {
		t.Fatalf("kayıt sürümü PostgreSQL'de yeniden sabitlenmeli: pg %q depo %q", pgMver, lv)
	}
	var rec lateRecordObject
	if found, err := e.st.GetJSON(e.ctx, rkey, &rec); err != nil || !found || rec.Mode != lateModeEarlier || rec.Rows != 12 {
		t.Fatalf("geç satır kaydı geri yazılmalı: %+v %v %v", rec, found, err)
	}
	// Verification passes, the month can be dropped again.
	e.resetBackoff(t)
	e.s.mu.Lock()
	e.s.dropFailedAt = nil
	e.s.mu.Unlock()
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", e.b.Add(-time.Hour), e.b.Add(time.Hour)); err != nil || run.Error != "" {
		t.Fatalf("geri yazmadan sonra doğrulama TAMAM olmalı: %+v %v", run, err)
	}
	if err := e.s.preDropCheck(e.ctx, e.cfg, month); err != nil {
		t.Fatalf("geri yazmadan sonra ay yeniden düşürülebilir olmalı: %v", err)
	}
	if len(auditActions(t, e.a, "cold_quarantine_restored_from_offsite")) != 1 {
		t.Fatal("geri yazma denetim izine yazılmalı")
	}
	// Second run: touches nothing.
	if rep2, err := b.restoreOffsiteAux(e.ctx, dest, b.readKeys(e.ctx)); err != nil || rep2.Intact != 1 || rep2.Files+rep2.Manifests+rep2.Records != 0 {
		t.Fatalf("ikinci çalıştırma yeniden yazmamalı: %+v %v", rep2, err)
	}

	// A tampered SFTP copy: not written back, PostgreSQL is not touched (no half state).
	loseQuarantineObjects(t, e, rkey)
	if err := dest.Put(e.ctx, destQuarantineDir+"1/rows.parquet.qsb", strings.NewReader("bu bir QubeSight şifreli dosyası değildir"), -1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	rep3, err := b.restoreOffsiteAux(e.ctx, dest, b.readKeys(e.ctx))
	if err != nil || len(rep3.Failed) != 1 || rep3.Files != 0 || rep3.Manifests != 0 {
		t.Fatalf("bozuk kopya Failed'a yazılmalı, hiçbir şey geri yazılmamalı: %+v %v", rep3, err)
	}
	if got := e.quarantineFile(t, 1); got.Version != after.Version {
		t.Fatalf("başarısız geri yazma PostgreSQL'deki sürümü değiştirmemeli: %q != %q", got.Version, after.Version)
	}
}

// If PostgreSQL was lost too (no decision row): written back to the store from the SFTP record, the catalogue catch-up brings the decision back as 'sealed' with its own id.
func TestColdTierQuarantineRestoredFromTheSFTPCopyWhenPostgresLostTheDecisionToo(t *testing.T) {
	testCHHTTP(t)
	e := newGovernanceLateEnv(t)
	e.forgedSealed(t)
	b := e.a.Backup
	srv := sftptest.Start(t, "yedekci", "sftp-parolasi")
	cfg := sftpBackupConfig(t, b, srv)
	if st, err := b.OffsiteLogsTick(e.ctx, true); err != nil || st.AuxFiles != 2 {
		t.Fatalf("SFTP kopyası (rows + manifest): %+v %v", st, err)
	}
	dest, err := b.backupDestination(e.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	oldVer := e.quarantineFile(t, 1).Version
	loseQuarantineObjects(t, e, "late-records/v1/none.json")
	if _, err := e.s.db().ExecContext(e.ctx, `DELETE FROM cold_late_exceptions WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	rep, err := b.restoreOffsiteAux(e.ctx, dest, b.readKeys(e.ctx))
	if err != nil || len(rep.Failed) != 0 || rep.Files != 1 || rep.Manifests != 1 {
		t.Fatalf("geri yazma: %+v %v", rep, err)
	}
	x := e.quarantineFile(t, 1)
	if x.Version == "" || x.Version == oldVer {
		t.Fatalf("karar yeni sürümle geri gelmeli: %+v (eski %s)", x, oldVer)
	}
	xs, _ := e.s.lateExceptions(e.ctx, "id = 1", nil, 1, false)
	if len(xs) != 1 || !xs[0].Sealed {
		t.Fatalf("karar 'mühürlü' geri gelmeli: %+v", xs)
	}
	if err := checkQuarantinePins(e.ctx, e.st, xs[0].Files); err != nil {
		t.Fatalf("sürüm denetimi geçmeli: %v", err)
	}
}

// A day file copy error does NOT hide the auxiliary (quarantine/record) copy error.
func TestOffsiteDayCopyErrorDoesNotMaskTheAuxCopyError(t *testing.T) {
	dayErr, auxErr := errors.New("2026-09-10 günü SFTP'ye yazılamadı"), errors.New("rows.parquet geri okunamadı")
	got := mergeOffsiteErrs(dayErr, auxErr)
	if got == nil || !strings.Contains(got.Error(), dayErr.Error()) || !strings.Contains(got.Error(), auxErr.Error()) || !errors.Is(got, dayErr) {
		t.Fatalf("iki hata da bildirilmeli: %v", got)
	}
	if mergeOffsiteErrs(nil, auxErr) != auxErr || mergeOffsiteErrs(dayErr, nil) != dayErr || mergeOffsiteErrs(nil, nil) != nil {
		t.Fatal("tek hata olduğu gibi dönmeli")
	}
}

// A copy that cannot be read again in the backup location after the write (the write silently vanished) is NOT recorded.
type lossyDest struct{ backupdest.Destination }

func (lossyDest) Put(_ context.Context, _ string, r io.Reader, _ int64, _ time.Time) error {
	_, err := io.Copy(io.Discard, r) // the write looks "successful" but the object is not there
	return err
}

func TestOffsiteCopyIsReadBackBeforeItIsRecorded(t *testing.T) {
	testCHHTTP(t)
	e := newLateEnv(t)
	e.forgedSealed(t)
	b := e.a.Backup
	srv := sftptest.Start(t, "yedekci", "sftp-parolasi")
	cfg := sftpBackupConfig(t, b, srv)
	dest, err := b.backupDestination(e.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	key, _, ok, err := b.writeKey(e.ctx)
	if err != nil || !ok {
		t.Fatalf("yedek anahtarı: %v %v", ok, err)
	}
	st := &OffsiteLogsState{Dest: "test-dest"}
	err = b.offsiteCopyAux(e.ctx, lossyDest{dest}, e.cfg, key, st)
	if err == nil || !strings.Contains(err.Error(), "geri okunamadı") {
		t.Fatalf("kaybolan yazı hata vermeli: %v", err)
	}
	var n int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM backup_aux_copies WHERE dest = 'test-dest'`).Scan(&n)
	if n != 0 {
		t.Fatalf("geri okunamayan kopya KAYDEDİLMEMELİ (aksi halde bir daha kopyalanmaz): %d kayıt", n)
	}
	// On a real target the same call records.
	if err := b.offsiteCopyAux(e.ctx, dest, e.cfg, key, st); err != nil {
		t.Fatal(err)
	}
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM backup_aux_copies WHERE dest = 'test-dest'`).Scan(&n)
	if n != 2 {
		t.Fatalf("rows + manifest kaydedilmeli: %d", n)
	}
}
