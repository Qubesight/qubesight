// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/s3lite/s3litetest"
	"github.com/qubesight/control-plane/internal/testutil"
)

type backupEnv struct {
	t     *testing.T
	pg    *sql.DB
	audit *AuditService
	a     *Assurance
	s     *BackupService
	dir   string
	clock time.Time
}

func newBackupEnv(t *testing.T) *backupEnv {
	t.Helper()
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	audit := NewAuditService(func() *sql.DB { return pg })
	a := &Assurance{GM: gm, Audit: audit, Notify: NewNotifyService(func() *sql.DB { return pg }, audit)}
	a.ColdTier = NewColdTierService(a)
	a.Backup = NewBackupService(a)
	e := &backupEnv{t: t, pg: pg, audit: audit, a: a, s: a.Backup, dir: t.TempDir(), clock: time.Date(2026, 10, 14, 2, 30, 0, 0, time.UTC)}
	e.s.now = func() time.Time { return e.clock }
	cfg := DefaultBackupConfig()
	cfg.LocalDir = e.dir
	cfg.ScheduleMode, cfg.Timezone = "daily", "UTC"
	if err := e.s.SaveConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	// Let there be real data in the chain: signed self-audit events.
	for i := 0; i < 25; i++ {
		if _, err := audit.Record(context.Background(), AuditEvent{Category: AuditCatConfig, Action: "seed_event", Actor: "tester", ActorRole: "admin", AuthMethod: "session", TargetID: string(rune('a' + i%26)), Details: map[string]any{"n": i, "txt": "Türkçe çğıöşü"}}); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *backupEnv) advance(d time.Duration) { e.clock = e.clock.Add(d) }

func (e *backupEnv) setConfig(mut func(*BackupConfig)) {
	e.t.Helper()
	cfg := e.s.Config(context.Background())
	mut(&cfg)
	if err := e.s.SaveConfig(context.Background(), cfg); err != nil {
		e.t.Fatal(err)
	}
}

func TestNextDueSchedule(t *testing.T) {
	utc := func(h, m int, d int) time.Time { return time.Date(2026, 10, d, h, m, 0, 0, time.UTC) }
	daily := DefaultBackupConfig()
	daily.Timezone, daily.DailyAt = "UTC", "02:30"
	// No run at all -> immediately.
	if due := NextDue(daily, time.Time{}, utc(10, 0, 14)); !due.Equal(utc(10, 0, 14)) {
		t.Fatalf("ilk koşu hemen olmalı: %v", due)
	}
	// Today's schedule has passed, the last run was yesterday 02:30 -> today's 02:30 is due (immediately).
	if due := NextDue(daily, utc(2, 30, 13), utc(3, 0, 14)); !due.Equal(utc(2, 30, 14)) || due.After(utc(3, 0, 14)) {
		t.Fatalf("zamanı gelmiş: %v", due)
	}
	// Today's schedule has run -> tomorrow 02:30.
	if due := NextDue(daily, utc(2, 31, 14), utc(5, 0, 14)); !due.Equal(utc(2, 30, 15)) {
		t.Fatalf("yarın: %v", due)
	}
	// Before the scheduled time, the last run after yesterday's schedule -> today 02:30.
	if due := NextDue(daily, utc(2, 31, 13), utc(1, 0, 14)); !due.Equal(utc(2, 30, 14)) {
		t.Fatalf("henüz değil: %v", due)
	}
	// A missed run (the machine was off): ran 3 days ago -> immediately.
	if due := NextDue(daily, utc(2, 30, 11), utc(9, 0, 14)); due.After(utc(9, 0, 14)) {
		t.Fatalf("kaçırılan koşu hemen yapılmalı: %v", due)
	}
	// Time zone: Istanbul 02:30 = 23:30 UTC (the previous day).
	ist := daily
	ist.Timezone = "Europe/Istanbul"
	if due := NextDue(ist, utc(23, 31, 13), utc(23, 0, 14)); !due.Equal(utc(23, 30, 14)) { // 14 October 02:30 TRT = 13 October 23:30 UTC -> next 14 October 23:30 UTC
		t.Fatalf("saat dilimi: %v", due)
	}
	interval := daily
	interval.ScheduleMode, interval.IntervalHours = "interval", 6
	if due := NextDue(interval, utc(1, 0, 14), utc(2, 0, 14)); !due.Equal(utc(7, 0, 14)) {
		t.Fatalf("aralık: %v", due)
	}
	off := daily
	off.Enabled = false
	if due := NextDue(off, time.Time{}, utc(1, 0, 14)); !due.IsZero() {
		t.Fatalf("kapalıyken planlanmaz: %v", due)
	}
}

func TestBackupConfigValidationAndSecretEncryption(t *testing.T) {
	good := DefaultBackupConfig()
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*BackupConfig){
		"saat":      func(c *BackupConfig) { c.DailyAt = "25:99" },
		"mod":       func(c *BackupConfig) { c.ScheduleMode = "weekly" },
		"aralık":    func(c *BackupConfig) { c.ScheduleMode, c.IntervalHours = "interval", 0 },
		"dilim":     func(c *BackupConfig) { c.Timezone = "Mars/Olympus" },
		"saklama":   func(c *BackupConfig) { c.RetentionCount = 0 },
		"dizin":     func(c *BackupConfig) { c.LocalDir = " " },
		"rpo":       func(c *BackupConfig) { c.RPOHours = 0 },
		"s3 eksik":  func(c *BackupConfig) { c.S3.Enabled = true },
		"ch s3 yok": func(c *BackupConfig) { c.ClickHouse.Enabled = true },
		"ch kapsam": func(c *BackupConfig) {
			c.S3 = S3Target{Enabled: true, Endpoint: "http://x", Bucket: "b", AccessKey: "a"}
			c.ClickHouse = CHTarget{Enabled: true, Scope: "everything"}
		},
	}
	for name, mut := range bad {
		c := DefaultBackupConfig()
		mut(&c)
		if c.Validate() == nil {
			t.Errorf("%s: reddedilmeli", name)
		}
	}
}

