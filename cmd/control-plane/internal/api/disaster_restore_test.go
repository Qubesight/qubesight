// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"

	"errors"

	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/backupkey"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/recovery"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Disaster drill (a real locked MinIO, PostgreSQL and ClickHouse): the source install transfers the activity data to the locked store, sets the backup password
// and writes the settings backup to the same store, locked. Then "all the servers are gone": with an EMPTY PostgreSQL and an EMPTY ClickHouse, using only the
// store address + password: (1) the latest backup and the key definition are found, opened with the password, the server keys come from the escrow;
// (2) the settings are restored (the cold tier setting, the record of the transferred blocks, the backup key); (3) the latest days are filled
// from the locked store into ClickHouse and are identical to the source row by row. A wrong password opens nothing.
func TestDisasterRestoreFromLockedStoreWithPassphrase(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	day := now.Add(-48 * time.Hour)
	e := newColdEnv(t, day.Add(3*time.Hour))
	ids := map[string]bool{}
	for i := 0; i < 5; i++ {
		id := uuid.NewString()
		ids[id] = true
		e.insert(t, id, "syslog", "Oracle", "app", "SELECT 1", day.Add(time.Duration(i)*time.Minute), day.Add(time.Duration(i)*time.Minute+time.Second))
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	var exported int64
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT coalesce(sum(rows),0) FROM cold_blocks WHERE kind = $1`, coldtier.KindBlock).Scan(&exported)
	if exported != 5 {
		t.Fatalf("5 satır kilitli depoya aktarılmalı: %d", exported)
	}

	// Source: the backup password + the settings backup in the locked store.
	const pass = "felaket-provasi-parolasi-2026"
	b := e.a.Backup
	b.now = func() time.Time { return now }
	if _, err := b.SetPassphrase(e.ctx, pass, "prova", "tester"); err != nil {
		t.Fatal(err)
	}
	cfg := b.Config(e.ctx)
	cfg.LocalDir, cfg.Method, cfg.PGLockDays = t.TempDir(), BackupMethodMinIO, 1
	if err := b.SaveConfig(e.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	run, err := b.RunPostgres(e.ctx, "manual", "tester")
	if err != nil || run.Detail["passphrase"] != true {
		t.Fatalf("kilitli depoya parolalı yedek: %+v %v", run.Detail, err)
	}
	if mode, until, err := e.st.Retention(e.ctx, backupdest.BackupPrefix+"postgres/"+run.FileName); err != nil || mode != "COMPLIANCE" || !until.After(time.Now()) {
		t.Fatalf("ayar yedeği kilitli olmalı: %s %v %v", mode, until, err)
	}
	// Password check (before the servers are deleted): opens the latest backup; a wrong password opens nothing.
	if chk, err := b.VerifyPassphrase(e.ctx, pass); err != nil || !chk.OK || chk.Backup != "postgres/"+run.FileName || !chk.EscrowMatches || chk.KeyID == "" {
		t.Fatalf("doğru parola sınaması: %+v %v", chk, err)
	}
	if chk, err := b.VerifyPassphrase(e.ctx, "yanlis-parola-0000"); err != nil || chk.OK || chk.Reason != "wrong_passphrase" {
		t.Fatalf("yanlış parola sınaması: %+v %v", chk, err)
	}

	// Disaster: only the store address, bucket, store keys and the password.
	dest, err := backupdest.OpenMinIO(backupdest.MinIOConfig{Endpoint: e.cfg.Endpoint, Bucket: e.cfg.Bucket, AccessKey: e.cfg.AccessKey, SecretKey: e.cfg.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	name, err := recovery.LatestBackup(e.ctx, dest, "")
	if err != nil || name != "postgres/"+run.FileName {
		t.Fatalf("en son yedek bulunmalı: %q %v", name, err)
	}
	open := func() (*bufio.Reader, func()) {
		rc, err := dest.Get(e.ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return bufio.NewReaderSize(rc, 1<<16), func() { rc.Close() }
	}
	br, done := open()
	keyID, err := recovery.ArchiveKeyID(br)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := recovery.UnlockBackup(e.ctx, dest, keyID, "yanlis-parola-0000"); !errors.Is(err, backupkey.ErrWrongPassphrase) {
		t.Fatalf("yanlış parola açmamalı: %v", err)
	}
	key, bundle, err := recovery.UnlockBackup(e.ctx, dest, keyID, pass)
	if err != nil || bundle.Env["GUARDIUM_SECRET_KEY"] == "" {
		t.Fatalf("parolayla yedek ve sunucu anahtarları açılmalı: %v %+v", err, bundle.Env)
	}

	// New install: the settings into an empty PostgreSQL.
	newPG := testutil.Postgres(t)
	rep, err := recovery.RestorePostgresGuarded(e.ctx, newPG, br, key, recovery.SchemaGuard{})
	done()
	if err != nil || len(rep.Problems) != 0 || rep.Rows == 0 {
		t.Fatalf("ayarlar geri yüklenmeli: %+v %v", rep, err)
	}
	var keys, blocks int
	_ = newPG.QueryRow(`SELECT count(*) FROM backup_keys`).Scan(&keys)
	_ = newPG.QueryRow(`SELECT count(*) FROM cold_blocks`).Scan(&blocks)
	if keys != 1 || blocks == 0 {
		t.Fatalf("yedek anahtarı ve kilitli depo kaydı geri gelmeli: anahtar %d, blok %d", keys, blocks)
	}

	// New install: an empty ClickHouse, the latest days from the locked store.
	gm2, conn2 := testGM(t)
	gm2.SetDB(newPG)
	ensureRestoreColumnsForTest(t, conn2)
	a2 := NewAssurance(gm2)
	a2.ColdTier.now = func() time.Time { return now }
	if c, _, err := a2.ColdTier.Config(e.ctx); err != nil || !c.Enabled() || c.Bucket != e.cfg.Bucket {
		t.Fatalf("soğuk katman ayarı geri gelmeli: %+v %v", c, err)
	}
	hot, err := a2.ColdTier.RehydrateHot(e.ctx, 7)
	if err != nil || hot.Rows != 5 {
		t.Fatalf("son günler ClickHouse'a dolmalı: %+v %v", hot, err)
	}
	rows, err := conn2.Query(e.ctx, `SELECT toString(log_id) FROM global_db_activity_logs FINAL`)
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !ids[id] {
			t.Fatalf("beklenmeyen satır: %s", id)
		}
		got++
	}
	rows.Close()
	if got != 5 {
		t.Fatalf("satırlar kaynakla aynı olmalı: %d", got)
	}
	// A second fill produces no duplicate records (the same log_id).
	if _, err := a2.ColdTier.RehydrateHot(e.ctx, 7); err != nil {
		t.Fatal(err)
	}
	var n uint64
	_ = conn2.QueryRow(e.ctx, `SELECT count() FROM global_db_activity_logs FINAL`).Scan(&n)
	if n != 5 {
		t.Fatalf("yeniden doldurma çift kayıt üretmemeli: %d", n)
	}
	// Password state on the new install: the same key as the source.
	if st, err := a2.Backup.KeyStatus(e.ctx); err != nil || !st.Set || st.KeyID != keyID {
		t.Fatalf("yedek parolası yeni kurulumda da geçerli olmalı: %+v %v", st, err)
	}
}

// writerFunc uses a function as an io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
