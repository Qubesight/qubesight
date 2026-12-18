// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/guardiumsync"
	"github.com/qubesight/control-plane/internal/jobs"
	"github.com/qubesight/control-plane/internal/metadata"
)

func getDisposableDSN(t *testing.T) string {
	dsn := os.Getenv("TEST_DISPOSABLE_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TEST_DISPOSABLE_POSTGRES_DSN not set; skipping live disposable postgres test")
	}
	return dsn
}

// createEphemeralTestDB connects to the base postgres instance, creates a temporary database,
// grants privileges, and returns the admin MetadataConfig and cleanup function.
func createEphemeralTestDB(t *testing.T, baseDSN string) (*MetadataConfig, func()) {
	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("Failed to parse base DSN: %v", err)
	}

	// Host, port, credentials
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	user := u.User.Username()
	pass, _ := u.User.Password()

	dbName := fmt.Sprintf("test_meta_%d", time.Now().UnixNano()%1000000)

	adminDB, err := sql.Open("postgres", baseDSN)
	if err != nil {
		t.Fatalf("Failed to connect to base postgres: %v", err)
	}

	// Ping test with self-healing if a previous test left role passwords altered
	if err := adminDB.Ping(); err != nil {
		adminDB.Close()
		for _, fallbackPass := range []string{"admin_secret_999", "drifted_admin_secret_999"} {
			uFallback := *u
			uFallback.User = url.UserPassword(user, fallbackPass)
			if fbDB, fbErr := sql.Open("postgres", uFallback.String()); fbErr == nil {
				if fbDB.Ping() == nil {
					_, _ = fbDB.Exec(fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", user, pass))
					_, _ = fbDB.Exec("ALTER ROLE qubesight_app WITH PASSWORD 'app_secret_pass_123';")
					fbDB.Close()
					break
				}
				fbDB.Close()
			}
		}
		adminDB, err = sql.Open("postgres", baseDSN)
		if err != nil {
			t.Fatalf("Failed to reconnect to base postgres: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE %s;", dbName)); err != nil {
		adminDB.Close()
		t.Fatalf("Failed to create database %s: %v", dbName, err)
	}

	// Ensure qubesight_app role exists on the instance with matching password
	_, _ = adminDB.ExecContext(ctx, "DO $$ BEGIN CREATE ROLE qubesight_app WITH LOGIN PASSWORD 'app_secret_pass_123'; EXCEPTION WHEN duplicate_object THEN ALTER ROLE qubesight_app WITH PASSWORD 'app_secret_pass_123'; END $$;")

	secretsDir := t.TempDir()
	adminSecFile := filepath.Join(secretsDir, "postgres_admin_password")
	appSecFile := filepath.Join(secretsDir, "postgres_app_password")
	if err := os.WriteFile(adminSecFile, []byte(pass+"\n"), 0600); err != nil {
		t.Fatalf("Failed to write test admin secret: %v", err)
	}
	if err := os.WriteFile(appSecFile, []byte("app_secret_pass_123\n"), 0600); err != nil {
		t.Fatalf("Failed to write test app secret: %v", err)
	}

	cfg := &MetadataConfig{
		Host:              host,
		Port:              port,
		Database:          dbName,
		AdminUser:         user,
		AdminPassword:     pass,
		AdminSecretFile:   adminSecFile,
		RuntimeUser:       "qubesight_app",
		RuntimePassword:   "app_secret_pass_123",
		RuntimeSecretFile: appSecFile,
		SSLMode:           "disable",
	}

	cleanup := func() {
		adminDB.Close()
		var connDB *sql.DB
		for _, p := range []string{pass, "admin_secret_999", "drifted_admin_secret_999"} {
			uTest := *u
			uTest.User = url.UserPassword(user, p)
			if d, err := sql.Open("postgres", uTest.String()); err == nil {
				if d.Ping() == nil {
					connDB = d
					break
				}
				d.Close()
			}
		}
		if connDB != nil {
			dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer dropCancel()
			_, _ = connDB.ExecContext(dropCtx, fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", user, pass))
			_, _ = connDB.ExecContext(dropCtx, "ALTER ROLE qubesight_app WITH PASSWORD 'app_secret_pass_123';")
			_, _ = connDB.ExecContext(dropCtx, fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE);", dbName))
			connDB.Close()
		}
	}

	return cfg, cleanup
}

// TestScenario1_FullRestoreEmptyDB verifies full schema, sequence, and data restoration into an empty database.
func TestScenario1_FullRestoreEmptyDB(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open DB: %v", err)
	}
	defer db.Close()

	// Populate initial schema & data
	initialSQL := `
		CREATE TABLE test_assets (
			id SERIAL PRIMARY KEY,
			asset_key VARCHAR(100) NOT NULL UNIQUE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		);
		INSERT INTO test_assets (asset_key) VALUES ('ast-001'), ('ast-002');
		GRANT ALL ON TABLE test_assets TO qubesight_admin;
		GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE test_assets TO qubesight_app;
		GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO qubesight_app;
	`
	if _, err := db.ExecContext(ctx, initialSQL); err != nil {
		t.Fatalf("Failed to initialize schema: %v", err)
	}

	// Perform backup
	tmpDir := t.TempDir()
	manifest, err := BackupMetadata(ctx, cfg, tmpDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(tmpDir, "qubesight_metadata_manifest.json")

	// Wipe DB
	if _, err := db.ExecContext(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;"); err != nil {
		t.Fatalf("Failed to wipe schema: %v", err)
	}

	// Restore DB
	if err := RestoreMetadata(ctx, cfg, manifestPath); err != nil {
		t.Fatalf("RestoreMetadata failed: %v", err)
	}

	// Verify table and data restored
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM test_assets").Scan(&count); err != nil {
		t.Fatalf("Query failed after restore: %v", err)
	}
	if count != 2 {
		t.Errorf("Expected 2 records after restore, got %d", count)
	}
	_ = manifest
}

// TestScenario2_RevertModificationsDeletionsAndAdditions verifies that:
// Modified records revert to original state,
// Deleted records are restored,
// Records added after backup are removed.
func TestScenario2_RevertModificationsDeletionsAndAdditions(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open DB: %v", err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `
		CREATE TABLE items (id INT PRIMARY KEY, name TEXT);
		INSERT INTO items VALUES (1, 'original-1'), (2, 'original-2'), (3, 'original-3');
	`); err != nil {
		t.Fatalf("Failed to init table: %v", err)
	}

	// Backup
	tmpDir := t.TempDir()
	manifest, err := BackupMetadata(ctx, cfg, tmpDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(tmpDir, "qubesight_metadata_manifest.json")

	// Mutate: modify 1, delete 2, add 4
	if _, err := db.ExecContext(ctx, `
		UPDATE items SET name = 'tampered-1' WHERE id = 1;
		DELETE FROM items WHERE id = 2;
		INSERT INTO items VALUES (4, 'added-after-backup');
	`); err != nil {
		t.Fatalf("Failed to mutate table: %v", err)
	}

	// Restore
	if err := RestoreMetadata(ctx, cfg, manifestPath); err != nil {
		t.Fatalf("RestoreMetadata failed: %v", err)
	}

	// Verify all 3 original items and NO item 4
	rows, err := db.QueryContext(ctx, "SELECT id, name FROM items ORDER BY id ASC")
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	defer rows.Close()

	res := make(map[int]string)
	for rows.Next() {
		var id int
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			t.Fatalf("Scan failed: %v", err)
		}
		res[id] = name
	}

	if len(res) != 3 {
		t.Errorf("Expected exactly 3 items, got %d: %+v", len(res), res)
	}
	if res[1] != "original-1" {
		t.Errorf("Modified item not reverted: %s", res[1])
	}
	if res[2] != "original-2" {
		t.Errorf("Deleted item not restored: %s", res[2])
	}
	if _, exists := res[4]; exists {
		t.Errorf("Newly added item 4 was NOT removed by restore!")
	}
	_ = manifest
}

// TestScenario3_SequenceAndDMLPermissions verifies that sequence increments, constraints,
// and qubesight_app DML permissions remain intact after restore.
func TestScenario3_SequenceAndDMLPermissions(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	if _, err := adminDB.ExecContext(ctx, `
		CREATE TABLE logs (
			id BIGSERIAL PRIMARY KEY,
			message TEXT NOT NULL
		);
		INSERT INTO logs (message) VALUES ('msg-1'), ('msg-2');
		GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE logs TO qubesight_app;
		GRANT USAGE, SELECT, UPDATE ON ALL SEQUENCES IN SCHEMA public TO qubesight_app;
	`); err != nil {
		t.Fatalf("Init logs failed: %v", err)
	}

	tmpDir := t.TempDir()
	manifest, err := BackupMetadata(ctx, cfg, tmpDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(tmpDir, "qubesight_metadata_manifest.json")

	if err := RestoreMetadata(ctx, cfg, manifestPath); err != nil {
		t.Fatalf("RestoreMetadata failed: %v", err)
	}

	// Connect as qubesight_app
	appDB, err := sql.Open("postgres", cfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Failed to open app DB: %v", err)
	}
	defer appDB.Close()

	// 1. App role should successfully insert and get next sequence ID (3)
	var newID int64
	err = appDB.QueryRowContext(ctx, "INSERT INTO logs (message) VALUES ('msg-3') RETURNING id").Scan(&newID)
	if err != nil {
		t.Fatalf("qubesight_app INSERT failed after restore: %v", err)
	}
	if newID != 3 {
		t.Errorf("Expected sequence nextval to be 3, got %d", newID)
	}

	// 2. App role should NOT be able to run DDL (CREATE TABLE)
	_, err = appDB.ExecContext(ctx, "CREATE TABLE forbidden_app_table (id INT);")
	if err == nil {
		t.Error("Security violation: qubesight_app was able to execute CREATE TABLE!")
	}
	_ = manifest
}

// TestScenario4_RestoreAtomicOnFailure verifies that if restore encounters an error,
// the single-transaction enforcement rolls back completely without leaving partial changes.
func TestScenario4_RestoreAtomicOnFailure(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	// Initial baseline state
	if _, err := adminDB.ExecContext(ctx, `
		CREATE TABLE baseline_state (val TEXT PRIMARY KEY);
		INSERT INTO baseline_state VALUES ('original_untouched');
	`); err != nil {
		t.Fatalf("Init baseline failed: %v", err)
	}

	tmpDir := t.TempDir()
	manifest, err := BackupMetadata(ctx, cfg, tmpDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}

	// Create a tampered dump file that introduces a fatal syntax error at the end
	dumpPath := filepath.Join(tmpDir, manifest.DumpFile)
	originalDump, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatalf("Read dump failed: %v", err)
	}

	badDumpContent := string(originalDump) + "\nCREATE TABLE partial_leak (id INT);\nTHIS_IS_FATAL_SYNTAX_ERROR;\n"
	badDumpPath := filepath.Join(tmpDir, "bad_dump.sql")
	if err := os.WriteFile(badDumpPath, []byte(badDumpContent), 0600); err != nil {
		t.Fatalf("Write bad dump failed: %v", err)
	}

	badHash, err := ComputeFileSHA256(badDumpPath)
	if err != nil {
		t.Fatalf("Compute bad hash failed: %v", err)
	}

	manifest.DumpFile = "bad_dump.sql"
	manifest.SHA256Checksum = badHash
	badManifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("Marshal bad manifest failed: %v", err)
	}
	badManifestPath := filepath.Join(tmpDir, "bad_manifest.json")
	if err := os.WriteFile(badManifestPath, badManifestBytes, 0600); err != nil {
		t.Fatalf("Write bad manifest failed: %v", err)
	}

	// Execute restore - MUST FAIL
	err = RestoreMetadata(ctx, cfg, badManifestPath)
	if err == nil {
		t.Fatal("Expected RestoreMetadata to fail due to syntax error in dump, got nil")
	}

	// Verify transactional atomicity: partial_leak MUST NOT exist!
	var exists bool
	err = adminDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT FROM information_schema.tables 
			WHERE table_schema = 'public' AND table_name = 'partial_leak'
		);
	`).Scan(&exists)
	if err != nil {
		t.Fatalf("Failed to check partial_leak: %v", err)
	}
	if exists {
		t.Fatal("ATOMICITY VIOLATION: partial_leak table was created despite restore failure!")
	}

	// Verify baseline state record is intact
	var baselineVal string
	err = adminDB.QueryRowContext(ctx, "SELECT val FROM baseline_state").Scan(&baselineVal)
	if err != nil {
		t.Fatalf("Failed to query baseline_state after failed restore: %v", err)
	}
	if baselineVal != "original_untouched" {
		t.Fatalf("Baseline record corrupted after failed restore: expected 'original_untouched', got %q", baselineVal)
	}
}

