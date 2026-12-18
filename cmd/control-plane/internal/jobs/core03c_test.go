// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

var (
	disposableDBOnce   sync.Once
	disposableDB       *sql.DB
	disposableErr      error
	disposableCleanups []func()
)

func getDisposablePostgres(t *testing.T) *sql.DB {
	t.Helper()
	disposableDBOnce.Do(func() {
		dsn := os.Getenv("TEST_DISPOSABLE_POSTGRES_DSN")
		if dsn == "" {
			dsn = os.Getenv("POSTGRES_METADATA_DSN")
		}

		if dsn != "" {
			db, err := sql.Open("postgres", dsn)
			if err == nil && db.Ping() == nil {
				disposableDB = db
				disposableCleanups = append(disposableCleanups, func() { db.Close() })
				return
			}
		}

		// Try standard test ports if a postgres container is already running
		for _, port := range []string{"55432", "55434", "5432"} {
			testDSN := fmt.Sprintf("postgres://qubesight_admin:test_disposable_admin_secret_123@127.0.0.1:%s/qubesight_metadata?sslmode=disable", port)
			if db, err := sql.Open("postgres", testDSN); err == nil {
				if db.Ping() == nil {
					disposableDB = db
					disposableCleanups = append(disposableCleanups, func() { db.Close() })
					return
				}
				db.Close()
			}
			testDSN2 := fmt.Sprintf("postgres://postgres:secret@127.0.0.1:%s/postgres?sslmode=disable", port)
			if db, err := sql.Open("postgres", testDSN2); err == nil {
				if db.Ping() == nil {
					disposableDB = db
					disposableCleanups = append(disposableCleanups, func() { db.Close() })
					return
				}
				db.Close()
			}
		}

		// Pick a dynamic free port
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			disposableErr = fmt.Errorf("failed to get free port: %w", err)
			return
		}
		port := l.Addr().(*net.TCPAddr).Port
		l.Close()

		containerName := fmt.Sprintf("qubesight_disp_pg_core03c_%d_%d", os.Getpid(), time.Now().UnixNano()%100000)
		cmd := exec.Command("docker", "run", "-d", "--rm",
			"-p", fmt.Sprintf("127.0.0.1:%d:5432", port),
			"--name", containerName,
			"-e", "POSTGRES_PASSWORD=disposable_test_pass",
			"-e", "POSTGRES_USER=qubesight_admin",
			"-e", "POSTGRES_DB=qubesight_metadata",
			"postgres:16-alpine",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			disposableErr = fmt.Errorf("docker run failed: %v (%s)", err, string(out))
			return
		}

		dsn = fmt.Sprintf("postgres://qubesight_admin:disposable_test_pass@127.0.0.1:%d/qubesight_metadata?sslmode=disable", port)
		var db *sql.DB
		deadline := time.Now().Add(15 * time.Second)
		var lastPingErr error
		for time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
			if db == nil {
				db, _ = sql.Open("postgres", dsn)
			}
			if db != nil {
				if err := db.Ping(); err == nil {
					lastPingErr = nil
					break
				} else {
					lastPingErr = err
				}
			}
		}
		if lastPingErr != nil {
			exec.Command("docker", "rm", "-f", containerName).Run()
			disposableErr = fmt.Errorf("disposable postgres not ready: %v", lastPingErr)
			return
		}

		disposableDB = db
		disposableCleanups = append(disposableCleanups, func() {
			db.Close()
			exec.Command("docker", "rm", "-fv", containerName).Run()
		})
	})

	if disposableErr != nil {
		t.Fatalf("Failed to initialize disposable postgres: %v", disposableErr)
	}
	if disposableDB == nil {
		t.Fatalf("Disposable postgres DB is nil")
	}

	// Ensure background_jobs table exists
	schemaSQL := `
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
	CREATE INDEX IF NOT EXISTS idx_jobs_status ON background_jobs(status);
	CREATE INDEX IF NOT EXISTS idx_jobs_type_status ON background_jobs(type, status);
	`
	if _, err := disposableDB.Exec(schemaSQL); err != nil {
		t.Fatalf("Failed to ensure background_jobs schema: %v", err)
	}

	return disposableDB
}