func TestBackupRunLocalAndS3VerifyRetentionAndAudit(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	fake := s3litetest.Start(t)
	e.setConfig(func(c *BackupConfig) {
		c.S3 = S3Target{Enabled: true, Endpoint: fake.Client.Endpoint, Bucket: "dr-bucket", Prefix: "qs", AccessKey: "AK", SecretKey: "SK", PathStyle: true}
		c.RetentionCount = 2
	})
	// The secret key is encrypted in storage; there is no plain text when the configuration is read.
	var stored string
	if err := e.pg.QueryRow(`SELECT value::text FROM system_settings WHERE key = 'backup_config'`).Scan(&stored); err != nil || strings.Contains(stored, `"SK"`) || !strings.Contains(stored, "secret_key_enc") {
		t.Fatalf("S3 gizli anahtarı şifreli saklanmalı: %s", stored)
	}

	run, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil || run.Status != "success" || run.SizeBytes == 0 || run.Tables < 20 || len(run.Destinations) != 2 {
		t.Fatalf("yedek: %+v %v", run, err)
	}
	if run.VerifyOK == nil || !*run.VerifyOK {
		t.Fatalf("yedek hemen doğrulanmalı: %+v", run.VerifySummary)
	}
	vs := run.VerifySummary
	if ac, ok := vs["audit_chain"].(map[string]any); !ok || ac["ok"] != true || ac["rows"].(float64) < 25 {
		t.Fatalf("yedeğin içindeki self-audit zinciri doğrulanmalı: %v", vs)
	}
	if hm := vs["head_matches_live"].(map[string]any); hm["audit"] != true {
		t.Fatalf("yedeğin zincir başı canlı zincirle tutarlı olmalı: %v", hm)
	}
	// The local file and the S3 object are the same bytes, the same SHA-256; the content is encrypted.
	local, err := os.ReadFile(filepath.Join(e.dir, run.FileName))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(local)
	if hex.EncodeToString(sum[:]) != run.SHA256 {
		t.Fatal("kayıtlı SHA-256 dosyayla uyuşmuyor")
	}
	remote := fake.Objects()["dr-bucket/qs/postgres/"+run.FileName]
	if !bytes.Equal(remote, local) {
		t.Fatalf("S3 kopyası yerel dosyayla aynı olmalı (%d/%d bayt)", len(remote), len(local))
	}
	if bytes.Contains(local, []byte("seed_event")) || bytes.Contains(local, []byte("Türkçe")) {
		t.Fatal("yedek şifreli olmalı")
	}
	if fake.BadSignatures() != 0 {
		t.Fatal("S3 istekleri geçerli imzalı olmalı")
	}

	// Retention: 4 more backups -> only the last 2 locally and in S3.
	var names []string
	names = append(names, run.FileName)
	for i := 0; i < 3; i++ {
		e.advance(time.Hour)
		r, err := e.s.RunPostgres(ctx, "schedule", "system")
		if err != nil || r.Status != "success" {
			t.Fatalf("yedek %d: %+v %v", i, r, err)
		}
		names = append(names, r.FileName)
	}
	entries, _ := os.ReadDir(e.dir)
	var localNames []string
	for _, f := range entries {
		localNames = append(localNames, f.Name())
	}
	if len(localNames) != 2 || localNames[0] != names[2] || localNames[1] != names[3] {
		t.Fatalf("yerelde son 2 yedek kalmalı: %v (üretilen %v)", localNames, names)
	}
	remoteKeys := 0
	for k := range fake.Objects() {
		if strings.HasPrefix(k, "dr-bucket/qs/postgres/") {
			remoteKeys++
		}
	}
	if remoteKeys != 2 {
		t.Fatalf("S3'te son 2 yedek kalmalı: %d", remoteKeys)
	}

	// Self-audit: completed backups are recorded with the summary and chain heads (can be forwarded to the SIEM).
	_ = e.audit.Flush(ctx)
	evs, _, _ := e.audit.List(ctx, AuditFilter{Actions: []string{"backup_completed"}, Limit: 20})
	if len(evs) != 4 || evs[0].Details["sha256"] == "" || evs[0].Details["chain_heads"] == nil {
		t.Fatalf("backup_completed olayları: %d %v", len(evs), evs)
	}
	runs, _ := e.s.Runs(ctx, "postgres", 10)
	if len(runs) != 4 || runs[0].ID < runs[3].ID {
		t.Fatalf("koşu geçmişi: %d", len(runs))
	}
}

