// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func TestPostgresJobStore_LifecycleAndConcurrency(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("Skipping PostgresJobStore test; POSTGRES_METADATA_DSN not set")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("Failed to connect to postgres: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		t.Skipf("Postgres not reachable (%v); skipping live test", err)
	}

	store := NewPostgresJobStore(db)
	jobID := "job-pg-lifecycle-test"

	// Cleanup any existing test row
	_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE type = $1", TypeRestore)

	// 1. Create Job
	job := &Job{
		ID:         jobID,
		Type:       TypeRestore,
		ItemsTotal: 5,
		Metadata:   map[string]string{"env": "test"},
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	// 2. Initial GetJob verification
	fetched, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if fetched.Status != StatusPending {
		t.Errorf("Expected status %s, got %s", StatusPending, fetched.Status)
	}

	// 3. Acquire lease with worker-alpha (TTL 1 second)
	leasedAlpha, err := store.AcquireLease(ctx, jobID, "worker-alpha", 1*time.Second)
	if err != nil {
		t.Fatalf("AcquireLease alpha failed: %v", err)
	}
	if leasedAlpha.OwnerID != "worker-alpha" || leasedAlpha.Status != StatusRunning {
		t.Errorf("Unexpected alpha lease state: %+v", leasedAlpha)
	}

	// 4. Concurrent lease attempt with worker-beta should be rejected (ErrLeaseHeld)
	_, err = store.AcquireLease(ctx, jobID, "worker-beta", 1*time.Second)
	if err != ErrLeaseHeld {
		t.Errorf("Expected ErrLeaseHeld for worker-beta, got %v", err)
	}

	// 5. Update progress
	err = store.UpdateProgress(ctx, jobID, "worker-alpha", "extracting", "chunk-0.tar.gz", 2, 5, 250, "chk-1")
	if err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}

	// 6. Simulate restart: create brand new store instance
	store2 := NewPostgresJobStore(db)
	reloaded, err := store2.GetJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetJob after restart simulation failed: %v", err)
	}
	if reloaded.ItemsDone != 2 || reloaded.CheckpointOffset != "chk-1" {
		t.Errorf("Progress not preserved across store restarts: %+v", reloaded)
	}

	// 7. Wait for lease to expire
	time.Sleep(1200 * time.Millisecond)

	// 8. Worker beta can now acquire expired lease
	leasedBeta, err := store2.AcquireLease(ctx, jobID, "worker-beta", 2*time.Second)
	if err != nil {
		t.Fatalf("Worker beta failed to steal expired lease: %v", err)
	}
	if leasedBeta.OwnerID != "worker-beta" {
		t.Errorf("Expected owner worker-beta, got %s", leasedBeta.OwnerID)
	}

	// 9. Complete Job
	if err := store2.CompleteJob(ctx, jobID, "worker-beta"); err != nil {
		t.Fatalf("CompleteJob failed: %v", err)
	}

	// 10. Completed job cannot be leased again
	_, err = store2.AcquireLease(ctx, jobID, "worker-alpha", 2*time.Second)
	if err != ErrJobFinished {
		t.Errorf("Expected ErrJobFinished on completed job, got %v", err)
	}

	// Cleanup
	_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE id = $1", jobID)
}

func TestPostgresJobStore_ExpiredOwnerRejection(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_METADATA_DSN set edilmediği için postgres canlı testi atlandı")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("failed to connect to postgres: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	store := NewPostgresJobStore(db)

	jobID := "job-pg-exp-" + time.Now().Format("150405.000")
	_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE type = $1", TypeRestore)
	_ = store.CreateJob(ctx, &Job{ID: jobID, Type: TypeRestore})
	defer func() { _, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE id = $1", jobID) }()

	// Acquire short 200ms lease
	_, err = store.AcquireLease(ctx, jobID, "worker-1", 200*time.Millisecond)
	if err != nil {
		t.Fatalf("acquire lease failed: %v", err)
	}

	// Wait for lease to expire
	time.Sleep(300 * time.Millisecond)

	// Worker 1 tries to update progress after expiration -> MUST fail with ErrLeaseHeld
	err = store.UpdateProgress(ctx, jobID, "worker-1", "stage", "item", 1, 1, 1, "chk")
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld when expired owner updates progress, got: %v", err)
	}

	// Worker 1 tries to complete after expiration -> MUST fail with ErrLeaseHeld
	err = store.CompleteJob(ctx, jobID, "worker-1")
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld when expired owner completes job, got: %v", err)
	}
}