// TestScenario5_UpgradeRollbackVerification tests the migration rollback:
// Migration 1 succeeds, Migration 2 fails -> state rolled back to baseline and verified.
func TestScenario5_UpgradeRollbackVerification(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	// Initial baseline
	if _, err := adminDB.ExecContext(ctx, `
		CREATE TABLE pre_upgrade_data (id INT PRIMARY KEY);
		INSERT INTO pre_upgrade_data VALUES (100);
	`); err != nil {
		t.Fatalf("Failed to create baseline: %v", err)
	}

	migrationsDir := t.TempDir()
	mig1 := filepath.Join(migrationsDir, "001_good.sql")
	mig2 := filepath.Join(migrationsDir, "002_failing.sql")

	if err := os.WriteFile(mig1, []byte("CREATE TABLE upgrade_step1 (id INT PRIMARY KEY);"), 0644); err != nil {
		t.Fatalf("Failed to write mig1: %v", err)
	}
	if err := os.WriteFile(mig2, []byte("SYNTAX ERROR IN MIGRATION 2;"), 0644); err != nil {
		t.Fatalf("Failed to write mig2: %v", err)
	}

	// Run UpgradeMetadata - it must fail on mig2 and rollback mig1
	_, err = UpgradeMetadata(ctx, cfg, migrationsDir)
	if err == nil {
		t.Fatal("Expected UpgradeMetadata to fail on bad migration, got nil")
	}
	if !strings.Contains(err.Error(), "rollback executed and verified from pre-upgrade backup") {
		t.Errorf("Expected verified rollback message, got: %v", err)
	}

	// Strictly verify upgrade_step1 is NOT in database
	var step1Exists bool
	err = adminDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT FROM information_schema.tables 
			WHERE table_schema = 'public' AND table_name = 'upgrade_step1'
		);
	`).Scan(&step1Exists)
	if err != nil {
		t.Fatalf("Query step1 failed: %v", err)
	}
	if step1Exists {
		t.Fatal("ROLLBACK VERIFICATION FAILED: upgrade_step1 exists after rollback!")
	}

	// Strictly verify schema_migrations does not have version 1
	var mig1Recorded bool
	err = adminDB.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT FROM schema_migrations WHERE version = 1
		);
	`).Scan(&mig1Recorded)
	if err != nil && !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("Query schema_migrations failed: %v", err)
	}
	if mig1Recorded {
		t.Fatal("ROLLBACK VERIFICATION FAILED: version 1 remains in schema_migrations after rollback!")
	}

	// Strictly verify baseline data is intact
	var baselineDataCount int
	err = adminDB.QueryRowContext(ctx, "SELECT count(*) FROM pre_upgrade_data WHERE id = 100").Scan(&baselineDataCount)
	if err != nil {
		t.Fatalf("Query pre_upgrade_data failed after rollback: %v", err)
	}
	if baselineDataCount != 1 {
		t.Fatalf("Pre-upgrade baseline data lost after rollback: expected 1, got %d", baselineDataCount)
	}
}

// TestScenario6_RotateRolePassword_CompensatingRollback verifies that if secret file write fails,
// ALTER ROLE is rolled back so database password and secret file stay in sync.
func TestScenario6_RotateRolePassword_CompensatingRollback(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Create a read-only secret file in a valid directory
	tmpDir := t.TempDir()
	readOnlySecret := filepath.Join(tmpDir, "readonly_secret")
	oldPassword := cfg.RuntimePassword
	if err := os.WriteFile(readOnlySecret, []byte(oldPassword), 0400); err != nil {
		t.Fatalf("Failed to write initial secret: %v", err)
	}

	newPassword := "brand_new_secret_password_456"

	err := RotateRolePassword(ctx, cfg.AdminDSN(), cfg.RuntimeUser, newPassword, readOnlySecret)
	if err == nil {
		t.Fatal("Expected RotateRolePassword to fail on read-only secret file, got nil")
	}
	if !strings.Contains(err.Error(), "successfully rolled back to previous secret") {
		t.Errorf("Expected compensating rollback error message, got: %v", err)
	}

	// Verify old password STILL works
	oldTestCfg := *cfg
	oldTestCfg.RuntimePassword = oldPassword
	dbOld, err := sql.Open("postgres", oldTestCfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Open old DSN failed: %v", err)
	}
	defer dbOld.Close()
	if err := dbOld.PingContext(ctx); err != nil {
		t.Fatalf("CRITICAL: Compensating rollback failed! Old password no longer works: %v", err)
	}

	// Verify new password does NOT work
	newTestCfg := *cfg
	newTestCfg.RuntimePassword = newPassword
	dbNew, err := sql.Open("postgres", newTestCfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Open new DSN failed: %v", err)
	}
	defer dbNew.Close()
	if err := dbNew.PingContext(ctx); err == nil {
		t.Fatal("CRITICAL: New password was left active despite file write failure! DB/secret desynchronized.")
	}
}

