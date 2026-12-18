// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	controlDB "github.com/qubesight/control-plane/internal/db"
)

func setup03LiveSpec(t *testing.T) ClickHouseSpec {
	t.Helper()
	address := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if address == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR is required for live SETUP-03 acceptance")
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatalf("invalid ClickHouse fixture address: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	user := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_USER")
	if user == "" {
		user = "default"
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	return ClickHouseSpec{
		Mode:            ClickHouseExisting,
		Endpoint:        host,
		NativePort:      port,
		Database:        "setup03_" + suffix,
		Username:        user,
		Password:        os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD"),
		RuntimeUsername: "setup03_runtime_" + suffix,
		RuntimePassword: "Setup03-Runtime-" + suffix + "!",
	}
}

func setup03Admin(t *testing.T, spec ClickHouseSpec) driver.Conn {
	t.Helper()
	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr:        []string{net.JoinHostPort(spec.Endpoint, strconv.Itoa(spec.NativePort))},
		Auth:        clickhouse.Auth{Database: "default", Username: spec.Username, Password: spec.Password},
		DialTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Ping(ctx); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestSETUP03_ClickHouseProbe(t *testing.T) {
	spec := setup03LiveSpec(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	result, err := ProbeClickHouse(ctx, spec)
	if err != nil {
		t.Fatalf("live ClickHouse probe failed: %v", err)
	}
	if !result.Reachable || result.Version == "" || result.DatabaseExists {
		t.Fatalf("unexpected live probe result: %+v", result)
	}

	wrongSecret := spec
	wrongSecret.Password = "SETUP03-WRONG-SECRET-MUST-NOT-LEAK"
	_, err = ProbeClickHouse(ctx, wrongSecret)
	if !errors.Is(err, ErrClickHouseAuthentication) {
		t.Fatalf("wrong secret error = %v, want authentication error", err)
	}
	if strings.Contains(fmt.Sprint(err), wrongSecret.Password) {
		t.Fatal("authentication error leaked the ClickHouse password")
	}

	missingCluster := spec
	missingCluster.ClusterName = "setup03_missing_cluster"
	_, err = ProbeClickHouse(ctx, missingCluster)
	if !errors.Is(err, ErrClickHouseCluster) {
		t.Fatalf("missing cluster error = %v, want cluster error", err)
	}

	badCA := filepath.Join(t.TempDir(), "bad-ca.pem")
	if err := os.WriteFile(badCA, []byte("not a certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	badTLS := spec
	badTLS.TLS = true
	badTLS.CACertPath = badCA
	_, err = ProbeClickHouse(ctx, badTLS)
	if !errors.Is(err, ErrClickHouseTLS) {
		t.Fatalf("bad CA error = %v, want TLS error", err)
	}
}

func TestSETUP03_ClickHouseDDLGeneration(t *testing.T) {
	statements, err := GenerateClickHouseDDL("qubesight_custom", "")
	if err != nil {
		t.Fatal(err)
	}
	expectedStatements := len(CanonicalClickHouseTables) + 2 + 7 + 3 // +3: session events table + view, statement metrics (2.0.101)
	if len(statements) != expectedStatements {
		t.Fatalf("expected %d DDL statements, got %d", expectedStatements, len(statements))
	}
	for _, statement := range statements {
		if !strings.HasSuffix(strings.TrimSpace(statement), ";") {
			t.Fatalf("DDL statement is not terminated for multiquery execution: %s", statement)
		}
		if !strings.Contains(statement, "IF NOT EXISTS") {
			t.Fatalf("DDL statement missing IF NOT EXISTS: %s", statement)
		}
		if strings.Contains(strings.ToUpper(statement), "DROP ") {
			t.Fatalf("dangerous DROP statement detected: %s", statement)
		}
		if !strings.Contains(statement, "qubesight_custom") {
			t.Fatalf("DDL is not namespaced: %s", statement)
		}
	}

	clusterStatements, err := GenerateClickHouseDDL("qubesight_custom", "eu_east_cluster")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range clusterStatements {
		if !strings.Contains(statement, "ON CLUSTER eu_east_cluster") {
			t.Fatalf("cluster clause missing: %s", statement)
		}
	}
	if _, err := GenerateClickHouseDDL("safe; DROP DATABASE default", ""); err == nil {
		t.Fatal("unsafe database identifier was accepted")
	}
	if _, err := GenerateClickHouseDDL("safe_db", "cluster; DROP TABLE x"); err == nil {
		t.Fatal("unsafe cluster identifier was accepted")
	}
}

func TestSETUP03_DBASQLPackage(t *testing.T) {
	spec := ClickHouseSpec{
		Database:        "enterprise_audit",
		ClusterName:     "analytics_cluster",
		RuntimeUsername: "enterprise_runtime",
	}
	sqlPackage, err := GenerateDBASQLPackage(spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"Target database: enterprise_audit",
		"Target cluster: analytics_cluster",
		"CREATE TABLE IF NOT EXISTS enterprise_audit.global_db_activity_logs ON CLUSTER analytics_cluster",
		"enterprise_audit.qubesight_schema_migrations",
		"GRANT SELECT, INSERT ON enterprise_audit.* TO enterprise_runtime",
	} {
		if !strings.Contains(sqlPackage, required) {
			t.Fatalf("DBA SQL package missing %q", required)
		}
	}
	if strings.Contains(strings.ToUpper(sqlPackage), "DROP DATABASE") || strings.Contains(strings.ToUpper(sqlPackage), "DROP TABLE") {
		t.Fatal("DBA SQL package contains forbidden DROP statements")
	}
	if strings.Contains(sqlPackage, "RuntimePassword") {
		t.Fatal("DBA package contains a runtime secret")
	}
	secretSpec := spec
	secretSpec.RuntimePassword = "SETUP03-RUNTIME-JSON-SECRET"
	payload, err := json.Marshal(secretSpec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), secretSpec.RuntimePassword) || strings.Contains(string(payload), "runtime_password") {
		t.Fatal("runtime password was serialized into setup plan JSON")
	}

	defaultPlan := DefaultDetailedSetupPlan()
	generatedArtifact, err := GenerateDBASQLPackage(defaultPlan.ClickHouse)
	if err != nil {
		t.Fatal(err)
	}
	checkedInArtifact, err := os.ReadFile("../../../../deploy/offline/clickhouse_ddl_v2.sql")
	if os.IsNotExist(err) {
		t.Skip("deploy/offline/clickhouse_ddl_v2.sql is not in this tree (the Community export does not carry it)")
	}
	if err != nil {
		t.Fatalf("read checked-in DBA artifact: %v", err)
	}
	if string(checkedInArtifact) != generatedArtifact {
		t.Fatal("checked-in DBA SQL artifact does not match the provisioning generator")
	}
}

func TestSETUP03_MetadataProvisioningIdempotence(t *testing.T) {
	tempSecrets := t.TempDir()
	executor := NewPrivilegedExecutor(tempSecrets, filepath.Join(tempSecrets, "qubesight.conf"))
	plan := DefaultDetailedSetupPlan()
	plan.AdminUser = "root_admin"
	plan.AdminPassword = "SecurePassword!2026"
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := executor.stepGenerateSecrets(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if plan.ClickHouse.Password == "" {
		t.Fatal("bundled ClickHouse administrator secret was not generated")
	}
	adminSecretInfo, err := os.Stat(filepath.Join(tempSecrets, "clickhouse_admin_password"))
	if err != nil || adminSecretInfo.Mode().Perm() != 0600 {
		t.Fatalf("ClickHouse administrator secret mode=%v err=%v, want 0600", adminSecretInfo, err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		if err := executor.stepProvisionMetadata(context.Background(), plan); err != nil {
			t.Fatalf("metadata provision attempt %d failed: %v", attempt+1, err)
		}
	}
	for _, name := range []string{"01_init.sql", "02_schema.sql", "03_seed_admin.sql"} {
		if _, err := os.Stat(filepath.Join(tempSecrets, "metadata_init", name)); err != nil {
			t.Fatalf("expected metadata init file %s: %v", name, err)
		}
	}
	seed, err := os.ReadFile(filepath.Join(tempSecrets, "metadata_init", "03_seed_admin.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(seed), "ON CONFLICT (username) DO NOTHING") {
		t.Fatal("metadata seed is not retry safe")
	}
	if err := executor.stepConfigureClickHouse(context.Background(), plan); err != nil {
		t.Fatalf("bundled ClickHouse preparation failed: %v", err)
	}
	runtimeSQL := filepath.Join(tempSecrets, "clickhouse_init", "clickhouse_runtime_user.sql")
	info, err := os.Stat(runtimeSQL)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("private runtime SQL mode = %o, want 600", info.Mode().Perm())
	}
}

func TestSETUP03_MetadataSeedEscapesSQLLiterals(t *testing.T) {
	tempSecrets := t.TempDir()
	executor := NewPrivilegedExecutor(tempSecrets, filepath.Join(tempSecrets, "qubesight.conf"))
	plan := DefaultDetailedSetupPlan()
	plan.AdminUser = "safe_admin"
	plan.AdminPassword = "SecurePassword!2026"
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	plan.AdminPasswordHash = "hash-with-'-quote"
	if err := executor.stepProvisionMetadata(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	seed, err := os.ReadFile(filepath.Join(tempSecrets, "metadata_init", "03_seed_admin.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(seed), "'hash-with-''-quote'") {
		t.Fatalf("metadata seed did not escape SQL literal: %s", seed)
	}
	if strings.Contains(string(seed), "DROP TABLE") {
		t.Fatal("metadata seed contains an executable SQL injection fragment")
	}
}

func TestSETUP03_ExistingClickHouseDoesNotWipeData(t *testing.T) {
	spec := setup03LiveSpec(t)
	admin := setup03Admin(t, spec)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	sentinelDB := spec.Database + "_customer"
	restrictedUser := spec.RuntimeUsername + "_readonly"
	runtimeConflictUser := spec.RuntimeUsername + "_collision"
	conflictDB := spec.Database + "_conflict"
	newerDB := spec.Database + "_newer"
	runtimeConflictDB := spec.Database + "_runtime_conflict"
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		for _, user := range []string{spec.RuntimeUsername, restrictedUser, runtimeConflictUser, spec.RuntimeUsername + "_conflict", spec.RuntimeUsername + "_newer"} {
			_ = admin.Exec(cleanupCtx, "DROP USER IF EXISTS "+user)
		}
		for _, database := range []string{spec.Database, sentinelDB, conflictDB, newerDB, runtimeConflictDB} {
			_ = admin.Exec(cleanupCtx, "DROP DATABASE IF EXISTS "+database)
		}
	})

	if err := admin.Exec(ctx, "CREATE DATABASE "+sentinelDB); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(ctx, "CREATE TABLE "+sentinelDB+".customer_data (id UInt64, value String) ENGINE=MergeTree ORDER BY id"); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(ctx, "INSERT INTO "+sentinelDB+".customer_data VALUES (7, 'preserve-me')"); err != nil {
		t.Fatal(err)
	}

	first, err := ProvisionClickHouse(ctx, spec, t.TempDir())
	if err != nil {
		t.Fatalf("first live provision failed: %v", err)
	}
	second, err := ProvisionClickHouse(ctx, spec, t.TempDir())
	if err != nil {
		t.Fatalf("idempotent live retry failed: %v", err)
	}
	if !first.Success || !first.DatabaseCreated || !first.RuntimeUserCreated || !second.Success || second.DatabaseCreated {
		t.Fatalf("unexpected provision results: first=%+v second=%+v", first, second)
	}
	var sentinel string
	if err := admin.QueryRow(ctx, "SELECT value FROM "+sentinelDB+".customer_data WHERE id=7").Scan(&sentinel); err != nil || sentinel != "preserve-me" {
		t.Fatalf("unrelated customer data changed: %q, %v", sentinel, err)
	}
	var migrationCount uint64
	if err := admin.QueryRow(ctx, "SELECT count() FROM "+spec.Database+".qubesight_schema_migrations FINAL WHERE version = 1").Scan(&migrationCount); err != nil || migrationCount != 1 {
		t.Fatalf("migration retry created duplicates: count=%d err=%v", migrationCount, err)
	}
	var databaseCount, runtimeUserCount uint64
	if err := admin.QueryRow(ctx, "SELECT count() FROM system.databases WHERE name = ?", spec.Database).Scan(&databaseCount); err != nil || databaseCount != 1 {
		t.Fatalf("database count=%d err=%v", databaseCount, err)
	}
	if err := admin.QueryRow(ctx, "SELECT count() FROM system.users WHERE name = ?", spec.RuntimeUsername).Scan(&runtimeUserCount); err != nil || runtimeUserCount != 1 {
		t.Fatalf("runtime user count=%d err=%v", runtimeUserCount, err)
	}

	runtime, err := clickhouse.Open(&clickhouse.Options{
		Addr:        []string{net.JoinHostPort(spec.Endpoint, strconv.Itoa(spec.NativePort))},
		Auth:        clickhouse.Auth{Database: spec.Database, Username: spec.RuntimeUsername, Password: spec.RuntimePassword},
		DialTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	if err := runtime.Ping(ctx); err != nil {
		t.Fatalf("runtime account cannot connect: %v", err)
	}
	if err := runtime.Exec(ctx, "INSERT INTO report_count_snapshots (scope_key, exact_key, from_utc, to_utc, total_count) VALUES ('setup03', 'setup03', '', '', 1)"); err != nil {
		t.Fatalf("runtime account cannot insert: %v", err)
	}
	if err := runtime.Exec(ctx, "CREATE TABLE forbidden_runtime_ddl (id UInt8) ENGINE=Memory"); err == nil {
		t.Fatal("runtime account unexpectedly has CREATE TABLE privilege")
	}
	t.Setenv("CLICKHOUSE_USER", spec.RuntimeUsername)
	t.Setenv("CLICKHOUSE_PASSWORD", spec.RuntimePassword)
	t.Setenv("CLICKHOUSE_DB", spec.Database)
	applicationRepo, err := controlDB.NewClickHouseRepo(net.JoinHostPort(spec.Endpoint, strconv.Itoa(spec.NativePort)))
	if err != nil {
		t.Fatalf("application ClickHouse client initialization failed: %v", err)
	}
	defer applicationRepo.Conn.Close()
	if err := applicationRepo.Conn.Ping(ctx); err != nil {
		t.Fatalf("application caller did not use the dedicated runtime account: %v", err)
	}

	// A colliding table with an incompatible required column must fail without
	// deleting or replacing that table.
	if err := admin.Exec(ctx, "CREATE DATABASE "+conflictDB); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(ctx, "CREATE TABLE "+conflictDB+".global_db_activity_logs (log_id String, signature_hash String, received_at DateTime64(3)) ENGINE=MergeTree ORDER BY received_at"); err != nil {
		t.Fatal(err)
	}
	conflictSpec := spec
	conflictSpec.Database = conflictDB
	conflictSpec.RuntimeUsername = spec.RuntimeUsername + "_conflict"
	_, err = ProvisionClickHouse(ctx, conflictSpec, t.TempDir())
	if !errors.Is(err, ErrClickHouseSchemaConflict) {
		t.Fatalf("schema collision error=%v, want schema conflict", err)
	}
	var conflictingType string
	if err := admin.QueryRow(ctx, "SELECT type FROM system.columns WHERE database=? AND table='global_db_activity_logs' AND name='log_id'", conflictDB).Scan(&conflictingType); err != nil || conflictingType != "String" {
		t.Fatalf("colliding table was modified: type=%q err=%v", conflictingType, err)
	}

	// A database from a newer installer version must stop before application
	// tables are created.
	if err := admin.Exec(ctx, "CREATE DATABASE "+newerDB); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(ctx, "CREATE TABLE "+newerDB+".qubesight_schema_migrations (version UInt32, name String, applied_at DateTime64(3)) ENGINE=ReplacingMergeTree(applied_at) ORDER BY version"); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(ctx, "INSERT INTO "+newerDB+".qubesight_schema_migrations VALUES (999, 'future', now64(3))"); err != nil {
		t.Fatal(err)
	}
	newerSpec := spec
	newerSpec.Database = newerDB
	newerSpec.RuntimeUsername = spec.RuntimeUsername + "_newer"
	_, err = ProvisionClickHouse(ctx, newerSpec, t.TempDir())
	if !errors.Is(err, ErrClickHouseVersionConflict) {
		t.Fatalf("newer migration error=%v, want version conflict", err)
	}
	var canonicalCount uint64
	if err := admin.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database=? AND name='global_db_activity_logs'", newerDB).Scan(&canonicalCount); err != nil || canonicalCount != 0 {
		t.Fatalf("newer schema was modified: count=%d err=%v", canonicalCount, err)
	}

	// An authenticated principal without DDL rights must receive an explicit DDL
	// error and the DBA package remains available for handoff.
	restrictedPassword := "Setup03-Restricted-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := admin.Exec(ctx, "CREATE USER "+restrictedUser+" IDENTIFIED WITH sha256_password BY "+clickHouseStringLiteral(restrictedPassword)); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(ctx, "GRANT SELECT ON system.* TO "+restrictedUser); err != nil {
		t.Fatal(err)
	}
	restrictedSpec := spec
	restrictedSpec.Database = spec.Database + "_denied"
	restrictedSpec.Username = restrictedUser
	restrictedSpec.Password = restrictedPassword
	restrictedSpec.RuntimeUsername = restrictedUser + "_runtime"
	t.Cleanup(func() {
		_ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+restrictedSpec.Database)
		_ = admin.Exec(context.Background(), "DROP USER IF EXISTS "+restrictedSpec.RuntimeUsername)
	})
	_, err = ProvisionClickHouse(ctx, restrictedSpec, t.TempDir())
	if !errors.Is(err, ErrClickHouseDDL) {
		t.Fatalf("restricted principal error=%v, want DDL error", err)
	}
	if strings.Contains(fmt.Sprint(err), restrictedPassword) {
		t.Fatal("DDL error leaked the provisioning password")
	}

	// A pre-existing runtime name with another secret is a hard conflict; the
	// installer must not silently report that the requested credential works.
	existingRuntimePassword := "Setup03-Existing-Runtime-Secret"
	if err := admin.Exec(ctx, "CREATE USER "+runtimeConflictUser+" IDENTIFIED WITH sha256_password BY "+clickHouseStringLiteral(existingRuntimePassword)); err != nil {
		t.Fatal(err)
	}
	runtimeConflictSpec := spec
	runtimeConflictSpec.Database = runtimeConflictDB
	runtimeConflictSpec.RuntimeUsername = runtimeConflictUser
	runtimeConflictSpec.RuntimePassword = "Setup03-Different-Requested-Secret"
	_, err = ProvisionClickHouse(ctx, runtimeConflictSpec, t.TempDir())
	if !errors.Is(err, ErrClickHouseRuntimeCredential) {
		t.Fatalf("runtime credential collision error=%v, want runtime credential error", err)
	}
	existingRuntime, err := clickhouse.Open(&clickhouse.Options{
		Addr:        []string{net.JoinHostPort(spec.Endpoint, strconv.Itoa(spec.NativePort))},
		Auth:        clickhouse.Auth{Database: runtimeConflictDB, Username: runtimeConflictUser, Password: existingRuntimePassword},
		DialTimeout: 3 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer existingRuntime.Close()
	if err := existingRuntime.Ping(ctx); err != nil {
		t.Fatalf("runtime collision changed the existing account secret: %v", err)
	}
	if err := existingRuntime.Exec(ctx, "INSERT INTO report_count_snapshots (scope_key, exact_key, from_utc, to_utc, total_count) VALUES ('collision', 'collision', '', '', 1)"); err == nil {
		t.Fatal("runtime collision account received Qubesight privileges before credential verification")
	}
}
