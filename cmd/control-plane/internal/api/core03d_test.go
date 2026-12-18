// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/chmirror"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/jobs"
)

func deterministicRecordUUID(testUUID, fileName string, idx int) uuid.UUID {
	data := fmt.Sprintf("%s-%s-%d", testUUID, fileName, idx)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(data))
}

// TestCORE03D_HelperWorker is invoked when the child process starts
func TestCORE03D_HelperWorker(t *testing.T) {
	if os.Getenv("GO_WANT_CORE03D_WORKER") != "1" {
		return
	}
	runCore03DHelperWorker()
}

func runCore03DHelperWorker() {
	workerID := os.Getenv("CORE03D_WORKER_ID")
	pgDSN := os.Getenv("CORE03D_PG_DSN")
	chAddr := os.Getenv("CORE03D_CH_ADDR")
	chDB := os.Getenv("CORE03D_CH_DB")
	testUUID := os.Getenv("CORE03D_TEST_UUID")
	crashOnFile := os.Getenv("CORE03D_CRASH_ON_FILE")
	leaseTTLStr := os.Getenv("CORE03D_LEASE_TTL")
	heartbeatStr := os.Getenv("CORE03D_HEARTBEAT")

	leaseTTL, err := time.ParseDuration(leaseTTLStr)
	if err != nil || leaseTTL <= 0 {
		leaseTTL = 2 * time.Second
	}
	heartbeat, err := time.ParseDuration(heartbeatStr)
	if err != nil || heartbeat <= 0 {
		heartbeat = 300 * time.Millisecond
	}

	// 1. Connect to PostgreSQL
	pgDB, err := sql.Open("postgres", pgDSN)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Worker %s: PG open failed: %v\n", workerID, err)
		os.Exit(1)
	}
	defer pgDB.Close()

	pgStore := jobs.NewPostgresJobStore(pgDB)
	SetRestoreJobStore(pgStore)
	SetRestoreLeaseTTLForTest(leaseTTL)
	SetRestoreHeartbeatIntervalForTest(heartbeat)
	SetRestoreWorkerIDForTest(workerID)

	// 2. Connect to ClickHouse
	opts := &clickhouse.Options{
		Addr: []string{chAddr},
		Auth: clickhouse.Auth{
			Database: chDB,
			Username: "default",
			Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD"),
		},
		DialTimeout: 5 * time.Second,
	}
	chConn, err := chmirror.Open(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Worker %s: CH open failed: %v\n", workerID, err)
		os.Exit(1)
	}
	defer chConn.Close()

	chRepo := &db.ClickHouseRepo{Conn: chConn}
	gm := &GuardiumManager{Repo: chRepo}

	// 3. Configure seams
	SetRestoreArchiveConnectorForTest(func(env *GuardiumRestoreEnvFull, password string) (*archiveConnection, error) {
		return &archiveConnection{env: env}, nil
	})
	SetRestoreMySQLOpenerForTest(func() (*sql.DB, error) {
		return nil, nil
	})

	// restoreArchiveProcessor writes deterministic records into ClickHouse
	SetRestoreArchiveProcessorForTest(func(ctx context.Context, gm *GuardiumManager, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, sharedSecret string, f GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (restoreJobResult, error) {
		source := "restore:" + env.EnvID
		now := time.Now().UTC()

		batch, err := gm.Repo.Conn.PrepareBatch(ctx, fmt.Sprintf("INSERT INTO %s.global_db_activity_logs (log_id, signature_hash, source, received_at, sql_timestamp, sql_query, client_ip, request_type, session_id)", chDB))
		if err != nil {
			return restoreJobResult{}, fmt.Errorf("CH batch error: %w", err)
		}

		// Insert 2 records per file
		for r := 0; r < 2; r++ {
			recID := deterministicRecordUUID(testUUID, f.FileName, r)
			sigHash := fmt.Sprintf("sig-%s-%s-%d", testUUID, f.FileName, r)
			sqlTs := time.Date(2026, 9, 16, 12, 0, r, 0, time.UTC)
			query := fmt.Sprintf("SELECT '%s' AS f, %d AS idx", f.FileName, r)
			if err := batch.Append(recID, sigHash, source, now, sqlTs, query, "10.0.0.1", "DB_SQL", "sess-1"); err != nil {
				return restoreJobResult{}, fmt.Errorf("CH append error: %w", err)
			}
		}
		if err := batch.Send(); err != nil {
			return restoreJobResult{}, fmt.Errorf("CH send error: %w", err)
		}

		// Check if we should signal crash on this file
		if crashOnFile != "" && f.FileName == crashOnFile {
			// Persist to ClickHouse succeeded, but before checkpoint update in PostgreSQL!
			fmt.Printf("PERSISTED_PRE_CHECKPOINT: %s\n", f.FileName)
			_ = os.Stdout.Sync()
			// Sleep indefinitely so parent process can kill us with SIGKILL
			time.Sleep(30 * time.Second)
		}

		return restoreJobResult{sessions: 1, sqls: 2, duplicates: 0}, nil
	})

	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID:      "env-" + testUUID,
			Name:       "Restore Env " + testUUID,
			SourceType: "local",
		},
	}

	files := []GuardiumRestoreFile{
		{EnvID: env.EnvID, FileName: "f1.tar.gz.enc", Status: "discovered", SizeBytes: 1024},
		{EnvID: env.EnvID, FileName: "f2.tar.gz.enc", Status: "discovered", SizeBytes: 1024},
		{EnvID: env.EnvID, FileName: "f3.tar.gz.enc", Status: "discovered", SizeBytes: 1024},
	}

	ctx := context.Background()

	// Check if this is Worker 2 resuming an existing job
	resumable, _ := pgStore.FindResumableJobs(ctx, jobs.TypeRestore)
	for _, rj := range resumable {
		if rj.Metadata["env_id"] == env.EnvID {
			fmt.Printf("RESUMED_JOB_ID: %s\n", rj.ID)
			_ = os.Stdout.Sync()
			break
		}
	}

	// Execute production runRestoreJob
	gm.runRestoreJob(ctx, env, "ssh-dummy-password", "secret-dummy-key", files)

	fmt.Println("JOB_COMPLETED")
	_ = os.Stdout.Sync()
	os.Exit(0)
}

