// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
	postgresmigrations "github.com/qubesight/control-plane/migrations/postgres"
)

func getTestPostgresDSN(t *testing.T) string {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("Skipping live postgres test; POSTGRES_METADATA_DSN not set")
	}
	return dsn
}
func TestPostgres_Migrations_FreshAndIdempotent(t *testing.T) {
	baseDSN := getTestPostgresDSN(t)

	// Connect to base to create a temporary fresh database
	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("Failed to parse base DSN: %v", err)
	}

	testDBName := fmt.Sprintf("qubesight_meta_test_%d", time.Now().UnixNano()%100000)
	adminDB, err := sql.Open("postgres", baseDSN)
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Create fresh database
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE %s;", testDBName)); err != nil {
		t.Fatalf("Failed to create temporary test DB %s: %v", testDBName, err)
	}
	defer func() {
		// Cleanup test DB
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_, _ = adminDB.ExecContext(dropCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE);", testDBName))
	}()

	// Construct fresh DSN
	u.Path = "/" + testDBName
	freshDSN := u.String()

	repo, err := NewPostgresRepositoryFromDSN(freshDSN)
	if err != nil {
		t.Fatalf("Failed to connect to fresh DB: %v", err)
	}
	defer repo.Close()

	// 2. Fresh Migration: Init(ctx)
	initCtx, initCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer initCancel()

	if err := repo.Init(initCtx); err != nil {
		t.Fatalf("Fresh migration Init failed: %v", err)
	}

	// Verify all 20 required tables exist
	expectedTables := []string{
		"schema_migrations",
		"metadata_assets",
		"metadata_checkpoints",
		"metadata_quarantine",
		"metadata_licenses",
		"metadata_license_audit",
		"metadata_system_clock",
		"metadata_marketplace_metering",
		"auth_users",
		"auth_sessions",
		"auth_revoked_tokens",
		"background_jobs",
		"system_settings",
		"guardium_cm_settings",
		"smtp_settings",
		"metadata_leases",
		"guardium_snapshots",
		"guardium_sync_jobs",
		"guardium_sync_job_items",
		"guardium_audit_logs",
	}

	for _, tbl := range expectedTables {
		var exists bool
		query := `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1);`
		if err := repo.DB().QueryRowContext(ctx, query, tbl).Scan(&exists); err != nil {
			t.Fatalf("Failed to check table existence for %s: %v", tbl, err)
		}
		if !exists {
			t.Errorf("Expected table %s to exist after fresh migration, but it was missing", tbl)
		}
	}

	// Verify schema_migrations versions 1, 2, 3, 4, 5
	rows, err := repo.DB().QueryContext(ctx, "SELECT version, name FROM schema_migrations ORDER BY version;")
	if err != nil {
		t.Fatalf("Failed to query schema_migrations: %v", err)
	}
	defer rows.Close()

	recordedVersions := make(map[int]string)
	for rows.Next() {
		var v int
		var name string
		if err := rows.Scan(&v, &name); err != nil {
			t.Fatalf("Failed to scan migration row: %v", err)
		}
		recordedVersions[v] = name
	}

	expectedVersions := map[int]string{
		1: "initial_metadata",
		2: "offline_licenses",
		3: "marketplace_metering",
		4: "auth_and_jobs",
		5: "settings_leases_and_sync",
	}
	for v, expectedName := range expectedVersions {
		if name, ok := recordedVersions[v]; !ok {
			t.Errorf("Expected migration version %d (%s) to be recorded, but not found", v, expectedName)
		} else if name != expectedName {
			t.Errorf("Migration version %d expected name %s, got %s", v, expectedName, name)
		}
	}

	// 3. Idempotent Migration: Re-run Init(ctx) on existing schema
	rerunCtx, rerunCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer rerunCancel()

	if err := repo.Init(rerunCtx); err != nil {
		t.Fatalf("Idempotent migration re-run failed: %v", err)
	}

	// Verify tables still exist and row count in schema_migrations has not changed
	var migrationCount int
	if err := repo.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations;").Scan(&migrationCount); err != nil {
		t.Fatalf("Failed to count migrations: %v", err)
	}
	// every migration the build knows is recorded exactly once, no matter how many were added since versions 1-5
	if migrationCount != len(migrations) {
		t.Errorf("Expected exactly %d migration records after re-run, got %d", len(migrations), migrationCount)
	}
}