func TestCORE03C(t *testing.T) {
	t.Cleanup(func() {
		for i := len(disposableCleanups) - 1; i >= 0; i-- {
			disposableCleanups[i]()
		}
	})

	db := getDisposablePostgres(t)
	store := NewPostgresJobStore(db)

	t.Run("aktif lease devralınamaz", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		jobID := fmt.Sprintf("c03c-active-%d", time.Now().UnixNano())
		job := &Job{
			ID:         jobID,
			Type:       TypeRestore,
			ItemsTotal: 10,
			Metadata:   map[string]string{"env_id": "test-env-1"},
		}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatalf("CreateJob failed: %v", err)
		}

		// Worker 1 acquires active lease for 10 seconds
		worker1 := "worker-alpha"
		leased1, err := store.AcquireLease(ctx, jobID, worker1, 10*time.Second)
		if err != nil {
			t.Fatalf("Worker 1 AcquireLease failed: %v", err)
		}
		if leased1.OwnerID != worker1 || leased1.Status != StatusRunning {
			t.Fatalf("Unexpected leased1 state: %+v", leased1)
		}

		// Worker 2 attempts to acquire active lease on the same job -> MUST fail with ErrLeaseHeld
		worker2 := "worker-beta"
		_, err = store.AcquireLease(ctx, jobID, worker2, 10*time.Second)
		if !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("Expected ErrLeaseHeld for worker 2 acquiring active lease, got: %v", err)
		}

		// Verify Worker 1 still owns the job in PostgreSQL
		current, err := store.GetJob(ctx, jobID)
		if err != nil {
			t.Fatalf("GetJob failed: %v", err)
		}
		if current.OwnerID != worker1 {
			t.Fatalf("Expected job owner to remain %s, got %s", worker1, current.OwnerID)
		}
		if current.Status != StatusRunning {
			t.Fatalf("Expected job status to remain %s, got %s", StatusRunning, current.Status)
		}

		// Also verify restore concurrency invariant: Worker 2 cannot acquire lease on ANOTHER restore job
		job2ID := fmt.Sprintf("c03c-second-restore-%d", time.Now().UnixNano())
		job2 := &Job{
			ID:         job2ID,
			Type:       TypeRestore,
			ItemsTotal: 5,
		}
		if err := store.CreateJob(ctx, job2); err != nil {
			t.Fatalf("CreateJob 2 failed: %v", err)
		}
		_, err = store.AcquireLease(ctx, job2ID, worker2, 10*time.Second)
		if !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("Expected ErrLeaseHeld for second restore job while restore 1 is active, got: %v", err)
		}

		// Cleanup
		_ = store.CompleteJob(ctx, jobID, worker1)
	})

	t.Run("süre dolunca tek worker devralır", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		jobID := fmt.Sprintf("c03c-expired-%d", time.Now().UnixNano())
		job := &Job{
			ID:         jobID,
			Type:       TypeRestore,
			ItemsTotal: 10,
		}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatalf("CreateJob failed: %v", err)
		}

		// Worker 1 acquires lease with 1 second TTL
		worker1 := "worker-stale"
		_, err := store.AcquireLease(ctx, jobID, worker1, 1*time.Second)
		if err != nil {
			t.Fatalf("Worker 1 AcquireLease failed: %v", err)
		}

		// Wait for lease to expire
		time.Sleep(1200 * time.Millisecond)

		// Worker 2 and Worker 3 concurrently attempt to steal the expired lease
		var wg sync.WaitGroup
		var (
			winner   string
			winCount int
			errCount int
			mu       sync.Mutex
		)

		for _, wID := range []string{"worker-concurrent-2", "worker-concurrent-3"} {
			wg.Add(1)
			go func(workerID string) {
				defer wg.Done()
				leased, err := store.AcquireLease(ctx, jobID, workerID, 10*time.Second)
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					winCount++
					winner = leased.OwnerID
				} else if errors.Is(err, ErrLeaseHeld) {
					errCount++
				} else {
					t.Errorf("Unexpected error for %s: %v", workerID, err)
				}
			}(wID)
		}
		wg.Wait()

		if winCount != 1 {
			t.Fatalf("Expected exactly 1 worker to acquire expired lease, got %d wins", winCount)
		}
		if errCount != 1 {
			t.Fatalf("Expected exactly 1 worker to receive ErrLeaseHeld, got %d", errCount)
		}

		// Check durable DB state
		finalJob, err := store.GetJob(ctx, jobID)
		if err != nil {
			t.Fatalf("GetJob failed: %v", err)
		}
		if finalJob.OwnerID != winner {
			t.Fatalf("Expected DB owner to be winner %s, got %s", winner, finalJob.OwnerID)
		}

		// Cleanup
		_ = store.CompleteJob(ctx, jobID, winner)
	})

	t.Run("eski owner progress yazamaz", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		jobID := fmt.Sprintf("c03c-old-owner-progress-%d", time.Now().UnixNano())
		job := &Job{
			ID:         jobID,
			Type:       TypeRestore,
			ItemsTotal: 10,
		}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatalf("CreateJob failed: %v", err)
		}

		// Worker 1 acquires with 1 second TTL
		worker1 := "worker-old-1"
		_, err := store.AcquireLease(ctx, jobID, worker1, 1*time.Second)
		if err != nil {
			t.Fatalf("AcquireLease failed: %v", err)
		}

		// Worker 1 can write progress while lease is active
		err = store.UpdateProgress(ctx, jobID, worker1, "stage1", "fileA", 1, 10, 100, "chkA")
		if err != nil {
			t.Fatalf("Worker 1 valid UpdateProgress failed: %v", err)
		}

		// Wait for lease to expire
		time.Sleep(1200 * time.Millisecond)

		// Worker 2 takes over lease
		worker2 := "worker-new-2"
		_, err = store.AcquireLease(ctx, jobID, worker2, 10*time.Second)
		if err != nil {
			t.Fatalf("Worker 2 takeover failed: %v", err)
		}

		// Worker 1 (old owner) attempts UpdateProgress -> MUST fail with ErrLeaseHeld
		err = store.UpdateProgress(ctx, jobID, worker1, "stage1", "fileB", 2, 10, 200, "chkB")
		if !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("Expected ErrLeaseHeld for old owner UpdateProgress, got: %v", err)
		}

		// Also test case where lease simply expired without being stolen
		jobExpID := fmt.Sprintf("c03c-expired-progress-%d", time.Now().UnixNano())
		jobExp := &Job{ID: jobExpID, Type: TypeRestore, ItemsTotal: 5}
		_ = store.CreateJob(ctx, jobExp)
		_, _ = store.AcquireLease(ctx, jobExpID, "worker-expired-only", 1*time.Second)
		time.Sleep(1200 * time.Millisecond)
		err = store.UpdateProgress(ctx, jobExpID, "worker-expired-only", "stage1", "fileExp", 1, 5, 50, "chk")
		if !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("Expected ErrLeaseHeld for expired owner without takeover, got: %v", err)
		}

		// Verify in DB that fileB was NOT written by old owner
		dbJob, err := store.GetJob(ctx, jobID)
		if err != nil {
			t.Fatalf("GetJob failed: %v", err)
		}
		if dbJob.CurrentItem == "fileB" || dbJob.ItemsDone == 2 {
			t.Fatalf("Old owner was able to modify job state: %+v", dbJob)
		}

		// Cleanup
		_ = store.CompleteJob(ctx, jobID, worker2)
	})

	t.Run("eski owner complete/fail yazamaz", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		jobID := fmt.Sprintf("c03c-old-owner-finish-%d", time.Now().UnixNano())
		job := &Job{
			ID:         jobID,
			Type:       TypeRestore,
			ItemsTotal: 10,
		}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatalf("CreateJob failed: %v", err)
		}

		// Worker 1 acquires with 1 second TTL
		worker1 := "worker-stale-finisher"
		_, err := store.AcquireLease(ctx, jobID, worker1, 1*time.Second)
		if err != nil {
			t.Fatalf("AcquireLease failed: %v", err)
		}

		// Wait for lease to expire
		time.Sleep(1200 * time.Millisecond)

		// Worker 2 takes over lease
		worker2 := "worker-active-finisher"
		_, err = store.AcquireLease(ctx, jobID, worker2, 10*time.Second)
		if err != nil {
			t.Fatalf("Worker 2 takeover failed: %v", err)
		}

		// Worker 1 attempts CompleteJob -> MUST fail with ErrLeaseHeld
		err = store.CompleteJob(ctx, jobID, worker1)
		if !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("Expected ErrLeaseHeld on old owner CompleteJob, got: %v", err)
		}

		// Worker 1 attempts FailJob -> MUST fail with ErrLeaseHeld
		err = store.FailJob(ctx, jobID, worker1, "fake worker 1 failure")
		if !errors.Is(err, ErrLeaseHeld) {
			t.Fatalf("Expected ErrLeaseHeld on old owner FailJob, got: %v", err)
		}

		// Verify job in DB is still running and owned by Worker 2
		dbJob, err := store.GetJob(ctx, jobID)
		if err != nil {
			t.Fatalf("GetJob failed: %v", err)
		}
		if dbJob.Status != StatusRunning || dbJob.OwnerID != worker2 {
			t.Fatalf("Old owner corrupted job status/ownership: %+v", dbJob)
		}

		// Worker 2 (legitimate owner) completes the job -> MUST succeed
		err = store.CompleteJob(ctx, jobID, worker2)
		if err != nil {
			t.Fatalf("Legitimate owner CompleteJob failed: %v", err)
		}

		finalJob, err := store.GetJob(ctx, jobID)
		if err != nil {
			t.Fatalf("GetJob failed: %v", err)
		}
		if finalJob.Status != StatusCompleted {
			t.Fatalf("Expected job status to be completed, got: %s", finalJob.Status)
		}
	})

	t.Run("recovery yalnız kendi seçili dosyalarını değiştirir", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		// Job 1 (Active job owned by Worker 1)
		job1ID := fmt.Sprintf("c03c-rec-job1-%d", time.Now().UnixNano())
		job1Files := []string{"job1_file_A.tar.gz", "job1_file_B.tar.gz"}
		files1JSON, _ := json.Marshal(job1Files)
		job1 := &Job{
			ID:               job1ID,
			Type:             TypeRestore,
			ItemsTotal:       2,
			ItemsDone:        1,
			CheckpointOffset: "job1_file_A.tar.gz",
			Metadata: map[string]string{
				"env_id":         "env-1",
				"selected_files": string(files1JSON),
			},
		}
		if err := store.CreateJob(ctx, job1); err != nil {
			t.Fatalf("CreateJob 1 failed: %v", err)
		}
		worker1 := "worker-active-1"
		_, err := store.AcquireLease(ctx, job1ID, worker1, 30*time.Second)
		if err != nil {
			t.Fatalf("Worker 1 acquire failed: %v", err)
		}

		// Job 2 (Resumable job owned by no one / expired)
		job2ID := fmt.Sprintf("c03c-rec-job2-%d", time.Now().UnixNano())
		job2Files := []string{"job2_file_X.tar.gz", "job2_file_Y.tar.gz"}
		files2JSON, _ := json.Marshal(job2Files)
		job2 := &Job{
			ID:               job2ID,
			Type:             TypeRestore,
			Status:           StatusPending,
			ItemsTotal:       2,
			ItemsDone:        0,
			CheckpointOffset: "",
			Metadata: map[string]string{
				"env_id":         "env-2",
				"selected_files": string(files2JSON),
			},
		}
		if err := store.CreateJob(ctx, job2); err != nil {
			t.Fatalf("CreateJob 2 failed: %v", err)
		}

		// Complete Job 1 so another restore job can be leased (single active restore invariant)
		_ = store.CompleteJob(ctx, job1ID, worker1)

		// Recreate Job 1 as a running job with custom Type (e.g. TypeSync) to test isolation
		job1SyncID := fmt.Sprintf("c03c-sync-job1-%d", time.Now().UnixNano())
		job1Sync := &Job{
			ID:               job1SyncID,
			Type:             "sync",
			ItemsTotal:       2,
			ItemsDone:        1,
			CurrentItem:      "job1_file_A.tar.gz",
			CheckpointOffset: "job1_file_A.tar.gz",
			Metadata: map[string]string{
				"env_id":         "env-1",
				"selected_files": string(files1JSON),
			},
		}
		_ = store.CreateJob(ctx, job1Sync)
		_, err = store.AcquireLease(ctx, job1SyncID, worker1, 30*time.Second)
		if err != nil {
			t.Fatalf("Worker 1 acquire sync failed: %v", err)
		}

		// Worker 2 recovers and runs Job 2
		worker2 := "worker-recovery-2"
		leased2, err := store.AcquireLease(ctx, job2ID, worker2, 30*time.Second)
		if err != nil {
			t.Fatalf("Worker 2 acquire Job 2 failed: %v", err)
		}

		// Worker 2 processes its own selected files
		var recoveredFiles []string
		if raw := leased2.Metadata["selected_files"]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &recoveredFiles)
		}
		if len(recoveredFiles) != 2 || recoveredFiles[0] != "job2_file_X.tar.gz" {
			t.Fatalf("Unexpected recovered files: %v", recoveredFiles)
		}

		// Worker 2 updates progress for its own file
		err = store.UpdateProgress(ctx, job2ID, worker2, "restored", recoveredFiles[0], 1, 2, 500, recoveredFiles[0])
		if err != nil {
			t.Fatalf("Worker 2 UpdateProgress failed: %v", err)
		}

		// VERIFICATION: Worker 1's job in PostgreSQL must remain COMPLETELY UNCHANGED
		job1After, err := store.GetJob(ctx, job1SyncID)
		if err != nil {
			t.Fatalf("Failed to fetch job1: %v", err)
		}
		if job1After.CurrentItem != "job1_file_A.tar.gz" || job1After.ItemsDone != 1 || job1After.OwnerID != worker1 {
			t.Fatalf("Worker 1 state was interfered with by Worker 2 recovery! %+v", job1After)
		}

		// Cleanup
		_ = store.CompleteJob(ctx, job2ID, worker2)
		_ = store.CompleteJob(ctx, job1SyncID, worker1)
	})
}
