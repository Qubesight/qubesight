// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/jobs"
)

// TestCORE03E_CancelToCancelled verifies that a user cancel sets job status to cancelled,
// updates progress stage to cancelled, and that FindResumableJobs excludes the cancelled job.
func TestCORE03E_CancelToCancelled(t *testing.T) {
	restoreRunLock.Lock()
	restoreActive = false
	restoreStopping = false
	restoreCancel = nil
	restoreRunLock.Unlock()

	store := jobs.NewMemoryJobStore()
	SetRestoreJobStore(store)
	workerID := "worker-core03e-cancel"
	SetRestoreWorkerIDForTest(workerID)
	SetRestoreLeaseTTLForTest(10 * time.Second)
	SetRestoreHeartbeatIntervalForTest(1 * time.Second)

	envID := "test-env-cancel"
	jobID := "job-core03e-cancel"
	files := []GuardiumRestoreFile{
		{EnvID: envID, FileName: "file1.tgz"},
		{EnvID: envID, FileName: "file2.tgz"},
	}

	job := &jobs.Job{
		ID:         jobID,
		Type:       jobs.TypeRestore,
		Status:     jobs.StatusPending,
		ItemsTotal: len(files),
		Metadata: map[string]string{
			"env_id": envID,
		},
	}
	ctx := context.Background()
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	gm := &GuardiumManager{}
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID:      envID,
			SourceType: ArchiveSourceLocal,
		},
	}

	resetMySQL := SetRestoreMySQLOpenerForTest(func() (*sql.DB, error) {
		return nil, nil
	})
	defer resetMySQL()

	// Override connector and processor to simulate user cancel during archive execution
	resetConn := SetRestoreArchiveConnectorForTest(func(env *GuardiumRestoreEnvFull, password string) (*archiveConnection, error) {
		return &archiveConnection{env: env}, nil
	})
	defer resetConn()

	resetProc := SetRestoreArchiveProcessorForTest(func(ctx context.Context, gm *GuardiumManager, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, sharedSecret string, f GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (restoreJobResult, error) {
		restoreUserCancel.Store(true)
		return restoreJobResult{}, context.Canceled
	})
	defer resetProc()

	// Execute runRestoreJob (it acquires and releases slot itself)
	gm.runRestoreJob(ctx, env, "", "", files)

	// 1. Verify store status is cancelled
	persisted, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if persisted.Status != jobs.StatusCancelled {
		t.Fatalf("expected job status cancelled, got %s", persisted.Status)
	}

	// 2. Verify progress is cancelled
	p := getRestoreProgress()
	if p.IsRunning {
		t.Fatalf("expected progress IsRunning to be false")
	}
	if p.CurrentStage != "cancelled" {
		t.Fatalf("expected progress stage cancelled, got %s", p.CurrentStage)
	}

	// 3. Verify FindResumableJobs excludes the cancelled job
	resumable, err := store.FindResumableJobs(ctx, jobs.TypeRestore)
	if err != nil {
		t.Fatalf("FindResumableJobs failed: %v", err)
	}
	for _, r := range resumable {
		if r.ID == jobID {
			t.Fatalf("cancelled job %s must NOT be returned by FindResumableJobs", jobID)
		}
	}

	// 4. Verify running flags and slot are cleared
	restoreRunLock.Lock()
	active := restoreActive
	stopping := restoreStopping
	restoreRunLock.Unlock()
	if active || stopping {
		t.Fatalf("expected restoreActive and restoreStopping to be false, got active=%v stopping=%v", active, stopping)
	}
}