func TestPostgres_AssetLifecycle(t *testing.T) {
	dsn := getTestPostgresDSN(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatalf("Failed to connect to postgres: %v", err)
	}
	defer repo.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = repo.Init(ctx)

	// Negative 1: nil asset
	if err := repo.RegisterAsset(ctx, nil); err != ErrInvalidPayload {
		t.Fatalf("Expected ErrInvalidPayload, got %v", err)
	}

	// Negative 2: invalid source
	badAsset := &Asset{
		ID:         "test-bad-source",
		Name:       "Illegal Agent Asset",
		SourceType: "ebpf_kernel_k_tap",
		Engine:     "oracle",
		Host:       "192.168.1.100",
		Port:       1521,
	}
	if err := repo.RegisterAsset(ctx, badAsset); err != ErrInvalidSource {
		t.Fatalf("Expected ErrInvalidSource, got %v", err)
	}

	// Positive 1: valid asset
	assetID := fmt.Sprintf("ast-pg-test-%d", time.Now().UnixNano())
	validAsset := &Asset{
		ID:          assetID,
		Name:        "Primary Postgres Core",
		SourceType:  SourceTypeKinesis,
		SourceID:    "stream-kinesis-01",
		Engine:      "postgres",
		Host:        "postgres-primary.internal",
		Port:        5432,
		DBName:      "core_db",
		Environment: "production",
		Tags:        []string{"core", "pci-dss"},
		Status:      "active",
	}

	if err := repo.RegisterAsset(ctx, validAsset); err != nil {
		t.Fatalf("Failed to register asset: %v", err)
	}
	defer func() { _ = repo.DeleteAsset(context.Background(), assetID) }()

	// Positive 2: Duplicate ID fails
	if err := repo.RegisterAsset(ctx, validAsset); err != ErrDuplicateKey {
		t.Fatalf("Expected ErrDuplicateKey on duplicate ID, got %v", err)
	}

	// Positive 3: GetAsset
	got, err := repo.GetAsset(ctx, assetID)
	if err != nil {
		t.Fatalf("Failed to get asset: %v", err)
	}
	if got.Name != validAsset.Name || got.Port != 5432 || got.SourceType != SourceTypeKinesis {
		t.Errorf("Asset data mismatch: got %+v, expected %+v", got, validAsset)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "core" {
		t.Errorf("Asset tags mismatch: got %+v", got.Tags)
	}

	// Positive 4: UpdateAsset
	got.Name = "Primary Postgres Core Updated"
	got.Status = "maintenance"
	got.Port = 5433
	if err := repo.UpdateAsset(ctx, got); err != nil {
		t.Fatalf("Failed to update asset: %v", err)
	}

	updated, err := repo.GetAsset(ctx, assetID)
	if err != nil {
		t.Fatalf("Failed to get updated asset: %v", err)
	}
	if updated.Name != "Primary Postgres Core Updated" || updated.Status != "maintenance" || updated.Port != 5433 {
		t.Errorf("Updated fields mismatch: %+v", updated)
	}

	// Positive 5: ListAssets with filters
	list, err := repo.ListAssets(ctx, AssetFilter{SourceType: SourceTypeKinesis, Search: "Updated"})
	if err != nil {
		t.Fatalf("Failed to list assets: %v", err)
	}
	found := false
	for _, a := range list {
		if a.ID == assetID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("Expected to find asset %s in filtered list, but it was not present", assetID)
	}

	// Positive 6: DeleteAsset
	if err := repo.DeleteAsset(ctx, assetID); err != nil {
		t.Fatalf("Failed to delete asset: %v", err)
	}

	if _, err := repo.GetAsset(ctx, assetID); err != ErrNotFound {
		t.Fatalf("Expected ErrNotFound after deletion, got %v", err)
	}
}

func TestPostgres_CheckpointUpsertAndRestore(t *testing.T) {
	dsn := getTestPostgresDSN(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatalf("Failed to connect to postgres: %v", err)
	}
	defer repo.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	sourceID := fmt.Sprintf("src-cp-%d", time.Now().UnixNano())
	stream := "events-stream-alpha"
	partition := "partition-0"

	cp := &Checkpoint{
		SourceID:         sourceID,
		StreamOrTopic:    stream,
		PartitionOrShard: partition,
		SequenceNumber:   "100001",
		Offset:           5000,
		ConsumerID:       "worker-node-1",
	}

	// 1. Initial Save
	if err := repo.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("Failed to save checkpoint: %v", err)
	}

	// 2. Query Back
	loaded, err := repo.GetCheckpoint(ctx, sourceID, stream, partition)
	if err != nil {
		t.Fatalf("Failed to get checkpoint: %v", err)
	}
	if loaded.Offset != 5000 || loaded.SequenceNumber != "100001" || loaded.ConsumerID != "worker-node-1" {
		t.Errorf("Checkpoint data mismatch: %+v", loaded)
	}

	// 3. Upsert / Progress update
	cp.SequenceNumber = "100002"
	cp.Offset = 10000
	cp.ConsumerID = "worker-node-2"
	if err := repo.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("Failed to update checkpoint: %v", err)
	}

	updated, err := repo.GetCheckpoint(ctx, sourceID, stream, partition)
	if err != nil {
		t.Fatalf("Failed to get updated checkpoint: %v", err)
	}
	if updated.Offset != 10000 || updated.SequenceNumber != "100002" || updated.ConsumerID != "worker-node-2" {
		t.Errorf("Updated checkpoint mismatch: %+v", updated)
	}

	// 4. Non-existent returns ErrNotFound
	if _, err := repo.GetCheckpoint(ctx, sourceID, "non-existent-stream", "0"); err != ErrNotFound {
		t.Fatalf("Expected ErrNotFound for non-existent checkpoint, got %v", err)
	}
}

