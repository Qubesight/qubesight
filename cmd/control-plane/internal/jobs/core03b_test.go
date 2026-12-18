// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockCore03bDriver implements database/sql/driver to test PostgresJobStore error branches.
type mockCore03bDriver struct {
	mu             sync.Mutex
	failCount      bool
	countResult    int
	txCommitted    bool
	txRolledBack   bool
	updateExecuted bool
}

var (
	core03bDriverOnce sync.Once
	globalMockDriver  = &mockCore03bDriver{}
)

func (d *mockCore03bDriver) Open(name string) (driver.Conn, error) {
	return &mockCore03bConn{d: d}, nil
}

type mockCore03bConn struct {
	d *mockCore03bDriver
}

func (c *mockCore03bConn) Prepare(query string) (driver.Stmt, error) {
	return &mockCore03bStmt{c: c, query: query}, nil
}

func (c *mockCore03bConn) Close() error {
	return nil
}

func (c *mockCore03bConn) Begin() (driver.Tx, error) {
	return &mockCore03bTx{d: c.d}, nil
}

type mockCore03bTx struct {
	d *mockCore03bDriver
}

func (tx *mockCore03bTx) Commit() error {
	tx.d.mu.Lock()
	tx.d.txCommitted = true
	tx.d.mu.Unlock()
	return nil
}

func (tx *mockCore03bTx) Rollback() error {
	tx.d.mu.Lock()
	tx.d.txRolledBack = true
	tx.d.mu.Unlock()
	return nil
}

type mockCore03bStmt struct {
	c     *mockCore03bConn
	query string
}

func (s *mockCore03bStmt) Close() error  { return nil }
func (s *mockCore03bStmt) NumInput() int { return -1 }

func (s *mockCore03bStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.c.d.mu.Lock()
	defer s.c.d.mu.Unlock()
	if strings.Contains(s.query, "UPDATE background_jobs") {
		s.c.d.updateExecuted = true
	}
	return driver.RowsAffected(1), nil
}

func (s *mockCore03bStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.c.d.mu.Lock()
	defer s.c.d.mu.Unlock()

	// 1. FOR UPDATE query (Get job)
	if strings.Contains(s.query, "FOR UPDATE") {
		cols := []string{
			"id", "type", "owner_id", "status", "stage", "current_item",
			"items_done", "items_total", "events_processed", "checkpoint",
			"lease_expires_at", "error_message", "metadata", "created_at", "updated_at",
		}
		now := time.Now().UTC()
		row := []driver.Value{
			"job-restore-test-1",
			TypeRestore,
			"",
			string(StatusPending),
			"stage-1",
			"file1.tar.gz",
			int64(0),
			int64(10),
			int64(0),
			"",
			now,
			"",
			`{"env_id":"env-1"}`,
			now,
			now,
		}
		return &mockCore03bRows{cols: cols, rows: [][]driver.Value{row}}, nil
	}

	// 2. Count active restore jobs
	if strings.Contains(s.query, "SELECT count(*)") {
		if s.c.d.failCount {
			return nil, errors.New("simulated metadata outage: relation lock timeout on count query")
		}
		return &mockCore03bRows{
			cols: []string{"count"},
			rows: [][]driver.Value{{int64(s.c.d.countResult)}},
		}, nil
	}

	return &mockCore03bRows{cols: []string{"dummy"}, rows: [][]driver.Value{}}, nil
}

type mockCore03bRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *mockCore03bRows) Columns() []string { return r.cols }
func (r *mockCore03bRows) Close() error      { return nil }
func (r *mockCore03bRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	for i, v := range r.rows[r.idx] {
		dest[i] = v
	}
	r.idx++
	return nil
}

func initMockDriver() {
	core03bDriverOnce.Do(func() {
		sql.Register("mock_core03b_pg", globalMockDriver)
	})
}

// failingOutageStore simulates a metadata store during an outage, optionally leaking raw DSNs.
type failingOutageStore struct {
	Store
	outageErr error
}

func (s *failingOutageStore) CreateJob(ctx context.Context, job *Job) error {
	return s.outageErr
}

func (s *failingOutageStore) GetJob(ctx context.Context, id string) (*Job, error) {
	return nil, s.outageErr
}

func (s *failingOutageStore) AcquireLease(ctx context.Context, jobID, workerID string, ttl time.Duration) (*Job, error) {
	return nil, s.outageErr
}

func (s *failingOutageStore) FindResumableJobs(ctx context.Context, jobType string) ([]*Job, error) {
	return nil, s.outageErr
}