func TestBackupFailureModesAreRecordedHonestly(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	fake := s3litetest.Start(t)
	e.setConfig(func(c *BackupConfig) {
		c.S3 = S3Target{Enabled: true, Endpoint: fake.Client.Endpoint, Bucket: "b", Prefix: "qs", AccessKey: "AK", SecretKey: "YANLIŞ", PathStyle: true}
	})
	// Wrong S3 secret key: a local backup is taken but the run counts as FAILED (no remote copy).
	run, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err == nil || run.Status != "failed" || !strings.Contains(run.Error, "S3") {
		t.Fatalf("S3 hatası başarısız koşu olmalı: %+v %v", run, err)
	}
	if len(run.Destinations) != 2 || run.Destinations[0]["ok"] != true || run.Destinations[1]["ok"] != false {
		t.Fatalf("hedef durumları dürüst olmalı: %v", run.Destinations)
	}
	_ = e.audit.Flush(ctx)
	if evs, _, _ := e.audit.List(ctx, AuditFilter{Actions: []string{"backup_failed"}}); len(evs) != 1 || evs[0].Severity != "high" || evs[0].Outcome != "failure" {
		t.Fatalf("backup_failed olayı: %+v", evs)
	}

	// Key mismatch: a backup encrypted with another key cannot be verified.
	e.setConfig(func(c *BackupConfig) { c.S3.Enabled = false })
	good, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil {
		t.Fatal(err)
	}
	// The backup was taken with the (default) password's key; a server that does not know that key (another server key) cannot verify it.
	if _, err := e.s.db().ExecContext(ctx, `ALTER TABLE backup_keys RENAME TO backup_keys_hidden`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BACKUP_ENCRYPTION_KEY", "başka-bir-anahtar")
	if _, err := e.s.VerifyFile(ctx, filepath.Join(e.dir, good.FileName)); err == nil || !strings.Contains(err.Error(), "anahtar") {
		t.Fatalf("yanlış anahtar: %v", err)
	}
	t.Setenv("BACKUP_ENCRYPTION_KEY", "")
	if _, err := e.s.db().ExecContext(ctx, `ALTER TABLE backup_keys_hidden RENAME TO backup_keys`); err != nil {
		t.Fatal(err)
	}

	// Corrupted file: verification fails.
	path := filepath.Join(e.dir, good.FileName)
	data, _ := os.ReadFile(path)
	data[len(data)/2] ^= 0x5a
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if vr, err := e.s.VerifyFile(ctx, path); err == nil || vr.OK {
		t.Fatalf("bozuk dosya doğrulanmamalı: %+v %v", vr, err)
	}
	// If the backup directory cannot be written the run fails and is recorded.
	e.setConfig(func(c *BackupConfig) { c.LocalDir = filepath.Join(path, "alt") }) // there cannot be a directory under a file
	if r, err := e.s.RunPostgres(ctx, "manual", "tester"); err == nil || r.Status != "failed" {
		t.Fatalf("yazılamayan dizin: %+v %v", r, err)
	}
}

func TestRestoreDrillRecordsRTOAndRejectsTamperedHistory(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	run, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err != nil {
		t.Fatal(err)
	}
	e.advance(90 * time.Minute) // RPO: backup 90 min ago
	dr, err := e.s.RunRestoreDrill(ctx, 0, "tester")
	if err != nil || !dr.OK || dr.BackupRunID != run.ID || dr.Rows < 25 || dr.DrillID == 0 || dr.DurationSec <= 0 {
		t.Fatalf("prova: %+v %v", dr, err)
	}
	if dr.Verify["audit_chain"] == nil {
		t.Fatalf("prova zinciri doğrulamalı: %v", dr.Verify)
	}
	if dr.RPOMinutes < 89 || dr.RPOMinutes > 91 {
		t.Fatalf("ölçülen RPO ≈ 90 dk olmalı: %v", dr.RPOMinutes)
	}
	var result, kind string
	var rto float64
	if err := e.pg.QueryRow(`SELECT result, drill_type, measured_rto_minutes FROM dr_drills WHERE id = $1`, dr.DrillID).Scan(&result, &kind, &rto); err != nil || result != "pass" || kind != "restore" || rto <= 0 {
		t.Fatalf("tatbikat kaydı: %s %s %v %v", result, kind, rto, err)
	}
	// No temporary schema left.
	var n int
	if err := e.pg.QueryRow(`SELECT count(*) FROM information_schema.schemata WHERE schema_name LIKE 'qs_drill_%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("geçici şema silinmeli: %d", n)
	}
	// Drill records are append-only.
	if _, err := e.pg.Exec(`UPDATE dr_drills SET result = 'pass'`); err == nil {
		t.Fatal("dr_drills UPDATE engellenmeli")
	}
	if _, err := e.pg.Exec(`DELETE FROM dr_drills`); err == nil {
		t.Fatal("dr_drills DELETE engellenmeli")
	}

	// If the self-audit history was tampered with (the trigger disabled and an event changed) the backup taken CATCHES it:
	// the backup does not silently carry a corrupted history, the rehearsal fails.
	if _, err := e.pg.Exec(`ALTER TABLE audit_events DISABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pg.Exec(`UPDATE audit_events SET actor = 'saldırgan' WHERE seq = 10`); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	bad, err := e.s.RunPostgres(ctx, "manual", "tester")
	if err == nil || bad.Status != "failed" || !strings.Contains(bad.Error, "denetim kaydı zinciri bozuk") {
		t.Fatalf("kurcalanmış zincirli yedek başarısız olmalı: %+v %v", bad, err)
	}
	if bad.VerifyOK == nil || *bad.VerifyOK {
		t.Fatalf("doğrulama sonucu başarısız kaydedilmeli: %+v", bad.VerifyOK)
	}
	// Its rehearsal also fails on the same backup.
	dr, err = e.s.RunRestoreDrill(ctx, bad.ID, "tester")
	if err != nil || dr.OK || !strings.Contains(strings.Join(dr.Problems, " "), "zinciri bozuk") {
		t.Fatalf("bozuk yedek provası başarısız olmalı: %+v %v", dr, err)
	}
}

func TestBackupTickRunsDueBackupsAndDrills(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	e.setConfig(func(c *BackupConfig) { c.DrillIntervalDays = 7 })
	// The drill record is stamped with the database time (NOW()), while the scheduler reads the fake clock. If the fake clock is bound to a fixed calendar day
	// (2026-10-14) the 7-day interval shifts relative to the real date and the test breaks by itself days later; so
	// we set the fake clock to today's 02:30 (the backup time). The difference between real and fake clock is at most one day.
	e.clock = time.Now().UTC().Truncate(24 * time.Hour).Add(2*time.Hour + 30*time.Minute)
	// First tick: no backup at all -> a backup is taken; then a restore rehearsal is done.
	e.s.Tick(ctx)
	runs, _ := e.s.Runs(ctx, "postgres", 10)
	if len(runs) != 1 || runs[0].Trigger != "schedule" || runs[0].Status != "success" {
		t.Fatalf("planlı yedek: %+v", runs)
	}
	var drills int
	_ = e.pg.QueryRow(`SELECT count(*) FROM dr_drills WHERE source = 'auto'`).Scan(&drills)
	if drills != 1 {
		t.Fatalf("ilk yedekten sonra prova: %d", drills)
	}
	// Second tick on the same day: no new work.
	e.advance(10 * time.Minute)
	e.s.Tick(ctx)
	if runs, _ = e.s.Runs(ctx, "postgres", 10); len(runs) != 1 {
		t.Fatalf("zamanı gelmeden yedek alınmamalı: %d", len(runs))
	}
	// The next day after 02:30: a new backup; the rehearsal interval (7 days) has not elapsed.
	e.advance(24 * time.Hour)
	e.s.Tick(ctx)
	if runs, _ = e.s.Runs(ctx, "postgres", 10); len(runs) != 2 {
		t.Fatalf("ertesi gün yedek: %d", len(runs))
	}
	_ = e.pg.QueryRow(`SELECT count(*) FROM dr_drills WHERE source = 'auto'`).Scan(&drills)
	if drills != 1 {
		t.Fatalf("prova aralığı dolmadan yeni prova yapılmamalı: %d", drills)
	}
	// The rehearsal repeats after 8 days.
	e.advance(8 * 24 * time.Hour)
	e.s.Tick(ctx)
	_ = e.pg.QueryRow(`SELECT count(*) FROM dr_drills WHERE source = 'auto'`).Scan(&drills)
	if drills != 2 {
		t.Fatalf("prova tekrarı: %d", drills)
	}
	// When disabled no backup is taken.
	e.setConfig(func(c *BackupConfig) { c.Enabled = false })
	before, _ := e.s.Runs(ctx, "postgres", 50)
	e.advance(48 * time.Hour)
	e.s.Tick(ctx)
	if after, _ := e.s.Runs(ctx, "postgres", 50); len(after) != len(before) {
		t.Fatal("devre dışıyken yedek alınmamalı")
	}
}

// ClickHouse BACKUP/RESTORE end to end: needs a real ClickHouse and an S3-compatible store (MinIO).
// It is skipped if QUBESIGHT_TEST_S3_ENDPOINT (+ _ACCESS_KEY/_SECRET_KEY, optional _CH_ENDPOINT: the address ClickHouse will reach) is absent.
func TestClickHouseBackupToS3AndRestoreVerification(t *testing.T) {
	ep := os.Getenv("QUBESIGHT_TEST_S3_ENDPOINT")
	if ep == "" {
		t.Skip("QUBESIGHT_TEST_S3_ENDPOINT tanımlı değil")
	}
	ctx := context.Background()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	audit := NewAuditService(func() *sql.DB { return pg })
	a := &Assurance{GM: gm, Audit: audit, Notify: NewNotifyService(func() *sql.DB { return pg }, audit)}
	a.ColdTier = NewColdTierService(a)
	a.Backup = NewBackupService(a)
	s := a.Backup

	if err := conn.Exec(ctx, `CREATE TABLE qs_bk_cfg (k String, v String) ENGINE = MergeTree ORDER BY k`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO qs_bk_cfg SELECT toString(number), concat('değer-', toString(number)) FROM numbers(250)`); err != nil {
		t.Fatal(err)
	}
	prefix := "selftest-" + strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	bucket := testS3Bucket()
	cfg := DefaultBackupConfig()
	cfg.LocalDir = t.TempDir()
	cfg.S3 = S3Target{Enabled: true, Endpoint: ep, CHEndpoint: os.Getenv("QUBESIGHT_TEST_S3_CH_ENDPOINT"), Bucket: bucket, Prefix: prefix,
		AccessKey: os.Getenv("QUBESIGHT_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("QUBESIGHT_TEST_S3_SECRET_KEY"), PathStyle: true}
	cfg.ClickHouse = CHTarget{Enabled: true, Scope: "tables", Tables: []string{"qs_bk_cfg"}}
	cfg.RetentionCount = 2
	if err := s.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	cl, _ := s.Config(ctx).s3Client()
	if err := cl.EnsureBucket(ctx, bucket); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		objs, _ := cl.List(context.Background(), bucket, prefix+"/")
		for _, o := range objs {
			_ = cl.Delete(context.Background(), bucket, o.Key)
		}
	})
	run, err := s.RunClickHouse(ctx, "manual", "tester")
	if err != nil || run.Status != "success" || run.Tables != 1 || run.SizeBytes == 0 {
		t.Fatalf("ClickHouse yedeği: %+v %v", run, err)
	}
	if run.VerifyOK == nil || !*run.VerifyOK || run.VerifySummary["restored_rows"].(float64) != 250 || run.VerifySummary["restore_status"] != "RESTORED" {
		t.Fatalf("geri yükleme doğrulaması: %v", run.VerifySummary)
	}
	if run.Detail["clickhouse_backup_id"] == "" || run.Detail["objects"].(float64) < 1 {
		t.Fatalf("ayrıntı: %v", run.Detail)
	}
	// Did verification leave the temporary table?
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.tables WHERE database = currentDatabase() AND startsWith(name, 'qs_restore_check_')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("geçici tablo kalmamalı: %d %v", n, err)
	}
	// The secret key must not appear in any record.
	raw, _ := json.Marshal(run)
	if strings.Contains(string(raw), cfg.S3.SecretKey) && cfg.S3.SecretKey != "" {
		t.Fatal("koşu kaydı S3 gizli anahtarını içeriyor")
	}
	// Retention: 3 backups -> only the last 2 ClickHouse backups remain.
	for i := 0; i < 2; i++ {
		time.Sleep(1100 * time.Millisecond)
		if _, err := s.RunClickHouse(ctx, "schedule", "system"); err != nil {
			t.Fatal(err)
		}
	}
	objs, _ := cl.List(ctx, bucket, prefix+"/clickhouse/")
	dirs := map[string]bool{}
	for _, o := range objs {
		parts := strings.Split(strings.TrimPrefix(o.Key, prefix+"/clickhouse/"), "/")
		dirs[parts[0]] = true
	}
	if len(dirs) != 2 {
		t.Fatalf("ClickHouse saklama: %d yedek kaldı (%v)", len(dirs), dirs)
	}
}

// testS3Bucket: the bucket of the ClickHouse backup tests (QUBESIGHT_TEST_S3_BUCKET, qubesight-backups if absent).
func testS3Bucket() string {
	if b := os.Getenv("QUBESIGHT_TEST_S3_BUCKET"); b != "" {
		return b
	}
	return "qubesight-backups"
}

// 2.0.140 clean install (defect D): the drill's inner "verify" block said ok:false with problems [] and tables 0 / rows 0 while the drill itself was
// ok:true. The block was built from a VerifyReport whose OK, Tables and Rows were never filled (only the audit-chain checks ran on it), so the zero values
// were serialised. The inner block must agree with the outer result: ok is false only with at least one problem, the counts are the restored ones, and a
// step that did not run says "skipped" with the reason (both languages) instead of a failure without a cause.
func TestRestoreDrillInnerVerifyAgreesWithTheDrill(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	if _, err := e.s.RunPostgres(ctx, "manual", "tester"); err != nil {
		t.Fatal(err)
	}
	dr, err := e.s.RunRestoreDrill(ctx, 0, "tester")
	if err != nil || !dr.OK {
		t.Fatalf("prova: %+v %v", dr, err)
	}
	if dr.Verify["ok"] != true {
		t.Fatalf("outer ok but inner verify ok = %v (problems %v)", dr.Verify["ok"], dr.Verify["problems"])
	}
	if p, _ := dr.Verify["problems"].([]string); len(p) != 0 {
		t.Fatalf("inner problems: %v", p)
	}
	if dr.Verify["tables"] != dr.Tables || dr.Verify["rows"] != dr.Rows || dr.Tables == 0 || dr.Rows == 0 {
		t.Fatalf("inner counts %v/%v differ from the drill's %d/%d", dr.Verify["tables"], dr.Verify["rows"], dr.Tables, dr.Rows)
	}
}

func TestDrillVerifyBlockIsTruthful(t *testing.T) {
	// restore did not complete: the chain verification could not run -> skipped with a reason, no ok at all (neither true nor a causeless false)
	sk := drillVerifyBlock(nil, errors.New("disk dolu"))
	if sk["skipped"] != true || sk["reason"] == "" || sk["reason_en"] == "" || sk["reason"] == sk["reason_en"] {
		t.Fatalf("skipped block must carry the reason in both languages: %v", sk)
	}
	if _, has := sk["ok"]; has {
		t.Fatalf("a skipped step has no ok: %v", sk)
	}
	// ran, nothing wrong
	good := drillVerifyBlock(&VerifyReport{Problems: []string{}, Tables: 3, Rows: 40}, nil)
	if good["ok"] != true || good["skipped"] == true {
		t.Fatalf("no problems must be ok: %v", good)
	}
	// ran, a problem: ok false AND the problem is listed
	bad := drillVerifyBlock(&VerifyReport{Problems: []string{"zincir bozuk"}, Tables: 3, Rows: 40}, nil)
	if bad["ok"] != false || len(bad["problems"].([]string)) != 1 {
		t.Fatalf("a problem must make it not ok and be listed: %v", bad)
	}
	// invariant over every shape: ok false <=> at least one problem (when it ran)
	for _, p := range [][]string{nil, {}, {"a"}, {"a", "b"}} {
		b := drillVerifyBlock(&VerifyReport{Problems: p}, nil)
		if (b["ok"] == false) != (len(p) > 0) {
			t.Fatalf("ok=%v with %d problems", b["ok"], len(p))
		}
	}
}

// A restore drill on another node holds the cluster lock; a second request must be refused instead of sharing qs_drill (it would drop the running drill's tables
// and the running drill would report "relation qs_drill.<table> does not exist" for every table). When the lock is free the drill runs normally.
func TestRestoreDrillIsSingleInTheClusterAndRunsAfterTheLockIsFree(t *testing.T) {
	e := newBackupEnv(t)
	ctx := context.Background()
	if _, err := e.s.RunPostgres(ctx, "manual", "tester"); err != nil {
		t.Fatal(err)
	}
	other, ok, err := clusterTryLockFenced(ctx, e.pg, lockRestoreDrill) // "the other node"
	if err != nil || !ok {
		t.Fatalf("test ön koşulu: kilit alınamadı: %v %v", ok, err)
	}
	if _, err := e.s.RunRestoreDrill(ctx, 0, "tester"); err == nil || !strings.Contains(err.Error(), "already running") && !strings.Contains(err.Error(), "zaten çalışıyor") {
		t.Fatalf("başka düğümde prova varken ikinci prova reddedilmeli: %v", err)
	}
	other.Release()
	if dr, err := e.s.RunRestoreDrill(ctx, 0, "tester"); err != nil || !dr.OK {
		t.Fatalf("kilit serbestken prova çalışmalı: %+v %v", dr, err)
	}
}