func TestPostgresJobStore_ConcurrentRestoreLocking(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_METADATA_DSN set edilmediği için postgres canlı testi atlandı")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("failed to connect to postgres: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	store := NewPostgresJobStore(db)

	job1 := "job-pg-restore-1-" + time.Now().Format("150405.000")
	job2 := "job-pg-restore-2-" + time.Now().Format("150405.000")
	_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE type = $1", TypeRestore)
	_ = store.CreateJob(ctx, &Job{ID: job1, Type: TypeRestore})
	_ = store.CreateJob(ctx, &Job{ID: job2, Type: TypeRestore})
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE id IN ($1, $2)", job1, job2)
	}()

	// Worker A acquires lease on job1
	_, err = store.AcquireLease(ctx, job1, "worker-a", 10*time.Second)
	if err != nil {
		t.Fatalf("worker a failed to acquire lease on job1: %v", err)
	}

	// Worker B attempts to acquire lease on job2 (different job, but same TypeRestore) -> MUST be rejected with ErrLeaseHeld!
	_, err = store.AcquireLease(ctx, job2, "worker-b", 10*time.Second)
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on concurrent TypeRestore job2, got: %v", err)
	}

	// Complete job1
	_ = store.CompleteJob(ctx, job1, "worker-a")

	// Now Worker B should be able to acquire lease on job2
	_, err = store.AcquireLease(ctx, job2, "worker-b", 10*time.Second)
	if err != nil {
		t.Fatalf("worker b should now acquire lease on job2 after job1 completed: %v", err)
	}
}

func TestPostgresJobStore_CancelJobTerminalProtection(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_METADATA_DSN set edilmediği için postgres canlı testi atlandı")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("failed to connect to postgres: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	store := NewPostgresJobStore(db)

	jobID := "job-pg-cancel-term-" + time.Now().Format("150405.000")
	_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE type = $1", TypeRestore)
	_ = store.CreateJob(ctx, &Job{ID: jobID, Type: TypeRestore})
	defer func() { _, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE id = $1", jobID) }()

	// Lease and complete
	_, _ = store.AcquireLease(ctx, jobID, "worker-x", 10*time.Second)
	if err := store.CompleteJob(ctx, jobID, "worker-x"); err != nil {
		t.Fatalf("complete failed: %v", err)
	}

	// Try to cancel completed job -> MUST fail with ErrJobFinished
	err = store.CancelJob(ctx, jobID)
	if !errors.Is(err, ErrJobFinished) {
		t.Fatalf("expected ErrJobFinished when cancelling completed job on PostgreSQL, got: %v", err)
	}
}

func TestPostgresJobStore_TTLValidation(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_METADATA_DSN set edilmediği için postgres canlı testi atlandı")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("failed to connect to postgres: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	store := NewPostgresJobStore(db)

	jobID := "job-pg-ttl-" + time.Now().Format("150405.000")
	_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE type = $1", TypeRestore)
	_ = store.CreateJob(ctx, &Job{ID: jobID, Type: TypeRestore})
	defer func() { _, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE id = $1", jobID) }()

	// 1. AcquireLease and RenewLease must immediately fail closed with ErrInvalidTTL when a negative or zero TTL is given
	for _, badTTL := range []time.Duration{0, -1 * time.Nanosecond, -1 * time.Second, -10 * time.Minute} {
		if _, err := store.AcquireLease(ctx, jobID, "worker-ttl", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("AcquireLease(%v) on Postgres: expected ErrInvalidTTL, got: %v", badTTL, err)
		}
		if err := store.RenewLease(ctx, jobID, "worker-ttl", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("RenewLease(%v) on Postgres: expected ErrInvalidTTL, got: %v", badTTL, err)
		}
	}

	// 2. Acquiring a lease with a valid positive TTL must succeed
	leased, err := store.AcquireLease(ctx, jobID, "worker-ttl", 5*time.Second)
	if err != nil {
		t.Fatalf("valid AcquireLease failed: %v", err)
	}
	if leased.OwnerID != "worker-ttl" {
		t.Fatalf("expected owner worker-ttl, got %s", leased.OwnerID)
	}

	// 3. RenewLease with a negative or zero TTL must return ErrInvalidTTL even when the owner is active
	for _, badTTL := range []time.Duration{0, -1 * time.Nanosecond, -1 * time.Second, -10 * time.Minute} {
		if err := store.RenewLease(ctx, jobID, "worker-ttl", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("RenewLease(%v) while active on Postgres: expected ErrInvalidTTL, got: %v", badTTL, err)
		}
	}
}

func TestPostgresJobStore_ActiveJob(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_METADATA_DSN set edilmediği için postgres canlı testi atlandı")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("failed to connect to postgres: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	store := NewPostgresJobStore(db)

	jobID := "job-pg-active-" + time.Now().Format("150405.000")
	_, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE type = $1", TypeRestore)
	_ = store.CreateJob(ctx, &Job{ID: jobID, Type: TypeRestore, Metadata: map[string]string{"env_id": "env-a"}})
	defer func() { _, _ = db.ExecContext(ctx, "DELETE FROM background_jobs WHERE id = $1", jobID) }()

	if j, err := store.ActiveJob(ctx, TypeRestore); err != nil || j != nil {
		t.Fatalf("kirası olmayan iş etkin sayılmamalı: %+v %v", j, err)
	}
	if _, err := store.AcquireLease(ctx, jobID, "worker-y", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	j, err := store.ActiveJob(ctx, TypeRestore)
	if err != nil || j == nil || j.ID != jobID || j.OwnerID != "worker-y" || j.Metadata["env_id"] != "env-a" {
		t.Fatalf("etkin iş bulunmalı: %+v %v", j, err)
	}
	if err := store.CancelJob(ctx, jobID); err != nil {
		t.Fatal(err)
	}
	if j, err := store.ActiveJob(ctx, TypeRestore); err != nil || j != nil {
		t.Fatalf("iptal edilen iş etkin sayılmamalı: %+v %v", j, err)
	}
}