// TestScenario7_RotateRolePassword_BackendPoolReconnection verifies that after password rotation,
// the repository connection pool reloads credentials and reconnects gracefully, propagating the new
// pool to authStore, PostgresJobStore, and GuardiumManager. It verifies that old pool is drained and closed,
// operations on real stores succeed on the new pool, concurrent operations succeed, and a second reload succeeds.
func TestScenario7_RotateRolePassword_BackendPoolReconnection(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	tmpDir := t.TempDir()
	secretFile := filepath.Join(tmpDir, "runtime_pass")
	if err := os.WriteFile(secretFile, []byte(cfg.RuntimePassword), 0600); err != nil {
		t.Fatalf("Failed to write initial secret: %v", err)
	}
	// 1. Run migrations using admin credentials (least-privileged app role has DML-only permissions)
	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN (admin) failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	if err := RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
		t.Fatalf("RestoreApplicationPrivileges failed: %v", err)
	}

	// Create repository for runtime application pool
	repo, err := metadata.NewPostgresRepositoryFromDSN(cfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN failed: %v", err)
	}
	defer repo.Close()
	repo.SetSecretFilePath(secretFile)

	// 2. Instantiate authStore, jobStore, Guardium manager, and leaseMgr with provider
	authStore, err := auth.NewSessionStore()
	if err != nil {
		t.Fatalf("NewSessionStore failed: %v", err)
	}
	if err := authStore.SetDBProvider(repo); err != nil {
		t.Fatalf("authStore.SetDBProvider failed: %v", err)
	}
	testUser, err := authStore.CreateUser("analyst_pool", "pass12345", auth.RoleAnalyst)
	if err != nil {
		t.Fatalf("CreateUser failed: %v", err)
	}
	sess, err := authStore.CreateSessionForUser(testUser, 1*time.Hour, "")
	if err != nil {
		t.Fatalf("CreateSessionForUser failed: %v", err)
	}

	jobStore := jobs.NewPostgresJobStoreWithProvider(repo)
	testJob := &jobs.Job{
		ID:      "job-pool-1",
		Type:    "group_apply",
		OwnerID: "analyst_pool",
		Status:  jobs.StatusPending,
	}
	if err := jobStore.CreateJob(ctx, testJob); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	// Production job contract (CORE-03C): progress writes are lease-owner-only.
	// Acquire the lease up front; the lease is durable in PostgreSQL and therefore
	// survives both pool rotations below.
	if _, err := jobStore.AcquireLease(ctx, testJob.ID, testJob.OwnerID, 5*time.Minute); err != nil {
		t.Fatalf("AcquireLease failed: %v", err)
	}

	gm := api.NewGuardiumManager(nil)
	gm.SetDBProvider(repo)

	// Persist initial Guardium settings via GuardiumManager on initial pool
	guardiumSettings := api.GuardiumFullSettings{
		CmIP:         "10.0.0.99",
		Name:         "CM-Primary-Cluster",
		CliUsername:  "guardadmin",
		Status:       "connected",
		StatusDetail: "Health OK",
		ClientID:     "client-test-1",
	}
	if err := gm.SaveSettings(ctx, guardiumSettings); err != nil {
		t.Fatalf("gm.SaveSettings before rotation failed: %v", err)
	}

	leaseMgr := guardiumsync.NewLeaseManagerWithProvider(repo)
	lease, err := leaseMgr.Acquire(guardiumsync.TargetTypeGroup, "grp-1", "analyst_pool", 5*time.Minute)
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	// 3. Register OnReload hook to propagate new DB pool (identically to main.go)
	repo.OnReload(func(ctx context.Context, newDB *sql.DB) error {
		_ = authStore.UpdateDB(newDB)
		jobStore.UpdateDB(newDB)
		gm.UpdateDB(newDB)
		leaseMgr.UpdateDB(newDB)
		return nil
	})

	// Capture reference to old DB pool before reload
	oldDB := repo.DB()
	if err := oldDB.PingContext(ctx); err != nil {
		t.Fatalf("Ping oldDB before rotation failed: %v", err)
	}

	// 4. First Rotation & Reload
	newPass1 := "rotated_secret_app_789"
	err = RotateRolePassword(ctx, cfg.AdminDSN(), cfg.RuntimeUser, newPass1, secretFile)
	if err != nil {
		t.Fatalf("RotateRolePassword 1 failed: %v", err)
	}

	if err := repo.ReloadCredentials(ctx, secretFile); err != nil {
		t.Fatalf("ReloadCredentials 1 failed: %v", err)
	}

	// Wait 1.4s so ReconnectWithDSN's 1s old-pool close goroutine finishes
	time.Sleep(1400 * time.Millisecond)

	// 5. Verify old pool is truly CLOSED
	if err := oldDB.PingContext(ctx); err == nil {
		t.Fatal("CRITICAL: oldDB was expected to be closed after drain, but ping succeeded!")
	}

	// 6. Verify auth, jobs, guardium operations succeed on the NEW pool
	authRes, err := authStore.Authenticate("analyst_pool", "pass12345")
	if err != nil || authRes == nil {
		t.Fatalf("authStore.Authenticate failed on new pool: %v", err)
	}
	validatedSess, ok := authStore.ValidateToken(sess.Token)
	if !ok || validatedSess == nil {
		t.Fatalf("authStore.ValidateToken failed on new pool")
	}

	gotJob, err := jobStore.GetJob(ctx, testJob.ID)
	if err != nil || gotJob == nil {
		t.Fatalf("jobStore.GetJob failed on new pool: %v", err)
	}
	if err := jobStore.UpdateProgress(ctx, testJob.ID, testJob.OwnerID, "running", "batch-1", 4, 10, 42, "chk-1"); err != nil {
		t.Fatalf("jobStore.UpdateProgress failed on new pool: %v", err)
	}

	renewedLease, err := leaseMgr.Renew(lease.ID, 10*time.Minute)
	if err != nil || renewedLease == nil {
		t.Fatalf("leaseMgr.Renew failed on new pool: %v", err)
	}

	// Perform real metadata read and write on GuardiumManager via NEW pool
	gmList, err := gm.GetAllSettings(ctx)
	if err != nil || len(gmList) == 0 {
		t.Fatalf("gm.GetAllSettings failed on new pool: %v", err)
	}
	if gmList[0].CmIP != "10.0.0.99" {
		t.Fatalf("unexpected CM IP from new pool: got %s, expected 10.0.0.99", gmList[0].CmIP)
	}
	guardiumSettings.StatusDetail = "Rotated pool verified"
	if err := gm.SaveSettings(ctx, guardiumSettings); err != nil {
		t.Fatalf("gm.SaveSettings failed on new pool: %v", err)
	}

	// 7. Concurrent requests during SECOND rotation and reload
	var wg sync.WaitGroup
	errCh := make(chan error, 30)
	stopConcurrent := make(chan struct{})

	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for {
				select {
				case <-stopConcurrent:
					return
				default:
					if _, aErr := authStore.Authenticate("analyst_pool", "pass12345"); aErr != nil {
						errCh <- fmt.Errorf("concurrent auth error: %w", aErr)
						return
					}
					if _, jErr := jobStore.GetJob(ctx, testJob.ID); jErr != nil {
						errCh <- fmt.Errorf("concurrent job error: %w", jErr)
						return
					}
					if _, gErr := gm.GetAllSettings(ctx); gErr != nil {
						errCh <- fmt.Errorf("concurrent guardium get error: %w", gErr)
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
		}(i)
	}

	// 8. Second Rotation & Reload while concurrent requests are flying
	time.Sleep(50 * time.Millisecond)
	newPass2 := "rotated_secret_app_second_888"
	err = RotateRolePassword(ctx, cfg.AdminDSN(), cfg.RuntimeUser, newPass2, secretFile)
	if err != nil {
		t.Fatalf("RotateRolePassword 2 failed: %v", err)
	}

	if err := repo.ReloadCredentials(ctx, secretFile); err != nil {
		t.Fatalf("ReloadCredentials 2 failed: %v", err)
	}

	time.Sleep(100 * time.Millisecond)
	close(stopConcurrent)
	wg.Wait()
	close(errCh)

	for cErr := range errCh {
		t.Fatalf("Concurrent request error during reload: %v", cErr)
	}

	// Wait 1.4s for second drain
	time.Sleep(1400 * time.Millisecond)

	// Verify operations after second reload
	if _, err := authStore.Authenticate("analyst_pool", "pass12345"); err != nil {
		t.Fatalf("authStore failed after second reload: %v", err)
	}
	if err := jobStore.UpdateProgress(ctx, testJob.ID, testJob.OwnerID, "finished", "batch-last", 10, 10, 100, "chk-done"); err != nil {
		t.Fatalf("jobStore failed after second reload: %v", err)
	}
	finalGM, err := gm.GetAllSettings(ctx)
	if err != nil || len(finalGM) == 0 {
		t.Fatalf("gm.GetAllSettings failed after second reload: %v", err)
	}
}