// TestCORE03B_JobAPI_401 verifies that unauthenticated or invalid token requests are rejected with 401.
func TestCORE03B_JobAPI_401(t *testing.T) {
	store := NewMemoryJobStore()
	token := "correct-internal-secret-token-12345"
	handler := NewInternalJobHandlerWithToken(store, token)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/internal/jobs", handler.Wrap(handler.HandleJobs))
	mux.HandleFunc("/api/v1/internal/jobs/resumable", handler.Wrap(handler.HandleResumable))
	mux.HandleFunc("/api/v1/internal/jobs/lease/acquire", handler.Wrap(handler.HandleLeaseAcquire))

	server := httptest.NewServer(mux)
	defer server.Close()

	cases := []struct {
		name       string
		path       string
		method     string
		headers    map[string]string
		expectCode int
	}{
		{
			name:       "no token GET /jobs",
			path:       "/api/v1/internal/jobs?id=job-1",
			method:     http.MethodGet,
			headers:    nil,
			expectCode: http.StatusUnauthorized,
		},
		{
			name:       "invalid X-Internal-Token GET /jobs",
			path:       "/api/v1/internal/jobs?id=job-1",
			method:     http.MethodGet,
			headers:    map[string]string{"X-Internal-Token": "bad-token"},
			expectCode: http.StatusUnauthorized,
		},
		{
			name:       "invalid Bearer token GET /resumable",
			path:       "/api/v1/internal/jobs/resumable",
			method:     http.MethodGet,
			headers:    map[string]string{"Authorization": "Bearer wrong-token-xyz"},
			expectCode: http.StatusUnauthorized,
		},
		{
			name:       "no token POST /lease/acquire",
			path:       "/api/v1/internal/jobs/lease/acquire",
			method:     http.MethodPost,
			headers:    nil,
			expectCode: http.StatusUnauthorized,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, server.URL+tc.path, nil)
			if err != nil {
				t.Fatalf("NewRequest failed: %v", err)
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tc.expectCode {
				t.Errorf("expected status %d, got %d", tc.expectCode, resp.StatusCode)
			}
			bodyBytes, _ := io.ReadAll(resp.Body)
			if !strings.Contains(string(bodyBytes), "unauthorized") {
				t.Errorf("expected unauthorized message in body, got: %s", string(bodyBytes))
			}
		})
	}

	// Also verify via HTTPJobStore with invalid token
	badStore := NewHTTPJobStore(server.URL, "invalid-token-abc")
	err := badStore.CreateJob(context.Background(), &Job{ID: "test", Type: TypeRestore})
	if err == nil {
		t.Fatal("expected error with bad token, got nil")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("expected error to mention 401, got %v", err)
	}
}

// TestCORE03B_ValidServiceToken_200 verifies that requests with valid service token succeed (200 / 201).
func TestCORE03B_ValidServiceToken_200(t *testing.T) {
	store := NewMemoryJobStore()
	token := "trusted-worker-service-secret"
	handler := NewInternalJobHandlerWithToken(store, token)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/internal/jobs", handler.Wrap(handler.HandleJobs))
	mux.HandleFunc("/api/v1/internal/jobs/resumable", handler.Wrap(handler.HandleResumable))
	mux.HandleFunc("/api/v1/internal/jobs/lease/acquire", handler.Wrap(handler.HandleLeaseAcquire))
	mux.HandleFunc("/api/v1/internal/jobs/lease/renew", handler.Wrap(handler.HandleLeaseRenew))
	mux.HandleFunc("/api/v1/internal/jobs/progress", handler.Wrap(handler.HandleProgress))
	mux.HandleFunc("/api/v1/internal/jobs/complete", handler.Wrap(handler.HandleComplete))

	server := httptest.NewServer(mux)
	defer server.Close()

	ctx := context.Background()
	httpStore := NewHTTPJobStore(server.URL, token)

	// 1. CreateJob
	job := &Job{
		ID:         "job-valid-token-1",
		Type:       TypeRestore,
		Status:     StatusPending,
		ItemsTotal: 5,
		Metadata:   map[string]string{"env_id": "prod-1"},
	}
	if err := httpStore.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob with valid token failed: %v", err)
	}

	// 2. GetJob
	fetched, err := httpStore.GetJob(ctx, "job-valid-token-1")
	if err != nil {
		t.Fatalf("GetJob with valid token failed: %v", err)
	}
	if fetched.ID != "job-valid-token-1" || fetched.Status != StatusPending {
		t.Errorf("unexpected job state: %+v", fetched)
	}

	// 3. FindResumableJobs
	resumables, err := httpStore.FindResumableJobs(ctx, TypeRestore)
	if err != nil {
		t.Fatalf("FindResumableJobs with valid token failed: %v", err)
	}
	if len(resumables) == 0 {
		t.Errorf("expected at least 1 resumable job, got %d", len(resumables))
	}

	// 4. AcquireLease
	leased, err := httpStore.AcquireLease(ctx, "job-valid-token-1", "worker-beta", 30*time.Second)
	if err != nil {
		t.Fatalf("AcquireLease with valid token failed: %v", err)
	}
	if leased.OwnerID != "worker-beta" || leased.Status != StatusRunning {
		t.Errorf("expected leased job, got: %+v", leased)
	}

	// 5. UpdateProgress
	if err := httpStore.UpdateProgress(ctx, "job-valid-token-1", "worker-beta", "extracting", "file.tar", 1, 5, 100, "cp-1"); err != nil {
		t.Fatalf("UpdateProgress failed: %v", err)
	}

	// 6. RenewLease
	if err := httpStore.RenewLease(ctx, "job-valid-token-1", "worker-beta", 30*time.Second); err != nil {
		t.Fatalf("RenewLease failed: %v", err)
	}

	// 7. CompleteJob
	if err := httpStore.CompleteJob(ctx, "job-valid-token-1", "worker-beta"); err != nil {
		t.Fatalf("CompleteJob failed: %v", err)
	}
}