// TestCORE03E_ShutdownToResumable verifies that process shutdown (ctx.Done without user cancel)
// leaves the job in running status with its checkpoint preserved, making it resumable after lease expires.
func TestCORE03E_ShutdownToResumable(t *testing.T) {
	restoreRunLock.Lock()
	restoreActive = false
	restoreStopping = false
	restoreCancel = nil
	restoreRunLock.Unlock()

	store := jobs.NewMemoryJobStore()
	SetRestoreJobStore(store)
	workerID := "worker-core03e-shutdown"
	SetRestoreWorkerIDForTest(workerID)
	SetRestoreLeaseTTLForTest(10 * time.Second)
	SetRestoreHeartbeatIntervalForTest(1 * time.Second)

	envID := "test-env-shutdown"
	jobID := "job-core03e-shutdown"
	files := []GuardiumRestoreFile{
		{EnvID: envID, FileName: "file1.tgz", Status: "done"},
		{EnvID: envID, FileName: "file2.tgz"},
		{EnvID: envID, FileName: "file3.tgz"},
	}

	job := &jobs.Job{
		ID:               jobID,
		Type:             jobs.TypeRestore,
		Status:           jobs.StatusPending,
		CurrentStage:     "restoring",
		CurrentItem:      "file1.tgz",
		ItemsDone:        1,
		ItemsTotal:       len(files),
		CheckpointOffset: "file1.tgz",
		Metadata: map[string]string{
			"env_id": envID,
		},
	}
	ctx := context.Background()
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	gm := &GuardiumManager{}
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID:      envID,
			SourceType: ArchiveSourceLocal,
		},
	}

	resetMySQL := SetRestoreMySQLOpenerForTest(func() (*sql.DB, error) {
		return nil, nil
	})
	defer resetMySQL()

	resetConn := SetRestoreArchiveConnectorForTest(func(env *GuardiumRestoreEnvFull, password string) (*archiveConnection, error) {
		return &archiveConnection{env: env}, nil
	})
	defer resetConn()

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())

	resetProc := SetRestoreArchiveProcessorForTest(func(ctx context.Context, gm *GuardiumManager, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, sharedSecret string, f GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (restoreJobResult, error) {
		// Cancel context simulating server shutdown, WITHOUT user cancel
		shutdownCancel()
		return restoreJobResult{}, shutdownCtx.Err()
	})
	defer resetProc()

	restoreRunLock.Lock()
	restoreUserCancel.Store(false)
	restoreRunLock.Unlock()

	// Run job with shutdown context
	gm.runRestoreJob(shutdownCtx, env, "", "", files)

	// 1. Verify job is NOT failed or cancelled in durable store; status remains running
	persisted, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if persisted.Status != jobs.StatusRunning {
		t.Fatalf("expected job status StatusRunning for resumable shutdown, got %s", persisted.Status)
	}
	if persisted.ItemsDone != 1 || persisted.CheckpointOffset != "file1.tgz" {
		t.Fatalf("checkpoint corrupted: itemsDone=%d, checkpointOffset=%s", persisted.ItemsDone, persisted.CheckpointOffset)
	}

	// 2. Verify progress is interrupted
	p := getRestoreProgress()
	if p.IsRunning {
		t.Fatalf("expected progress IsRunning to be false")
	}
	if p.CurrentStage != "interrupted" {
		t.Fatalf("expected progress stage interrupted, got %s", p.CurrentStage)
	}

	// 3. Simulate lease expiration and verify FindResumableJobs returns this job
	persisted.LeaseExpiresAt = time.Now().Add(-1 * time.Second)
	_ = store.CreateJob(ctx, persisted) // update in memory store

	resumables, err := store.FindResumableJobs(ctx, jobs.TypeRestore)
	if err != nil {
		t.Fatalf("FindResumableJobs failed: %v", err)
	}
	found := false
	for _, r := range resumables {
		if r.ID == jobID {
			found = true
			if r.CheckpointOffset != "file1.tgz" {
				t.Fatalf("expected resumable checkpoint file1.tgz, got %s", r.CheckpointOffset)
			}
			break
		}
	}
	if !found {
		t.Fatalf("expected interrupted job %s to be returned as resumable after lease expiry", jobID)
	}
}