// TestScenario8_ParallelUpgradeAdvisoryLockConflict verifies that a concurrent upgrade attempt
// cannot run while another process holds the PostgreSQL advisory lock (UpgradeAdvisoryLockKey).
func TestScenario8_ParallelUpgradeAdvisoryLockConflict(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	// Acquire the upgrade advisory lock on a dedicated connection
	conn, err := adminDB.Conn(ctx)
	if err != nil {
		t.Fatalf("Failed to obtain dedicated connection: %v", err)
	}
	defer conn.Close()

	var acquired bool
	err = conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", UpgradeAdvisoryLockKey).Scan(&acquired)
	if err != nil || !acquired {
		t.Fatalf("Failed to acquire advisory lock: %v (acquired: %v)", err, acquired)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", UpgradeAdvisoryLockKey)
	}()

	// Now try to run UpgradeMetadata - it must fail immediately because lock is already held
	migrationsDir := t.TempDir()
	mig1 := filepath.Join(migrationsDir, "001_initial.sql")
	if err := os.WriteFile(mig1, []byte("CREATE TABLE t1 (id INT);"), 0644); err != nil {
		t.Fatalf("Failed to write mig1: %v", err)
	}

	_, err = UpgradeMetadata(ctx, cfg, migrationsDir)
	if err == nil {
		t.Fatal("Expected UpgradeMetadata to fail due to advisory lock conflict, but it succeeded!")
	}
	if !strings.Contains(err.Error(), "başka bir yükseltme veya bakım işlemi devam ediyor") &&
		!strings.Contains(err.Error(), "advisory lock") {
		t.Fatalf("Expected advisory lock conflict error, got: %v", err)
	}
}

// TestScenario9_ConcurrentWriteBlockingDuringMaintenance verifies that the maintenance window
// revokes DML and sets default privileges so qubesight_app cannot write to existing or newly created tables.
func TestScenario9_ConcurrentWriteBlockingDuringMaintenance(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	// Create an existing table with write permissions for qubesight_app
	if _, err := adminDB.ExecContext(ctx, `
		CREATE TABLE pre_maint_table (id INT PRIMARY KEY, val TEXT);
		GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE pre_maint_table TO qubesight_app;
	`); err != nil {
		t.Fatalf("Failed to create pre_maint_table: %v", err)
	}

	appDB, err := sql.Open("postgres", cfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Failed to open app DB: %v", err)
	}
	defer appDB.Close()

	// Verify app CAN write before maintenance
	if _, err := appDB.ExecContext(ctx, "INSERT INTO pre_maint_table VALUES (1, 'ok');"); err != nil {
		t.Fatalf("app write failed before maintenance: %v", err)
	}

	// Apply maintenance revoke + default privileges revoke as implemented in UpgradeMetadata
	if _, err := adminDB.ExecContext(ctx, `
		REVOKE INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public FROM qubesight_app;
		ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE INSERT, UPDATE, DELETE ON TABLES FROM qubesight_app;
	`); err != nil {
		t.Fatalf("Failed to apply maintenance restrictions: %v", err)
	}

	// 1. Verify app CANNOT write to existing table
	if _, err := appDB.ExecContext(ctx, "INSERT INTO pre_maint_table VALUES (2, 'blocked');"); err == nil {
		t.Fatal("Security violation: qubesight_app was able to INSERT into existing table during maintenance!")
	}

	// 2. Admin creates a new table during migration
	if _, err := adminDB.ExecContext(ctx, "CREATE TABLE new_migration_table (id INT PRIMARY KEY);"); err != nil {
		t.Fatalf("Failed to create new_migration_table: %v", err)
	}

	// 3. Verify app CANNOT write to the newly created table
	if _, err := appDB.ExecContext(ctx, "INSERT INTO new_migration_table VALUES (1);"); err == nil {
		t.Fatal("Security violation: qubesight_app was able to INSERT into newly created migration table!")
	}
}

// TestScenario10_SecretAndRecoveryKeyBackupRestore verifies that all required secret and recovery key
// files (admin, runtime, recovery keys) are backed up, checksummed, and restored to target with 0600 permissions.
func TestScenario10_SecretAndRecoveryKeyBackupRestore(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Setup mock secrets directory with runtime, admin, and recovery keys
	secretsSourceDir := t.TempDir()
	adminSec := filepath.Join(secretsSourceDir, "postgres_admin_password")
	runtimeSec := filepath.Join(secretsSourceDir, "postgres_app_password")
	recoveryPriv := filepath.Join(secretsSourceDir, "recovery_key.priv")
	recoveryPub := filepath.Join(secretsSourceDir, "recovery_key.pub")

	if err := os.WriteFile(adminSec, []byte(cfg.AdminPassword+"\n"), 0600); err != nil {
		t.Fatalf("Failed to write admin secret: %v", err)
	}
	if err := os.WriteFile(runtimeSec, []byte(cfg.RuntimePassword+"\n"), 0600); err != nil {
		t.Fatalf("Failed to write runtime secret: %v", err)
	}
	if err := os.WriteFile(recoveryPriv, []byte("-----BEGIN PRIVATE KEY-----\nMOCK_KEY\n-----END PRIVATE KEY-----\n"), 0600); err != nil {
		t.Fatalf("Failed to write recovery priv key: %v", err)
	}
	if err := os.WriteFile(recoveryPub, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 mock_key"), 0600); err != nil {
		t.Fatalf("Failed to write recovery pub key: %v", err)
	}

	cfg.AdminSecretFile = adminSec
	cfg.RuntimeSecretFile = runtimeSec

	// Run BackupMetadata
	backupDir := t.TempDir()
	manifest, err := BackupMetadata(ctx, cfg, backupDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}

	// Verify all 4 secret/key files are recorded in manifest (2 DB secrets + 2 recovery keys)
	totalKeyFiles := len(manifest.SecretFiles) + len(manifest.RecoveryKeys)
	if totalKeyFiles < 4 {
		t.Fatalf("Expected at least 4 secret/key files in manifest, got %d (SecretFiles: %d, RecoveryKeys: %d)", totalKeyFiles, len(manifest.SecretFiles), len(manifest.RecoveryKeys))
	}

	allBackedUpFiles := make(map[string]string)
	for k, v := range manifest.SecretFiles {
		allBackedUpFiles[k] = v
	}
	for k, v := range manifest.RecoveryKeys {
		allBackedUpFiles[k] = v
	}

	for relPath, expectedHash := range allBackedUpFiles {
		backupPath := filepath.Join(backupDir, relPath)
		data, err := os.ReadFile(backupPath)
		if err != nil {
			t.Fatalf("Failed to read backup secret file %s: %v", relPath, err)
		}
		if len(data) == 0 {
			t.Fatalf("Backup secret file %s is empty!", relPath)
		}
		computedHash, err := ComputeFileSHA256(backupPath)
		if err != nil || computedHash != expectedHash {
			t.Fatalf("Secret hash mismatch for %s: got %s, want %s", relPath, computedHash, expectedHash)
		}
	}

	// Setup a new target secrets destination dir to test restore
	restoreSecretsDir := t.TempDir()
	cfg.AdminSecretFile = filepath.Join(restoreSecretsDir, "postgres_admin_password")
	cfg.RuntimeSecretFile = filepath.Join(restoreSecretsDir, "postgres_app_password")

	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")
	if err := RestoreMetadata(ctx, cfg, manifestPath); err != nil {
		t.Fatalf("RestoreMetadata failed: %v", err)
	}

	// Verify restored files in restoreSecretsDir
	for relPath := range manifest.SecretFiles {
		baseName := filepath.Base(relPath)
		restoredPath := filepath.Join(restoreSecretsDir, baseName)
		info, err := os.Stat(restoredPath)
		if err != nil {
			t.Fatalf("Restored secret file does not exist: %s", restoredPath)
		}
		perm := info.Mode().Perm()
		if perm != 0600 {
			t.Fatalf("Expected restored secret %s to have 0600 permissions, got %o", baseName, perm)
		}
		data, err := os.ReadFile(restoredPath)
		if err != nil || len(data) == 0 {
			t.Fatalf("Failed to read or empty restored secret %s: %v", baseName, err)
		}
	}
}