func ensurePostgresContainer(t *testing.T) string {
	baseDSN := os.Getenv("POSTGRES_METADATA_DSN")
	if baseDSN == "" {
		baseDSN = "postgres://qubesight_admin:disposable_test_pass@127.0.0.1:55436/postgres?sslmode=disable"
	}

	// Test if reachable
	conn, err := sql.Open("postgres", baseDSN)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err = conn.PingContext(ctx)
		cancel()
		conn.Close()
		if err == nil {
			return baseDSN
		}
	}

	// Start disposable container
	containerName := "qubesight_disp_pg_core03d"
	_ = exec.Command("docker", "rm", "-f", containerName).Run()
	cmd := exec.Command("docker", "run", "-d",
		"-p", "127.0.0.1:55436:5432",
		"--name", containerName,
		"-e", "POSTGRES_PASSWORD=disposable_test_pass",
		"-e", "POSTGRES_USER=qubesight_admin",
		"-e", "POSTGRES_DB=qubesight_metadata",
		"postgres:16-alpine",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Failed to start disposable postgres container: %v, output: %s", err, string(out))
	}

	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", containerName).Run()
	})

	// Wait for postgres ready
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		c, err := sql.Open("postgres", baseDSN)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			if err := c.PingContext(ctx); err == nil {
				cancel()
				c.Close()
				return baseDSN
			}
			cancel()
			c.Close()
		}
	}
	t.Fatalf("Disposable postgres container failed to accept connections within deadline")
	return ""
}

