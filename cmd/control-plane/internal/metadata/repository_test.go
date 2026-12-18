// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"testing"
	"time"
)

func TestMemoryRepository_AssetLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()

	// 1. Register with invalid source should fail
	badAsset := &Asset{
		Name:       "Bad Source DB",
		SourceType: "unsupported_daemon",
		Engine:     "mysql",
		Host:       "10.0.0.1",
	}
	if err := repo.RegisterAsset(ctx, badAsset); err != ErrInvalidSource {
		t.Fatalf("expected ErrInvalidSource, got %v", err)
	}

	// 2. Register valid asset
	asset1 := &Asset{
		ID:          "ast-mysql-01",
		Name:        "Production MySQL Cluster",
		SourceType:  SourceTypeKinesis,
		SourceID:    "kinesis-stream-prod",
		Engine:      "mysql",
		Host:        "mysql-prod.internal",
		Port:        3306,
		DBName:      "orders_db",
		Environment: "production",
		Tags:        []string{"pci", "tier1"},
		Status:      "active",
	}
	if err := repo.RegisterAsset(ctx, asset1); err != nil {
		t.Fatalf("failed to register asset: %v", err)
	}

	// 3. Register duplicate ID should fail
	if err := repo.RegisterAsset(ctx, asset1); err != ErrDuplicateKey {
		t.Fatalf("expected ErrDuplicateKey, got %v", err)
	}

	// 4. GetAsset
	got, err := repo.GetAsset(ctx, "ast-mysql-01")
	if err != nil {
		t.Fatalf("failed to get asset: %v", err)
	}
	if got.Name != asset1.Name || got.Port != 3306 {
		t.Errorf("asset mismatch: %+v", got)
	}

	// 5. UpdateAsset
	got.Name = "Production MySQL Primary"
	got.Port = 3307
	if err := repo.UpdateAsset(ctx, got); err != nil {
		t.Fatalf("failed to update asset: %v", err)
	}
	updated, _ := repo.GetAsset(ctx, "ast-mysql-01")
	if updated.Name != "Production MySQL Primary" || updated.Port != 3307 {
		t.Errorf("expected updated fields, got %+v", updated)
	}

	// 6. ListAssets with filter
	list, err := repo.ListAssets(ctx, AssetFilter{SourceType: SourceTypeKinesis})
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 asset, got %d (err: %v)", len(list), err)
	}
	listEmpty, _ := repo.ListAssets(ctx, AssetFilter{SourceType: SourceTypeEventHub})
	if len(listEmpty) != 0 {
		t.Fatalf("expected 0 assets for eventhub, got %d", len(listEmpty))
	}

	// 7. DeleteAsset
	if err := repo.DeleteAsset(ctx, "ast-mysql-01"); err != nil {
		t.Fatalf("failed to delete asset: %v", err)
	}
	if _, err := repo.GetAsset(ctx, "ast-mysql-01"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after deletion, got %v", err)
	}
}

func TestMemoryRepository_CheckpointLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()

	cp := &Checkpoint{
		SourceID:         "kinesis-orders-01",
		StreamOrTopic:    "orders-stream",
		PartitionOrShard: "shardId-000000000001",
		SequenceNumber:   "495827394857293847293",
		Offset:           1024,
		ConsumerID:       "worker-node-alpha",
	}

	// 1. SaveCheckpoint
	if err := repo.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("failed to save checkpoint: %v", err)
	}

	// 2. GetCheckpoint
	loaded, err := repo.GetCheckpoint(ctx, "kinesis-orders-01", "orders-stream", "shardId-000000000001")
	if err != nil {
		t.Fatalf("failed to get checkpoint: %v", err)
	}
	if loaded.SequenceNumber != cp.SequenceNumber || loaded.Offset != 1024 {
		t.Errorf("checkpoint data mismatch: %+v", loaded)
	}

	// 3. Overwrite / Resume update (Idempotent progress)
	cp.SequenceNumber = "495827394857293847300"
	cp.Offset = 2048
	if err := repo.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("failed to update checkpoint: %v", err)
	}

	updated, _ := repo.GetCheckpoint(ctx, "kinesis-orders-01", "orders-stream", "shardId-000000000001")
	if updated.Offset != 2048 || updated.SequenceNumber != "495827394857293847300" {
		t.Errorf("expected updated checkpoint, got %+v", updated)
	}

	// 4. Non-existent checkpoint returns ErrNotFound
	if _, err := repo.GetCheckpoint(ctx, "kinesis-orders-01", "non-existent", "0"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestMemoryRepository_QuarantineLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryRepository()

	q := &QuarantinedEvent{
		ID:            "q-12345",
		SourceType:    SourceTypeGuardiumRestore,
		SourceID:      "env-archive-old-01",
		RawPayload:    "CORRUPTED_DUMP_HEADER_BINARY",
		RawHash:       "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		ErrorDetail:   "Gzip magic bytes not found at header",
		ParserVersion: CurrentParserVersion,
		CreatedAt:     time.Now().UTC(),
	}

	if err := repo.SaveQuarantine(ctx, q); err != nil {
		t.Fatalf("failed to save quarantine: %v", err)
	}

	loaded, err := repo.GetQuarantine(ctx, "q-12345")
	if err != nil {
		t.Fatalf("failed to get quarantine: %v", err)
	}
	if loaded.ErrorDetail != q.ErrorDetail {
		t.Errorf("quarantine detail mismatch: %+v", loaded)
	}

	list, err := repo.ListQuarantine(ctx, 10, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 quarantine item, got %d", len(list))
	}
}
