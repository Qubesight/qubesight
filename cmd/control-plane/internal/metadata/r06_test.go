// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"context"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func TestMetadataRepository_FailClosedWhenRequired(t *testing.T) {
	// Set environment to simulate production / require postgres
	origReq := os.Getenv("REQUIRE_POSTGRES")
	origEnv := os.Getenv("ENVIRONMENT")
	defer func() {
		os.Setenv("REQUIRE_POSTGRES", origReq)
		os.Setenv("ENVIRONMENT", origEnv)
	}()

	os.Setenv("REQUIRE_POSTGRES", "true")
	os.Setenv("ENVIRONMENT", "production")

	// 1. Invalid DSN must fail to connect
	invalidDSN := "postgres://invalid:user@127.0.0.1:54399/nonexistent?sslmode=disable&connect_timeout=1"
	pr, err := NewPostgresRepositoryFromDSN(invalidDSN)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		initErr := pr.Init(ctx)
		if initErr == nil {
			t.Fatal("Expected Init to fail on unreachable PostgreSQL DSN under REQUIRE_POSTGRES=true")
		}
		pr.Close()
	}
}

func TestMetadataRepository_PingHealth(t *testing.T) {
	dsn := os.Getenv("POSTGRES_METADATA_DSN")
	if dsn == "" {
		t.Skip("Skipping live ping test; POSTGRES_METADATA_DSN not set")
	}

	pr, err := NewPostgresRepositoryFromDSN(dsn)
	if err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}
	defer pr.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := pr.Ping(ctx); err != nil {
		t.Fatalf("Expected healthy ping, got: %v", err)
	}

	// Ping on closed repository must fail
	_ = pr.Close()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel2()
	if err := pr.Ping(ctx2); err == nil {
		t.Errorf("Expected ping to fail on closed repository, got nil")
	}
}

func TestMemoryRepository_Ping(t *testing.T) {
	mem := NewMemoryRepository()
	ctx := context.Background()
	if err := mem.Ping(ctx); err != nil {
		t.Errorf("Memory repository ping should always succeed, got: %v", err)
	}
}
