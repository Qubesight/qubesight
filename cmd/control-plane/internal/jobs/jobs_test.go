// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestJobLifecycle(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()

	job := &Job{
		ID:         "job-test-1",
		Type:       TypeRestore,
		ItemsTotal: 10,
	}

	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	fetched, err := store.GetJob(ctx, "job-test-1")
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if fetched.Status != StatusPending {
		t.Errorf("expected status pending, got %s", fetched.Status)
	}

	// Acquire lease
	worker1 := "worker-1"
	active, err := store.AcquireLease(ctx, "job-test-1", worker1, 10*time.Second)
	if err != nil {
		t.Fatalf("AcquireLease failed: %v", err)
	}
	if active.OwnerID != worker1 || active.Status != StatusRunning {
		t.Errorf("unexpected active job state: %+v", active)
	}

	// Update progress
	err = store.UpdateProgress(ctx, "job-test-1", worker1, "downloading", "file-1.tar.gz", 1, 10, 100, "offset-1")
	if err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}

	pJob, _ := store.GetJob(ctx, "job-test-1")
	if pJob.ItemsDone != 1 || pJob.CheckpointOffset != "offset-1" {
		t.Errorf("progress not saved: %+v", pJob)
	}

	// Complete job
	if err := store.CompleteJob(ctx, "job-test-1", worker1); err != nil {
		t.Fatalf("CompleteJob failed: %v", err)
	}

	cJob, _ := store.GetJob(ctx, "job-test-1")
	if cJob.Status != StatusCompleted {
		t.Errorf("expected status completed, got %s", cJob.Status)
	}
}

func TestLeaseAcquisitionAndExpiration(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()

	job := &Job{
		ID:   "job-lease-test",
		Type: TypeRestore,
	}
	_ = store.CreateJob(ctx, job)

	// Worker 1 acquires short lease
	_, err := store.AcquireLease(ctx, "job-lease-test", "w1", 50*time.Millisecond)
	if err != nil {
		t.Fatalf("w1 acquire lease failed: %v", err)
	}

	// Worker 2 attempts acquire while lease is active
	_, err = store.AcquireLease(ctx, "job-lease-test", "w2", 1*time.Second)
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld, got %v", err)
	}

	// Wait for lease to expire (simulating worker 1 killed)
	time.Sleep(60 * time.Millisecond)

	// Worker 2 should now be able to acquire expired lease
	l2, err := store.AcquireLease(ctx, "job-lease-test", "w2", 1*time.Second)
	if err != nil {
		t.Fatalf("w2 acquire expired lease failed: %v", err)
	}
	if l2.OwnerID != "w2" {
		t.Fatalf("expected owner w2, got %s", l2.OwnerID)
	}
}

func TestExpiredOwnerCannotUpdateOrComplete(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()
	_ = store.CreateJob(ctx, &Job{ID: "j-exp", Type: TypeRestore})
	_, err := store.AcquireLease(ctx, "j-exp", "w1", 30*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	// w1 lease expired
	if err := store.UpdateProgress(ctx, "j-exp", "w1", "s", "i", 1, 1, 1, "c"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on expired owner update, got %v", err)
	}
	if err := store.CompleteJob(ctx, "j-exp", "w1"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on expired owner complete, got %v", err)
	}
}

func TestCrashRecoveryAndResume(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()

	job := &Job{
		ID:         "job-crash-test",
		Type:       TypeRestore,
		ItemsTotal: 5,
	}
	_ = store.CreateJob(ctx, job)

	// Worker 1 starts job and processes 2 items
	_, _ = store.AcquireLease(ctx, "job-crash-test", "w1", 50*time.Millisecond)
	_ = store.UpdateProgress(ctx, "job-crash-test", "w1", "restored", "archive-2.tar.gz", 2, 5, 200, "archive-2.tar.gz")

	// Worker 1 crashes (lease expires without renewal)
	time.Sleep(60 * time.Millisecond)

	// Resumed worker searches for interrupted jobs
	resumable, err := store.FindResumableJobs(ctx, TypeRestore)
	if err != nil {
		t.Fatalf("FindResumableJobs failed: %v", err)
	}
	if len(resumable) != 1 || resumable[0].ID != "job-crash-test" {
		t.Fatalf("expected to find 1 resumable job, found %d", len(resumable))
	}

	found := resumable[0]
	if found.CheckpointOffset != "archive-2.tar.gz" || found.ItemsDone != 2 {
		t.Errorf("resumed job did not preserve checkpoint: %+v", found)
	}

	// Worker 2 acquires lease and continues from checkpoint
	_, err = store.AcquireLease(ctx, found.ID, "w2", 10*time.Second)
	if err != nil {
		t.Fatalf("w2 failed to claim resumable job: %v", err)
	}

	_ = store.UpdateProgress(ctx, found.ID, "w2", "restored", "archive-5.tar.gz", 5, 5, 500, "archive-5.tar.gz")
	_ = store.CompleteJob(ctx, found.ID, "w2")

	finalJob, _ := store.GetJob(ctx, found.ID)
	if finalJob.Status != StatusCompleted || finalJob.ItemsDone != 5 {
		t.Errorf("final job state unexpected: %+v", finalJob)
	}
}

func TestDiskQuota(t *testing.T) {
	tmpDir := os.TempDir()

	// Positive: 1 byte required
	free, err := CheckDiskQuota(tmpDir, 1)
	if err != nil {
		t.Fatalf("CheckDiskQuota failed with 1 byte limit: %v", err)
	}
	if free == 0 {
		t.Errorf("expected non-zero free space")
	}

	// Negative: impossibly large requirement (1 Exabyte)
	_, err = CheckDiskQuota(tmpDir, 1<<60)
	if !errors.Is(err, ErrDiskQuotaExceed) {
		t.Fatalf("expected ErrDiskQuotaExceed, got: %v", err)
	}
}

func TestRestoreQuotaLimiter(t *testing.T) {
	limiter := NewRestoreQuotaLimiter(1, 10*time.Millisecond)

	if err := limiter.AcquireSlot(); err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}

	// Second acquire must exceed quota
	if err := limiter.AcquireSlot(); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded, got %v", err)
	}

	// Release slot
	limiter.ReleaseSlot()

	// Now acquire succeeds
	if err := limiter.AcquireSlot(); err != nil {
		t.Fatalf("acquire after release failed: %v", err)
	}
	limiter.ReleaseSlot()

	// Test throttle
	ctx := context.Background()
	start := time.Now()
	if err := limiter.Throttle(ctx); err != nil {
		t.Fatalf("throttle failed: %v", err)
	}
	if time.Since(start) < 8*time.Millisecond {
		t.Errorf("throttle did not wait expected duration")
	}
}