// TestCORE03E_LeaseLoss_OldOwnerCannotWrite verifies that when a worker loses its lease,
// all write operations by the old worker fail with ErrLeaseHeld and durable store state is protected.
func TestCORE03E_LeaseLoss_OldOwnerCannotWrite(t *testing.T) {
	restoreRunLock.Lock()
	restoreActive = false
	restoreStopping = false
	restoreCancel = nil
	restoreRunLock.Unlock()

	store := jobs.NewMemoryJobStore()
	SetRestoreJobStore(store)
	SetRestoreWorkerIDForTest("worker-old")

	jobID := "job-core03e-leaseloss"
	job := &jobs.Job{
		ID:               jobID,
		Type:             jobs.TypeRestore,
		OwnerID:          "worker-old",
		Status:           jobs.StatusRunning,
		CurrentStage:     "restoring",
		ItemsDone:        2,
		ItemsTotal:       5,
		CheckpointOffset: "file2.tgz",
		LeaseExpiresAt:   time.Now().Add(10 * time.Millisecond),
	}
	ctx := context.Background()
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	// Wait for lease to expire
	time.Sleep(25 * time.Millisecond)

	// 1. Another worker acquires the lease
	_, err := store.AcquireLease(ctx, jobID, "worker-new", 5*time.Minute)
	if err != nil {
		t.Fatalf("worker-new AcquireLease failed: %v", err)
	}

	// 2. Old owner attempts to write progress -> ErrLeaseHeld
	err = store.UpdateProgress(ctx, jobID, "worker-old", "restoring", "file3.tgz", 3, 5, 200, "chk3")
	if !errors.Is(err, jobs.ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on UpdateProgress by old worker, got: %v", err)
	}

	// 3. Old owner attempts CompleteJob -> ErrLeaseHeld
	err = store.CompleteJob(ctx, jobID, "worker-old")
	if !errors.Is(err, jobs.ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on CompleteJob by old worker, got: %v", err)
	}

	// 4. Old owner attempts FailJob -> ErrLeaseHeld
	err = store.FailJob(ctx, jobID, "worker-old", "aborted")
	if !errors.Is(err, jobs.ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on FailJob by old worker, got: %v", err)
	}

	// 5. Verify in restoreOneArchive: when isLeaseLost is true, restoreOneArchive aborts immediately
	var isLeaseLost atomic.Bool
	isLeaseLost.Store(true)

	gm := &GuardiumManager{}
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID:      "test-env-lease",
			SourceType: ArchiveSourceLocal,
		},
	}
	res, resErr := gm.restoreOneArchive(ctx, nil, nil, env, "pass", GuardiumRestoreFile{FileName: "test.tgz"}, t.TempDir(), nil, &isLeaseLost)
	if !errors.Is(resErr, jobs.ErrLeaseHeld) {
		t.Fatalf("expected restoreOneArchive to return ErrLeaseHeld on lease loss, got: %v (res: %+v)", resErr, res)
	}

	// 6. Verify job remains active and owned by worker-new
	persisted, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if persisted.OwnerID != "worker-new" {
		t.Fatalf("expected owner to be worker-new, got %s", persisted.OwnerID)
	}
	if persisted.Status != jobs.StatusRunning {
		t.Fatalf("expected status StatusRunning, got %s", persisted.Status)
	}
}

