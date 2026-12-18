// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestInternalAuthMiddlewareUnconfiguredFailsClosed(t *testing.T) {
	t.Setenv("INTERNAL_API_TOKEN", "")
	t.Setenv("WORKER_SHARED_SECRET", "")
	rec := httptest.NewRecorder()
	InternalAuthMiddleware(func(http.ResponseWriter, *http.Request) { t.Fatal("unauthenticated handler called") })(rec, httptest.NewRequest("GET", "/api/v1/internal/checkpoints", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestInternalAuthMiddleware(t *testing.T) {
	t.Setenv("INTERNAL_API_TOKEN", "")
	origSecret := os.Getenv("WORKER_SHARED_SECRET")
	defer os.Setenv("WORKER_SHARED_SECRET", origSecret)

	os.Setenv("WORKER_SHARED_SECRET", "super-secret-token-123")

	handler := InternalAuthMiddleware(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"authorized"}`))
	})

	// 1. Without token -> 401 Unauthorized
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/internal/checkpoints", nil)
	rec1 := httptest.NewRecorder()
	handler(rec1, req1)
	if rec1.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rec1.Code)
	}

	// 2. With wrong token -> 401 Unauthorized
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/internal/checkpoints", nil)
	req2.Header.Set("X-Internal-Token", "wrong-token")
	rec2 := httptest.NewRecorder()
	handler(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Errorf("expected 401, got %d", rec2.Code)
	}

	// 3. With correct token -> 200 OK
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/internal/checkpoints", nil)
	req3.Header.Set("X-Internal-Token", "super-secret-token-123")
	rec3 := httptest.NewRecorder()
	handler(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec3.Code)
	}

	// 4. With Bearer token -> 200 OK
	req4 := httptest.NewRequest(http.MethodGet, "/api/v1/internal/checkpoints", nil)
	req4.Header.Set("Authorization", "Bearer super-secret-token-123")
	rec4 := httptest.NewRecorder()
	handler(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec4.Code)
	}
}

func TestCheckpointAPI(t *testing.T) {
	repo := NewMemoryRepository()
	mgr := NewManager(repo)

	// 1. POST checkpoint
	cp := Checkpoint{
		SourceID:         "eventhub-ingest-01",
		StreamOrTopic:    "eh-activity-topic",
		PartitionOrShard: "partition-0",
		SequenceNumber:   "10050",
		Offset:           50000,
		ConsumerID:       "worker-01",
	}
	body, _ := json.Marshal(cp)
	reqPost := httptest.NewRequest(http.MethodPost, "/api/v1/internal/checkpoints", bytes.NewReader(body))
	recPost := httptest.NewRecorder()
	mgr.CheckpointHandler(recPost, reqPost)

	if recPost.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (body: %s)", recPost.Code, recPost.Body.String())
	}

	// 2. GET checkpoint
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/internal/checkpoints?source_id=eventhub-ingest-01&stream=eh-activity-topic&partition=partition-0", nil)
	recGet := httptest.NewRecorder()
	mgr.CheckpointHandler(recGet, reqGet)

	if recGet.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recGet.Code)
	}
	var loaded Checkpoint
	if err := json.Unmarshal(recGet.Body.Bytes(), &loaded); err != nil {
		t.Fatalf("failed to parse json: %v", err)
	}
	if loaded.Offset != 50000 || loaded.SequenceNumber != "10050" {
		t.Errorf("unexpected checkpoint data: %+v", loaded)
	}

	// 3. GET not found
	reqNotFound := httptest.NewRequest(http.MethodGet, "/api/v1/internal/checkpoints?source_id=eventhub-ingest-01&stream=unknown&partition=0", nil)
	recNotFound := httptest.NewRecorder()
	mgr.CheckpointHandler(recNotFound, reqNotFound)
	if recNotFound.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", recNotFound.Code)
	}
}

func TestQuarantineAPI(t *testing.T) {
	repo := NewMemoryRepository()
	mgr := NewManager(repo)

	// POST Quarantine
	payload := map[string]string{
		"source_type":  SourceTypeGuardiumSNMP,
		"source_id":    "snmp-trap-collector",
		"raw_payload":  "INVALID_SNMP_PDU_STREAM",
		"error_detail": "SNMPv3 security parameters decode failure",
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/quarantine", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	mgr.QuarantineHandler(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d (body: %s)", rec.Code, rec.Body.String())
	}

	// GET Quarantine list
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/internal/quarantine?limit=10", nil)
	recGet := httptest.NewRecorder()
	mgr.QuarantineHandler(recGet, reqGet)

	if recGet.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recGet.Code)
	}
}

func TestAssetsAPI(t *testing.T) {
	repo := NewMemoryRepository()
	mgr := NewManager(repo)

	// POST Asset
	asset := Asset{
		ID:          "ast-pg-core",
		Name:        "Core PostgreSQL DB",
		SourceType:  SourceTypeFilebeat,
		SourceID:    "fb-int-01",
		Engine:      "postgresql",
		Host:        "postgres-server.local",
		Port:        5432,
		DBName:      "payments",
		Environment: "production",
	}
	body, _ := json.Marshal(asset)
	reqPost := httptest.NewRequest(http.MethodPost, "/api/v1/assets", bytes.NewReader(body))
	recPost := httptest.NewRecorder()
	mgr.AssetsHandler(recPost, reqPost)

	if recPost.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d (body: %s)", recPost.Code, recPost.Body.String())
	}

	// GET Asset by ID
	reqGet := httptest.NewRequest(http.MethodGet, "/api/v1/assets?id=ast-pg-core", nil)
	recGet := httptest.NewRecorder()
	mgr.AssetsHandler(recGet, reqGet)

	if recGet.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recGet.Code)
	}

	// DELETE Asset
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/assets?id=ast-pg-core", nil)
	recDel := httptest.NewRecorder()
	mgr.AssetsHandler(recDel, reqDel)

	if recDel.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", recDel.Code)
	}
}

// 2.0.133 rehearsal: the /api/v1/assets error responses (a user-facing path) are bilingual.
func TestAssetsHandlerErrorsAreBilingual(t *testing.T) {
	m := NewManager(nil)
	for _, c := range []struct{ method, body string }{{"POST", `{}`}, {"POST", `{bad`}, {"DELETE", ``}} {
		req := httptest.NewRequest(c.method, "/api/v1/assets", strings.NewReader(c.body))
		rec := httptest.NewRecorder()
		m.AssetsHandler(rec, req)
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s %q: JSON değil: %s", c.method, c.body, rec.Body.String())
		}
		if got["error"] == nil || got["error_en"] == nil {
			t.Errorf("%s %q: çift yok: %s", c.method, c.body, rec.Body.String())
		}
	}
}