// TestCORE03B_MetadataOutage_FailClosed verifies fail-closed behavior on metadata outage and absence of credential leaks.
func TestCORE03B_MetadataOutage_FailClosed(t *testing.T) {
	secretDSN := "postgres://qubesight_user:UltraSecretPostgresPassword99@pg-cluster.internal:5432/qubesight_db?sslmode=require"
	simulatedErr := fmt.Errorf("connection to database failed: %s: connection refused", secretDSN)

	outageStore := &failingOutageStore{outageErr: simulatedErr}
	token := "service-secret-token"
	handler := NewInternalJobHandlerWithToken(outageStore, token)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/internal/jobs", handler.Wrap(handler.HandleJobs))
	mux.HandleFunc("/api/v1/internal/jobs/resumable", handler.Wrap(handler.HandleResumable))

	server := httptest.NewServer(mux)
	defer server.Close()

	// Direct API call
	req, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/internal/jobs?id=job-1", nil)
	if err != nil {
		t.Fatalf("NewRequest failed: %v", err)
	}
	req.Header.Set("X-Internal-Token", token)

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("expected HTTP 500 on metadata outage, got %d", resp.StatusCode)
	}

	bodyBytes, _ := io.ReadAll(resp.Body)
	bodyStr := string(bodyBytes)

	// CRITICAL INVARIANT: The raw secret password and DSN must NEVER leak in the HTTP response or logs!
	if strings.Contains(bodyStr, "UltraSecretPostgresPassword99") {
		t.Fatalf("SECURITY VIOLATION: raw database password leaked in HTTP response: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, "***") {
		t.Errorf("expected redacted '***' in error response, got: %s", bodyStr)
	}

	// Calling via HTTPJobStore
	clientStore := NewHTTPJobStore(server.URL, token)
	_, getErr := clientStore.GetJob(context.Background(), "job-1")
	if getErr == nil {
		t.Fatal("expected error from HTTPJobStore during outage, got nil")
	}
	if strings.Contains(getErr.Error(), "UltraSecretPostgresPassword99") {
		t.Fatalf("SECURITY VIOLATION: raw password leaked in client error: %v", getErr)
	}
	if strings.Contains(getErr.Error(), token) {
		t.Fatalf("SECURITY VIOLATION: raw service token leaked in client error: %v", getErr)
	}

	// PostgresJobStore with disconnected DB should fail cleanly
	disconnectedStore := NewPostgresJobStore(nil)
	if _, err := disconnectedStore.GetJob(context.Background(), "job-1"); err == nil {
		t.Errorf("expected error from nil DB PostgresJobStore, got nil")
	}
	if err := disconnectedStore.CreateJob(context.Background(), &Job{ID: "j"}); err == nil {
		t.Errorf("expected error from nil DB PostgresJobStore on CreateJob, got nil")
	}
}