// TestCORE03E_StopStart409Conflict verifies that starting a restore while stopping
// or active returns HTTP 409 Conflict, and that a new restore slot cannot be acquired
// until the running worker finishes.
func TestCORE03E_StopStart409Conflict(t *testing.T) {
	gm := &GuardiumManager{}

	// Case 1: restoreActive is true -> HTTP 409 Conflict
	restoreRunLock.Lock()
	restoreActive = true
	restoreStopping = false
	restoreRunLock.Unlock()

	reqBody := `{"env_id": "env-1", "files": ["archive1.tgz"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(reqBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	gm.RestoreStartHandler(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 Conflict when restoreActive=true, got %d (body: %s)", w.Code, w.Body.String())
	}

	// Case 2: restoreStopping is true -> HTTP 409 Conflict
	restoreRunLock.Lock()
	restoreActive = true
	restoreStopping = true
	restoreRunLock.Unlock()

	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(reqBody))
	req2.Header.Set("Content-Type", "application/json")

	gm.RestoreStartHandler(w2, req2)
	if w2.Code != http.StatusConflict {
		t.Fatalf("expected HTTP 409 Conflict when restoreStopping=true, got %d (body: %s)", w2.Code, w2.Body.String())
	}

	// Case 3: Verify quota slot is held while running
	// If active jobs == 1 (max active 1), AcquireSlot must return ErrQuotaExceeded
	limiter := jobs.NewRestoreQuotaLimiter(1, 10*time.Millisecond)
	if err := limiter.AcquireSlot(); err != nil {
		t.Fatalf("initial AcquireSlot failed: %v", err)
	}
	if err := limiter.AcquireSlot(); !errors.Is(err, jobs.ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded while slot is occupied, got: %v", err)
	}

	// Once worker releases slot:
	limiter.ReleaseSlot()
	if err := limiter.AcquireSlot(); err != nil {
		t.Fatalf("expected AcquireSlot to succeed after slot release, got: %v", err)
	}
	limiter.ReleaseSlot()

	// Reset state
	restoreRunLock.Lock()
	restoreActive = false
	restoreStopping = false
	restoreRunLock.Unlock()
}

// TestCORE03E_StreamingWriteExceedsQuota verifies that exceeding cumulative scratch byte quota
// or filesystem free space limits during streaming writes returns ErrDiskQuotaExceed.
func TestCORE03E_StreamingWriteExceedsQuota(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Cumulative scratch quota check
	maxScratch := uint64(2048)
	tracker := jobs.NewCumulativeDiskTrackerWithLimit(tmpDir, jobs.DefaultMinDiskFreeBytes, maxScratch)
	tracker.SetCheckInterval(512)

	var buf bytes.Buffer
	qw := jobs.NewQuotaCheckingWriterWithTracker(&buf, tracker)

	// Write within budget: 1024 bytes
	n, err := qw.Write(make([]byte, 1024))
	if err != nil {
		t.Fatalf("unexpected write error within budget: %v", err)
	}
	if n != 1024 {
		t.Fatalf("expected 1024 bytes written, got %d", n)
	}

	// Exceed budget: write 1200 bytes (total 2224 > 2048) -> ErrDiskQuotaExceed
	_, err = qw.Write(make([]byte, 1200))
	if !errors.Is(err, jobs.ErrDiskQuotaExceed) {
		t.Fatalf("expected ErrDiskQuotaExceed on exceeding cumulative scratch quota, got: %v", err)
	}

	// 2. Physical free space quota check
	hugeMinFree := uint64(1 << 62)
	qwDisk := jobs.NewQuotaCheckingWriter(&buf, tmpDir, hugeMinFree)
	qwDisk.SetCheckInterval(10)

	_, err = qwDisk.Write(make([]byte, 20))
	if !errors.Is(err, jobs.ErrDiskQuotaExceed) {
		t.Fatalf("expected ErrDiskQuotaExceed on physical disk space check, got: %v", err)
	}
}

// TestCORE03E_ChildProcessAndTempCleanup verifies that during decrypt/extract,
// child processes are cleanly killed and reaped upon error/cancellation,
// and all temporary tablespace files in the scratch workDir are completely cleaned up.
func TestCORE03E_ChildProcessAndTempCleanup(t *testing.T) {
	tmpDir := t.TempDir()

	// Compile standalone mock gpg executable
	mockGpgSrc := filepath.Join(tmpDir, "mock_gpg.go")
	mockGpgBin := filepath.Join(tmpDir, "mock_gpg")
	pidFile := filepath.Join(tmpDir, "child.pid")
	src := fmt.Sprintf(`package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"time"
)

