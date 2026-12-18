// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/jobs"
)

type mockCore03bRestoreStore struct {
	jobs.Store
	findResumableErr error
	createCalled     atomic.Bool
	acquireLeaseErr  error
	acquireCalled    atomic.Bool
}

func (m *mockCore03bRestoreStore) FindResumableJobs(ctx context.Context, jobType string) ([]*jobs.Job, error) {
	if m.findResumableErr != nil {
		return nil, m.findResumableErr
	}
	return m.Store.FindResumableJobs(ctx, jobType)
}

func (m *mockCore03bRestoreStore) CreateJob(ctx context.Context, job *jobs.Job) error {
	m.createCalled.Store(true)
	return m.Store.CreateJob(ctx, job)
}

func (m *mockCore03bRestoreStore) AcquireLease(ctx context.Context, jobID, workerID string, ttl time.Duration) (*jobs.Job, error) {
	m.acquireCalled.Store(true)
	if m.acquireLeaseErr != nil {
		return nil, m.acquireLeaseErr
	}
	return m.Store.AcquireLease(ctx, jobID, workerID, ttl)
}

func resetRestoreTestState() {
	restoreRunLock.Lock()
	restoreActive = false
	restoreStopping = false
	restoreCancel = nil
	restoreRunLock.Unlock()
	setRestoreProgress(func(p *GuardiumRestoreProgress) {
		p.IsRunning = false
		p.LastError = ""
		p.CurrentStage = ""
	})
}

// TestCORE03B_ResumableQueryError_NoCreate verifies that when FindResumableJobs fails,
// CreateJob is NOT called, and restore aborts fail-closed immediately.
func TestCORE03B_ResumableQueryError_NoCreate(t *testing.T) {
	resetRestoreTestState()

	memStore := jobs.NewMemoryJobStore()
	mockStore := &mockCore03bRestoreStore{
		Store:            memStore,
		findResumableErr: errors.New("metadata cluster outage: relation lock timeout on resumable query"),
	}

	SetRestoreJobStore(mockStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-core03b-test",
			Name:  "CORE-03B Test Env",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	files := []GuardiumRestoreFile{
		{FileName: "archive-20260916.tar.gz.enc"},
	}

	// Trigger restore job
	gm.runRestoreJob(context.Background(), env, "pass", "secret", files)

	// INVARIANT 1: CreateJob must NEVER be called when FindResumableJobs fails!
	if mockStore.createCalled.Load() {
		t.Fatalf("FAIL-CLOSED VIOLATION: CreateJob was called despite FindResumableJobs error!")
	}

	// INVARIANT 2: Restore progress must show failure and not running
	prog := getRestoreProgress()
	if prog.IsRunning {
		t.Errorf("expected restore progress IsRunning to be false, got true")
	}
	if !strings.Contains(prog.LastError, "failed to query resumable jobs") {
		t.Errorf("expected 'failed to query resumable jobs' in LastError, got: %s", prog.LastError)
	}

	// INVARIANT 3: restoreActive lock state must be cleanly released
	restoreRunLock.Lock()
	active := restoreActive
	restoreRunLock.Unlock()
	if active {
		t.Errorf("expected restoreActive to be false after fail-closed abort")
	}
}

// TestCORE03B_ResumableLeaseError_NoCreate verifies that if an existing resumable job cannot be leased,
// CreateJob is NOT called to spawn duplicate jobs, and the process aborts fail-closed.
func TestCORE03B_ResumableLeaseError_NoCreate(t *testing.T) {
	resetRestoreTestState()

	memStore := jobs.NewMemoryJobStore()
	// Pre-create an existing job for this env
	existingJob := &jobs.Job{
		ID:         "job-existing-resumable-1",
		Type:       jobs.TypeRestore,
		Status:     jobs.StatusPending,
		ItemsTotal: 1,
		Metadata:   map[string]string{"env_id": "env-core03b-lease-fail"},
	}
	_ = memStore.CreateJob(context.Background(), existingJob)

	mockStore := &mockCore03bRestoreStore{
		Store:           memStore,
		acquireLeaseErr: errors.New("lease acquisition failed: active worker conflict"),
	}

	SetRestoreJobStore(mockStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-core03b-lease-fail",
			Name:  "Lease Fail Env",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	files := []GuardiumRestoreFile{
		{FileName: "archive-existing.tar.gz.enc"},
	}

	gm.runRestoreJob(context.Background(), env, "pass", "secret", files)

	// INVARIANT: When lease fails on existing job, CreateJob must NOT be called!
	if mockStore.createCalled.Load() {
		t.Fatalf("FAIL-CLOSED VIOLATION: CreateJob was called after resumable lease failure!")
	}

	prog := getRestoreProgress()
	if prog.IsRunning {
		t.Errorf("expected IsRunning to be false, got true")
	}

	restoreRunLock.Lock()
	active := restoreActive
	restoreRunLock.Unlock()
	if active {
		t.Errorf("expected restoreActive to be false after lease failure")
	}
}

// TestCORE03B_RestoreMetadataOutage_FailClosed verifies fail-closed handling during complete metadata outage.
func TestCORE03B_RestoreMetadataOutage_FailClosed(t *testing.T) {
	resetRestoreTestState()

	memStore := jobs.NewMemoryJobStore()
	mockStore := &mockCore03bRestoreStore{
		Store:            memStore,
		findResumableErr: errors.New("database connection refused: postgres metadata unreachable"),
	}

	SetRestoreJobStore(mockStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-outage-fail",
			Name:  "Outage Env",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	gm.runRestoreJob(context.Background(), env, "pass", "secret", []GuardiumRestoreFile{
		{FileName: "test-file.tar.gz.enc"},
	})

	if mockStore.createCalled.Load() {
		t.Fatalf("FAIL-CLOSED VIOLATION: CreateJob was called during metadata outage!")
	}

	prog := getRestoreProgress()
	if prog.IsRunning {
		t.Errorf("expected restore progress IsRunning to be false")
	}
}

// TestCORE03B runs all CORE-03B subtests in internal/api.
func TestCORE03B(t *testing.T) {
	t.Run("resumable sorgu hatasında create çağrılmaması", TestCORE03B_ResumableQueryError_NoCreate)
	t.Run("resumable lease hatasında create çağrılmaması", TestCORE03B_ResumableLeaseError_NoCreate)
	t.Run("metadata outage fail-closed", TestCORE03B_RestoreMetadataOutage_FailClosed)
}
