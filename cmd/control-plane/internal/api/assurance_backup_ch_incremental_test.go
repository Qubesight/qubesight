// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Incremental ClickHouse backup end to end (real ClickHouse + S3-compatible store):
//   - verification in whole-database scope really runs (it used to be skipped silently),
//   - the second backup is a differential backup based on the full backup and uploads only new parts,
//   - DR restore finds the differential backup (the table definitions are in the base) and brings back all rows,
//   - when the full backup interval elapses a new chain starts, retention deletes the old chain as a whole.
func TestClickHouseIncrementalBackupVerifiedAndRestorableOnDR(t *testing.T) {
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
	clock := time.Now().UTC()
	s.now = func() time.Time { return clock }

	var srcDB string
	if err := conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&srcDB); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `CREATE TABLE qs_inc_events (d Date, x UInt64) ENGINE = MergeTree PARTITION BY toYYYYMM(d) ORDER BY x`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `INSERT INTO qs_inc_events SELECT '2026-09-01', number FROM numbers(200000)`); err != nil {
		t.Fatal(err)
	}
	prefix := "selftest-inc-" + strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	bucket := testS3Bucket()
	cfg := DefaultBackupConfig()
	cfg.LocalDir = t.TempDir()
	cfg.S3 = S3Target{Enabled: true, Endpoint: ep, CHEndpoint: os.Getenv("QUBESIGHT_TEST_S3_CH_ENDPOINT"), Bucket: bucket, Prefix: prefix,
		AccessKey: os.Getenv("QUBESIGHT_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("QUBESIGHT_TEST_S3_SECRET_KEY"), PathStyle: true}
	cfg.ClickHouse = CHTarget{Enabled: true, Scope: "database", Tables: []string{}, Incremental: true, FullEveryDays: 7}
	cfg.RetentionCount = 1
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

	full, err := s.RunClickHouse(ctx, "manual", "tester")
	if err != nil || full.Status != "success" || full.Detail["kind"] != "full" {
		t.Fatalf("tam yedek: %+v %v", full, err)
	}
	if full.VerifyOK == nil || !*full.VerifyOK || full.VerifySummary["restored_rows"].(float64) == 0 {
		t.Fatalf("tüm veritabanı kapsamında doğrulama çalışmalı ve dolu bir tablo geri yüklemeli: %v", full.VerifySummary)
	}

	if err := conn.Exec(ctx, `INSERT INTO qs_inc_events SELECT '2026-10-01', number FROM numbers(1000)`); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Hour)
	inc, err := s.RunClickHouse(ctx, "schedule", "system")
	fullName := strings.TrimSuffix(strings.TrimPrefix(full.FileName, prefix+"/clickhouse/"), "/")
	if err != nil || inc.Status != "success" || inc.Detail["kind"] != "incremental" || inc.Detail["base"] != fullName {
		t.Fatalf("fark yedeği tam yedeğe dayanmalı: %+v %v", inc.Detail, err)
	}
	if inc.VerifyOK == nil || !*inc.VerifyOK {
		t.Fatalf("fark yedeği de doğrulanmalı: %v", inc.VerifySummary)
	}
	if inc.SizeBytes <= 0 || inc.SizeBytes*5 > full.SizeBytes {
		t.Fatalf("fark yedeği yalnız yeni parçaları yüklemeli: fark %d bayt, tam %d bayt", inc.SizeBytes, full.SizeBytes)
	}

	// DR: the newest backup is the differential backup; the tables and the base are read from the content file, the restore brings back all rows.
	src := recovery.S3Source{Endpoint: ep, CHEndpoint: os.Getenv("QUBESIGHT_TEST_S3_CH_ENDPOINT"), Region: "us-east-1", Bucket: bucket, Prefix: prefix,
		AccessKey: cfg.S3.AccessKey, SecretKey: cfg.S3.SecretKey}
	b, err := recovery.LatestClickHouse(ctx, src)
	if err != nil || b.Folder != inc.FileName || b.Base != full.FileName {
		t.Fatalf("DR en yeni yedeği ve tabanını bulmalı: %+v %v (fark %s, tam %s)", b, err, inc.FileName, full.FileName)
	}
	list := recovery.FolderTables(b.Tables, srcDB)
	found := false
	for _, n := range list {
		found = found || n == "qs_inc_events"
	}
	if !found {
		t.Fatalf("fark yedeğinde tablo listesi tabandan gelmeli: %v", list)
	}
	drConn := testutil.ClickHouse(t)
	rep, err := recovery.RestoreClickHouse(ctx, drConn, src, b, srcDB, []string{"qs_inc_events"})
	if err != nil || len(rep.Tables) != 1 || rep.Tables[0].Error != "" || rep.Rows != 201000 {
		t.Fatalf("DR geri yüklemesi: %+v %v", rep, err)
	}

	// Full verification: all data tables of the differential backup are restored into the temporary database, counted and dropped; recorded as a rehearsal.
	s.verifyDiskLimit = 0.01 // as if the disk is not enough: it must not start at all
	if _, err := s.StartFullVerifyCH(ctx, inc.ID, "tester"); !errors.Is(err, ErrVerifyDisk) {
		t.Fatalf("disk yetersizken tam doğrulama başlamamalı: %v", err)
	}
	s.verifyDiskLimit = 99.9
	if _, err := s.StartFullVerifyCH(ctx, inc.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	var vr BackupRun
	for i := 0; i < 120; i++ {
		time.Sleep(500 * time.Millisecond)
		vr, _ = s.GetRun(ctx, inc.ID)
		if vr.VerifySummary["status"] != "running" && vr.VerifySummary["method"] == "tam geri yükleme (geçici veritabanı)" {
			break
		}
	}
	per, _ := vr.VerifySummary["per_table"].(map[string]any)
	ev, _ := per["qs_inc_events"].(map[string]any)
	if vr.VerifyOK == nil || !*vr.VerifyOK || ev == nil || ev["restored_rows"].(float64) != 201000 {
		t.Fatalf("tam doğrulama: %v", vr.VerifySummary)
	}
	var left uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.databases WHERE startsWith(name, 'qs_verify_')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("geçici veritabanı silinmeli: %d %v", left, err)
	}
	var kind string
	if err := pg.QueryRow(`SELECT detail->>'kind' FROM dr_drills WHERE backup_run_id = $1 AND result = 'pass' ORDER BY id DESC LIMIT 1`, inc.ID).Scan(&kind); err != nil || kind != "clickhouse_full" {
		t.Fatalf("tam doğrulama prova olarak kaydedilmeli: %q %v", kind, err)
	}
	// RTO header: a log restore on the same server is not shown as "full recovery" (recovery to DR takes longer).
	a.DR = NewDRService(a)
	if h := a.DR.backupHeadline(ctx); h == nil || h.MeasuredRTOScope != "log_restore" {
		t.Fatalf("RTO kapsamı log_restore olmalı: %+v", h)
	}

	// When the full backup interval elapses a new chain; retention 1 -> the old chain (full + differential) is deleted as a whole.
	clock = clock.Add(8 * 24 * time.Hour)
	next, err := s.RunClickHouse(ctx, "schedule", "system")
	if err != nil || next.Detail["kind"] != "full" {
		t.Fatalf("aralık dolunca tam yedek alınmalı: %+v %v", next.Detail, err)
	}
	folders, err := s.chFolders(ctx, s.Config(ctx))
	if err != nil || len(folders) != 1 || folders[strings.TrimSuffix(strings.TrimPrefix(next.FileName, prefix+"/clickhouse/"), "/")] == nil {
		names := []string{}
		for n := range folders {
			names = append(names, n)
		}
		t.Fatalf("yalnız yeni zincir kalmalı: %v %v", names, err)
	}
}