func TestPostgres_QuarantineHandling(t *testing.T) {
	dsn := getTestPostgresDSN(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatalf("Failed to connect to postgres: %v", err)
	}
	defer repo.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qID := fmt.Sprintf("q-test-%d", time.Now().UnixNano())
	rawPayload := "CORRUPTED_EVENT_DATA_PAYLOAD_BINARY_GARBAGE"
	envelope := CanonicalEventEnvelope{
		RawPayloadRef: rawPayload,
		SourceType:    SourceTypeGuardiumSNMP,
		ParserVersion: CurrentParserVersion,
	}

	qEvent := &QuarantinedEvent{
		ID:            qID,
		SourceType:    envelope.SourceType,
		SourceID:      "snmp-trap-collector-01",
		RawPayload:    rawPayload,
		RawHash:       envelope.ComputeSignatureHash(),
		ErrorDetail:   "ASN.1 decode error: unexpected EOF in BER sequence",
		ParserVersion: envelope.ParserVersion,
		CreatedAt:     time.Now().UTC(),
	}

	// 1. SaveQuarantine
	if err := repo.SaveQuarantine(ctx, qEvent); err != nil {
		t.Fatalf("Failed to save quarantined event: %v", err)
	}

	// 2. GetQuarantine
	loaded, err := repo.GetQuarantine(ctx, qID)
	if err != nil {
		t.Fatalf("Failed to get quarantine: %v", err)
	}
	if loaded.RawHash != qEvent.RawHash || loaded.ErrorDetail != qEvent.ErrorDetail || loaded.RawPayload != rawPayload {
		t.Errorf("Quarantined event data mismatch: %+v", loaded)
	}

	// 3. ListQuarantine
	list, err := repo.ListQuarantine(ctx, 10, 0)
	if err != nil {
		t.Fatalf("Failed to list quarantine: %v", err)
	}
	found := false
	for _, item := range list {
		if item.ID == qID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("Quarantined item %s not found in list", qID)
	}
}

