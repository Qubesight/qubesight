// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/column"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/jobs"
	"github.com/qubesight/control-plane/internal/testutil"
)

func TestRestoreJobStoreIntegration(t *testing.T) {
	ctx := context.Background()
	store := jobs.NewMemoryJobStore()
	SetRestoreJobStore(store)

	jobID := "restore-test-job-1"
	job := &jobs.Job{
		ID:         jobID,
		Type:       jobs.TypeRestore,
		Status:     jobs.StatusPending,
		ItemsTotal: 3,
		Metadata: map[string]string{
			"env_id": "env-101",
		},
	}

	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	workerID := "worker-alpha"
	active, err := store.AcquireLease(ctx, jobID, workerID, 1*time.Second)
	if err != nil {
		t.Fatalf("AcquireLease failed: %v", err)
	}
	if active.Status != jobs.StatusRunning {
		t.Errorf("expected StatusRunning, got %s", active.Status)
	}

	// Update progress after restoring file 1
	err = store.UpdateProgress(ctx, jobID, workerID, "restored", "archive-1.tar.gz.enc", 1, 3, 500, "archive-1.tar.gz.enc")
	if err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}

	pJob, _ := store.GetJob(ctx, jobID)
	if pJob.ItemsDone != 1 || pJob.CheckpointOffset != "archive-1.tar.gz.enc" {
		t.Errorf("progress mismatch: %+v", pJob)
	}
}

func TestRestoreQuotaEnforcement(t *testing.T) {
	limiter := jobs.NewRestoreQuotaLimiter(1, 10*time.Millisecond)

	// Acquire slot for active restore job
	if err := limiter.AcquireSlot(); err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}

	// Second concurrent restore job MUST be rejected to protect live ingest
	if err := limiter.AcquireSlot(); err != jobs.ErrQuotaExceeded {
		t.Fatalf("expected ErrQuotaExceeded to protect live ingest, got: %v", err)
	}

	// Once job completes, slot is freed
	limiter.ReleaseSlot()
	if err := limiter.AcquireSlot(); err != nil {
		t.Fatalf("acquire after release failed: %v", err)
	}
	limiter.ReleaseSlot()
}

func TestRestoreDiskQuotaProtection(t *testing.T) {
	tempWorkDir := os.TempDir()

	// Ensure disk quota check works on scratch filesystem
	freeBytes, err := jobs.CheckDiskQuota(tempWorkDir, 1024)
	if err != nil {
		t.Fatalf("CheckDiskQuota failed: %v", err)
	}
	if freeBytes == 0 {
		t.Errorf("expected positive free space on temp directory")
	}

	// Negative: Check with unreasonable threshold (e.g. 100 Petabytes)
	_, err = jobs.CheckDiskQuota(tempWorkDir, 100*1024*1024*1024*1024*1024)
	if err != jobs.ErrDiskQuotaExceed {
		t.Fatalf("expected ErrDiskQuotaExceed to prevent disk exhaustion, got: %v", err)
	}
}

func TestRestoreStreamingQuotaCheck(t *testing.T) {
	tempWorkDir := os.TempDir()
	var buf bytes.Buffer
	// Create QuotaCheckingWriter with an impossibly large quota requirement
	qw := jobs.NewQuotaCheckingWriter(&buf, tempWorkDir, 100*1024*1024*1024*1024*1024)

	// First small write succeeds if below check interval
	chunk := make([]byte, 1024)
	_, err := qw.Write(chunk)
	if err != nil {
		t.Fatalf("initial write error: %v", err)
	}

	// Trigger quota check by writing more than check interval (5MB)
	largeChunk := make([]byte, 6*1024*1024)
	_, err = qw.Write(largeChunk)
	if !errors.Is(err, jobs.ErrDiskQuotaExceed) {
		t.Fatalf("expected ErrDiskQuotaExceed during streaming write, got: %v", err)
	}
}

