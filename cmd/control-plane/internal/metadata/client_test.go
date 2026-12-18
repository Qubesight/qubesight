// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPInternalClient_CheckpointsAndQuarantine(t *testing.T) {
	t.Setenv("INTERNAL_API_TOKEN", "test-internal-token")
	repo := NewMemoryRepository()
	_ = repo.Init(context.Background())
	mgr := NewManager(repo)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/internal/checkpoints", InternalAuthMiddleware(mgr.CheckpointHandler))
	mux.HandleFunc("/api/v1/internal/quarantine", InternalAuthMiddleware(mgr.QuarantineHandler))

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewInternalClient(server.URL, "test-internal-token")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Save Checkpoint
	cp := &Checkpoint{
		SourceID:         "src-test-01",
		StreamOrTopic:    "topic-audit",
		PartitionOrShard: "part-0",
		SequenceNumber:   "100200",
		Offset:           100200,
		ConsumerID:       "worker-01",
		UpdatedAt:        time.Now().UTC(),
	}
	if err := client.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("failed to save checkpoint via client: %v", err)
	}

	// 2. Get Checkpoint
	gotCP, err := client.GetCheckpoint(ctx, "src-test-01", "topic-audit", "part-0")
	if err != nil {
		t.Fatalf("failed to get checkpoint via client: %v", err)
	}
	if gotCP.SequenceNumber != "100200" {
		t.Errorf("expected sequence 100200, got %s", gotCP.SequenceNumber)
	}

	// 3. Save Quarantine
	q := NewQuarantinedEvent(SourceTypeEventHub, "eh-eastus-01", "{bad json payload", "syntax error at byte 5")
	if err := client.SaveQuarantine(ctx, q); err != nil {
		t.Fatalf("failed to save quarantine via client: %v", err)
	}

	// 4. List Quarantine
	qList, err := client.ListQuarantine(ctx, 10, 0)
	if err != nil {
		t.Fatalf("failed to list quarantine via client: %v", err)
	}
	if len(qList) == 0 {
		t.Fatalf("expected at least 1 quarantined event in list")
	}
	if qList[0].SourceID != "eh-eastus-01" {
		t.Errorf("expected source_id eh-eastus-01, got %s", qList[0].SourceID)
	}
}