func TestPostgres_LicenseAndClockLifecycle(t *testing.T) {
	dsn := getTestPostgresDSN(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatalf("Failed to connect to postgres: %v", err)
	}
	defer repo.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	licID := fmt.Sprintf("lic-pg-%d", time.Now().UnixNano())
	now := time.Now().UTC().Truncate(time.Microsecond)
	storedLic := &StoredLicense{
		LicenseID:  licID,
		CustomerID: "enterprise-customer-01",
		Edition:    "enterprise",
		RawToken:   "header.payload.signature",
		ClaimsJSON: `{"customer_id":"enterprise-customer-01","edition":"enterprise","max_monitored_dbs":100}`,
		IsActive:   true,
		IssuedAt:   now.Add(-24 * time.Hour),
		NotBefore:  now.Add(-24 * time.Hour),
		ExpiresAt:  now.Add(365 * 24 * time.Hour),
		CreatedAt:  now,
	}

	// 1. Save License
	if err := repo.SaveLicense(ctx, storedLic); err != nil {
		t.Fatalf("Failed to save license: %v", err)
	}

	// 2. Get Active License
	activeLic, err := repo.GetActiveLicense(ctx)
	if err != nil {
		t.Fatalf("Failed to get active license: %v", err)
	}
	if activeLic.LicenseID != licID || activeLic.CustomerID != "enterprise-customer-01" {
		t.Errorf("Active license mismatch: %+v", activeLic)
	}

	// 3. Record License Audit
	auditEntry := &LicenseAuditEntry{
		ID:        fmt.Sprintf("audit-%d", time.Now().UnixNano()),
		LicenseID: licID,
		Action:    "activate",
		Actor:     "admin@qubesight.local",
		Details:   "Activated via REST API",
		CreatedAt: now,
	}
	if err := repo.SaveLicenseAudit(ctx, auditEntry); err != nil {
		t.Fatalf("Failed to save license audit: %v", err)
	}

	audits, err := repo.ListLicenseAudit(ctx, 10)
	if err != nil {
		t.Fatalf("Failed to list license audits: %v", err)
	}
	if len(audits) == 0 {
		t.Fatal("Expected at least 1 license audit entry")
	}

	// 4. Monotonic System Clock
	time1 := now
	recordedTime1, err := repo.RecordSystemTime(ctx, time1)
	if err != nil {
		t.Fatalf("Failed to record system time 1: %v", err)
	}
	// RecordSystemTime returns the PREVIOUS last-seen time (see Repository contract
	// and the MemoryRepository implementation). On a fresh database the very first
	// call therefore has no previous value; record a second time to obtain the
	// stored baseline before verifying monotonicity below.
	if recordedTime1.IsZero() {
		recordedTime1, err = repo.RecordSystemTime(ctx, time1)
		if err != nil {
			t.Fatalf("Failed to record system time baseline: %v", err)
		}
	}
	if recordedTime1.IsZero() {
		t.Fatal("Expected non-zero recorded time")
	}

	// Attempting to move system time backwards should return the previous forward time
	backwardTime := time1.Add(-1 * time.Hour)
	clockCheck, err := repo.RecordSystemTime(ctx, backwardTime)
	if err != nil {
		t.Fatalf("Failed to record system time with backward skew: %v", err)
	}
	if clockCheck.Before(recordedTime1) {
		t.Errorf("System clock must be monotonic and prevent backward roll, got %v < %v", clockCheck, recordedTime1)
	}
}