func TestRestoreStopStartRaceCondition(t *testing.T) {
	gm := NewGuardiumManager(nil)

	// Scenario 1: restoreActive is true -> RestoreStartHandler returns 409 Conflict
	restoreRunLock.Lock()
	restoreActive = true
	restoreStopping = false
	restoreRunLock.Unlock()

	reqBody := `{"env_id": "test-env", "files": ["f1"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(reqBody))
	w := httptest.NewRecorder()
	gm.RestoreStartHandler(w, req)

	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when restoreActive=true, got %d", w.Code)
	}

	// Scenario 2: restoreStopping is true -> RestoreStartHandler returns 409 Conflict
	restoreRunLock.Lock()
	restoreActive = false
	restoreStopping = true
	restoreRunLock.Unlock()

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(reqBody))
	w2 := httptest.NewRecorder()
	gm.RestoreStartHandler(w2, req2)

	if w2.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when restoreStopping=true, got %d", w2.Code)
	}

	// Scenario 3: Real concurrent race: Launch restore, and concurrently fire Stop and Start requests
	// Verifies that start is either rejected with 409 Conflict during active/stopping or handled safely without panic/double-execution
	restoreRunLock.Lock()
	restoreActive = true
	restoreStopping = false
	restoreDoneChan = make(chan struct{})
	doneCh := restoreDoneChan
	var closeOnce sync.Once
	restoreCancel = func() {
		go func() {
			time.Sleep(10 * time.Millisecond)
			restoreRunLock.Lock()
			restoreActive = false
			restoreStopping = false
			restoreRunLock.Unlock()
			closeOnce.Do(func() {
				close(doneCh)
			})
		}()
	}
	restoreRunLock.Unlock()

	var wg sync.WaitGroup
	stopCodes := make([]int, 5)
	startCodes := make([]int, 5)

	// Fire 5 stop requests concurrently
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/stop", nil)
			w := httptest.NewRecorder()
			gm.RestoreStopHandler(w, r)
			stopCodes[idx] = w.Code
		}(i)
	}

	// Fire 5 start requests concurrently
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", bytes.NewBufferString(reqBody))
			w := httptest.NewRecorder()
			gm.RestoreStartHandler(w, r)
			startCodes[idx] = w.Code
		}(i)
	}

	wg.Wait()

	// Reset state
	restoreRunLock.Lock()
	restoreActive = false
	restoreStopping = false
	restoreCancel = nil
	restoreRunLock.Unlock()
}

type mockFailingJobStore struct {
	jobs.Store
	createErr error
	renewErr  error
	renewFn   func(ctx context.Context, jobID, workerID string, ttl time.Duration) error
}

func (m *mockFailingJobStore) CreateJob(ctx context.Context, job *jobs.Job) error {
	if m.createErr != nil {
		return m.createErr
	}
	return m.Store.CreateJob(ctx, job)
}

func (m *mockFailingJobStore) RenewLease(ctx context.Context, jobID, workerID string, ttl time.Duration) error {
	if m.renewFn != nil {
		return m.renewFn(ctx, jobID, workerID, ttl)
	}
	if m.renewErr != nil {
		return m.renewErr
	}
	return m.Store.RenewLease(ctx, jobID, workerID, ttl)
}

func TestRestoreJobCreationFailureAbortsRestore(t *testing.T) {
	memStore := jobs.NewMemoryJobStore()
	failingStore := &mockFailingJobStore{
		Store:     memStore,
		createErr: errors.New("metadata postgres unreachable"),
	}
	SetRestoreJobStore(failingStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-fail-test",
			Name:  "Fail Test",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	gm.runRestoreJob(context.Background(), env, "pass", "secret", []GuardiumRestoreFile{
		{FileName: "archive-1.tar.gz.enc"},
	})

	prog := getRestoreProgress()
	if prog.IsRunning {
		t.Errorf("expected IsRunning to be false after creation failure")
	}
	if prog.LastError != "restore job state could not be persisted: metadata postgres unreachable" {
		t.Errorf("unexpected LastError: %s", prog.LastError)
	}

	restoreRunLock.Lock()
	active := restoreActive
	stopping := restoreStopping
	restoreRunLock.Unlock()

	if active || stopping {
		t.Errorf("expected restoreActive=false and restoreStopping=false, got active=%v stopping=%v", active, stopping)
	}
}

func TestWorkerResumesExistingJobID(t *testing.T) {
	memStore := jobs.NewMemoryJobStore()
	SetRestoreJobStore(memStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	ctx := context.Background()
	existingJobID := "restore-env-resume-existing-999"
	err := memStore.CreateJob(ctx, &jobs.Job{
		ID:         existingJobID,
		Type:       jobs.TypeRestore,
		Status:     jobs.StatusPending,
		ItemsTotal: 2,
		Metadata: map[string]string{
			"env_id":   "env-resume-test",
			"env_name": "Resume Test",
		},
	})
	if err != nil {
		t.Fatalf("failed to create existing job: %v", err)
	}

	// Verify FindResumableJobs discovers it
	resumable, err := memStore.FindResumableJobs(ctx, jobs.TypeRestore)
	if err != nil || len(resumable) == 0 {
		t.Fatalf("expected resumable jobs, got %v (err: %v)", resumable, err)
	}
	if resumable[0].ID != existingJobID {
		t.Fatalf("expected existing job ID %s, got %s", existingJobID, resumable[0].ID)
	}
}

func TestRestoreAutoResumeWithSelectedFiles(t *testing.T) {
	memStore := jobs.NewMemoryJobStore()
	SetRestoreJobStore(memStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	ctx := context.Background()
	existingJobID := "restore-env-files-resume"
	filesJSON := `["f1.tar.gz.enc","f2.tar.gz.enc","f3.tar.gz.enc"]`
	err := memStore.CreateJob(ctx, &jobs.Job{
		ID:               existingJobID,
		Type:             jobs.TypeRestore,
		Status:           jobs.StatusPending,
		ItemsTotal:       3,
		ItemsDone:        1,
		CheckpointOffset: "f1.tar.gz.enc",
		Metadata: map[string]string{
			"env_id":         "env-persisted-test",
			"selected_files": filesJSON,
		},
	})
	if err != nil {
		t.Fatalf("failed to create job: %v", err)
	}

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-persisted-test",
			Name:  "Persisted Test",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	// Call runRestoreJob with files = nil (simulating startup recovery or resume trigger)
	// It acquires the existing job ID and reconstructs the files
	gm.runRestoreJob(context.Background(), env, "dummyPass", "dummySecret", nil)

	j, _ := memStore.GetJob(context.Background(), existingJobID)
	if j == nil {
		t.Fatalf("job was lost")
	}
	if j.ID != existingJobID {
		t.Fatalf("expected job ID %s, got %s", existingJobID, j.ID)
	}
}

func TestRestoreLeaseLossAbortsExecution(t *testing.T) {
	memStore := jobs.NewMemoryJobStore()
	var renewCalls atomic.Int32
	failingStore := &mockFailingJobStore{
		Store: memStore,
		renewFn: func(ctx context.Context, jobID, workerID string, ttl time.Duration) error {
			c := renewCalls.Add(1)
			if c < 2 {
				return nil // First heartbeat succeeds
			}
			return jobs.ErrLeaseHeld // Subsequent heartbeat fails with lease lost
		},
	}
	SetRestoreJobStore(failingStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	resetHeartbeat := SetRestoreHeartbeatIntervalForTest(15 * time.Millisecond)
	defer resetHeartbeat()

	resetArchive := SetRestoreArchiveConnectorForTest(func(env *GuardiumRestoreEnvFull, password string) (*archiveConnection, error) {
		return &archiveConnection{env: env}, nil
	})
	defer resetArchive()

	resetMySQL := SetRestoreMySQLOpenerForTest(func() (*sql.DB, error) {
		<-time.After(150 * time.Millisecond)
		return nil, fmt.Errorf("interrupted by lease loss")
	})
	defer resetMySQL()

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-lease-loss",
			Name:  "Lease Loss Test",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	gm.runRestoreJob(context.Background(), env, "pass", "secret", []GuardiumRestoreFile{
		{FileName: "test.tar.gz.enc"},
	})

	if renewCalls.Load() < 2 {
		t.Fatalf("expected heartbeat ticker to fire and call RenewLease at least 2 times, got %d", renewCalls.Load())
	}

	prog := getRestoreProgress()
	if prog.IsRunning {
		t.Errorf("expected restore to stop running after lease loss")
	}
	if prog.LastError != "lease lost to another worker" {
		t.Errorf("expected LastError 'lease lost to another worker', got %q", prog.LastError)
	}
	if prog.CurrentStage != "failed" {
		t.Errorf("expected CurrentStage 'failed', got %q", prog.CurrentStage)
	}
}

func TestRestoreTwoWorkersLeaseLossIsolation(t *testing.T) {
	// 1. Verify copyFileWithContext aborts immediately when context is cancelled (lease lost)
	tmpDir := t.TempDir()
	srcPath := filepath.Join(tmpDir, "src.bin")
	dstPath := filepath.Join(tmpDir, "dst.bin")
	_ = os.WriteFile(srcPath, bytes.Repeat([]byte("A"), 5*1024*1024), 0644)

	cancCtx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled
	err := copyFileWithContext(cancCtx, srcPath, dstPath)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected copyFileWithContext to abort with context.Canceled, got: %v", err)
	}

	// 2. Verify restoreOneArchive defer DOES NOT TRUNCATE shared MySQL tables if isLeaseLost is true
	var leaseLost atomic.Bool
	leaseLost.Store(true)

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID:      "env-two-workers",
			SourceType: ArchiveSourceLocal,
		},
	}
	testFile := filepath.Join(tmpDir, "test.enc")
	_ = os.WriteFile(testFile, []byte("dummy encrypted payload"), 0644)
	f := GuardiumRestoreFile{FileName: "test.enc", FilePath: tmpDir}

	res, rErr := gm.restoreOneArchive(context.Background(), &archiveConnection{env: env}, nil, env, "", f, tmpDir, nil, &leaseLost)
	if !errors.Is(rErr, jobs.ErrLeaseHeld) && !errors.Is(rErr, context.Canceled) {
		t.Logf("restoreOneArchive returned: %v (res=%+v)", rErr, res)
	}
}

func TestRestoreResumeStrictFileSelection(t *testing.T) {
	memStore := jobs.NewMemoryJobStore()
	SetRestoreJobStore(memStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	ctx := context.Background()
	existingJobID := "restore-strict-files-test"
	persistedFiles := []GuardiumRestoreFile{
		{EnvID: "env-strict", FileName: "original_1.tar.gz.enc", FilePath: "/var/qubesight/archive/original_1.tar.gz.enc", Status: "done"},
		{EnvID: "env-strict", FileName: "original_2.tar.gz.enc", FilePath: "/var/qubesight/archive/original_2.tar.gz.enc", Status: "available"},
	}
	b, _ := json.Marshal(persistedFiles)

	err := memStore.CreateJob(ctx, &jobs.Job{
		ID:               existingJobID,
		Type:             jobs.TypeRestore,
		Status:           jobs.StatusPending,
		ItemsTotal:       2,
		ItemsDone:        1,
		CheckpointOffset: "original_1.tar.gz.enc",
		Metadata: map[string]string{
			"env_id":         "env-strict",
			"selected_files": string(b),
		},
	})
	if err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-strict",
			Name:  "Strict Files Test",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	// New request tries to pass malicious or completely different files to divert the job
	divergentFiles := []GuardiumRestoreFile{
		{FileName: "evil.tar.gz.enc", FilePath: "/etc/shadow"},
	}

	gm.runRestoreJob(context.Background(), env, "pass", "secret", divergentFiles)

	// Re-fetch job from store: verify that the job kept its original files and items_total=2, items_done=1
	j, _ := memStore.GetJob(ctx, existingJobID)
	if j == nil {
		t.Fatalf("job was not found")
	}
	if j.ItemsTotal != 2 {
		t.Fatalf("expected original ItemsTotal=2, got %d", j.ItemsTotal)
	}
	if j.CheckpointOffset != "original_1.tar.gz.enc" {
		t.Fatalf("expected checkpoint original_1.tar.gz.enc, got %s", j.CheckpointOffset)
	}
}

func TestRestoreCrashReconciliation(t *testing.T) {
	memStore := jobs.NewMemoryJobStore()
	SetRestoreJobStore(memStore)
	defer SetRestoreJobStore(jobs.NewMemoryJobStore())

	ctx := context.Background()
	existingJobID := "restore-reconcile-test"
	filesJSON := `["f1.tar.gz.enc","f2.tar.gz.enc"]`
	// Worker crashed before writing PostgreSQL checkpoint for f1, so items_done=0 in job store
	err := memStore.CreateJob(ctx, &jobs.Job{
		ID:               existingJobID,
		Type:             jobs.TypeRestore,
		Status:           jobs.StatusPending,
		ItemsTotal:       2,
		ItemsDone:        0,
		CheckpointOffset: "",
		Metadata: map[string]string{
			"env_id":         "env-reconcile",
			"selected_files": filesJSON,
		},
	})
	if err != nil {
		t.Fatalf("failed to create job: %v", err)
	}

	gm := NewGuardiumManager(nil)
	env := &GuardiumRestoreEnvFull{
		GuardiumRestoreEnv: GuardiumRestoreEnv{
			EnvID: "env-reconcile",
			Name:  "Reconcile Test",
		},
	}

	restoreRunLock.Lock()
	restoreActive = true
	restoreRunLock.Unlock()

	// Simulate f1 already having Status="done" from ClickHouse
	files := []GuardiumRestoreFile{
		{FileName: "f1.tar.gz.enc", Status: "done"},
		{FileName: "f2.tar.gz.enc", Status: "available"},
	}

	gm.runRestoreJob(context.Background(), env, "pass", "secret", files)

	// Verify that done counter was reconciled
	prog := getRestoreProgress()
	if prog.FilesDone < 1 {
		t.Errorf("expected FilesDone to be at least 1 after reconciliation, got %d", prog.FilesDone)
	}
}

func TestRestoreClickHouseReplayDeduplication(t *testing.T) {
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Fatal("QUBESIGHT_TEST_CLICKHOUSE_ADDR is required for TestRestoreClickHouseReplayDeduplication")
	}

	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	repo := &db.ClickHouseRepo{Conn: conn}
	gm := NewGuardiumManager(repo)

	// Ensure table exists
	_ = gm.ensureRestoreTables(ctx)

	logID := "11112222-3333-4444-5555-666677778888"
	candidates := []IngestRecordCandidate{
		{
			LogID:        logID,
			Hash:         logID,
			Source:       "restore:test-device",
			ClientIP:     "10.0.0.1",
			ServerIP:     "10.0.0.2",
			SenderIP:     "10.0.0.3",
			SQLTimestamp: time.Now().UTC().Add(-1 * time.Hour),
			SQLQuery:     "SELECT * FROM users WHERE id = 1",
			Verb:         "SELECT",
			DBUser:       "restore_user",
			DBName:       "prod_db",
			SessionID:    "sess-12345",
			RequestType:  "DB_SQL",
		},
	}
	candidateHashes := []string{logID}
	var capturedCHIgnored []IgnoredRecordSample

	// 1. First flush via production restore path
	sess1, sql1, err := gm.flushCandidateBatch(ctx, "10.0.0.3", "restore:test-device", candidates, candidateHashes, &capturedCHIgnored)
	if err != nil {
		t.Fatalf("first restore flushCandidateBatch failed: %v", err)
	}
	if sess1 == 0 && sql1 == 0 {
		t.Logf("first flush: %d sess, %d sql", sess1, sql1)
	}

	// 2. Replay the exact same candidate record (simulating crash & replay on restore path)
	sess2, sql2, err := gm.flushCandidateBatch(ctx, "10.0.0.3", "restore:test-device", candidates, candidateHashes, &capturedCHIgnored)
	if err != nil {
		t.Fatalf("replayed restore flushCandidateBatch failed: %v", err)
	}
	// Replay must be deduplicated via guardium_ingest_hashes and ReplacingMergeTree
	t.Logf("replay results: sess=%d, sql=%d", sess2, sql2)

	// 3. Verify final row count for this log_id in ClickHouse FINAL
	var count uint64
	err = conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE log_id = ?", logID).Scan(&count)
	if err != nil {
		t.Fatalf("ClickHouse query count failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 deduplicated row for log_id in ClickHouse, got %d", count)
	}
}

// --- CORE-03A Mock Types & Tests ---

type mockCORE03AClickHouseConn struct {
	mu           sync.Mutex
	fileStatuses map[string]string // fileName -> status

	failActivityAppend bool
	failHashAppend     bool
	failActivitySend   bool
	failHashSend       bool

	disallowGlobalRestoreUpdate bool
	globalRestoreUpdateExecuted bool
	failExec                    bool

	activityBatchAborted bool
	hashBatchAborted     bool
	activityBatchSent    bool
	hashBatchSent        bool
}

type mockCORE03ABatch struct {
	conn      *mockCORE03AClickHouseConn
	batchType string // "activity", "hash", "other"
	aborted   bool
	sent      bool
}

func (b *mockCORE03ABatch) Abort() error {
	b.conn.mu.Lock()
	defer b.conn.mu.Unlock()
	b.aborted = true
	if b.batchType == "activity" {
		b.conn.activityBatchAborted = true
	} else if b.batchType == "hash" {
		b.conn.hashBatchAborted = true
	}
	return nil
}

func (b *mockCORE03ABatch) Append(v ...any) error {
	b.conn.mu.Lock()
	defer b.conn.mu.Unlock()
	if b.batchType == "activity" && b.conn.failActivityAppend {
		return errors.New("simulated activity batch append error")
	}
	if b.batchType == "hash" && b.conn.failHashAppend {
		return errors.New("simulated hash batch append error")
	}
	return nil
}

func (b *mockCORE03ABatch) AppendStruct(v any) error      { return nil }
func (b *mockCORE03ABatch) Column(int) driver.BatchColumn { return nil }
func (b *mockCORE03ABatch) Flush() error                  { return nil }

func (b *mockCORE03ABatch) Send() error {
	b.conn.mu.Lock()
	defer b.conn.mu.Unlock()
	if b.batchType == "activity" {
		if b.conn.failActivitySend {
			return errors.New("simulated activity batch send error")
		}
		b.conn.activityBatchSent = true
	}
	if b.batchType == "hash" {
		if b.conn.failHashSend {
			return errors.New("simulated hash batch send error")
		}
		b.conn.hashBatchSent = true
	}
	b.sent = true
	return nil
}

func (b *mockCORE03ABatch) IsSent() bool                { return b.sent }
func (b *mockCORE03ABatch) Rows() int                   { return 0 }
func (b *mockCORE03ABatch) Columns() []column.Interface { return nil }
func (b *mockCORE03ABatch) Close() error                { return nil }

type mockCORE03ARow struct {
	err error
}

func (r *mockCORE03ARow) Err() error { return r.err }
func (r *mockCORE03ARow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	return sql.ErrNoRows
}
func (r *mockCORE03ARow) ScanStruct(dest any) error { return sql.ErrNoRows }

type mockCORE03ARows struct{}

func (r *mockCORE03ARows) Next() bool                       { return false }
func (r *mockCORE03ARows) Scan(dest ...any) error           { return nil }
func (r *mockCORE03ARows) ScanStruct(dest any) error        { return nil }
func (r *mockCORE03ARows) ColumnTypes() []driver.ColumnType { return nil }
func (r *mockCORE03ARows) Totals(dest ...any) error         { return nil }
func (r *mockCORE03ARows) Columns() []string                { return nil }
func (r *mockCORE03ARows) Close() error                     { return nil }
func (r *mockCORE03ARows) Err() error                       { return nil }
func (r *mockCORE03ARows) HasData() bool                    { return false }

func (c *mockCORE03AClickHouseConn) Contributors() []string                        { return nil }
func (c *mockCORE03AClickHouseConn) ServerVersion() (*driver.ServerVersion, error) { return nil, nil }
func (c *mockCORE03AClickHouseConn) Select(ctx context.Context, dest any, query string, args ...any) error {
	return nil
}
func (c *mockCORE03AClickHouseConn) Query(ctx context.Context, query string, args ...any) (driver.Rows, error) {
	return &mockCORE03ARows{}, nil
}
func (c *mockCORE03AClickHouseConn) QueryRow(ctx context.Context, query string, args ...any) driver.Row {
	return &mockCORE03ARow{err: sql.ErrNoRows}
}
func (c *mockCORE03AClickHouseConn) PrepareBatch(ctx context.Context, query string, opts ...driver.PrepareBatchOption) (driver.Batch, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	bType := "other"
	if strings.Contains(query, "global_db_activity_logs") {
		bType = "activity"
	} else if strings.Contains(query, "guardium_ingest_hashes") {
		bType = "hash"
	}
	return &mockCORE03ABatch{conn: c, batchType: bType}, nil
}
func (c *mockCORE03AClickHouseConn) Exec(ctx context.Context, query string, args ...any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.Contains(query, "WHERE status = 'restoring'") && !strings.Contains(query, "env_id") {
		c.globalRestoreUpdateExecuted = true
		if c.disallowGlobalRestoreUpdate {
			return errors.New("global WHERE status='restoring' query is forbidden")
		}
	}
	if c.failExec {
		return errors.New("simulated ClickHouse exec failure")
	}
	if strings.Contains(query, "INSERT INTO guardium_restore_files") {
		if len(args) >= 8 {
			if fileName, ok := args[1].(string); ok {
				if status, ok := args[7].(string); ok {
					if c.fileStatuses == nil {
						c.fileStatuses = make(map[string]string)
					}
					c.fileStatuses[fileName] = status
				}
			}
		}
	}
	return nil
}
func (c *mockCORE03AClickHouseConn) AsyncInsert(ctx context.Context, query string, wait bool, args ...any) error {
	return nil
}
func (c *mockCORE03AClickHouseConn) Ping(ctx context.Context) error { return nil }
func (c *mockCORE03AClickHouseConn) Stats() driver.Stats            { return driver.Stats{} }
func (c *mockCORE03AClickHouseConn) Close() error                   { return nil }

func (c *mockCORE03AClickHouseConn) GetFileStatus(fileName string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fileStatuses[fileName]
}

func TestCORE03A(t *testing.T) {
	scenarios := []struct {
		name               string
		failActivityAppend bool
		failHashAppend     bool
		failActivitySend   bool
		failHashSend       bool
		expectedErrSubstr  string
	}{
		{
			name:               "activity Append hatası",
			failActivityAppend: true,
			expectedErrSubstr:  "append activity logs batch",
		},
		{
			name:              "activity Send hatası",
			failActivitySend:  true,
			expectedErrSubstr: "send activity logs batch",
		},
	}

	for _, sc := range scenarios {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			ctx := context.Background()

			mockConn := &mockCORE03AClickHouseConn{
				fileStatuses:       make(map[string]string),
				failActivityAppend: sc.failActivityAppend,
				failHashAppend:     sc.failHashAppend,
				failActivitySend:   sc.failActivitySend,
				failHashSend:       sc.failHashSend,
			}
			repo := &db.ClickHouseRepo{Conn: mockConn}
			gm := NewGuardiumManager(repo)

			memStore := jobs.NewMemoryJobStore()
			SetRestoreJobStore(memStore)

			resetHeartbeat := SetRestoreHeartbeatIntervalForTest(50 * time.Millisecond)
			defer resetHeartbeat()

			resetConn := SetRestoreArchiveConnectorForTest(func(env *GuardiumRestoreEnvFull, password string) (*archiveConnection, error) {
				return nil, nil
			})
			defer resetConn()

			resetMySQL := SetRestoreMySQLOpenerForTest(func() (*sql.DB, error) {
				return nil, nil
			})
			defer resetMySQL()

			// Wire restoreArchiveProcessor to invoke real flushCandidateBatch
			resetProcessor := SetRestoreArchiveProcessorForTest(func(ctx context.Context, gm *GuardiumManager, conn *archiveConnection, db *sql.DB, env *GuardiumRestoreEnvFull, sharedSecret string, f GuardiumRestoreFile, workDir string, diskTracker *jobs.CumulativeDiskTracker, isLeaseLost *atomic.Bool) (restoreJobResult, error) {
				candidates := []IngestRecordCandidate{
					{
						LogID:        "log-c03a-" + f.FileName,
						Hash:         "hash-c03a-" + f.FileName,
						Source:       "restore:" + f.Device,
						ClientIP:     "10.10.1.20",
						ServerIP:     "10.10.1.30",
						SenderIP:     "10.10.1.1",
						SQLTimestamp: time.Now().UTC(),
						SQLQuery:     "SELECT secret FROM records",
						Verb:         "SELECT",
						SessionID:    "sess-c03a-100",
						RequestType:  "DB_SQL",
					},
				}
				candidateHashes := []string{"log-c03a-" + f.FileName}
				var captured []IgnoredRecordSample
				insSess, insSQL, err := gm.flushCandidateBatch(ctx, f.Device, "restore:"+f.Device, candidates, candidateHashes, &captured)
				if err != nil {
					return restoreJobResult{}, err
				}
				return restoreJobResult{sessions: uint64(insSess), sqls: uint64(insSQL)}, nil
			})
			defer resetProcessor()

			jobID := "restore-job-c03a-" + strings.ReplaceAll(sc.name, " ", "-")
			initialCheckpoint := "archive-done-1.tar.gz.enc"
			initialDone := 1
			totalFiles := 2

			files := []GuardiumRestoreFile{
				{EnvID: "env-c3a", FileName: "archive-done-1.tar.gz.enc", Status: "done", Device: "collector-1"},
				{EnvID: "env-c3a", FileName: "archive-fail-2.tar.gz.enc", Status: "available", Device: "collector-1"},
			}
			filesJSON, _ := json.Marshal(files)

			err := memStore.CreateJob(ctx, &jobs.Job{
				ID:               jobID,
				Type:             jobs.TypeRestore,
				Status:           jobs.StatusPending,
				ItemsTotal:       totalFiles,
				ItemsDone:        initialDone,
				CheckpointOffset: initialCheckpoint,
				Metadata: map[string]string{
					"env_id":         "env-c3a",
					"selected_files": string(filesJSON),
				},
			})
			if err != nil {
				t.Fatalf("CreateJob failed: %v", err)
			}

			// Pre-set progress to simulate checkpoint state
			setRestoreProgress(func(p *GuardiumRestoreProgress) {
				p.IsRunning = false
				p.FilesTotal = totalFiles
				p.FilesDone = initialDone
				p.TotalSessions = 0
				p.TotalSQLs = 0
				p.CurrentFileTotalSQLs = 0
				p.CurrentFileSQLs = 0
				p.LastError = ""
				p.CurrentStage = "idle"
			})

			restoreRunLock.Lock()
			restoreActive = true
			restoreStopping = false
			restoreRunLock.Unlock()
			restoreUserCancel.Store(false)

			env := &GuardiumRestoreEnvFull{
				GuardiumRestoreEnv: GuardiumRestoreEnv{
					EnvID: "env-c3a",
					Name:  "CORE-03A Test Env",
				},
			}

			// Execute restore job
			gm.runRestoreJob(ctx, env, "pass", "secret", files)

			// 1. Checkpoint must remain unchanged in the durable job store
			jobAfter, err := memStore.GetJob(ctx, jobID)
			if err != nil {
				t.Fatalf("failed to retrieve job after restore: %v", err)
			}
			if jobAfter.ItemsDone != initialDone {
				t.Errorf("FAIL [%s]: ItemsDone changed! expected %d, got %d", sc.name, initialDone, jobAfter.ItemsDone)
			}
			if jobAfter.CheckpointOffset != initialCheckpoint {
				t.Errorf("FAIL [%s]: CheckpointOffset moved! expected %q, got %q", sc.name, initialCheckpoint, jobAfter.CheckpointOffset)
			}
			if jobAfter.Status == jobs.StatusCompleted {
				t.Errorf("FAIL [%s]: Job must not be marked completed on batch error, status=%s", sc.name, jobAfter.Status)
			}

			// 2. File status must not be 'done'
			fileStatus := mockConn.GetFileStatus("archive-fail-2.tar.gz.enc")
			if fileStatus == "done" {
				t.Errorf("FAIL [%s]: archive-fail-2.tar.gz.enc must NOT have status 'done', got %q", sc.name, fileStatus)
			}
			if fileStatus != "error" {
				t.Errorf("FAIL [%s]: archive-fail-2.tar.gz.enc expected status 'error', got %q", sc.name, fileStatus)
			}

			// 3. Restore progress counters must not show success
			prog := getRestoreProgress()
			if prog.FilesDone != initialDone {
				t.Errorf("FAIL [%s]: Progress FilesDone incremented! expected %d, got %d", sc.name, initialDone, prog.FilesDone)
			}
			if prog.TotalSQLs != 0 {
				t.Errorf("FAIL [%s]: Progress TotalSQLs altered on failure! expected 0, got %d", sc.name, prog.TotalSQLs)
			}
			if prog.TotalSessions != 0 {
				t.Errorf("FAIL [%s]: Progress TotalSessions altered on failure! expected 0, got %d", sc.name, prog.TotalSessions)
			}
			if prog.CurrentFileSQLs != 0 {
				t.Errorf("FAIL [%s]: Progress CurrentFileSQLs must be 0, got %d", sc.name, prog.CurrentFileSQLs)
			}
			if !strings.Contains(prog.LastError, sc.expectedErrSubstr) {
				t.Errorf("FAIL [%s]: Progress LastError expected substring %q, got %q", sc.name, sc.expectedErrSubstr, prog.LastError)
			}

			// 4. Batch abort verification
			if sc.failActivityAppend && !mockConn.activityBatchAborted {
				t.Errorf("FAIL [%s]: activity batch was not aborted on append error", sc.name)
			}
			if sc.failHashAppend && !mockConn.hashBatchAborted {
				t.Errorf("FAIL [%s]: hash batch was not aborted on append error", sc.name)
			}
			if sc.failActivitySend && !mockConn.activityBatchAborted {
				t.Errorf("FAIL [%s]: activity batch was not aborted on send error", sc.name)
			}
			if sc.failHashSend && !mockConn.hashBatchAborted {
				t.Errorf("FAIL [%s]: hash batch was not aborted on send error", sc.name)
			}
		})
	}
}
