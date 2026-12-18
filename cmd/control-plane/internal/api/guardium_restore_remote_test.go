// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/jobs"
)

// remoteJobStore builds a memory store containing a restore job that is running with another worker's (the other node in cluster mode) lease.
func remoteJobStore(t *testing.T) (*jobs.MemoryJobStore, string) {
	t.Helper()
	old := restoreJobStore
	t.Cleanup(func() { restoreJobStore = old })
	st := jobs.NewMemoryJobStore()
	ctx := context.Background()
	job := &jobs.Job{ID: "restore-remote-1", Type: jobs.TypeRestore, Metadata: map[string]string{"env_id": "env-x"}}
	if err := st.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AcquireLease(ctx, job.ID, "restore-worker-node2", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateProgress(ctx, job.ID, "restore-worker-node2", "restored", "a.tar.gz.enc", 1250, 1362, 5231, "a.tar.gz.enc"); err != nil {
		t.Fatal(err)
	}
	restoreJobStore = st
	return st, job.ID
}

func TestRestoreProgressShowsJobRunningOnAnotherWorker(t *testing.T) {
	remoteJobStore(t)
	rec := httptest.NewRecorder()
	(&GuardiumManager{}).RestoreProgressHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/restore/progress", nil))
	var p GuardiumRestoreProgress
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if !p.IsRunning || !p.Remote || p.EnvID != "env-x" || p.FilesDone != 1250 || p.FilesTotal != 1362 || p.EventsProcessed != 5231 {
		t.Fatalf("başka worker'daki iş görünmeli: %+v", p)
	}
}

func TestRestoreStopCancelsJobOnAnotherWorker(t *testing.T) {
	st, id := remoteJobStore(t)
	rec := httptest.NewRecorder()
	(&GuardiumManager{}).RestoreStopHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/stop", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"remote":true`) {
		t.Fatalf("kod %d gövde %s", rec.Code, rec.Body)
	}
	j, _ := st.GetJob(context.Background(), id)
	if j.Status != jobs.StatusCancelled {
		t.Fatalf("iş iptal edilmeliydi: %s", j.Status)
	}
	// The owner worker cannot renew its lease at the next heartbeat and stops.
	if err := st.RenewLease(context.Background(), id, "restore-worker-node2", time.Minute); err == nil {
		t.Fatal("iptal edilen işin kirası yenilenmemeli")
	}
}

func TestRestoreStartRefusedWhileJobRunsOnAnotherWorker(t *testing.T) {
	remoteJobStore(t)
	rec := httptest.NewRecorder()
	(&GuardiumManager{}).RestoreStartHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", strings.NewReader(`{"env_id":"env-x"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("kod %d, 409 bekleniyordu: %s", rec.Code, rec.Body)
	}
}

// This worker's own job is not counted as "another worker".
func TestRemoteRestoreJobIgnoresOwnJob(t *testing.T) {
	st, id := remoteJobStore(t)
	ctx := context.Background()
	_ = st.CancelJob(ctx, id)
	own := &jobs.Job{ID: "restore-own", Type: jobs.TypeRestore}
	_ = st.CreateJob(ctx, own)
	if _, err := st.AcquireLease(ctx, own.ID, getRestoreWorkerID(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if j := remoteRestoreJob(ctx); j != nil {
		t.Fatalf("kendi işi uzak sayıldı: %+v", j)
	}
}