func TestPostgres_MarketplaceMeteringLifecycle(t *testing.T) {
	dsn := getTestPostgresDSN(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatalf("Failed to connect to postgres: %v", err)
	}
	defer repo.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	recordID := fmt.Sprintf("meter-pg-%d", time.Now().UnixNano()) // full value: does not collide with the previous run's record in the persistent test database
	now := time.Now().UTC().Truncate(time.Microsecond)
	record := &MarketplaceMeteringRecord{
		RecordID:        recordID,
		Provider:        "aws",
		SubscriptionID:  "sub-aws-12345",
		Dimension:       "monitored_databases",
		Quantity:        25,
		RecordTimestamp: now,
		Delivered:       false,
		Attempts:        0,
		CreatedAt:       now,
	}

	// 1. Save Metering Record
	if err := repo.SaveMeteringRecord(ctx, record); err != nil {
		t.Fatalf("Failed to save metering record: %v", err)
	}

	// 2. Get Metering Record
	got, err := repo.GetMeteringRecord(ctx, recordID)
	if err != nil {
		t.Fatalf("Failed to get metering record: %v", err)
	}
	if got.Quantity != 25 || got.Provider != "aws" || got.Delivered != false {
		t.Errorf("Metering record data mismatch: %+v", got)
	}

	// 3. List Undelivered
	undelivered, err := repo.ListUndeliveredMeteringRecords(ctx, 100)
	if err != nil {
		t.Fatalf("Failed to list undelivered: %v", err)
	}
	found := false
	for _, u := range undelivered {
		if u.RecordID == recordID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("Expected record %s in undelivered list", recordID)
	}

	// 4. Update Attempt
	if err := repo.UpdateMeteringRecordAttempt(ctx, recordID, "HTTP 503 from AWS Marketplace"); err != nil {
		t.Fatalf("Failed to update metering attempt: %v", err)
	}
	afterAttempt, err := repo.GetMeteringRecord(ctx, recordID)
	if err != nil {
		t.Fatalf("Failed to get record after attempt update: %v", err)
	}
	if afterAttempt.Attempts != 1 || afterAttempt.LastError != "HTTP 503 from AWS Marketplace" {
		t.Errorf("Attempt fields mismatch: %+v", afterAttempt)
	}

	// 5. Mark Delivered
	deliveredAt := time.Now().UTC().Truncate(time.Microsecond)
	if err := repo.MarkMeteringRecordDelivered(ctx, recordID, deliveredAt); err != nil {
		t.Fatalf("Failed to mark delivered: %v", err)
	}

	afterDelivered, err := repo.GetMeteringRecord(ctx, recordID)
	if err != nil {
		t.Fatalf("Failed to get record after delivery: %v", err)
	}
	if !afterDelivered.Delivered {
		t.Errorf("Expected delivered to be true, got %v", afterDelivered.Delivered)
	}
}

