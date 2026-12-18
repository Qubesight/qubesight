// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// A MinIO upgrade (in place, the same data directory) must not break the locked store. The product's own paths write to the OLD MinIO (10-minute blocks,
// Guardium live rows being finalised, manifests, daily merge + long lock, settings backup, lock probe); MinIO is upgraded; all
// versions stay with the same id/ETag/lock, the content digests match, the lock still does not allow deletion/shortening, the product's verification passes clean. Rollback:
// on first start the new version writes .minio.sys in the new format and the old version cannot open that directory; with the .minio.sys copy taken before the upgrade
// the old version opens (before writing: exactly the same; after writing: every version from before the upgrade is the same, what the new version wrote is not visible but
// not lost). The NEW version is written to (a new day, merge, intervention repair, backup, probe), and when moving forward again everything is in place; a month dropped from the hot
// tier is queried from the locked files.
//
// Requirements: QUBESIGHT_TEST_WORM_S3_* (points at the OLD MinIO; ClickHouse must be able to reach it too), QUBESIGHT_TEST_MINIO_UPGRADE_CMD (takes the .minio.sys
// copy and moves to the NEW version with the same data directory, returns when healthy) and QUBESIGHT_TEST_MINIO_ROLLBACK_CMD (puts the .minio.sys
// copy back and returns to the OLD version). Skipped if absent.
func TestMinIOUpgradeKeepsWORMVault(t *testing.T) {
	up, back := os.Getenv("QUBESIGHT_TEST_MINIO_UPGRADE_CMD"), os.Getenv("QUBESIGHT_TEST_MINIO_ROLLBACK_CMD")
	if up == "" || back == "" {
		t.Skip("QUBESIGHT_TEST_MINIO_UPGRADE_CMD / _ROLLBACK_CMD yok (yerinde MinIO yükseltme sınaması)")
	}
	month := time.Now().UTC().AddDate(0, -3, 0)
	d1 := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	d2 := d1.Add(24 * time.Hour)
	d3 := d1.Add(74 * time.Hour) // after the first stage's clock (d1+72 h): so that no late rows fall into the blocks (empty) transferred until then
	e := newColdEnv(t, d1.Add(72*time.Hour))
	ctx := e.ctx
	rows := 0
	ins := func(source, product, user, sql string, ts time.Time) {
		e.insert(t, uuid.NewString(), source, product, user, sql, ts, ts.Add(time.Minute))
		rows++
	}
	raw, err := minio.New(e.cfg.Endpoint, &minio.Options{Creds: credentials.NewStaticV4(e.cfg.AccessKey, e.cfg.SecretKey, ""), Region: e.cfg.Region})
	if err != nil {
		t.Fatal(err)
	}

	// 1) The OLD MinIO is written to with the product's paths.
	ins("syslog", "Oracle", "A", "SELECT * FROM B", d1)
	ins("syslog", "Oracle", "A", "UPDATE C SET X = 1", d1.Add(time.Second))
	ins("kafka:raw-db-logs", "Guardium", "G", "SELECT 1", d1.Add(2*time.Second)) // Guardium live: finalised into a "fin" block
	ins("filebeat", "MongoDB", "M", "db.x.find({})", d1.Add(20*time.Minute))
	ins("syslog", "PostgreSQL", "P", "DROP TABLE T", d2)
	ins("syslog", "PostgreSQL", "Q", "GRANT ALL ON T TO Q", d2.Add(31*time.Minute))
	exportAndMerge(t, e, "eski MinIO")
	verifyAll(t, e, d1, d3, 2, "eski MinIO")
	day1, day2 := d1.Format("20060102"), d2.Format("20060102")
	for _, day := range []string{day1, day2} {
		var retain *time.Time
		if err := e.s.db().QueryRowContext(ctx, `SELECT retain_until FROM cold_days WHERE day = $1 AND batch = 1`, day).Scan(&retain); err != nil || retain == nil {
			t.Fatalf("%s günlük dosyası yok: %v", day, err)
		}
	}
	bk, err := backupdest.OpenMinIO(backupdest.MinIOConfig{Endpoint: e.cfg.Endpoint, Bucket: e.cfg.Bucket, AccessKey: e.cfg.AccessKey, SecretKey: e.cfg.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	backupBody := "sifreli-yedek-" + uuid.NewString()
	if err := bk.Put(ctx, "postgres/qs-upgrade-1.qsb", strings.NewReader(backupBody), int64(len(backupBody)), time.Now().Add(26*time.Hour)); err != nil {
		t.Fatalf("ayar yedeği: %v", err)
	}
	if _, err := e.st.ProbeImmutable(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	// The product does not use legal hold; that MinIO protects it too is tested separately.
	hold := []byte("legal hold " + uuid.NewString())
	if _, err := raw.PutObject(ctx, e.cfg.Bucket, "probes/legalhold.txt", bytes.NewReader(hold), int64(len(hold)), minio.PutObjectOptions{LegalHold: minio.LegalHoldEnabled, SendContentMd5: true}); err != nil {
		t.Fatal(err)
	}
	// Trial mode (GOVERNANCE) bucket.
	gcfg := e.cfg
	gcfg.Bucket, gcfg.LockMode = "qs-govtest-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:16], coldtier.LockGovernance
	gst, err := coldtier.Open(gcfg)
	if err != nil {
		t.Fatal(err)
	}
	if li, err := gst.Ensure(ctx); err != nil || li.Mode != "GOVERNANCE" {
		t.Fatalf("GOVERNANCE bucket: %+v %v", li, err)
	}
	if err := gst.PutJSON(ctx, "probes/governance.json", map[string]string{"x": "y"}); err != nil {
		t.Fatal(err)
	}

	snap := func(label string) (coldtier.Inventory, coldtier.Inventory, map[string]string) {
		t.Helper()
		inv, err := e.st.TakeInventory(ctx, true)
		if err != nil {
			t.Fatalf("%s envanter: %v", label, err)
		}
		ginv, err := gst.TakeInventory(ctx, true)
		if err != nil {
			t.Fatalf("%s GOVERNANCE envanter: %v", label, err)
		}
		var keys []string
		for _, v := range inv.Versions {
			if v.Latest && !v.DeleteMarker {
				keys = append(keys, v.Key)
			}
		}
		dig, err := e.st.ContentDigests(ctx, keys)
		if err != nil {
			t.Fatalf("%s içerik özetleri: %v", label, err)
		}
		t.Logf("%s: %d sürüm, %d işaret, %d bayt, %d kilitli, %d yasal tutma; kilit %+v; sürümleme %s", label, inv.Objects, inv.Markers, inv.Bytes, inv.Locked, inv.LegalHolds, inv.Lock, inv.Versioning)
		return inv, ginv, dig
	}
	same := func(label string, a, b coldtier.Inventory, ga, gb coldtier.Inventory, da, db map[string]string) {
		t.Helper()
		if d := a.Diff(b, false, 20); len(d) > 0 {
			t.Fatalf("%s: envanter farklı:\n%s", label, strings.Join(d, "\n"))
		}
		if d := ga.Diff(gb, false, 20); len(d) > 0 {
			t.Fatalf("%s: GOVERNANCE envanteri farklı:\n%s", label, strings.Join(d, "\n"))
		}
		if len(da) != len(db) {
			t.Fatalf("%s: içerik özeti sayısı %d → %d", label, len(da), len(db))
		}
		for k, v := range da {
			if db[k] != v {
				t.Fatalf("%s: %s içeriği değişti", label, k)
			}
		}
	}
	inv0, ginv0, dig0 := snap("eski MinIO")
	var unlocked []string
	for _, v := range inv0.Versions {
		// MinIO does not apply the bucket's default lock to an object written with an open legal hold; the hold protects it (enforceLocks tests it).
		if !v.DeleteMarker && !v.LegalHold && !v.Until.After(time.Now()) {
			unlocked = append(unlocked, v.Key+" "+v.Mode)
		}
	}
	if inv0.Lock.Mode != "COMPLIANCE" || inv0.Versioning != "Enabled" || len(unlocked) > 0 || inv0.LegalHolds != 1 {
		t.Fatalf("başlangıç envanteri beklenen gibi değil: kilit %+v sürümleme %s yasal tutma %d kilitsiz %v", inv0.Lock, inv0.Versioning, inv0.LegalHolds, unlocked)
	}

	// 2) In-place upgrade (the .minio.sys copy is taken first). Verification only reads.
	minioSwap(t, up, e.st)
	inv1, ginv1, dig1 := snap("yeni MinIO")
	same("yükseltme", inv0, inv1, ginv0, ginv1, dig0, dig1)
	enforceLocks(t, ctx, raw, e.cfg.Bucket, inv1)
	verifyAll(t, e, d1, d3, 2, "yeni MinIO")
	// GOVERNANCE rule: it is not deleted without the bypass permission.
	for _, v := range ginv1.Versions {
		if err := raw.RemoveObject(ctx, gcfg.Bucket, v.Key, minio.RemoveObjectOptions{VersionID: v.VersionID}); err == nil {
			t.Fatal("GOVERNANCE kilitli sürüm atlama olmadan silinmemeli")
		}
	}

	// 3) Rollback before writing (what is done if the upgrade gate does not pass): on first start the new version writes .minio.sys in the new format, the old version CANNOT open that
	// directory; when the .minio.sys copy taken before the upgrade is put back the old version opens and everything is exactly the same.
	minioSwap(t, back, e.st)
	invB, ginvB, digB := snap("yazmadan geri dönülen eski MinIO")
	same("yazmadan geri dönüş", inv0, invB, ginv0, ginvB, dig0, digB)
	enforceLocks(t, ctx, raw, e.cfg.Bucket, invB)
	verifyAll(t, e, d1, d3, 2, "yazmadan geri dönüş")
	minioSwap(t, up, e.st)
	invU, ginvU, digU := snap("yeniden yükseltilen MinIO")
	same("yeniden yükseltme", inv0, invU, ginv0, ginvU, dig0, digU)

	// 4) The NEW MinIO is written to: a new day is transferred and merged, an intervention on a daily file is repaired, a backup and a probe are written.
	ins("syslog", "Oracle", "R", "ALTER TABLE Z ADD COLUMN W INT", d3)
	ins("kafka:raw-db-logs", "Guardium", "G", "SELECT 2", d3.Add(3*time.Second))
	e.s.now = func() time.Time { return d1.Add(120 * time.Hour) }
	exportAndMerge(t, e, "yeni MinIO")
	verifyAll(t, e, d1, d3, 3, "yeni MinIO yeni gün")
	var dkey, dver string
	if err := e.s.db().QueryRowContext(ctx, `SELECT data_key, data_read_version FROM cold_days WHERE day = $1 AND batch = 1`, day1).Scan(&dkey, &dver); err != nil {
		t.Fatal(err)
	}
	fake := []byte("PAR1 not really parquet")
	if _, err := raw.PutObject(ctx, e.cfg.Bucket, dkey, bytes.NewReader(fake), int64(len(fake)), minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.maintain(ctx, e.cfg, e.st, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("yeni MinIO'da bakım: %v", err)
	}
	var healed string
	if err := e.s.db().QueryRowContext(ctx, `SELECT data_read_version FROM cold_days WHERE day = $1 AND batch = 1`, day1).Scan(&healed); err != nil || healed == dver {
		t.Fatalf("üstüne yazılan günlük dosya yeni MinIO'da onarılmalı: %q %v", healed, err)
	}
	if lv, err := e.st.LatestVersion(ctx, dkey); err != nil || lv != healed {
		t.Fatalf("onarılan sürüm en üstte olmalı: %s %v", lv, err)
	}
	if mode, until, err := e.st.Retention(ctx, dkey); err != nil || mode != "COMPLIANCE" || until.Before(time.Now().Add(36*time.Hour)) {
		t.Fatalf("onarılan kopya uzun kilitli olmalı: %s %v %v", mode, until, err)
	}
	if err := bk.Put(ctx, "postgres/qs-upgrade-2.qsb", strings.NewReader(backupBody), int64(len(backupBody)), time.Now().Add(26*time.Hour)); err != nil {
		t.Fatalf("yeni MinIO'ya ayar yedeği: %v", err)
	}
	if err := bk.Delete(ctx, "postgres/qs-upgrade-2.qsb"); err == nil {
		t.Fatal("yeni MinIO'da kilitli yedek silinmemeli")
	}
	if _, err := e.st.ProbeImmutable(ctx, time.Now()); err != nil {
		t.Fatalf("yeni MinIO kilit sınaması: %v", err)
	}
	verifyAll(t, e, d1, d3, 3, "onarımdan sonra")
	inv2, ginv2, dig2 := snap("yeni MinIO yazdıktan sonra")
	if inv2.Objects <= inv1.Objects {
		t.Fatalf("yeni MinIO'ya yazılmadı: %d → %d", inv1.Objects, inv2.Objects)
	}
	// Every version left from before stays as it was (new versions may be added).
	if d := inv1.Diff(inv2, true, 20); len(d) > 0 {
		t.Fatalf("yeni yazımlar eski sürümleri değiştirdi:\n%s", strings.Join(d, "\n"))
	}

	// 5) Rollback after writing (the documented limit): the old version opens with the .minio.sys copy. MinIO keeps ALL the versions of a key in a single
	// xl.meta: the old versions of a key that the new version wrote (added a new version to) are also unreadable/invisible on the old MinIO - not deleted,
	// all come back when moving forward again. Every key the new version did not touch is exactly the same and locked. That is why the product's upgrade does the rollback
	// only before writing (if the gate does not pass); once writing has started the way is forward.
	touched := map[string]bool{}
	for k, v := range inv2.Versions {
		if _, ok := inv1.Versions[k]; !ok {
			touched[v.Key] = true
		}
	}
	minioSwap(t, back, e.st)
	invE, err := e.st.TakeInventory(ctx, true)
	if err != nil {
		t.Logf("yazdıktan sonra eski MinIO'da tam envanter alınamadı (yeni biçimli nesneler): %v", err)
	}
	pre := coldtier.Inventory{Bucket: inv0.Bucket, Lock: inv0.Lock, Versioning: inv0.Versioning, Versions: map[string]coldtier.VersionInfo{}}
	for k, v := range inv0.Versions {
		if !touched[v.Key] {
			pre.Versions[k] = v
		}
	}
	if d := pre.Diff(invE, true, 20); len(d) > 0 {
		t.Fatalf("yazdıktan sonra geri dönüşte yeni sürümün dokunmadığı sürümler değişti:\n%s", strings.Join(d, "\n"))
	}
	for k, v := range invE.Versions {
		if touched[v.Key] {
			t.Logf("not: yeni sürümün yazdığı anahtar eski MinIO'da görünüyor: %s", k)
		}
	}
	var preKeys []string
	for _, v := range pre.Versions {
		if v.Latest && !v.DeleteMarker {
			preKeys = append(preKeys, v.Key)
		}
	}
	if digE, err := e.st.ContentDigests(ctx, preKeys); err != nil {
		t.Fatalf("yükseltme öncesi nesneler eski MinIO'da okunmalı: %v", err)
	} else {
		for _, k := range preKeys {
			if digE[k] != dig0[k] {
				t.Fatalf("%s içeriği değişti", k)
			}
		}
	}
	enforceLocks(t, ctx, raw, e.cfg.Bucket, pre)
	t.Logf("yazdıktan sonra geri dönüş: eski MinIO'da %d/%d sürüm görünüyor; yeni sürümün dokunduğu %d anahtar görünmüyor", len(invE.Versions), len(inv2.Versions), len(touched))

	// 6) Upgrade again: everything is in place including what the new version wrote; a month dropped from the hot tier is queried from the locked files.
	minioSwap(t, up, e.st)
	inv4, ginv4, dig4 := snap("ileri dönülen yeni MinIO")
	same("ileri dönüş", inv2, inv4, ginv2, ginv4, dig2, dig4)
	enforceLocks(t, ctx, raw, e.cfg.Bucket, inv4)
	verifyAll(t, e, d1, d3, 3, "ileri dönüş")
	part := d1.Format("200601")
	if ok, why := e.s.HotDropAllowed(ctx, e.cfg, part); !ok {
		t.Fatalf("ay düşürülebilmeli: %s", why)
	}
	if err := e.gm.Repo.Conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ?", part); err != nil {
		t.Fatal(err)
	}
	e.s.NoteHotDrop(ctx, part)
	from, to := d1.Add(-time.Hour).Format("2006-01-02 15:04:05"), d3.Add(time.Hour).Format("2006-01-02 15:04:05")
	qctx := e.gm.withColdRange(ctx, from, to)
	var n uint64
	q := "SELECT count() FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"
	if err := e.gm.Repo.Conn.QueryRow(qctx, coldSQL(qctx, q), from, to).Scan(&n); err != nil || int(n) != rows {
		t.Fatalf("düşen ay kilitli dosyalardan: %d (beklenen %d) %v", n, rows, err)
	}
	if !coldUsed(qctx) {
		t.Fatal("soğuk kaynak kullanılmalı")
	}
	// GOVERNANCE: the root identity with the bypass permission can delete (the known behaviour of trial mode is the same after the upgrade).
	for _, v := range ginv4.Versions {
		if err := raw.RemoveObject(ctx, gcfg.Bucket, v.Key, minio.RemoveObjectOptions{VersionID: v.VersionID, GovernanceBypass: true}); err != nil {
			t.Fatalf("GOVERNANCE atlama ile silme: %v", err)
		}
	}
}

// verifyAll runs the product's verification for the whole day range (not rotating): every block and every daily file is compared with ClickHouse by log_id
// matching; there must be no violation and wantDays days must have been checked.
func verifyAll(t *testing.T, e coldEnv, first, last time.Time, wantDays int64, label string) {
	t.Helper()
	from, to := first.Truncate(24*time.Hour), last.Truncate(24*time.Hour).Add(48*time.Hour)
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", from, to)
	if err != nil || run.Violations != 0 || run.Error != "" || run.Days != wantDays || run.OK == 0 {
		t.Fatalf("%s doğrulaması: %+v %v\n%s", label, run, err, coldDebug(t, e))
	}
	t.Logf("%s doğrulaması: %d blok, %d gün, %d tamam, 0 ihlal", label, run.Blocks, run.Days, run.OK)
}

// coldDebug is a summary of the block and day records for the failure message.
func coldDebug(t *testing.T, e coldEnv) string {
	t.Helper()
	var b strings.Builder
	rows, err := e.s.db().QueryContext(e.ctx, `SELECT kind, block_start, rows, status, days, merged_days FROM cold_blocks WHERE rows > 0 ORDER BY block_start, kind`)
	if err == nil {
		for rows.Next() {
			var kind, status string
			var start time.Time
			var n int64
			var days, merged pq.StringArray
			if rows.Scan(&kind, &start, &n, &status, &days, &merged) == nil {
				fmt.Fprintf(&b, "%s %s rows=%d %s days=%v merged=%v\n", kind, start.Format(time.RFC3339), n, status, days, merged)
			}
		}
		rows.Close()
	}
	rows, err = e.s.db().QueryContext(e.ctx, `SELECT day, batch, rows FROM cold_days ORDER BY day, batch`)
	if err == nil {
		for rows.Next() {
			var day string
			var batch int
			var n int64
			if rows.Scan(&day, &batch, &n) == nil {
				fmt.Fprintf(&b, "day %s batch %d rows %d\n", day, batch, n)
			}
		}
		rows.Close()
	}
	fmt.Fprintf(&b, "now=%s\n", e.s.now().UTC().Format(time.RFC3339))
	return b.String()
}

// exportAndMerge: the product's order - round (block transfer + finalisation) -> block verification -> round (daily merge of the verified blocks).
func exportAndMerge(t *testing.T, e coldEnv, label string) {
	t.Helper()
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatalf("%s aktarım: %v", label, err)
	}
	// Verification checks a limited number of blocks per round (a fake clock produces hundreds of empty blocks): until no full block is left waiting.
	for i := 0; ; i++ {
		if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Violations != 0 || run.Error != "" {
			t.Fatalf("%s blok doğrulaması: %+v %v", label, run, err)
		}
		var pending int
		if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_blocks WHERE rows > 0 AND status = 'pending'`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 {
			break
		}
		if i == 30 {
			t.Fatalf("%s: %d dolu blok doğrulanmadı\n%s", label, pending, coldDebug(t, e))
		}
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatalf("%s birleştirme: %v", label, err)
	}
}

// minioSwap changes the MinIO version with the given command and waits until the store responds again.
func minioSwap(t *testing.T, cmd string, st *coldtier.Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sh", "-c", cmd).CombinedOutput()
	t.Logf("sürüm değişimi: %s", strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("sürüm değişimi başarısız: %v", err)
	}
	for i := 0; i < 30; i++ {
		if li, err := st.Inspect(ctx); err == nil && li.LockEnabled {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatal("MinIO sürüm değişiminden sonra yanıt vermedi")
}

// enforceLocks: every COMPLIANCE-locked data version (even by version id, even with the bypass flag) cannot be deleted, its lock cannot be shortened, its mode
// cannot be changed to GOVERNANCE; the hold of a version with a legal hold has not been lifted.
func enforceLocks(t *testing.T, ctx context.Context, raw *minio.Client, bucket string, inv coldtier.Inventory) {
	t.Helper()
	checked, held := 0, 0
	for _, v := range inv.Versions {
		if v.LegalHold && !v.DeleteMarker {
			st, err := raw.GetObjectLegalHold(ctx, bucket, v.Key, minio.GetObjectLegalHoldOptions{VersionID: v.VersionID})
			if err != nil || st == nil || *st != minio.LegalHoldEnabled {
				t.Fatalf("yasal tutma kalkmış: %s %v", v.Key, err)
			}
			if err := raw.RemoveObject(ctx, bucket, v.Key, minio.RemoveObjectOptions{VersionID: v.VersionID, GovernanceBypass: true}); err == nil {
				t.Fatalf("yasal tutmalı sürüm silindi: %s (%s)", v.Key, v.VersionID)
			}
			held++
		}
		if v.DeleteMarker || v.Mode != "COMPLIANCE" || !v.Until.After(time.Now()) {
			continue
		}
		if err := raw.RemoveObject(ctx, bucket, v.Key, minio.RemoveObjectOptions{VersionID: v.VersionID}); err == nil {
			t.Fatalf("kilitli sürüm silindi: %s (%s)", v.Key, v.VersionID)
		}
		if err := raw.RemoveObject(ctx, bucket, v.Key, minio.RemoveObjectOptions{VersionID: v.VersionID, GovernanceBypass: true}); err == nil {
			t.Fatalf("COMPLIANCE sürüm atlama bayrağıyla silindi: %s (%s)", v.Key, v.VersionID)
		}
		shorter, comp, gov := time.Now().Add(time.Hour).UTC().Truncate(time.Second), minio.Compliance, minio.Governance
		if v.Until.After(shorter.Add(time.Minute)) {
			if err := raw.PutObjectRetention(ctx, bucket, v.Key, minio.PutObjectRetentionOptions{VersionID: v.VersionID, Mode: &comp, RetainUntilDate: &shorter}); err == nil {
				t.Fatalf("COMPLIANCE kilit kısaltıldı: %s (%s)", v.Key, v.VersionID)
			}
		}
		until := v.Until
		if err := raw.PutObjectRetention(ctx, bucket, v.Key, minio.PutObjectRetentionOptions{VersionID: v.VersionID, Mode: &gov, RetainUntilDate: &until}); err == nil {
			t.Fatalf("COMPLIANCE kilit GOVERNANCE'a çevrildi: %s (%s)", v.Key, v.VersionID)
		}
		checked++
	}
	if checked == 0 || held == 0 {
		t.Fatalf("sınanacak kilitli sürüm yok (%d kilitli, %d yasal tutma)", checked, held)
	}
	t.Logf("%d kilitli sürümde silme/kısaltma/kip değişikliği, %d yasal tutmalı sürümde silme reddedildi", checked, held)
}