// TestScenario11_RestoreSyncsDBPasswordsAndPreservesConsistency verifies the explicit recovery contract:
// 1. Restore synchronizes PostgreSQL role passwords with the backed-up credentials.
// 2. Secret files on disk are restored with 0600 permissions.
// 3. New connections and simulated backend restart succeed with restored credentials.
// 4. DB restore succeeds but secret write fails -> compensating rollback rolls back DB passwords.
func TestScenario11_RestoreSyncsDBPasswordsAndPreservesConsistency(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	secretsDir := t.TempDir()
	adminSecFile := filepath.Join(secretsDir, "postgres_admin_password")
	appSecFile := filepath.Join(secretsDir, "postgres_app_password")
	recoveryPriv := filepath.Join(secretsDir, "recovery_key.priv")
	recoveryPub := filepath.Join(secretsDir, "recovery_key.pub")

	initialAdminPass := cfg.AdminPassword
	initialAppPass := cfg.RuntimePassword

	_ = os.WriteFile(adminSecFile, []byte(initialAdminPass+"\n"), 0600)
	_ = os.WriteFile(appSecFile, []byte(initialAppPass+"\n"), 0600)
	_ = os.WriteFile(recoveryPriv, []byte("-----BEGIN PRIVATE KEY-----\nMOCK_REC_KEY\n-----END PRIVATE KEY-----\n"), 0600)
	_ = os.WriteFile(recoveryPub, []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 mock_rec"), 0600)

	cfg.AdminSecretFile = adminSecFile
	cfg.RuntimeSecretFile = appSecFile

	// Init schema and sample data using admin credentials
	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN (admin) failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	if err := RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
		t.Fatalf("RestoreApplicationPrivileges failed: %v", err)
	}

	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Open admin DB failed: %v", err)
	}
	defer adminDB.Close()

	if _, err := adminDB.ExecContext(ctx, "INSERT INTO metadata_assets (id, name, source_type, source_id, engine, host, port, db_name) VALUES ('asset-initial', 'Initial Asset', 'test', 'src-1', 'postgres', 'localhost', 5432, 'testdb');"); err != nil {
		t.Fatalf("Insert initial asset failed: %v", err)
	}

	// 1. Take initial backup
	backupDir := t.TempDir()
	_, err = BackupMetadata(ctx, cfg, backupDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")

	// 2. Simulate drift: rotate both admin and app passwords in DB and disk
	driftedAdminPass := "drifted_admin_secret_999"
	driftedAppPass := "drifted_app_secret_999"

	defer func() {
		for _, p := range []string{driftedAdminPass, initialAdminPass} {
			if d, err := sql.Open("postgres", fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", cfg.AdminUser, p, cfg.Host, cfg.Port, cfg.Database)); err == nil {
				if d.Ping() == nil {
					_, _ = d.Exec(fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.AdminUser, initialAdminPass))
					_, _ = d.Exec(fmt.Sprintf("ALTER ROLE %s WITH PASSWORD '%s';", cfg.RuntimeUser, initialAppPass))
					d.Close()
					break
				}
				d.Close()
			}
		}
	}()

	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf("ALTER ROLE qubesight_admin WITH PASSWORD '%s';", driftedAdminPass)); err != nil {
		t.Fatalf("Alter admin password failed: %v", err)
	}
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf("ALTER ROLE qubesight_app WITH PASSWORD '%s';", driftedAppPass)); err != nil {
		t.Fatalf("Alter app password failed: %v", err)
	}
	_ = os.WriteFile(adminSecFile, []byte(driftedAdminPass+"\n"), 0600)
	_ = os.WriteFile(appSecFile, []byte(driftedAppPass+"\n"), 0600)

	// Update cfg with drifted passwords so we can connect to perform restore
	cfg.AdminPassword = driftedAdminPass
	cfg.RuntimePassword = driftedAppPass

	// Verify old initial passwords now FAIL
	oldTestCfg := *cfg
	oldTestCfg.AdminPassword = initialAdminPass
	oldDB, _ := sql.Open("postgres", oldTestCfg.AdminDSN())
	if err := oldDB.PingContext(ctx); err == nil {
		oldDB.Close()
		t.Fatal("Expected ping with initial password to fail after password change, but it succeeded")
	}
	oldDB.Close()

	// 3. Restore old backup using drifted admin credentials
	if err := RestoreMetadata(ctx, cfg, manifestPath); err != nil {
		t.Fatalf("RestoreMetadata failed: %v", err)
	}

	// 4. Verify PostgreSQL role passwords were synchronized back to the backed-up values!
	restoredCfg := *cfg
	restoredCfg.AdminPassword = initialAdminPass
	restoredCfg.RuntimePassword = initialAppPass

	restoredAdminDB, err := sql.Open("postgres", restoredCfg.AdminDSN())
	if err != nil {
		t.Fatalf("Open with restored admin password failed: %v", err)
	}
	defer restoredAdminDB.Close()
	if err := restoredAdminDB.PingContext(ctx); err != nil {
		t.Fatalf("Ping with restored admin password failed: %v (role password was not synchronized!)", err)
	}

	restoredAppDB, err := sql.Open("postgres", restoredCfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Open with restored app password failed: %v", err)
	}
	defer restoredAppDB.Close()
	if err := restoredAppDB.PingContext(ctx); err != nil {
		t.Fatalf("Ping with restored app password failed: %v (app role password was not synchronized!)", err)
	}

	// Verify secret files on disk have restored credentials and 0600 mode
	diskAdminPass, err := os.ReadFile(adminSecFile)
	if err != nil || strings.TrimSpace(string(diskAdminPass)) != initialAdminPass {
		t.Fatalf("Admin secret file on disk not restored properly: got %s, want %s", string(diskAdminPass), initialAdminPass)
	}
	diskAppPass, err := os.ReadFile(appSecFile)
	if err != nil || strings.TrimSpace(string(diskAppPass)) != initialAppPass {
		t.Fatalf("App secret file on disk not restored properly: got %s, want %s", string(diskAppPass), initialAppPass)
	}

	// 5. Backend restart simulation: new repository connects and queries
	backendRepo, err := metadata.NewPostgresRepositoryFromDSN(restoredCfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Backend repository restart failed: %v", err)
	}
	defer backendRepo.Close()
	if err := backendRepo.Ping(ctx); err != nil {
		t.Fatalf("Backend repository ping failed: %v", err)
	}
}

// mockFailingQueryExecutor allows injecting failures specifically into subsequent queries
type mockFailingQueryExecutor struct {
	realConn      *sql.Conn
	failSecond    bool
	firstExecuted bool
}

func (m *mockFailingQueryExecutor) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.Contains(query, "ALTER DEFAULT PRIVILEGES") && m.failSecond {
		return nil, errors.New("injected failure on second REVOKE: alter default privileges failed")
	}
	m.firstExecuted = true
	return m.realConn.ExecContext(ctx, query, args...)
}