func TestPostgres_Migration_UpgradeFromPreviousVersion(t *testing.T) {
	baseDSN := getTestPostgresDSN(t)

	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("Failed to parse base DSN: %v", err)
	}

	testDBName := fmt.Sprintf("qubesight_upgrade_test_%d", time.Now().UnixNano()%100000)
	adminDB, err := sql.Open("postgres", baseDSN)
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Create fresh isolated test database
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE %s;", testDBName)); err != nil {
		t.Fatalf("Failed to create temporary test DB %s: %v", testDBName, err)
	}
	defer func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_, _ = adminDB.ExecContext(dropCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE);", testDBName))
	}()

	u.Path = "/" + testDBName
	testDSN := u.String()

	testDB, err := sql.Open("postgres", testDSN)
	if err != nil {
		t.Fatalf("Failed to connect to test DB: %v", err)
	}
	defer testDB.Close()

	// 2. Apply ONLY schema v1 (001_initial_metadata.sql)
	v1SQL, err := postgresmigrations.MigrationFS.ReadFile("001_initial_metadata.sql")
	if err != nil {
		t.Fatalf("Failed to read 001_initial_metadata.sql: %v", err)
	}
	if _, err := testDB.ExecContext(ctx, string(v1SQL)); err != nil {
		t.Fatalf("Failed to apply v1 schema: %v", err)
	}
	if _, err := testDB.ExecContext(ctx, "INSERT INTO schema_migrations (version, name) VALUES (1, 'initial_metadata');"); err != nil {
		t.Fatalf("Failed to record v1 migration: %v", err)
	}

	// 3. Seed pre-existing v1 data (Asset, Checkpoint, Quarantine)
	assetID := "ast-legacy-prod-01"
	_, err = testDB.ExecContext(ctx, `
		INSERT INTO metadata_assets (id, name, source_type, source_id, engine, host, port, db_name, environment, tags, status)
		VALUES ($1, 'Legacy Prod DB', 'kinesis', 'src-kinesis-01', 'postgresql', '10.0.0.5', 5432, 'prod_db', 'production', '["legacy","critical"]'::jsonb, 'active')`,
		assetID)
	if err != nil {
		t.Fatalf("Failed to insert pre-existing asset: %v", err)
	}

	_, err = testDB.ExecContext(ctx, `
		INSERT INTO metadata_checkpoints (source_id, stream_or_topic, partition_or_shard, sequence_number, offset_pos, consumer_id)
		VALUES ('src-kinesis-01', 'audit-events', 'shard-001', '496000111222', 12345, 'consumer-v1')`)
	if err != nil {
		t.Fatalf("Failed to insert pre-existing checkpoint: %v", err)
	}

	qID := "q-legacy-01"
	_, err = testDB.ExecContext(ctx, `
		INSERT INTO metadata_quarantine (id, source_type, source_id, raw_payload, raw_hash, error_detail, parser_version)
		VALUES ($1, 'filebeat', 'fb-host-01', 'MALFORMED RAW EVENT', 'hash-112233', 'corrupted header', 'v1.0.0')`,
		qID)
	if err != nil {
		t.Fatalf("Failed to insert pre-existing quarantine record: %v", err)
	}

	// 4. Perform Upgrade: Instantiate repo and run Init(ctx) (which applies v2 -> v5)
	repo := NewPostgresRepository(testDB)
	if err := repo.Init(ctx); err != nil {
		t.Fatalf("Upgrade Init failed: %v", err)
	}

	// 5. Verify every known version exists in schema_migrations
	var count int
	if err := testDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations;").Scan(&count); err != nil {
		t.Fatalf("Failed to count schema_migrations: %v", err)
	}
	if count != len(migrations) {
		t.Errorf("Expected %d migrations applied, got %d", len(migrations), count)
	}

	// 6. Verify pre-existing data was NOT lost or corrupted during upgrade
	loadedAsset, err := repo.GetAsset(ctx, assetID)
	if err != nil {
		t.Fatalf("Failed to get pre-existing asset after upgrade: %v", err)
	}
	if loadedAsset.Name != "Legacy Prod DB" || loadedAsset.DBName != "prod_db" || len(loadedAsset.Tags) != 2 {
		t.Errorf("Pre-existing asset data was modified during upgrade: %+v", loadedAsset)
	}

	loadedCP, err := repo.GetCheckpoint(ctx, "src-kinesis-01", "audit-events", "shard-001")
	if err != nil {
		t.Fatalf("Failed to get pre-existing checkpoint after upgrade: %v", err)
	}
	if loadedCP.SequenceNumber != "496000111222" || loadedCP.Offset != 12345 {
		t.Errorf("Pre-existing checkpoint data was modified during upgrade: %+v", loadedCP)
	}

	loadedQ, err := repo.GetQuarantine(ctx, qID)
	if err != nil {
		t.Fatalf("Failed to get pre-existing quarantine after upgrade: %v", err)
	}
	if loadedQ.RawPayload != "MALFORMED RAW EVENT" || loadedQ.RawHash != "hash-112233" {
		t.Errorf("Pre-existing quarantine data was modified during upgrade: %+v", loadedQ)
	}

	// 7. Verify new v2..v5 tables exist and function properly
	license := &StoredLicense{
		LicenseID:  "lic-upgraded-01",
		CustomerID: "cust-upgraded",
		Edition:    "enterprise",
		RawToken:   "dummy.token.here",
		ClaimsJSON: `{"sub":"cust-upgraded"}`,
		IsActive:   true,
		IssuedAt:   time.Now().UTC(),
		NotBefore:  time.Now().UTC(),
		ExpiresAt:  time.Now().Add(24 * time.Hour).UTC(),
		CreatedAt:  time.Now().UTC(),
	}
	if err := repo.SaveLicense(ctx, license); err != nil {
		t.Fatalf("Failed to save license in upgraded database: %v", err)
	}
}