func ensureClickHouseContainer(t *testing.T) string {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:59000"
	}

	// Test if reachable
	testConn, err := net.DialTimeout("tcp", addr, 1*time.Second)
	if err == nil {
		testConn.Close()
		return addr
	}

	// Start disposable clickhouse container
	containerName := "qubesight_disp_ch_core03d"
	_ = exec.Command("docker", "rm", "-f", containerName).Run()
	cmd := exec.Command("docker", "run", "-d",
		"-p", "127.0.0.1:59000:9000",
		"-p", "127.0.0.1:58123:8123",
		"-e", "CLICKHOUSE_USER=default",
		"-e", "CLICKHOUSE_PASSWORD=",
		"-e", "CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1",
		"--name", containerName,
		"clickhouse/clickhouse-server:24.3",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Failed to start disposable clickhouse container: %v, output: %s", err, string(out))
	}

	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", containerName).Run()
	})

	// Wait for clickhouse ready
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		c, err := net.DialTimeout("tcp", addr, 1*time.Second)
		if err == nil {
			c.Close()
			return addr
		}
	}
	t.Fatalf("Disposable clickhouse container failed to accept connections within deadline")
	return ""
}

func setupUniquePostgresDB(t *testing.T, baseDSN, testUUID string) (*sql.DB, string) {
	rootDB, err := sql.Open("postgres", baseDSN)
	if err != nil {
		t.Fatalf("Failed to open root postgres: %v", err)
	}
	defer rootDB.Close()

	targetDB := fmt.Sprintf("qubesight_c03d_%s", strings.ReplaceAll(testUUID, "-", "_"))
	_, err = rootDB.Exec(fmt.Sprintf("CREATE DATABASE %s", targetDB))
	if err != nil {
		t.Fatalf("Failed to create test database %s: %v", targetDB, err)
	}

	// Connect to test database
	var testDSN string
	if strings.Contains(baseDSN, "/postgres?") {
		testDSN = strings.Replace(baseDSN, "/postgres?", "/"+targetDB+"?", 1)
	} else if strings.Contains(baseDSN, "/qubesight_metadata?") {
		testDSN = strings.Replace(baseDSN, "/qubesight_metadata?", "/"+targetDB+"?", 1)
	} else {
		testDSN = fmt.Sprintf("postgres://qubesight_admin:disposable_test_pass@127.0.0.1:55436/%s?sslmode=disable", targetDB)
	}

	db, err := sql.Open("postgres", testDSN)
	if err != nil {
		t.Fatalf("Failed to connect to %s: %v", targetDB, err)
	}

	schema := `
	CREATE TABLE IF NOT EXISTS background_jobs (
		id VARCHAR(64) PRIMARY KEY,
		type VARCHAR(64) NOT NULL,
		owner_id VARCHAR(128) NOT NULL DEFAULT '',
		status VARCHAR(32) NOT NULL DEFAULT 'pending',
		stage VARCHAR(64) NOT NULL DEFAULT '',
		current_item VARCHAR(255) NOT NULL DEFAULT '',
		items_done INT NOT NULL DEFAULT 0,
		items_total INT NOT NULL DEFAULT 0,
		events_processed BIGINT NOT NULL DEFAULT 0,
		checkpoint TEXT NOT NULL DEFAULT '',
		lease_expires_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		error_message TEXT NOT NULL DEFAULT '',
		metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE INDEX IF NOT EXISTS idx_background_jobs_type_status ON background_jobs(type, status);
	CREATE INDEX IF NOT EXISTS idx_background_jobs_lease_expires_at ON background_jobs(lease_expires_at);
	`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("Failed to apply schema to %s: %v", targetDB, err)
	}

	t.Cleanup(func() {
		// The test must clean up only the records it created with a UUID
		_, _ = db.Exec("DELETE FROM background_jobs WHERE id LIKE $1", "%"+testUUID+"%")
		db.Close()
		cleanupRoot, err := sql.Open("postgres", baseDSN)
		if err == nil {
			_, _ = cleanupRoot.Exec(fmt.Sprintf("DROP DATABASE IF EXISTS %s WITH (FORCE)", targetDB))
			cleanupRoot.Close()
		}
	})

	return db, testDSN
}