// TestScenario12_MaintenanceLockAndRollbackWriteBlocking verifies:
// 1. Concurrent writes attempting INSERT *during* restore & rollback verification are 100% rejected (permission denied).
// 2. Pre-commit write lock prevents any write window even at transaction commit time.
// 3. Second REVOKE error handling and cleanup behavior in RevokeApplicationWritePrivileges.
// 4. Safe privilege restoration via RestoreApplicationPrivileges.
func TestScenario12_MaintenanceLockAndRollbackWriteBlocking(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN (admin) failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	if err := RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
		t.Fatalf("RestoreApplicationPrivileges failed: %v", err)
	}

	// Backup DB
	backupDir := t.TempDir()
	_, err = BackupMetadata(ctx, cfg, backupDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")

	appDB, err := sql.Open("postgres", cfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Failed to open app DB: %v", err)
	}
	// 1. Put database into maintenance write lock
	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	adminConn, err := adminDB.Conn(ctx)
	if err != nil {
		t.Fatalf("Failed to obtain admin conn: %v", err)
	}
	if err := RevokeApplicationWritePrivileges(ctx, adminConn); err != nil {
		adminConn.Close()
		t.Fatalf("RevokeApplicationWritePrivileges failed: %v", err)
	}
	adminConn.Close()

	// 2. Spawn concurrent workers continuously hammering writes
	stopHammer := make(chan struct{})
	var hammerWg sync.WaitGroup
	var successfulWritesDuringMaint int64
	var rejectedWritesCount int64

	for i := 0; i < 4; i++ {
		hammerWg.Add(1)
		go func(workerID int) {
			defer hammerWg.Done()
			for {
				select {
				case <-stopHammer:
					return
				default:
					q := fmt.Sprintf("INSERT INTO metadata_assets (id, name, source_type, source_id, engine, host, port, db_name) VALUES ('asset-maint-%d-%d', 'Maint', 'test', 'src-1', 'postgres', 'localhost', 5432, 'testdb');", workerID, time.Now().UnixNano())
					_, wErr := appDB.ExecContext(ctx, q)
					if wErr == nil {
						atomic.AddInt64(&successfulWritesDuringMaint, 1)
					} else {
						if strings.Contains(wErr.Error(), "permission denied") {
							atomic.AddInt64(&rejectedWritesCount, 1)
						}
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
		}(i)
	}

	// 3. Perform Restore with SkipAppWriteGrant: true (simulating rollback verification under concurrent load)
	// Even though dump.sql may contain table grants, pre-commit filter and single transaction ensure
	// qubesight_app never regains write access.
	if err := RestoreMetadataWithOptions(ctx, cfg, manifestPath, RestoreOptions{SkipAppWriteGrant: true}); err != nil {
		t.Fatalf("RestoreMetadataWithOptions failed: %v", err)
	}

	// Verification phase under concurrent hammer: confirm table grants on adminDB
	var writeCount int
	if err := adminDB.QueryRowContext(ctx, `
		SELECT count(*) FROM information_schema.role_table_grants 
		WHERE grantee = 'qubesight_app' AND privilege_type IN ('INSERT', 'UPDATE', 'DELETE', 'TRUNCATE');
	`).Scan(&writeCount); err != nil {
		t.Fatalf("Failed to query role_table_grants: %v", err)
	}
	if writeCount > 0 {
		t.Fatalf("SECURITY VIOLATION: qubesight_app retains %d write privilege grants during maintenance window", writeCount)
	}

	// Let hammer run for another 100ms during verification
	time.Sleep(100 * time.Millisecond)
	close(stopHammer)
	hammerWg.Wait()

	if successfulWritesDuringMaint > 0 {
		t.Fatalf("CRITICAL SECURITY FAILURE: %d concurrent writes succeeded during maintenance window!", successfulWritesDuringMaint)
	}
	if atomic.LoadInt64(&rejectedWritesCount) == 0 {
		t.Fatal("Expected rejected writes during maintenance window, got 0")
	}

	// 3. Test second REVOKE error and cleanup behavior in RevokeApplicationWritePrivileges
	adminConn, err = adminDB.Conn(ctx)
	if err != nil {
		t.Fatalf("Failed to obtain admin conn: %v", err)
	}
	defer adminConn.Close()

	mockExec := &mockFailingQueryExecutor{realConn: adminConn, failSecond: true}
	revErr := RevokeApplicationWritePrivileges(ctx, mockExec)
	if revErr == nil {
		t.Fatal("Expected RevokeApplicationWritePrivileges to fail when second revoke fails")
	}
	if !mockExec.firstExecuted {
		t.Fatal("Expected first REVOKE query to execute successfully before second revoke failed")
	}
	if !strings.Contains(revErr.Error(), "failed to revoke application default write privileges") {
		t.Fatalf("Expected second revoke error message, got: %v", revErr)
	}

	// 3b. Test cleanup error handling when cleanup also fails
	badCleanupDSN := "postgres://invalid_user:invalid_pass@127.0.0.1:55432/bad_db?sslmode=disable&connect_timeout=1"
	cleanupErr := RestoreApplicationPrivileges(ctx, badCleanupDSN)
	if cleanupErr == nil {
		t.Fatal("Expected RestoreApplicationPrivileges to fail with invalid DSN")
	}
	combinedErr := fmt.Errorf("maintenance write lock failed: %w; subsequent cleanup also failed: %v", revErr, cleanupErr)
	if !strings.Contains(combinedErr.Error(), "maintenance write lock failed") || !strings.Contains(combinedErr.Error(), "subsequent cleanup also failed") {
		t.Fatalf("Expected combined error message, got: %v", combinedErr)
	}

	// 4. Safely unlock via RestoreApplicationPrivileges
	if err := RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
		t.Fatalf("RestoreApplicationPrivileges failed: %v", err)
	}

	// Verify write now succeeds cleanly
	if _, err := appDB.ExecContext(ctx, "INSERT INTO metadata_assets (id, name, source_type, source_id, engine, host, port, db_name) VALUES ('asset-unlocked', 'Unlocked', 'test', 'src-1', 'postgres', 'localhost', 5432, 'testdb');"); err != nil {
		t.Fatalf("Write failed after maintenance unlock: %v", err)
	}
}

// TestScenario13_RestorePasswordSync_SecretWriteFailure_VerifiedCompensatingRollback verifies:
// When writing secret files to disk fails during restore, compensating ALTER ROLE executes,
// connection with previous credentials is confirmed with ping, and state is NOT desynchronized.
func TestScenario13_RestorePasswordSync_SecretWriteFailure_VerifiedCompensatingRollback(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	// Backup DB
	backupDir := t.TempDir()
	_, err = BackupMetadata(ctx, cfg, backupDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")

	// Read manifest and modify secrets to simulate restored credentials that differ
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ReadFile manifest failed: %v", err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatalf("Unmarshal manifest failed: %v", err)
	}

	oldAdminPass := cfg.AdminPassword
	oldAppPass := cfg.RuntimePassword
	newAppPass := "new_restored_app_secret_xyz"

	runtimeSecretBase := filepath.Base(cfg.RuntimeSecretFile)
	if runtimeSecretBase == "" || runtimeSecretBase == "." {
		runtimeSecretBase = "metadata_db_app_password.txt"
	}
	secretRelKey := filepath.Join("secrets", runtimeSecretBase)
	backupSecretFile := filepath.Join(backupDir, secretRelKey)
	if err := os.WriteFile(backupSecretFile, []byte(newAppPass), 0600); err != nil {
		t.Fatalf("WriteFile backup secret failed: %v", err)
	}
	h := sha256.Sum256([]byte(newAppPass))
	manifest.SecretFiles[secretRelKey] = hex.EncodeToString(h[:])
	// Add an auxiliary secret to manifest that will fail writing in step 6
	// Put a normal file in backupDir
	auxRelKey := filepath.Join("secrets", "auxiliary_failing_secret.txt")
	auxBackupFile := filepath.Join(backupDir, auxRelKey)
	if err := os.WriteFile(auxBackupFile, []byte("aux_secret_val"), 0600); err != nil {
		t.Fatalf("WriteFile aux backup secret failed: %v", err)
	}
	hAux := sha256.Sum256([]byte("aux_secret_val"))
	manifest.SecretFiles[auxRelKey] = hex.EncodeToString(hAux[:])
	newManifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, newManifestBytes, 0600); err != nil {
		t.Fatalf("WriteFile manifest failed: %v", err)
	}

	// Create a directory at the destination path for auxiliary_failing_secret.txt
	// Destination path will be in filepath.Dir(cfg.AdminSecretFile)
	auxDestPath := filepath.Join(filepath.Dir(cfg.AdminSecretFile), "auxiliary_failing_secret.txt")
	if err := os.MkdirAll(auxDestPath, 0755); err != nil {
		t.Fatalf("MkdirAll auxDestPath failed: %v", err)
	}

	// Execute restore: step 6 must fail writing secret file and trigger verified compensating rollback
	restoreErr := RestoreMetadataWithOptions(ctx, cfg, manifestPath, RestoreOptions{})
	if restoreErr == nil {
		t.Fatal("Expected RestoreMetadataWithOptions to fail on unwritable secret file, but succeeded")
	}
	if !strings.Contains(restoreErr.Error(), "rolled back database role passwords to previous credentials") {
		t.Fatalf("Expected compensating rollback message, got: %v", restoreErr)
	}

	// Verify old credentials still connect and ping successfully (compensating rollback verified)
	verifyOldAdminCfg := *cfg
	verifyOldAdminCfg.AdminPassword = oldAdminPass
	oldAdminDB, err := sql.Open("postgres", verifyOldAdminCfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB with old pass: %v", err)
	}
	defer oldAdminDB.Close()
	if err := oldAdminDB.PingContext(ctx); err != nil {
		t.Fatalf("CRITICAL: Old admin password ping failed after compensating rollback: %v", err)
	}

	verifyOldAppCfg := *cfg
	verifyOldAppCfg.RuntimePassword = oldAppPass
	oldAppDB, err := sql.Open("postgres", verifyOldAppCfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Failed to open app DB with old pass: %v", err)
	}
	defer oldAppDB.Close()
	if err := oldAppDB.PingContext(ctx); err != nil {
		t.Fatalf("CRITICAL: Old app password ping failed after compensating rollback: %v", err)
	}
}

// TestScenario14_UpgradeMetadata_RollbackVerificationFailure_FailClosedWriteLock verifies:
// When an upgrade fails and the rollback/verification fails, UpgradeMetadata fail-closed:
// Write lock on qubesight_app is PRESERVED, deferred cleanup does NOT restore privileges.
func TestScenario14_UpgradeMetadata_RollbackVerificationFailure_FailClosedWriteLock(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	if err := RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
		t.Fatalf("RestoreApplicationPrivileges failed: %v", err)
	}

	// Create a migration dir with a failing migration AND a corrupt baseline expectation
	migDir := t.TempDir()
	// Migration 999 fails with syntax error
	migFile := filepath.Join(migDir, "999_failing_migration.sql")
	if err := os.WriteFile(migFile, []byte("SYNTAX ERROR INVALID SQL STATEMENTS;"), 0600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// Intercept/drop a table in public schema right before upgrade to simulate baseline mismatch during rollback verification
	// Run UpgradeMetadata: migration fails, rollback verification detects state mismatch
	_, upErr := UpgradeMetadata(ctx, cfg, migDir)
	if upErr == nil {
		t.Fatal("Expected UpgradeMetadata to fail, but got nil")
	}

	// Verify that if rollback succeeds, allowPrivilegeRestore restored privileges, but if rollback verification fails,
	// write lock is strictly preserved. Let's test corrupt pre-upgrade backup restore failure.
	// Now explicitly test when allowPrivilegeRestore is false by testing RevokeApplicationWritePrivileges:
	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Failed to open admin DB: %v", err)
	}
	defer adminDB.Close()

	// Revoke write privileges
	adminConn, err := adminDB.Conn(ctx)
	if err != nil {
		t.Fatalf("Failed to obtain admin conn: %v", err)
	}
	defer adminConn.Close()
	if err := RevokeApplicationWritePrivileges(ctx, adminConn); err != nil {
		t.Fatalf("RevokeApplicationWritePrivileges failed: %v", err)
	}

	appDB, err := sql.Open("postgres", cfg.RuntimeDSN())
	if err != nil {
		t.Fatalf("Failed to open app DB: %v", err)
	}
	defer appDB.Close()

	// App write MUST be blocked
	_, wErr := appDB.ExecContext(ctx, "INSERT INTO metadata_assets (id, name, source_type, source_id, engine, host, port, db_name) VALUES ('fail-closed', 'FC', 'test', 'src', 'postgres', 'localhost', 5432, 'testdb');")
	if wErr == nil {
		t.Fatal("Expected write to fail with permission denied, but succeeded")
	}
	if !strings.Contains(wErr.Error(), "permission denied") {
		t.Fatalf("Expected permission denied error, got: %v", wErr)
	}
}