func TestPostgres_Migration_PartialFailureAndRecovery(t *testing.T) {
	baseDSN := getTestPostgresDSN(t)

	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("Failed to parse base DSN: %v", err)
	}

	testDBName := fmt.Sprintf("qubesight_fail_test_%d", time.Now().UnixNano()%100000)
	adminDB, err := sql.Open("postgres", baseDSN)
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// 1. Create fresh test database
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE %s;", testDBName)); err != nil {
		t.Fatalf("Failed to create temporary test DB %s: %v", testDBName, err)
	}
	defer func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_, _ = adminDB.ExecContext(dropCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE);", testDBName))
	}()

	u.Path = "/" + testDBName
	testDSN := u.String()

	repo, err := NewPostgresRepositoryFromDSN(testDSN)
	if err != nil {
		t.Fatalf("Failed to connect to test DB: %v", err)
	}
	defer repo.Close()

	// Ensure schema_migrations table
	if _, err := repo.DB().ExecContext(ctx, `CREATE TABLE schema_migrations (version INT PRIMARY KEY, name VARCHAR(255) NOT NULL, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW());`); err != nil {
		t.Fatalf("Failed to create schema_migrations: %v", err)
	}

	// 2. Attempt a failing migration with intentional syntax error halfway through
	failingSQL := `
		CREATE TABLE test_partial_migration (id INT PRIMARY KEY, val TEXT);
		INSERT INTO test_partial_migration VALUES (1, 'ok');
		THIS IS INTENTIONALLY INVALID SQL SYNTAX THAT MUST TRIGGER A ROLLBACK;
	`
	err = repo.applyMigrationTx(ctx, 999, "failing_migration", failingSQL)
	if err == nil {
		t.Fatalf("Expected error from failing migration, got nil")
	}

	// 3. Verify transaction was rolled back: table must NOT exist, and version must NOT be recorded
	var tableExists bool
	_ = repo.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'test_partial_migration');`).Scan(&tableExists)
	if tableExists {
		t.Errorf("Partial table test_partial_migration exists! Transaction rollback failed.")
	}

	var versionExists bool
	_ = repo.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = 999);`).Scan(&versionExists)
	if versionExists {
		t.Errorf("Version 999 was recorded in schema_migrations despite migration failure!")
	}

	// 4. Recovery: Apply the repaired migration with valid SQL
	validSQL := `
		CREATE TABLE test_partial_migration (id INT PRIMARY KEY, val TEXT);
		INSERT INTO test_partial_migration VALUES (1, 'recovered');
	`
	err = repo.applyMigrationTx(ctx, 999, "repaired_migration", validSQL)
	if err != nil {
		t.Fatalf("Failed to apply repaired migration: %v", err)
	}

	// 5. Verify recovery succeeded: table exists with data, and version IS recorded
	_ = repo.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'test_partial_migration');`).Scan(&tableExists)
	if !tableExists {
		t.Errorf("Recovered table test_partial_migration does not exist")
	}

	var val string
	if err := repo.DB().QueryRowContext(ctx, `SELECT val FROM test_partial_migration WHERE id = 1;`).Scan(&val); err != nil {
		t.Fatalf("Failed to read from recovered table: %v", err)
	}
	if val != "recovered" {
		t.Errorf("Expected 'recovered', got '%s'", val)
	}

	_ = repo.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = 999);`).Scan(&versionExists)
	if !versionExists {
		t.Errorf("Version 999 was NOT recorded in schema_migrations after successful recovery")
	}
}

// Monitored database counted in the license: servers whose activity was seen in the logs in the last N days (scan_targets.last_seen); old and never-seen
// (added manually, last_seen empty) targets are not counted. Since the shared database may contain other rows, the difference is measured.
func TestPostgres_CountMonitoredDatabases(t *testing.T) {
	dsn := getTestPostgresDSN(t)
	repo, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatalf("Failed to connect to postgres: %v", err)
	}
	defer repo.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = repo.Init(ctx)
	db, err := repo.getDB()
	if err != nil {
		t.Fatal(err)
	}
	before, err := repo.CountMonitoredDatabases(ctx, 30)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	sfx := fmt.Sprint(time.Now().UnixNano() % 1000000)
	ids := []string{"lic-cnt-new-" + sfx, "lic-cnt-old-" + sfx, "lic-cnt-manual-" + sfx}
	defer func() {
		_, _ = db.ExecContext(context.Background(), `DELETE FROM scan_targets WHERE id = ANY($1)`, "{"+ids[0]+","+ids[1]+","+ids[2]+"}")
	}()
	for i, row := range []struct{ host, seen string }{{"10.250.0.1", "NOW() - interval '2 days'"}, {"10.250.0.2", "NOW() - interval '60 days'"}, {"10.250.0.3", "NULL"}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO scan_targets (id, engine, host, port, asset, last_seen) VALUES ($1, 'postgresql', $2, 5432, $2, `+row.seen+`)`, ids[i], row.host+"-"+sfx); err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	after, err := repo.CountMonitoredDatabases(ctx, 30)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if after != before+1 {
		t.Fatalf("izlenen sayısı %d → %d; yalnız son 30 günde görülen 1 sunucu eklenmeliydi", before, after)
	}
}