func setupUniqueClickHouseDB(t *testing.T, chAddr, testUUID string) (driver.Conn, string) {
	rootConn, err := chmirror.Open(&clickhouse.Options{
		Addr: []string{chAddr},
		Auth: clickhouse.Auth{
			Database: "default",
			Username: "default",
			Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD"),
		},
		DialTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Failed to connect to ClickHouse root: %v", err)
	}
	defer rootConn.Close()

	chDBName := fmt.Sprintf("ch_c03d_%s", strings.ReplaceAll(testUUID, "-", "_"))
	ctx := context.Background()
	if err := rootConn.Exec(ctx, fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s", chDBName)); err != nil {
		t.Fatalf("Failed to create ClickHouse DB %s: %v", chDBName, err)
	}

	conn, err := chmirror.Open(&clickhouse.Options{
		Addr: []string{chAddr},
		Auth: clickhouse.Auth{
			Database: chDBName,
			Username: "default",
			Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD"),
		},
		DialTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Failed to connect to ClickHouse test DB %s: %v", chDBName, err)
	}

	tables := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.guardium_restore_envs (
			env_id String,
			name String,
			archive_host String,
			archive_port UInt16 DEFAULT 22,
			ssh_user String DEFAULT 'root',
			ssh_password_enc String,
			archive_path String,
			shared_secret_enc String,
			created_at DateTime DEFAULT now(),
			updated_at DateTime DEFAULT now()
		) ENGINE = ReplacingMergeTree(updated_at) ORDER BY env_id;`, chDBName),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.guardium_restore_files (
			env_id String,
			file_name String,
			file_path String DEFAULT '',
			device String,
			data_date Date DEFAULT toDate(now()),
			format_version UInt32 DEFAULT 1,
			size_bytes UInt64 DEFAULT 0,
			status LowCardinality(String) DEFAULT 'discovered',
			sessions UInt64 DEFAULT 0,
			sqls UInt64 DEFAULT 0,
			duplicates UInt64 DEFAULT 0,
			last_error String DEFAULT '',
			restored_at DateTime DEFAULT toDateTime(0),
			restore_duration_sec UInt32 DEFAULT 0,
			ignored_samples String DEFAULT '',
			updated_at DateTime DEFAULT now()
		) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (env_id, file_name);`, chDBName),

		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s.global_db_activity_logs (
			log_id UUID DEFAULT generateUUIDv4(),
			signature_hash String,
			source String,
			received_at DateTime64(3),
			sql_timestamp DateTime64(3),
			sql_query String,
			client_ip String DEFAULT '',
			request_type String DEFAULT 'DB_SQL',
			session_id String DEFAULT ''
		) ENGINE = ReplacingMergeTree(received_at)
		ORDER BY (sql_timestamp, log_id);`, chDBName),
	}

	for _, ddl := range tables {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatalf("Failed to create ClickHouse table: %v\nDDL: %s", err, ddl)
		}
	}

	t.Cleanup(func() {
		// The test must clean up only the records it created with a UUID
		cleanCtx := context.Background()
		_ = conn.Exec(cleanCtx, fmt.Sprintf("ALTER TABLE %s.global_db_activity_logs DELETE WHERE source LIKE '%%%s%%'", chDBName, testUUID))
		_ = conn.Exec(cleanCtx, fmt.Sprintf("ALTER TABLE %s.guardium_restore_files DELETE WHERE env_id LIKE '%%%s%%'", chDBName, testUUID))
		conn.Close()

		dropConn, err := chmirror.Open(&clickhouse.Options{
			Addr: []string{chAddr},
			Auth: clickhouse.Auth{Database: "default", Username: "default", Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")},
		})
		if err == nil {
			_ = dropConn.Exec(context.Background(), fmt.Sprintf("DROP DATABASE IF EXISTS %s", chDBName))
			dropConn.Close()
		}
	})

	return conn, chDBName
}

func generateTestUUID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func TestCORE03D(t *testing.T) {
	testUUID := generateTestUUID()
	basePgDSN := ensurePostgresContainer(t)
	chAddr := ensureClickHouseContainer(t)

	pgDB, pgDSN := setupUniquePostgresDB(t, basePgDSN, testUUID)
	chConn, chDB := setupUniqueClickHouseDB(t, chAddr, testUUID)
	pgStore := jobs.NewPostgresJobStore(pgDB)

	ctx := context.Background()
	leaseTTL := 2 * time.Second
	heartbeat := 300 * time.Millisecond
	envID := "env-" + testUUID

	var initialJobID string
	var leaseExpiresAt time.Time

	// -------------------------------------------------------------
	// Scenario 1: the first worker is killed on the real restore path
	// -------------------------------------------------------------
	t.Run("ilk worker gerçek restore yolunda öldürülür", func(t *testing.T) {
		cmd1 := exec.Command(os.Args[0], "-test.run=TestCORE03D_HelperWorker", "--")
		cmd1.Env = append(os.Environ(),
			"GO_WANT_CORE03D_WORKER=1",
			"CORE03D_WORKER_ID=worker-alpha",
			"CORE03D_PG_DSN="+pgDSN,
			"CORE03D_CH_ADDR="+chAddr,
			"CORE03D_CH_DB="+chDB,
			"CORE03D_TEST_UUID="+testUUID,
			"CORE03D_CRASH_ON_FILE=f2.tar.gz.enc",
			"CORE03D_LEASE_TTL="+leaseTTL.String(),
			"CORE03D_HEARTBEAT="+heartbeat.String(),
			"WORKER_INSTANCE_ID=worker-alpha",
		)

		stdoutPipe, err := cmd1.StdoutPipe()
		if err != nil {
			t.Fatalf("StdoutPipe failed: %v", err)
		}
		stderrPipe, err := cmd1.StderrPipe()
		if err != nil {
			t.Fatalf("StderrPipe failed: %v", err)
		}

		if err := cmd1.Start(); err != nil {
			t.Fatalf("Failed to start Worker 1: %v", err)
		}

		// Read stderr in background for debugging
		go func() {
			sc := bufio.NewScanner(stderrPipe)
			for sc.Scan() {
				t.Logf("[Worker 1 stderr] %s", sc.Text())
			}
		}()

		reader := bufio.NewReader(stdoutPipe)
		sigkillSent := false

		readDeadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(readDeadline) {
			line, err := reader.ReadString('\n')
			if err != nil {
				if err == io.EOF {
					break
				}
				break
			}
			line = strings.TrimSpace(line)
			t.Logf("[Worker 1 stdout] %s", line)

			if strings.Contains(line, "PERSISTED_PRE_CHECKPOINT: f2.tar.gz.enc") {
				// File 2 was persisted to ClickHouse, but before checkpoint update!
				// Send SIGKILL immediately!
				t.Logf("Persist confirmed for f2.tar.gz.enc! Sending SIGKILL to Worker 1 (pid %d)...", cmd1.Process.Pid)
				if err := cmd1.Process.Kill(); err != nil {
					t.Fatalf("Failed to kill Worker 1: %v", err)
				}
				sigkillSent = true
				break
			}
		}

		if !sigkillSent {
			_ = cmd1.Process.Kill()
			t.Fatalf("Worker 1 did not output PERSISTED_PRE_CHECKPOINT within deadline")
		}

		waitErr := cmd1.Wait()
		t.Logf("Worker 1 exited after SIGKILL: %v", waitErr)
		if waitErr == nil {
			t.Fatalf("Expected Worker 1 to exit with failure after SIGKILL, but got nil")
		}

		// Verify job state in PostgreSQL
		var found *jobs.Job
		rows, err := pgDB.QueryContext(ctx, `
			SELECT id, type, owner_id, status, stage, current_item, items_done, items_total,
			       events_processed, checkpoint, lease_expires_at, error_message, metadata,
			       created_at, updated_at
			FROM background_jobs
			WHERE type = $1
		`, jobs.TypeRestore)
		if err != nil {
			t.Fatalf("Query background_jobs failed: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var j jobs.Job
			var metaStr string
			if err := rows.Scan(
				&j.ID, &j.Type, &j.OwnerID, &j.Status, &j.CurrentStage, &j.CurrentItem,
				&j.ItemsDone, &j.ItemsTotal, &j.EventsProcessed, &j.CheckpointOffset,
				&j.LeaseExpiresAt, &j.LastError, &metaStr, &j.CreatedAt, &j.UpdatedAt,
			); err != nil {
				t.Fatalf("Scan failed: %v", err)
			}
			_ = json.Unmarshal([]byte(metaStr), &j.Metadata)
			if j.Metadata["env_id"] == envID {
				found = &j
				break
			}
		}
		if found == nil {
			t.Fatalf("Job for env %s not found in PostgreSQL after Worker 1 crash", envID)
		}

		initialJobID = found.ID
		leaseExpiresAt = found.LeaseExpiresAt
		t.Logf("Created Job ID: %s, Owner: %s, Status: %s, Checkpoint: %s, ItemsDone: %d, LeaseExpiresAt: %s",
			found.ID, found.OwnerID, found.Status, found.CheckpointOffset, found.ItemsDone, found.LeaseExpiresAt)

		if found.OwnerID != "worker-alpha" {
			t.Errorf("Expected OwnerID 'worker-alpha', got '%s'", found.OwnerID)
		}
		if found.Status != jobs.StatusRunning {
			t.Errorf("Expected StatusRunning, got '%s'", found.Status)
		}
		if found.CheckpointOffset != "f1.tar.gz.enc" {
			t.Errorf("Expected CheckpointOffset 'f1.tar.gz.enc', got '%s'", found.CheckpointOffset)
		}
		if found.ItemsDone != 1 {
			t.Errorf("Expected ItemsDone 1, got %d", found.ItemsDone)
		}
	})

	// -------------------------------------------------------------
	// Senaryo 2: lease dolmadan ikinci worker yazamaz
	// -------------------------------------------------------------
	t.Run("lease dolmadan ikinci worker yazamaz", func(t *testing.T) {
		if initialJobID == "" {
			t.Fatalf("initialJobID is empty, cannot proceed")
		}

		now := time.Now().UTC()
		if !now.Before(leaseExpiresAt) {
			t.Fatalf("Worker 1 lease already expired before Senaryo 2 started (now: %v, expires: %v)", now, leaseExpiresAt)
		}

		// 1. Worker 2 attempts to acquire lease while Worker 1 lease is still valid
		_, err := pgStore.AcquireLease(ctx, initialJobID, "worker-beta", 2*time.Second)
		if err != jobs.ErrLeaseHeld {
			t.Fatalf("Expected ErrLeaseHeld when acquiring active lease, got: %v", err)
		}

		// 2. Worker 2 attempts to update progress while Worker 1 lease is active
		err = pgStore.UpdateProgress(ctx, initialJobID, "worker-beta", "restored", "f2.tar.gz.enc", 2, 3, 4, "f2.tar.gz.enc")
		if err != jobs.ErrLeaseHeld {
			t.Fatalf("Expected ErrLeaseHeld when updating progress with non-owner, got: %v", err)
		}

		// 3. Worker 2 attempts to complete job while Worker 1 lease is active
		err = pgStore.CompleteJob(ctx, initialJobID, "worker-beta")
		if err != jobs.ErrLeaseHeld {
			t.Fatalf("Expected ErrLeaseHeld when completing job with non-owner, got: %v", err)
		}

		// 4. Worker 2 attempts to fail job while Worker 1 lease is active
		err = pgStore.FailJob(ctx, initialJobID, "worker-beta", "attempted takeover")
		if err != jobs.ErrLeaseHeld {
			t.Fatalf("Expected ErrLeaseHeld when failing job with non-owner, got: %v", err)
		}

		t.Logf("Verified: All write attempts by worker-beta rejected with ErrLeaseHeld before lease expiration.")
	})

	// -------------------------------------------------------------
	// Scenario 3: after the lease the same job ID is taken over
	// -------------------------------------------------------------
	var resumedJobID string
	t.Run("lease sonrasında aynı job ID devralınır", func(t *testing.T) {
		if initialJobID == "" {
			t.Fatalf("initialJobID is empty, cannot proceed")
		}

		// Wait for Worker 1 lease to expire
		sleepDuration := time.Until(leaseExpiresAt) + 200*time.Millisecond
		if sleepDuration > 0 {
			t.Logf("Waiting %v for Worker 1 lease to expire...", sleepDuration)
			time.Sleep(sleepDuration)
		}

		// Launch Worker 2 to run real production runRestoreJob
		cmd2 := exec.Command(os.Args[0], "-test.run=TestCORE03D_HelperWorker", "--")
		cmd2.Env = append(os.Environ(),
			"GO_WANT_CORE03D_WORKER=1",
			"CORE03D_WORKER_ID=worker-beta",
			"CORE03D_PG_DSN="+pgDSN,
			"CORE03D_CH_ADDR="+chAddr,
			"CORE03D_CH_DB="+chDB,
			"CORE03D_TEST_UUID="+testUUID,
			"CORE03D_CRASH_ON_FILE=", // no crash
			"CORE03D_LEASE_TTL="+leaseTTL.String(),
			"CORE03D_HEARTBEAT="+heartbeat.String(),
			"WORKER_INSTANCE_ID=worker-beta",
		)

		stdoutPipe, err := cmd2.StdoutPipe()
		if err != nil {
			t.Fatalf("StdoutPipe failed: %v", err)
		}
		stderrPipe, err := cmd2.StderrPipe()
		if err != nil {
			t.Fatalf("StderrPipe failed: %v", err)
		}

		if err := cmd2.Start(); err != nil {
			t.Fatalf("Failed to start Worker 2: %v", err)
		}

		go func() {
			sc := bufio.NewScanner(stderrPipe)
			for sc.Scan() {
				t.Logf("[Worker 2 stderr] %s", sc.Text())
			}
		}()

		reader := bufio.NewReader(stdoutPipe)
		completed := false

		readDeadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(readDeadline) {
			line, err := reader.ReadString('\n')
			if err != nil {
				if err == io.EOF {
					break
				}
				break
			}
			line = strings.TrimSpace(line)
			t.Logf("[Worker 2 stdout] %s", line)

			if strings.HasPrefix(line, "RESUMED_JOB_ID: ") {
				resumedJobID = strings.TrimPrefix(line, "RESUMED_JOB_ID: ")
			}
			if line == "JOB_COMPLETED" {
				completed = true
				break
			}
		}

		if waitErr := cmd2.Wait(); waitErr != nil {
			t.Fatalf("Worker 2 failed: %v", waitErr)
		}
		if !completed {
			t.Fatalf("Worker 2 did not complete job within deadline")
		}

		if resumedJobID == "" {
			t.Fatalf("Worker 2 did not output RESUMED_JOB_ID")
		}
		if resumedJobID != initialJobID {
			t.Fatalf("Worker 2 took over different job ID: expected '%s', got '%s'", initialJobID, resumedJobID)
		}

		t.Logf("Verified: Worker 2 successfully took over the EXACT SAME job ID '%s'", resumedJobID)
	})

	// -------------------------------------------------------------
	// Scenario 4: after a crash/replay between persist and checkpoint, the logical record count is exact and duplicates are zero
	// -------------------------------------------------------------
	t.Run("persist sonrası checkpoint öncesi crash/replay sonunda mantıksal kayıt sayısı tam ve duplicate sıfırdır", func(t *testing.T) {
		if initialJobID == "" {
			t.Fatalf("initialJobID is empty, cannot proceed")
		}

		// 1. Verify Job in PostgreSQL
		job, err := pgStore.GetJob(ctx, initialJobID)
		if err != nil {
			t.Fatalf("GetJob failed: %v", err)
		}
		if job.Status != jobs.StatusCompleted {
			t.Fatalf("Expected StatusCompleted, got: %s", job.Status)
		}
		if job.ItemsDone != 3 {
			t.Fatalf("Expected ItemsDone == 3, got: %d", job.ItemsDone)
		}
		if job.CheckpointOffset != "f3.tar.gz.enc" {
			t.Fatalf("Expected CheckpointOffset == 'f3.tar.gz.enc', got: %s", job.CheckpointOffset)
		}
		if job.OwnerID != "" && job.OwnerID != "worker-beta" {
			t.Fatalf("Expected OwnerID empty or 'worker-beta', got: %s", job.OwnerID)
		}

		// 2. Check that the secret is not written to the job metadata
		for k, v := range job.Metadata {
			if strings.Contains(strings.ToLower(k), "pass") || strings.Contains(strings.ToLower(k), "secret") {
				t.Fatalf("Security violation: sensitive key found in job metadata: %s", k)
			}
			if strings.Contains(v, "ssh-dummy-password") || strings.Contains(v, "secret-dummy-key") {
				t.Fatalf("Security violation: secret value leaked into job metadata: %s=%s", k, v)
			}
		}
		t.Logf("Verified: Job metadata contains no sensitive keys or leaked credentials.")

		// 3. ClickHouse Table Verification
		source := "restore:" + envID

		// A. Query raw rows without FINAL
		var rawCount uint64
		err = chConn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.global_db_activity_logs WHERE source = ?", chDB), source).Scan(&rawCount)
		if err != nil {
			t.Fatalf("Failed to query raw activity log count: %v", err)
		}
		t.Logf("Raw ClickHouse rows before FINAL: %d", rawCount)

		// B. Query logical rows with FINAL (ReplacingMergeTree deduplication)
		var logicalCount uint64
		err = chConn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.global_db_activity_logs FINAL WHERE source = ?", chDB), source).Scan(&logicalCount)
		if err != nil {
			t.Fatalf("Failed to query FINAL activity log count: %v", err)
		}
		t.Logf("Logical ClickHouse rows with FINAL: %d", logicalCount)

		// Each of the 3 files produced exactly 2 unique records -> total logical records MUST be 6
		expectedLogicalCount := uint64(6)
		if logicalCount != expectedLogicalCount {
			t.Fatalf("Expected logical count %d, got %d", expectedLogicalCount, logicalCount)
		}

		// Because f2 was inserted before Worker 1 crash and then replayed by Worker 2,
		// rawCount must reflect the replay (rawCount > logicalCount).
		if rawCount <= logicalCount {
			t.Fatalf("Expected rawCount (%d) > logicalCount (%d) due to crash and replay of f2", rawCount, logicalCount)
		}

		// Check duplicates with FINAL
		// In ClickHouse, querying with FINAL must have ZERO duplicate records for the primary key
		type dedupRow struct {
			Count uint64
		}
		var maxDupCount uint64
		dupQuery := fmt.Sprintf("SELECT count() as c FROM %s.global_db_activity_logs FINAL WHERE source = ? GROUP BY sql_timestamp, log_id ORDER BY c DESC LIMIT 1", chDB)
		err = chConn.QueryRow(ctx, dupQuery, source).Scan(&maxDupCount)
		if err != nil {
			t.Fatalf("Failed to check duplicate count: %v", err)
		}
		if maxDupCount > 1 {
			t.Fatalf("ReplacingMergeTree FINAL failed: found key with count %d > 1", maxDupCount)
		}

		// 4. Verify all files marked done in guardium_restore_files
		var doneFiles uint64
		err = chConn.QueryRow(ctx, fmt.Sprintf("SELECT count() FROM %s.guardium_restore_files FINAL WHERE env_id = ? AND status = 'done'", chDB), envID).Scan(&doneFiles)
		if err != nil {
			t.Fatalf("Failed to query guardium_restore_files: %v", err)
		}
		if doneFiles != 3 {
			t.Fatalf("Expected 3 files marked done in guardium_restore_files, got %d", doneFiles)
		}

		t.Logf("Verified: Logical count is exact (%d), duplicates with FINAL is zero, and raw replay (%d rows) deduplicated successfully.", logicalCount, rawCount)
	})
}
