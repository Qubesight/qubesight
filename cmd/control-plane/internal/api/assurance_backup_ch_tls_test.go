// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/backupdest"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/recovery"
	"github.com/qubesight/control-plane/internal/s3lite/s3litetest"
	"github.com/qubesight/control-plane/internal/testutil"
)

// archiveOnPrivateCA stores a cold-tier setting that points at an https store signed by a private CA (the witness archive shape) and returns the
// services around it. Needs PostgreSQL only.
func archiveOnPrivateCA(t *testing.T) (*Assurance, *s3litetest.Server, coldtier.Config) {
	t.Helper()
	srv := s3litetest.StartTLS(t)
	pg := testutil.Postgres(t)
	gm := &GuardiumManager{}
	gm.SetDB(pg)
	a := &Assurance{GM: gm}
	a.ColdTier = NewColdTierService(a)
	a.Backup = NewBackupService(a)
	cc := coldtier.Config{Mode: coldtier.ModeExternal, HotDays: 7, ColdYears: 1, Endpoint: strings.TrimPrefix(srv.Client.Endpoint, "https://"), Secure: true, CAPEM: srv.CAPEM,
		Bucket: "qs-archive", AccessKey: "AK", SecretKey: "SK", Region: "us-east-1", LiveFinalizeHours: 12, Placement: coldtier.PlacementWitness}.Normalize()
	if err := cc.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := a.ColdTier.save(context.Background(), cc, false); err != nil {
		t.Fatal(err)
	}
	return a, srv, cc
}

// 2.0.140 (F1): since the archive moved to the witness, the ClickHouse backup's restore check failed with "x509: certificate signed by unknown
// authority": chConfig built the S3 client from the endpoint alone. The client of the backup (listing, size, the table definition read by the
// check, the retention, the full verify, the restore) must verify the store with the CA recorded in the archive setting.
func TestClickHouseBackupClientTrustsTheWitnessArchiveCA(t *testing.T) {
	a, srv, cc := archiveOnPrivateCA(t)
	ctx := context.Background()
	b := a.Backup
	bc := DefaultBackupConfig()
	bc.LocalDir, bc.Method = t.TempDir(), BackupMethodMinIO
	if err := b.SaveConfig(ctx, bc); err != nil {
		t.Fatal(err)
	}
	cfg := b.chConfig(ctx)
	if !cfg.S3.Enabled || !strings.HasPrefix(cfg.S3.Endpoint, "https://") || cfg.s3CAPEM != cc.CAPEM {
		t.Fatalf("the ClickHouse backup configuration must carry the store's address and CA: %+v", cfg.S3)
	}
	cl, err := cfg.s3Client()
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.EnsureBucket(ctx, cc.Bucket); err != nil {
		t.Fatalf("bucket check against the private-CA store: %v", err)
	}
	if err := cl.Put(ctx, cc.Bucket, "backups/clickhouse/x/metadata/default/t.sql", strings.NewReader("x"), 1, "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"); err != nil {
		t.Fatalf("put: %v", err)
	}
	objs, err := cl.List(ctx, cc.Bucket, "backups/clickhouse/")
	if err != nil || len(objs) != 1 {
		t.Fatalf("list: %v %v", objs, err)
	}
	// The same configuration without the CA (what 2.0.140 built) fails exactly like the lab.
	bare := cfg
	bare.s3CAPEM = ""
	bcl, err := bare.s3Client()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bcl.List(ctx, cc.Bucket, "backups/clickhouse/"); err == nil || !strings.Contains(err.Error(), "x509:") {
		t.Fatalf("a client without the store CA must fail certificate verification (x509): %v", err)
	}
	// The PostgreSQL backup destination (already carried the CA) still works through the same setting.
	dest, err := b.backupDestination(ctx, b.Config(ctx))
	if err != nil {
		t.Fatal(err)
	}
	dest.Close()
	_ = srv
}

// The disaster restore reads the ClickHouse backup (and the PostgreSQL backup) from the same store: the source it builds must carry the CA of the
// setting, or the CA the installer was given for its own address, and never the setting's CA for a different address.
func TestDisasterSourceCarriesTheArchiveCA(t *testing.T) {
	a, srv, cc := archiveOnPrivateCA(t)
	ctx := context.Background()
	src, err := a.disasterSource(ctx, DisasterRestoreState{})
	if err != nil {
		t.Fatal(err)
	}
	if src.CAPEM != cc.CAPEM || !strings.HasPrefix(src.Endpoint, "https://") {
		t.Fatalf("source from the restored setting: %+v", src)
	}
	cl := srv.Client
	if err := cl.Put(ctx, cc.Bucket, "backups/postgres/20261210-023000.qsb", strings.NewReader("x"), 1, "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"); err == nil {
		t.Fatal("the bare fake client must not trust the private CA")
	}
	hc, err := coldtier.S3HTTPClient(src.Endpoint, src.CAPEM)
	if err != nil {
		t.Fatal(err)
	}
	put := *cl
	put.HTTP = hc
	if err := put.Put(ctx, cc.Bucket, "backups/postgres/20261210-023000.qsb", strings.NewReader("x"), 1, "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"); err != nil {
		t.Fatal(err)
	}
	if key, err := recovery.LatestPostgres(ctx, src); err != nil || !strings.HasSuffix(key, ".qsb") {
		t.Fatalf("restore side must read the backup list of the private-CA store: %q %v", key, err)
	}
	// Installer-given endpoint: its own CA (none here), not the setting's.
	other, err := a.disasterSource(ctx, DisasterRestoreState{Endpoint: "198.51.100.7:9000", Secure: true, Bucket: "b", AccessKey: "AK"})
	if err != nil || other.CAPEM != "" {
		t.Fatalf("a different installer address must not inherit the setting's CA: %+v %v", other, err)
	}
	with, err := a.disasterSource(ctx, DisasterRestoreState{Endpoint: "198.51.100.7:9000", Secure: true, Bucket: "b", AccessKey: "AK", CAPEM: "PEM"})
	if err != nil || with.CAPEM != "PEM" {
		t.Fatalf("the installer's CA: %+v %v", with, err)
	}
}