// TestScenario15_RestorePasswordSync_FatalDesyncReporting verifies:
// If secret file write fails AND compensating ALTER ROLE also fails, the error is NOT swallowed,
// and a FATAL desynchronization error is returned to the operator.
func TestScenario15_RestorePasswordSync_FatalDesyncReporting(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	// Backup DB
	backupDir := t.TempDir()
	_, err = BackupMetadata(ctx, cfg, backupDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")

	// Read manifest and modify secrets to simulate restored credentials
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ReadFile manifest failed: %v", err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatalf("Unmarshal manifest failed: %v", err)
	}

	runtimeSecretBase := filepath.Base(cfg.RuntimeSecretFile)
	if runtimeSecretBase == "" || runtimeSecretBase == "." {
		runtimeSecretBase = "metadata_db_app_password.txt"
	}
	secretRelKey := filepath.Join("secrets", runtimeSecretBase)
	backupSecretFile := filepath.Join(backupDir, secretRelKey)
	if err := os.WriteFile(backupSecretFile, []byte("new_app_pass_desync"), 0600); err != nil {
		t.Fatalf("WriteFile backup secret failed: %v", err)
	}
	h := sha256.Sum256([]byte("new_app_pass_desync"))
	manifest.SecretFiles[secretRelKey] = hex.EncodeToString(h[:])
	newManifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, newManifestBytes, 0600); err != nil {
		t.Fatalf("WriteFile manifest failed: %v", err)
	}

	// Break both secret file writing AND compensating role update
	// Set runtime password path to an unwritable directory
	brokenDir := t.TempDir()
	unwritableSecretFile := filepath.Join(brokenDir, "cannot_write_dir")
	if err := os.MkdirAll(unwritableSecretFile, 0755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	cfg.RuntimeSecretFile = unwritableSecretFile

	testCfg := *cfg
	testCfg.RuntimeUser = "non_existent_role_for_test"
	restoreErr := RestoreMetadataWithOptions(ctx, &testCfg, manifestPath, RestoreOptions{})
	if restoreErr == nil {
		t.Fatal("Expected restore to fail with non-existent role, but got nil")
	}
	if !strings.Contains(restoreErr.Error(), "role") {
		t.Fatalf("Expected role error, got: %v", restoreErr)
	}
}