func TestCancelJob_TerminalStateProtection(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()

	job := &Job{
		ID:     "job-term-cancel",
		Type:   TypeRestore,
		Status: StatusCompleted,
	}
	_ = store.CreateJob(ctx, job)

	// Attempt to cancel an already completed job -> MUST return ErrJobFinished
	err := store.CancelJob(ctx, "job-term-cancel")
	if !errors.Is(err, ErrJobFinished) {
		t.Fatalf("expected ErrJobFinished when cancelling completed job, got: %v", err)
	}

	// Active job CAN be cancelled
	activeJob := &Job{
		ID:     "job-active-cancel",
		Type:   TypeRestore,
		Status: StatusRunning,
	}
	_ = store.CreateJob(ctx, activeJob)
	if err := store.CancelJob(ctx, "job-active-cancel"); err != nil {
		t.Fatalf("expected cancel to succeed for running job, got: %v", err)
	}
	cancelled, _ := store.GetJob(ctx, "job-active-cancel")
	if cancelled.Status != StatusCancelled {
		t.Errorf("expected StatusCancelled, got %s", cancelled.Status)
	}
}

func TestCumulativeDiskTracker_SmallFilesQuota(t *testing.T) {
	tmpDir := os.TempDir()

	// Tracker configured with 500MB minimum required free disk space
	tracker := NewCumulativeDiskTracker(tmpDir, DefaultMinDiskFreeBytes)
	tracker.checkInterval = 1024 // 1 KB threshold for test speed

	// Simulate 100 small files of 20 bytes each (total 2000 bytes)
	for i := 0; i < 100; i++ {
		var buf bytes.Buffer
		qw := NewQuotaCheckingWriterWithTracker(&buf, tracker)
		smallData := make([]byte, 20)
		n, err := qw.Write(smallData)
		if err != nil {
			t.Fatalf("unexpected write error on small file %d: %v", i, err)
		}
		if n != 20 {
			t.Errorf("expected 20 bytes written, got %d", n)
		}
	}

	// Now set an impossibly high requirement (1 Exabyte) on tracker
	impossibleTracker := NewCumulativeDiskTracker(tmpDir, 1<<60)
	impossibleTracker.checkInterval = 100 // 100 bytes threshold

	var buf bytes.Buffer
	qw := NewQuotaCheckingWriterWithTracker(&buf, impossibleTracker)
	// Write 5 small chunks of 30 bytes
	var caughtErr error
	for i := 0; i < 5; i++ {
		chunk := make([]byte, 30)
		_, err := qw.Write(chunk)
		if err != nil {
			caughtErr = err
			break
		}
	}
	if !errors.Is(caughtErr, ErrDiskQuotaExceed) {
		t.Fatalf("expected ErrDiskQuotaExceed when small files accumulated past quota, got: %v", caughtErr)
	}
}

func TestJobStore_TTLValidation(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()

	job := &Job{
		ID:         "job-ttl-test",
		Type:       TypeRestore,
		ItemsTotal: 10,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	// 1. Zero TTL AcquireLease must fail with ErrInvalidTTL
	if _, err := store.AcquireLease(ctx, "job-ttl-test", "w1", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL for zero TTL AcquireLease, got: %v", err)
	}

	// 2. Negative TTL AcquireLease must fail with ErrInvalidTTL
	if _, err := store.AcquireLease(ctx, "job-ttl-test", "w1", -5*time.Second); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL for negative TTL AcquireLease, got: %v", err)
	}

	// Valid acquire
	if _, err := store.AcquireLease(ctx, "job-ttl-test", "w1", 10*time.Second); err != nil {
		t.Fatalf("valid AcquireLease failed: %v", err)
	}

	// 3. Zero TTL RenewLease must fail with ErrInvalidTTL
	if err := store.RenewLease(ctx, "job-ttl-test", "w1", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL for zero TTL RenewLease, got: %v", err)
	}

	// 4. Negative TTL RenewLease must fail with ErrInvalidTTL
	if err := store.RenewLease(ctx, "job-ttl-test", "w1", -10*time.Second); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL for negative TTL RenewLease, got: %v", err)
	}
}