func main() {
	_ = os.WriteFile(%q, []byte(fmt.Sprintf("%%d", os.Getpid())), 0644)

	tarBuf := new(bytes.Buffer)
	tw := tar.NewWriter(tarBuf)
	fileContent := bytes.Repeat([]byte("A"), 1024*1024)
	_ = tw.WriteHeader(&tar.Header{
		Name: "GDM_SESSION.ibd",
		Mode: 0644,
		Size: int64(len(fileContent)),
	})
	_, _ = tw.Write(fileContent)
	_ = tw.Close()

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(tarBuf.Bytes())
	_ = gw.Close()

	gzData := gzBuf.Bytes()
	chunkSize := 2048
	for i := 0; i < len(gzData); i += chunkSize {
		end := i + chunkSize
		if end > len(gzData) {
			end = len(gzData)
		}
		_, _ = os.Stdout.Write(gzData[i:end])
		time.Sleep(10 * time.Millisecond)
	}

	time.Sleep(30 * time.Second)
}
`, pidFile)

	if err := os.WriteFile(mockGpgSrc, []byte(src), 0644); err != nil {
		t.Fatalf("failed to write mock_gpg.go: %v", err)
	}
	buildCmd := exec.Command("go", "build", "-o", mockGpgBin, mockGpgSrc)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to build mock_gpg: %v (out: %s)", err, string(out))
	}

	oldGpgBinary := os.Getenv("RESTORE_GPG_BINARY")
	if err := os.Setenv("RESTORE_GPG_BINARY", mockGpgBin); err != nil {
		t.Fatalf("failed to set mock gpg binary: %v", err)
	}
	defer os.Setenv("RESTORE_GPG_BINARY", oldGpgBinary)

	workDir := filepath.Join(tmpDir, "scratch")
	if err := os.MkdirAll(workDir, 0755); err != nil {
		t.Fatalf("mkdir scratch failed: %v", err)
	}

	// Create preexisting temp file to test cleanRestoreWorkDirFiles
	schemaFile := filepath.Join(workDir, "tmp_db_schema.sql")
	_ = os.WriteFile(schemaFile, []byte("CREATE TABLE dummy;"), 0644)

	// Use disk tracker with tight quota to trigger quota error mid-stream deterministically
	tracker := jobs.NewCumulativeDiskTrackerWithLimit(workDir, jobs.DefaultMinDiskFreeBytes, 1024)
	tracker.SetCheckInterval(512)

	// The input must start with a symmetric-key encrypted session key packet (tag 3, new format 0xc3), or the archive is refused before
	// the mock gpg starts; the mock ignores its input.
	dummyEncrypted := bytes.NewReader(append([]byte{0xc3, 0x0d}, []byte("not_gzip_dummy_data")...))
	err := decryptAndExtract(context.Background(), dummyEncrypted, "pass", workDir, tracker, nil)
	if err == nil {
		t.Fatalf("expected error from quota-exceeded decryptAndExtract, got nil")
	}

	// 1. Verify child process PID was spawned, killed, and reaped
	pidBytes, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("failed to read child PID file: %v", readErr)
	}
	var childPID int
	if _, scanErr := fmt.Sscanf(string(pidBytes), "%d", &childPID); scanErr != nil || childPID <= 0 {
		t.Fatalf("invalid child PID %q: %v", string(pidBytes), scanErr)
	}

	deadline := time.Now().Add(2 * time.Second)
	var processAlive bool
	for time.Now().Before(deadline) {
		// syscall.Kill with signal 0 checks if process exists
		if err := syscall.Kill(childPID, 0); err != nil {
			processAlive = false
			break
		}
		processAlive = true
		time.Sleep(50 * time.Millisecond)
	}
	if processAlive {
		t.Fatalf("child process %d is still alive after cleanup", childPID)
	}

	// 2. Verify temporary files in scratch workDir were deleted
	sessionIbd := filepath.Join(workDir, "GDM_SESSION.ibd")
	if _, err := os.Stat(sessionIbd); !os.IsNotExist(err) {
		t.Fatalf("expected extracted GDM_SESSION.ibd to be cleaned up, but it still exists")
	}
	if _, err := os.Stat(schemaFile); !os.IsNotExist(err) {
		t.Fatalf("expected tmp_db_schema.sql to be cleaned up, but it still exists")
	}
}