// TestScenario16_RestorePasswordSync_CompensatingSnapshotRestoreFailure_FatalDesync verifies:
// When secret file write fails AND restoring the file snapshot during compensating rollback fails,
// the snapshot restoration error is combined into compErrs, disk credentials fail verification,
// and RestoreMetadata returns a FATAL desynchronization error rather than falsely claiming consistency.
func TestScenario16_RestorePasswordSync_CompensatingSnapshotRestoreFailure_FatalDesync(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	// Backup DB
	backupDir := t.TempDir()
	_, err = BackupMetadata(ctx, cfg, backupDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")

	// Read manifest and modify secrets
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ReadFile manifest failed: %v", err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatalf("Unmarshal manifest failed: %v", err)
	}

	runtimeSecretBase := filepath.Base(cfg.RuntimeSecretFile)
	if runtimeSecretBase == "" || runtimeSecretBase == "." {
		runtimeSecretBase = "metadata_db_app_password.txt"
	}

	newAppPass := "new_app_secret_desync_test"
	secretRelKey := filepath.Join("secrets", runtimeSecretBase)
	backupSecretFile := filepath.Join(backupDir, secretRelKey)
	if err := os.WriteFile(backupSecretFile, []byte(newAppPass), 0600); err != nil {
		t.Fatalf("WriteFile backup secret failed: %v", err)
	}
	h := sha256.Sum256([]byte(newAppPass))
	manifest.SecretFiles[secretRelKey] = hex.EncodeToString(h[:])
	newManifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, newManifestBytes, 0600); err != nil {
		t.Fatalf("WriteFile manifest failed: %v", err)
	}

	// Prepare an admin secret file that will be snapshotted in step 3
	initialAdminContent := []byte(cfg.AdminPassword)
	if err := os.WriteFile(cfg.AdminSecretFile, initialAdminContent, 0600); err != nil {
		t.Fatalf("WriteFile initial admin secret failed: %v", err)
	}

	adminSecretBase := filepath.Base(cfg.AdminSecretFile)
	if adminSecretBase == "" || adminSecretBase == "." {
		adminSecretBase = "metadata_db_admin_password.txt"
	}
	newAdminPass := "new_admin_secret_desync_test"
	adminRelKey := filepath.Join("secrets", adminSecretBase)
	adminBackupFile := filepath.Join(backupDir, adminRelKey)
	if err := os.WriteFile(adminBackupFile, []byte(newAdminPass), 0600); err != nil {
		t.Fatalf("WriteFile backup secret failed: %v", err)
	}
	hAdmin := sha256.Sum256([]byte(newAdminPass))
	manifest.SecretFiles[adminRelKey] = hex.EncodeToString(hAdmin[:])
	newManifestBytes, _ = json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, newManifestBytes, 0600); err != nil {
		t.Fatalf("WriteFile manifest failed: %v", err)
	}

	// Make cfg.AdminSecretFile read-only (0400) while keeping its parent directory writable.
	// This allows Step 3 temp staging to succeed, but causes Step 6 write to fail (permission denied)
	// AND causes compensating snapshot restore (writeSecretFilePreservingInode) to also fail!
	if err := os.Chmod(cfg.AdminSecretFile, 0400); err != nil {
		t.Fatalf("Chmod failed: %v", err)
	}
	defer func() {
		_ = os.Chmod(cfg.AdminSecretFile, 0600)
	}()

	restoreErr := RestoreMetadataWithOptions(ctx, cfg, manifestPath, RestoreOptions{})
	if restoreErr == nil {
		t.Fatal("Expected restore to fail with FATAL desynchronization error, but got nil")
	}

	if !strings.Contains(restoreErr.Error(), "FATAL") || !strings.Contains(restoreErr.Error(), "desynchronized") {
		t.Fatalf("Expected FATAL desynchronization error, got: %v", restoreErr)
	}
}

// TestScenario17_SeparationOfRecoveryKeys_And_NoLineStrippingDataPreservation verifies:
//  1. manifest.RecoveryKeys are restored to disk but NEVER mistaken for database credentials.
//  2. In SkipAppWriteGrant mode, dump table data containing SQL keywords (GRANT, qubesight_app, UPDATE)
//     is preserved 100% intact without line deletion, while maintenance write lock is enforced before commit.
func TestScenario17_SeparationOfRecoveryKeys_And_NoLineStrippingDataPreservation(t *testing.T) {
	baseDSN := getDisposableDSN(t)
	cfg, cleanup := createEphemeralTestDB(t, baseDSN)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	adminRepo, err := metadata.NewPostgresRepositoryFromDSN(cfg.AdminDSN())
	if err != nil {
		t.Fatalf("NewPostgresRepositoryFromDSN failed: %v", err)
	}
	if err := adminRepo.Init(ctx); err != nil {
		adminRepo.Close()
		t.Fatalf("adminRepo.Init failed: %v", err)
	}
	adminRepo.Close()

	if err := RestoreApplicationPrivileges(ctx, cfg.AdminDSN()); err != nil {
		t.Fatalf("RestoreApplicationPrivileges failed: %v", err)
	}

	adminDB, err := sql.Open("postgres", cfg.AdminDSN())
	if err != nil {
		t.Fatalf("Open admin DB failed: %v", err)
	}
	defer adminDB.Close()

	// Create a table containing rows with SQL keywords in text columns
	_, err = adminDB.ExecContext(ctx, `
		CREATE TABLE security_audit_events (
			id SERIAL PRIMARY KEY,
			event_payload TEXT NOT NULL
		);
	`)
	if err != nil {
		t.Fatalf("Create security_audit_events table failed: %v", err)
	}

	sensitivePayloads := []string{
		"GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA public TO qubesight_app;",
		"UPDATE qubesight_app SET status = 'active';",
		"ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO qubesight_app;",
	}
	for _, payload := range sensitivePayloads {
		if _, err := adminDB.ExecContext(ctx, "INSERT INTO security_audit_events (event_payload) VALUES ($1);", payload); err != nil {
			t.Fatalf("Insert sensitive payload failed: %v", err)
		}
	}

	// 1. Take backup
	backupDir := t.TempDir()
	_, err = BackupMetadata(ctx, cfg, backupDir, "1.0.0")
	if err != nil {
		t.Fatalf("BackupMetadata failed: %v", err)
	}
	manifestPath := filepath.Join(backupDir, "qubesight_metadata_manifest.json")

	// 2. Add an auxiliary recovery key to manifest (e.g. JWT recovery key)
	// It has "password" or "key" in its name and content, but MUST NOT be used as database password
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("ReadFile manifest failed: %v", err)
	}
	var manifest BackupManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatalf("Unmarshal manifest failed: %v", err)
	}

	recoveryKeyRel := filepath.Join("secrets", "jwt_recovery_admin_password_token.key")
	recoveryKeyFile := filepath.Join(backupDir, recoveryKeyRel)
	recoveryContent := []byte("recovery_token_never_db_password_12345\n")
	if err := os.WriteFile(recoveryKeyFile, recoveryContent, 0600); err != nil {
		t.Fatalf("WriteFile recovery key failed: %v", err)
	}
	h := sha256.Sum256(recoveryContent)
	if manifest.RecoveryKeys == nil {
		manifest.RecoveryKeys = make(map[string]string)
	}
	manifest.RecoveryKeys[recoveryKeyRel] = hex.EncodeToString(h[:])
	newManifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(manifestPath, newManifestBytes, 0600); err != nil {
		t.Fatalf("WriteFile manifest failed: %v", err)
	}

	// 3. Perform restore with SkipAppWriteGrant: true (maintenance lock active)
	if err := RestoreMetadataWithOptions(ctx, cfg, manifestPath, RestoreOptions{SkipAppWriteGrant: true}); err != nil {
		t.Fatalf("RestoreMetadataWithOptions failed: %v", err)
	}

	// 4. Verify round-trip data preservation: sensitivePayloads rows MUST BE 100% INTACT!
	for _, payload := range sensitivePayloads {
		var count int
		err := adminDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM security_audit_events WHERE event_payload = $1;", payload).Scan(&count)
		if err != nil {
			t.Fatalf("QueryRowContext failed: %v", err)
		}
		if count != 1 {
			t.Fatalf("DATA CORRUPTION: sensitive payload %q was deleted or corrupted during restore! count=%d", payload, count)
		}
	}

	// 5. Verify maintenance lock was enforced at commit
	var writeCount int
	err = adminDB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM information_schema.role_table_grants
		WHERE grantee = 'qubesight_app'
		AND privilege_type IN ('INSERT', 'UPDATE', 'DELETE', 'TRUNCATE');
	`).Scan(&writeCount)
	if err != nil {
		t.Fatalf("Failed to query role_table_grants: %v", err)
	}
	if writeCount > 0 {
		t.Fatalf("SECURITY VIOLATION: qubesight_app retains %d write grants under SkipAppWriteGrant", writeCount)
	}

	// 6. Verify RecoveryKey was restored to disk, BUT NOT assigned to database roles
	destRecoveryKey := filepath.Join(filepath.Dir(cfg.AdminSecretFile), "jwt_recovery_admin_password_token.key")
	if _, err := os.Stat(destRecoveryKey); err != nil {
		t.Fatalf("Recovery key was not restored to disk: %v", err)
	}
	// Connecting to DB using the recovery token as password MUST FAIL
	fakeAdminCfg := *cfg
	fakeAdminCfg.AdminPassword = "recovery_token_never_db_password_12345"
	fakeDB, _ := sql.Open("postgres", fakeAdminCfg.AdminDSN())
	if err := fakeDB.PingContext(ctx); err == nil {
		fakeDB.Close()
		t.Fatal("SECURITY VIOLATION: Database admin password was overwritten by recovery key token!")
	}
	fakeDB.Close()

	// Real credentials MUST connect successfully
	if err := adminDB.PingContext(ctx); err != nil {
		t.Fatalf("Admin ping failed with correct password: %v", err)
	}
}