// TestCORE03B_ActiveRestoreCountError_NoLease verifies that if querying active restore jobs errors out,
// AcquireLease fails closed, rolls back, and does NOT grant the lease.
func TestCORE03B_ActiveRestoreCountError_NoLease(t *testing.T) {
	initMockDriver()

	db, err := sql.Open("mock_core03b_pg", "mock_dsn")
	if err != nil {
		t.Fatalf("failed to open mock db: %v", err)
	}
	defer db.Close()

	store := NewPostgresJobStore(db)
	ctx := context.Background()

	// Scenario 1: COUNT query returns error -> MUST fail-closed, NO lease granted!
	globalMockDriver.mu.Lock()
	globalMockDriver.failCount = true
	globalMockDriver.countResult = 0
	globalMockDriver.txCommitted = false
	globalMockDriver.txRolledBack = false
	globalMockDriver.updateExecuted = false
	globalMockDriver.mu.Unlock()

	leasedJob, err := store.AcquireLease(ctx, "job-restore-test-1", "worker-gamma", 30*time.Second)
	if err == nil {
		t.Fatal("expected AcquireLease to fail when restore count query errors, got nil")
	}
	if leasedJob != nil {
		t.Fatalf("expected nil leasedJob on error, got %+v", leasedJob)
	}
	if !strings.Contains(err.Error(), "failed to count active restore jobs") {
		t.Errorf("expected 'failed to count active restore jobs' error, got: %v", err)
	}

	globalMockDriver.mu.Lock()
	rolledBack := globalMockDriver.txRolledBack
	updated := globalMockDriver.updateExecuted
	committed := globalMockDriver.txCommitted
	globalMockDriver.mu.Unlock()

	if !rolledBack {
		t.Errorf("expected transaction to be rolled back on count error")
	}
	if updated {
		t.Errorf("SECURITY/CORRECTNESS BUG: UPDATE background_jobs was executed despite count error!")
	}
	if committed {
		t.Errorf("expected transaction NOT to be committed")
	}

	// Scenario 2: COUNT query returns count > 0 -> ErrLeaseHeld, NO lease granted
	globalMockDriver.mu.Lock()
	globalMockDriver.failCount = false
	globalMockDriver.countResult = 1
	globalMockDriver.txCommitted = false
	globalMockDriver.txRolledBack = false
	globalMockDriver.updateExecuted = false
	globalMockDriver.mu.Unlock()

	leasedJob2, err2 := store.AcquireLease(ctx, "job-restore-test-1", "worker-gamma", 30*time.Second)
	if !errors.Is(err2, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld when active restore jobs > 0, got: %v", err2)
	}
	if leasedJob2 != nil {
		t.Fatalf("expected nil job on ErrLeaseHeld, got: %+v", leasedJob2)
	}

	// Scenario 3: COUNT query succeeds with count == 0 -> lease is granted
	globalMockDriver.mu.Lock()
	globalMockDriver.failCount = false
	globalMockDriver.countResult = 0
	globalMockDriver.txCommitted = false
	globalMockDriver.txRolledBack = false
	globalMockDriver.updateExecuted = false
	globalMockDriver.mu.Unlock()

	leasedJob3, err3 := store.AcquireLease(ctx, "job-restore-test-1", "worker-gamma", 30*time.Second)
	if err3 != nil {
		t.Fatalf("expected lease grant when count == 0, got err: %v", err3)
	}
	if leasedJob3 == nil || leasedJob3.OwnerID != "worker-gamma" {
		t.Fatalf("expected leased job with owner worker-gamma, got: %+v", leasedJob3)
	}

	globalMockDriver.mu.Lock()
	wasUpdated := globalMockDriver.updateExecuted
	wasCommitted := globalMockDriver.txCommitted
	globalMockDriver.mu.Unlock()

	if !wasUpdated || !wasCommitted {
		t.Errorf("expected UPDATE and COMMIT on successful lease acquisition")
	}
}