// The PostgreSQL backup path opens the archive through backupdest with the setting's CA (it worked on the lab); keep it that way.
func TestBackupDestinationOpensThePrivateCAStore(t *testing.T) {
	a, _, cc := archiveOnPrivateCA(t)
	ctx := context.Background()
	if _, err := backupdest.OpenMinIO(backupdest.MinIOConfig{Endpoint: cc.Endpoint, Secure: true, Bucket: cc.Bucket, AccessKey: "AK", SecretKey: "SK", CAPEM: cc.CAPEM}); err != nil {
		t.Fatal(err)
	}
	bc := DefaultBackupConfig()
	bc.LocalDir, bc.Method = t.TempDir(), BackupMethodMinIO
	if err := a.Backup.SaveConfig(ctx, bc); err != nil {
		t.Fatal(err)
	}
	d, err := a.Backup.backupDestination(ctx, a.Backup.Config(ctx))
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
}

// F1 end to end on real services: ClickHouse BACKUP to a store that is served over https with a private CA (ClickHouse trusts the CA the way the
// cluster nodes do, through its openSSL client section), the restore check that follows, the retention listing, and then the disaster side: the
// restore source built from the setting finds the backup and brings the table back into an emptied database. 2.0.140 failed at the restore check.
func TestClickHouseBackupAndRestoreWithTheArchiveOnAPrivateCAStore(t *testing.T) {
	e := newColdEnvTLS(t, time.Now().UTC())
	ctx, b, conn := e.ctx, e.a.Backup, e.a.GM.Repo.Conn
	for _, q := range []string{"CREATE TABLE qs_bk_small (k String, v String) ENGINE = MergeTree ORDER BY k", "INSERT INTO qs_bk_small SELECT toString(number), concat('v-', toString(number)) FROM numbers(250)"} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	cfg := b.Config(ctx)
	cfg.LocalDir, cfg.Method, cfg.PGLockDays, cfg.Enabled, cfg.S3 = t.TempDir(), BackupMethodMinIO, 1, true, S3Target{}
	cfg.ClickHouse = CHTarget{Enabled: true, Scope: "tables", Tables: []string{"qs_bk_small"}}
	if err := b.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	run, err := b.RunClickHouse(ctx, "manual", "tester")
	if err != nil || run.Status != "success" {
		t.Fatalf("ClickHouse backup to the private-CA store: %+v %v", run, err)
	}
	if run.VerifyOK == nil || !*run.VerifyOK || run.VerifySummary["restored_rows"].(float64) != 250 || run.VerifySummary["restore_status"] != "RESTORED" {
		t.Fatalf("the restore check after the backup: %v", run.VerifySummary)
	}
	if n, _ := run.Detail["objects"].(float64); n < 1 || run.SizeBytes == 0 {
		t.Fatalf("size and object count come from listing the store: %v %d", run.Detail, run.SizeBytes)
	}

	// Disaster side: drop the table, restore it from the store with the source the disaster job builds.
	var db string
	if err := conn.QueryRow(ctx, "SELECT currentDatabase()").Scan(&db); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, "DROP TABLE qs_bk_small SYNC"); err != nil {
		t.Fatal(err)
	}
	src, err := e.a.disasterSource(ctx, DisasterRestoreState{})
	if err != nil {
		t.Fatal(err)
	}
	bk, err := recovery.LatestClickHouse(ctx, src)
	if err != nil {
		t.Fatalf("the restore side must read the backup list of the private-CA store: %v", err)
	}
	rep, err := recovery.RestoreClickHouse(ctx, conn, src, bk, db, recovery.FolderTables(bk.Tables, db))
	if err != nil {
		t.Fatalf("restore: %v %+v", err, rep)
	}
	var n uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM qs_bk_small").Scan(&n); err != nil || n != 250 {
		t.Fatalf("restored rows: %d %v", n, err)
	}
	// The same source without the CA fails like the old code did.
	src.CAPEM = ""
	if _, err := recovery.LatestClickHouse(ctx, src); err == nil || !strings.Contains(err.Error(), "x509") {
		t.Fatalf("without the CA the read must fail verification: %v", err)
	}
}
