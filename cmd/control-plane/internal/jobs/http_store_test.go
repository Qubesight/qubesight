// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPJobStoreLifecycle(t *testing.T) {
	memStore := NewMemoryJobStore()
	handler := NewInternalJobHandler(memStore)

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

	clientStore := NewHTTPJobStore(server.URL, "test-internal-token")
	ctx := context.Background()

	// 1. CreateJob
	jobID := "test-job-lifecycle-1"
	job := &Job{
		ID:         jobID,
		Type:       TypeRestore,
		Status:     StatusPending,
		ItemsTotal: 5,
		Metadata: map[string]string{
			"env_id": "env-001",
		},
	}
	if err := clientStore.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	// 2. GetJob
	fetched, err := clientStore.GetJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetJob failed: %v", err)
	}
	if fetched.ID != jobID || fetched.ItemsTotal != 5 || fetched.Metadata["env_id"] != "env-001" {
		t.Fatalf("GetJob returned unexpected job: %+v", fetched)
	}

	// 3. FindResumableJobs
	resumable, err := clientStore.FindResumableJobs(ctx, TypeRestore)
	if err != nil {
		t.Fatalf("FindResumableJobs failed: %v", err)
	}
	if len(resumable) != 1 || resumable[0].ID != jobID {
		t.Fatalf("expected 1 resumable job %s, got %+v", jobID, resumable)
	}

	// 4. AcquireLease
	workerA := "worker-instance-a"
	leased, err := clientStore.AcquireLease(ctx, jobID, workerA, 2*time.Second)
	if err != nil {
		t.Fatalf("AcquireLease failed: %v", err)
	}
	if leased.OwnerID != workerA || leased.Status != StatusRunning {
		t.Fatalf("unexpected lease state: %+v", leased)
	}

	// 5. Another worker attempts to acquire lease -> ErrLeaseHeld
	workerB := "worker-instance-b"
	_, err = clientStore.AcquireLease(ctx, jobID, workerB, 2*time.Second)
	if err != ErrLeaseHeld {
		t.Fatalf("expected ErrLeaseHeld for concurrent worker, got: %v", err)
	}

	// 6. RenewLease from workerA
	if err := clientStore.RenewLease(ctx, jobID, workerA, 5*time.Second); err != nil {
		t.Fatalf("RenewLease failed: %v", err)
	}

	// 7. RenewLease from workerB -> ErrLeaseHeld
	if err := clientStore.RenewLease(ctx, jobID, workerB, 5*time.Second); err != ErrLeaseHeld {
		t.Fatalf("expected ErrLeaseHeld for wrong worker lease renew, got: %v", err)
	}

	// 8. UpdateProgress
	if err := clientStore.UpdateProgress(ctx, jobID, workerA, "restoring", "file1.tar.gz", 1, 5, 100, "file1.tar.gz"); err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}
	pJob, _ := clientStore.GetJob(ctx, jobID)
	if pJob.ItemsDone != 1 || pJob.CurrentItem != "file1.tar.gz" {
		t.Fatalf("progress not updated properly: %+v", pJob)
	}

	// 9. CompleteJob
	if err := clientStore.CompleteJob(ctx, jobID, workerA); err != nil {
		t.Fatalf("CompleteJob failed: %v", err)
	}
	cJob, _ := clientStore.GetJob(ctx, jobID)
	if cJob.Status != StatusCompleted {
		t.Fatalf("expected StatusCompleted, got: %s", cJob.Status)
	}

	// 10. Operations on completed job fail with ErrJobFinished
	if err := clientStore.RenewLease(ctx, jobID, workerA, 5*time.Second); err != ErrJobFinished {
		t.Fatalf("expected ErrJobFinished on completed job renew, got: %v", err)
	}
	if err := clientStore.UpdateProgress(ctx, jobID, workerA, "restoring", "file2", 2, 5, 200, "file2"); err != ErrJobFinished {
		t.Fatalf("expected ErrJobFinished on completed job update, got: %v", err)
	}
}

func TestHTTPJobStoreServerDown(t *testing.T) {
	// Connect to closed server to verify clean failure without panic
	clientStore := NewHTTPJobStore("http://127.0.0.1:59999", "token")
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	err := clientStore.CreateJob(ctx, &Job{ID: "fail-job", Type: TypeRestore})
	if err == nil {
		t.Fatalf("expected error when server is unreachable, got nil")
	}
}

func TestHTTPJobStore_TTLValidation(t *testing.T) {
	memStore := NewMemoryJobStore()
	handler := NewInternalJobHandler(memStore)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/internal/jobs", handler.HandleJobs)
	mux.HandleFunc("/api/v1/internal/jobs/lease/acquire", handler.HandleLeaseAcquire)
	mux.HandleFunc("/api/v1/internal/jobs/lease/renew", handler.HandleLeaseRenew)

	server := httptest.NewServer(mux)
	defer server.Close()

	clientStore := NewHTTPJobStore(server.URL, "test-internal-token")
	ctx := context.Background()

	jobID := "job-ttl-http"
	_ = clientStore.CreateJob(ctx, &Job{ID: jobID, Type: TypeRestore})

	// Client-side validation
	if _, err := clientStore.AcquireLease(ctx, jobID, "w1", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL on client AcquireLease(0), got: %v", err)
	}
	if _, err := clientStore.AcquireLease(ctx, jobID, "w1", -10*time.Second); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL on client AcquireLease(-10s), got: %v", err)
	}
	if err := clientStore.RenewLease(ctx, jobID, "w1", 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL on client RenewLease(0), got: %v", err)
	}
	if err := clientStore.RenewLease(ctx, jobID, "w1", -5*time.Second); !errors.Is(err, ErrInvalidTTL) {
		t.Fatalf("expected ErrInvalidTTL on client RenewLease(-5s), got: %v", err)
	}

	// Server-side HTTP endpoint validation: acquire with 0, negative, or overflow TTLSeconds (e.g. 18446744074)
	for _, ttlVal := range []int64{0, -1, -30, 18446744074, 9223372036854775807} {
		body := fmt.Sprintf(`{"job_id":"%s","worker_id":"w1","ttl_seconds":%d}`, jobID, ttlVal)
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/v1/internal/jobs/lease/acquire", strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 Bad Request for ttl_seconds=%d, got %d", ttlVal, resp.StatusCode)
		}
		resp.Body.Close()
	}

	// Server-side HTTP endpoint validation: renew with 0, negative, or overflow TTLSeconds (e.g. 18446744074)
	for _, ttlVal := range []int64{0, -1, -30, 18446744074, 9223372036854775807} {
		body := fmt.Sprintf(`{"job_id":"%s","worker_id":"w1","ttl_seconds":%d}`, jobID, ttlVal)
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/api/v1/internal/jobs/lease/renew", strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 Bad Request for renew ttl_seconds=%d, got %d", ttlVal, resp.StatusCode)
		}
		resp.Body.Close()
	}
}