// TestCORE03B_TTLValidation verifies that zero or negative TTL durations are strictly
// rejected at all layers: MemoryJobStore, PostgresJobStore, HTTPJobStore client, and HTTP API endpoints.
func TestCORE03B_TTLValidation(t *testing.T) {
	ctx := context.Background()

	// 1. MemoryJobStore validation
	memStore := NewMemoryJobStore()
	testJob := &Job{
		ID:        "job-ttl-val-1",
		Type:      TypeRestore,
		Status:    StatusPending,
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := memStore.CreateJob(ctx, testJob); err != nil {
		t.Fatalf("CreateJob failed: %v", err)
	}

	for _, badTTL := range []time.Duration{0, -1 * time.Second, -10 * time.Minute} {
		if _, err := memStore.AcquireLease(ctx, "job-ttl-val-1", "worker-1", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("MemoryJobStore.AcquireLease(%v): expected ErrInvalidTTL, got: %v", badTTL, err)
		}
		if err := memStore.RenewLease(ctx, "job-ttl-val-1", "worker-1", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("MemoryJobStore.RenewLease(%v): expected ErrInvalidTTL, got: %v", badTTL, err)
		}
	}

	// 2. PostgresJobStore validation (nil DB or mock DB)
	pgStore := NewPostgresJobStore(nil)
	for _, badTTL := range []time.Duration{0, -1 * time.Second, -5 * time.Second} {
		if _, err := pgStore.AcquireLease(ctx, "job-ttl-val-1", "worker-1", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("PostgresJobStore.AcquireLease(%v): expected ErrInvalidTTL, got: %v", badTTL, err)
		}
		if err := pgStore.RenewLease(ctx, "job-ttl-val-1", "worker-1", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("PostgresJobStore.RenewLease(%v): expected ErrInvalidTTL, got: %v", badTTL, err)
		}
	}

	// 3. HTTPJobStore client-side pre-validation (including sub-second TTLs that floor to 0 seconds)
	httpClientStore := NewHTTPJobStore("http://127.0.0.1:9999", "dummy-token")
	for _, badTTL := range []time.Duration{0, -1 * time.Second, -10 * time.Second, 500 * time.Millisecond} {
		if _, err := httpClientStore.AcquireLease(ctx, "job-ttl-val-1", "worker-1", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("HTTPJobStore.AcquireLease(%v): expected ErrInvalidTTL, got: %v", badTTL, err)
		}
		if err := httpClientStore.RenewLease(ctx, "job-ttl-val-1", "worker-1", badTTL); !errors.Is(err, ErrInvalidTTL) {
			t.Errorf("HTTPJobStore.RenewLease(%v): expected ErrInvalidTTL, got: %v", badTTL, err)
		}
	}

	// 4. Server-side HTTP endpoint validation
	handler := NewInternalJobHandlerWithToken(memStore, "valid-token")
	ts := httptest.NewServer(handler.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/internal/jobs/lease/acquire":
			handler.HandleLeaseAcquire(w, r)
		case "/api/v1/internal/jobs/lease/renew":
			handler.HandleLeaseRenew(w, r)
		default:
			http.NotFound(w, r)
		}
	})))
	defer ts.Close()

	// Acquire endpoint with bad TTL values
	for _, badPayload := range []string{
		`{"job_id":"job-ttl-val-1","worker_id":"worker-1","ttl_seconds":0}`,
		`{"job_id":"job-ttl-val-1","worker_id":"worker-1","ttl_seconds":-1}`,
		`{"job_id":"job-ttl-val-1","worker_id":"worker-1","ttl_seconds":-60}`,
		`{"job_id":"job-ttl-val-1","worker_id":"worker-1"}`, // missing ttl_seconds -> defaults to 0
	} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/internal/jobs/lease/acquire", strings.NewReader(badPayload))
		req.Header.Set("X-Internal-Token", "valid-token")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("HTTP request failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("expected 400 Bad Request for acquire with bad TTL payload %s, got %d: %s", badPayload, resp.StatusCode, string(body))
		}
		if !strings.Contains(string(body), ErrInvalidTTL.Error()) {
			t.Errorf("expected error message to contain %q, got: %s", ErrInvalidTTL.Error(), string(body))
		}
	}

	// Renew endpoint with bad TTL values
	for _, badPayload := range []string{
		`{"job_id":"job-ttl-val-1","worker_id":"worker-1","ttl_seconds":0}`,
		`{"job_id":"job-ttl-val-1","worker_id":"worker-1","ttl_seconds":-5}`,
		`{"job_id":"job-ttl-val-1","worker_id":"worker-1"}`, // missing ttl_seconds
	} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/internal/jobs/lease/renew", strings.NewReader(badPayload))
		req.Header.Set("X-Internal-Token", "valid-token")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("HTTP request failed: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("expected 400 Bad Request for renew with bad TTL payload %s, got %d: %s", badPayload, resp.StatusCode, string(body))
		}
		if !strings.Contains(string(body), ErrInvalidTTL.Error()) {
			t.Errorf("expected error message to contain %q, got: %s", ErrInvalidTTL.Error(), string(body))
		}
	}
}

// TestCORE03B runs all CORE-03B subtests in internal/jobs.
func TestCORE03B(t *testing.T) {
	t.Run("job API 401", TestCORE03B_JobAPI_401)
	t.Run("geçerli servis tokenı 200", TestCORE03B_ValidServiceToken_200)
	t.Run("metadata outage fail-closed", TestCORE03B_MetadataOutage_FailClosed)
	t.Run("aktif restore COUNT hatasında lease verilmemesi", TestCORE03B_ActiveRestoreCountError_NoLease)
	t.Run("negatif veya sıfır TTL kontrolü", TestCORE03B_TTLValidation)
}
