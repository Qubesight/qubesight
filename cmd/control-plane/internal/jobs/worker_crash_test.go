// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	_ "github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/chmirror"
)

func TestRealWorkerProcessKillAndResume(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_WORKER") == "1" {
		runHelperWorker()
		return
	}

	ctx := context.Background()

	var store Store
	var cleanupDB func()

	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn != "" {
		db, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatalf("failed to open pg: %v", err)
		}
		defer db.Close()
		pgStore := NewPostgresJobStore(db)
		store = pgStore
		cleanupDB = func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE type = 'restore'")
		}
		cleanupDB()
		defer cleanupDB()
	} else {
		store = NewMemoryJobStore()
	}

	chAddr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	chDB := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_DB")
	var chConn driver.Conn
	if chAddr != "" {
		chConn = openClickHouseConn(chAddr)
		if chConn != nil {
			defer chConn.Close()
			_ = chConn.Exec(ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE source = 'restore:proc-crash-test'")
		}
	}

	handler := NewInternalJobHandler(store)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/internal/jobs", handler.HandleJobs)
	mux.HandleFunc("/api/v1/internal/jobs/resumable", handler.HandleResumable)
	mux.HandleFunc("/api/v1/internal/jobs/lease/acquire", handler.HandleLeaseAcquire)
	mux.HandleFunc("/api/v1/internal/jobs/lease/renew", handler.HandleLeaseRenew)
	mux.HandleFunc("/api/v1/internal/jobs/progress", handler.HandleProgress)
	mux.HandleFunc("/api/v1/internal/jobs/complete", handler.HandleComplete)
	mux.HandleFunc("/api/v1/internal/jobs/fail", handler.HandleFail)
	mux.HandleFunc("/api/v1/internal/jobs/cancel", handler.HandleCancel)

	server := httptest.NewServer(mux)
	defer server.Close()

	secret := "test-shared-internal-token-12345"

	// 1. Launch Worker 1 process
	cmd1 := exec.Command(os.Args[0], "-test.run=TestRealWorkerProcessKillAndResume", "--")
	cmd1.Env = append(os.Environ(),
		"GO_WANT_HELPER_WORKER=1",
		"TEST_CP_URL="+server.URL,
		"TEST_SHARED_SECRET="+secret,
		"WORKER_CRASH_AFTER_ITEM1=1",
		"WORKER_ID=worker-alpha-proc",
	)
	if chAddr != "" {
		cmd1.Env = append(cmd1.Env, "QUBESIGHT_TEST_CLICKHOUSE_ADDR="+chAddr)
		if chDB != "" {
			cmd1.Env = append(cmd1.Env, "QUBESIGHT_TEST_CLICKHOUSE_DB="+chDB)
		}
	}
	stdout1, err := cmd1.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd1.Stderr = os.Stderr

	if err := cmd1.Start(); err != nil {
		t.Fatalf("failed to start worker 1: %v", err)
	}

	reader1 := bufio.NewReader(stdout1)
	line1, err := reader1.ReadString('\n')
	if err != nil || line1 != "ITEM1_DONE\n" {
		_ = cmd1.Process.Kill()
		t.Fatalf("expected ITEM1_DONE from worker 1, got: %q (err: %v)", line1, err)
	}

	// 2. Kill Worker 1 process with SIGKILL (crashed after writing item 2 to ClickHouse, but before updating PostgreSQL checkpoint)
	if err := cmd1.Process.Kill(); err != nil {
		t.Fatalf("failed to kill worker 1: %v", err)
	}
	_ = cmd1.Wait()

	// 3. Verify job is left in store and wait for short lease to expire
	resumables, err := store.FindResumableJobs(ctx, TypeRestore)
	if err != nil {
		t.Fatalf("FindResumableJobs error: %v", err)
	}
	// Give lease time to expire
	time.Sleep(1200 * time.Millisecond)

	resumables, err = store.FindResumableJobs(ctx, TypeRestore)
	if err != nil || len(resumables) == 0 {
		t.Fatalf("expected resumable job after worker 1 crash, got %v", resumables)
	}
	initialJobID := resumables[0].ID
	if resumables[0].ItemsDone != 1 || resumables[0].CheckpointOffset != "f1.tar.gz.enc" {
		t.Fatalf("expected items_done=1 checkpoint=f1.tar.gz.enc, got: %+v", resumables[0])
	}

	// 4. Launch Worker 2 process to resume the job from checkpoint 1
	cmd2 := exec.Command(os.Args[0], "-test.run=TestRealWorkerProcessKillAndResume", "--")
	cmd2.Env = append(os.Environ(),
		"GO_WANT_HELPER_WORKER=1",
		"TEST_CP_URL="+server.URL,
		"TEST_SHARED_SECRET="+secret,
		"WORKER_CRASH_AFTER_ITEM1=0",
		"WORKER_ID=worker-beta-proc",
	)
	if chAddr != "" {
		cmd2.Env = append(cmd2.Env, "QUBESIGHT_TEST_CLICKHOUSE_ADDR="+chAddr)
		if chDB != "" {
			cmd2.Env = append(cmd2.Env, "QUBESIGHT_TEST_CLICKHOUSE_DB="+chDB)
		}
	}
	stdout2, err := cmd2.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd2.Stderr = os.Stderr

	if err := cmd2.Start(); err != nil {
		t.Fatalf("failed to start worker 2: %v", err)
	}

	reader2 := bufio.NewReader(stdout2)
	line2, err := reader2.ReadString('\n')
	if err != nil || line2 != "JOB_COMPLETED\n" {
		_ = cmd2.Process.Kill()
		t.Fatalf("expected JOB_COMPLETED from worker 2, got: %q (err: %v)", line2, err)
	}
	if err := cmd2.Wait(); err != nil {
		t.Fatalf("worker 2 exited with error: %v", err)
	}

	// 5. Verify final status in store
	finalJob, err := store.GetJob(ctx, initialJobID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if finalJob.Status != StatusCompleted {
		t.Fatalf("expected StatusCompleted, got %s", finalJob.Status)
	}
	if finalJob.ItemsDone != 3 {
		t.Fatalf("expected items_done=3, got %d", finalJob.ItemsDone)
	}
	if finalJob.CheckpointOffset != "f3.tar.gz.enc" {
		t.Fatalf("expected checkpoint f3.tar.gz.enc, got %s", finalJob.CheckpointOffset)
	}

	// 6. Verify ClickHouse deduplicated replay if ClickHouse was enabled
	if chConn != nil {
		var rowCount uint64
		err := chConn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE source = 'restore:proc-crash-test'").Scan(&rowCount)
		if err != nil {
			t.Fatalf("ClickHouse query failed: %v", err)
		}
		if rowCount != 3 {
			t.Fatalf("expected exactly 3 deduplicated rows in ClickHouse after crash and replay, got %d", rowCount)
		}
	}
}

func runHelperWorker() {
	serverURL := os.Getenv("TEST_CP_URL")
	secret := os.Getenv("TEST_SHARED_SECRET")
	workerID := os.Getenv("WORKER_ID")
	crashAfter1 := os.Getenv("WORKER_CRASH_AFTER_ITEM1") == "1"
	chAddr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")

	var chConn driver.Conn
	if chAddr != "" {
		chConn = openClickHouseConn(chAddr)
		if chConn != nil {
			defer chConn.Close()
		}
	}

	store := NewHTTPJobStore(serverURL, secret)
	ctx := context.Background()

	// Check if there is an existing job to resume
	resumables, err := store.FindResumableJobs(ctx, TypeRestore)
	var jobID string
	var currentDone int

	if err == nil && len(resumables) > 0 {
		for _, rj := range resumables {
			if rj.Metadata["env_id"] == "env-real-proc-test" {
				leased, lErr := store.AcquireLease(ctx, rj.ID, workerID, 1*time.Second)
				if lErr == nil {
					jobID = leased.ID
					currentDone = leased.ItemsDone
					break
				}
			}
		}
	}

	if jobID == "" {
		jobID = fmt.Sprintf("restore-proc-%d", time.Now().UnixNano())
		err := store.CreateJob(ctx, &Job{
			ID:         jobID,
			Type:       TypeRestore,
			Status:     StatusPending,
			ItemsTotal: 3,
			Metadata: map[string]string{
				"env_id":         "env-real-proc-test",
				"selected_files": `["f1.tar.gz.enc","f2.tar.gz.enc","f3.tar.gz.enc"]`,
			},
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "create job failed: %v\n", err)
			os.Exit(1)
		}
		_, err = store.AcquireLease(ctx, jobID, workerID, 1*time.Second)
		if err != nil {
			fmt.Fprintf(os.Stderr, "acquire lease failed: %v\n", err)
			os.Exit(1)
		}
	}

	files := []string{"f1.tar.gz.enc", "f2.tar.gz.enc", "f3.tar.gz.enc"}
	for i := currentDone; i < len(files); i++ {
		f := files[i]

		// Write to ClickHouse before checkpoint update
		if chConn != nil {
			fixedTimestamp := time.Date(2026, 9, 16, 12, 0, i, 0, time.UTC)
			now := time.Now().UTC()
			logID := fmt.Sprintf("00000000-0000-0000-0000-00000000000%d", i+1)
			sigHash := "hash-" + f
			batch, bErr := chConn.PrepareBatch(ctx, "INSERT INTO global_db_activity_logs (log_id, signature_hash, source, received_at, sql_timestamp, sql_query)")
			if bErr == nil {
				_ = batch.Append(logID, sigHash, "restore:proc-crash-test", now, fixedTimestamp, "SELECT "+f)
				_ = batch.Send()
			}
		}

		if crashAfter1 && currentDone == 1 {
			// Item 1 was completed. We just wrote item 2 to ClickHouse.
			// Now crash BEFORE updating checkpoint for item 2 in PostgreSQL!
			fmt.Println("ITEM1_DONE")
			time.Sleep(10 * time.Second)
			os.Exit(1)
		}

		currentDone++
		if err := store.UpdateProgress(ctx, jobID, workerID, "restored", f, currentDone, 3, uint64(currentDone*100), f); err != nil {
			fmt.Fprintf(os.Stderr, "update progress failed: %v\n", err)
			os.Exit(1)
		}
	}

	if err := store.CompleteJob(ctx, jobID, workerID); err != nil {
		fmt.Fprintf(os.Stderr, "complete job failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Println("JOB_COMPLETED")
	os.Exit(0)
}

func openClickHouseConn(chAddr string) driver.Conn {
	if chAddr == "" {
		return nil
	}
	dbName := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_DB")
	candidates := []string{dbName, "qubesight", "default"}
	for _, db := range candidates {
		if db == "" {
			continue
		}
		c, err := chmirror.Open(&clickhouse.Options{
			Addr: []string{chAddr},
			Auth: clickhouse.Auth{
				Database: db,
				Username: "default",
				Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD"),
			},
		})
		if err == nil {
			var count uint64
			if err := c.QueryRow(context.Background(), "SELECT count() FROM global_db_activity_logs").Scan(&count); err == nil {
				return c
			}
			_ = c.Close()
		}
	}
	c, _ := chmirror.Open(&clickhouse.Options{
		Addr: []string{chAddr},
		Auth: clickhouse.Auth{
			Database: "default",
			Username: "default",
			Password: "",
		},
	})
	return c
}
