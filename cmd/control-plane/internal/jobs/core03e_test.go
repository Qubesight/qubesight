// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

// TestCORE03E_Jobs_CumulativeDiskQuota tests that CumulativeDiskTracker and QuotaCheckingWriter
// enforce both filesystem free space limits and cumulative scratch write byte budgets,
// returning ErrDiskQuotaExceed upon breach.
func TestCORE03E_Jobs_CumulativeDiskQuota(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Test cumulative scratch ceiling
	maxScratch := uint64(500)
	tracker := NewCumulativeDiskTrackerWithLimit(tmpDir, DefaultMinDiskFreeBytes, maxScratch)
	tracker.SetCheckInterval(100)

	var buf bytes.Buffer
	qw := NewQuotaCheckingWriterWithTracker(&buf, tracker)

	// Write 300 bytes (within budget)
	n, err := qw.Write(make([]byte, 300))
	if err != nil {
		t.Fatalf("unexpected error writing within budget: %v", err)
	}
	if n != 300 {
		t.Fatalf("expected 300 bytes written, got %d", n)
	}
	if tracker.TotalWritten() != 300 {
		t.Fatalf("expected total written 300, got %d", tracker.TotalWritten())
	}

	// Write another 250 bytes (total 550 > 500 maxScratch) -> must return ErrDiskQuotaExceed
	_, err = qw.Write(make([]byte, 250))
	if err == nil {
		t.Fatalf("expected ErrDiskQuotaExceed when exceeding maxScratchBytes, got nil")
	}
	if !errors.Is(err, ErrDiskQuotaExceed) {
		t.Fatalf("expected ErrDiskQuotaExceed, got: %v", err)
	}

	// Check() must also return ErrDiskQuotaExceed once ceiling is breached
	if _, checkErr := tracker.Check(); !errors.Is(checkErr, ErrDiskQuotaExceed) {
		t.Fatalf("expected Check() to return ErrDiskQuotaExceed after breach, got: %v", checkErr)
	}

	// 2. Test filesystem free space threshold via QuotaCheckingWriter
	hugeMinFree := uint64(1 << 62) // larger than any physical disk
	qwDisk := NewQuotaCheckingWriter(&buf, tmpDir, hugeMinFree)
	qwDisk.SetCheckInterval(50) // small check interval for instant test

	_, err = qwDisk.Write(make([]byte, 60))
	if !errors.Is(err, ErrDiskQuotaExceed) {
		t.Fatalf("expected ErrDiskQuotaExceed on physical disk quota check, got: %v", err)
	}
}

// TestCORE03E_Jobs_LeaseProtection verifies that when a worker loses its lease (or a stale
// owner attempts to modify a job), all modification attempts (UpdateProgress, CompleteJob,
// FailJob, RenewLease) fail-closed with ErrLeaseHeld.
func TestCORE03E_Jobs_LeaseProtection(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryJobStore()

	job := &Job{
		ID:             "job-lease-core03e",
		Type:           TypeRestore,
		OwnerID:        "worker-alpha",
		Status:         StatusRunning,
		CurrentStage:   "restoring",
		ItemsTotal:     10,
		LeaseExpiresAt: time.Now().Add(10 * time.Millisecond),
	}

	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	// Wait for lease to expire
	time.Sleep(25 * time.Millisecond)

	// 1. Worker Alpha tries to update progress after lease expiration -> must fail
	err := store.UpdateProgress(ctx, job.ID, "worker-alpha", "restoring", "file1.tar", 1, 10, 100, "chk1")
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld for progress update after lease expired, got: %v", err)
	}

	// 2. Worker Beta acquires the expired lease
	_, err = store.AcquireLease(ctx, job.ID, "worker-beta", 2*time.Second)
	if err != nil {
		t.Fatalf("Worker Beta AcquireLease failed: %v", err)
	}

	// 3. Stale Worker Alpha attempts RenewLease -> must fail with ErrLeaseHeld
	err = store.RenewLease(ctx, job.ID, "worker-alpha", 2*time.Second)
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld for stale worker RenewLease, got: %v", err)
	}

	// 4. Stale Worker Alpha attempts CompleteJob -> must fail with ErrLeaseHeld
	err = store.CompleteJob(ctx, job.ID, "worker-alpha")
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld for stale worker CompleteJob, got: %v", err)
	}

	// 5. Stale Worker Alpha attempts FailJob -> must fail with ErrLeaseHeld
	err = store.FailJob(ctx, job.ID, "worker-alpha", "stale abort")
	if !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld for stale worker FailJob, got: %v", err)
	}

	// Verify that the job is still active under Worker Beta
	current, err := store.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if current.OwnerID != "worker-beta" {
		t.Fatalf("expected job owner to remain worker-beta, got %s", current.OwnerID)
	}
	if current.Status != StatusRunning {
		t.Fatalf("expected job status StatusRunning, got %s", current.Status)
	}
}
