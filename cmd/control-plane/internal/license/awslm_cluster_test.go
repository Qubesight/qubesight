// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"database/sql"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// In a cluster the marketplace setting is written from the first node's .env to PostgreSQL; a node without .env (one joining the cluster) reads the same setting. Only
// a single node runs the check (advisory lock); when that node's session closes another node takes over.
func TestAWSMarketplaceConfigSharedAcrossNodesAndSingleChecker(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	node1Env := map[string]string{"QUBESIGHT_MARKETPLACE": "aws", "QUBESIGHT_AWS_PRODUCT_SKU": "prod-abc", "QUBESIGHT_AWS_REGION": "us-east-1",
		"QUBESIGHT_AWS_INSTANCE_ID": "i-node1"}
	c1, ok, src := ResolveAWSMarketplaceConfig(ctx, db, func(k string) string { return node1Env[k] })
	if !ok || src != "env" || c1.ProductSKU != "prod-abc" || c1.NodeID != "i-node1" {
		t.Fatalf("node-1: %+v %v %s", c1, ok, src)
	}
	node2Env := map[string]string{"QUBESIGHT_AWS_INSTANCE_ID": "i-node2"}
	c2, ok, src := ResolveAWSMarketplaceConfig(ctx, db, func(k string) string { return node2Env[k] })
	if !ok || src != "cluster" || c2.ProductSKU != "prod-abc" || c2.Entitlement != DefaultAWSEntitlement || c2.Region != "us-east-1" || c2.NodeID != "i-node2" {
		t.Fatalf("node-2 must read the cluster setting: %+v %v %s", c2, ok, src)
	}
	if _, ok, _ := ResolveAWSMarketplaceConfig(ctx, nil, func(string) string { return "" }); ok {
		t.Fatal("no env and no database: not a marketplace install")
	}

	pool := func() *sql.DB { return db }
	a, b := NewMarketplaceLeader(pool), NewMarketplaceLeader(pool)
	defer a.Release()
	defer b.Release()
	if !a.IsLeader(ctx) {
		t.Fatal("first node must become the checker")
	}
	if b.IsLeader(ctx) {
		t.Fatal("two checkers at once")
	}
	if !a.IsLeader(ctx) {
		t.Fatal("leader must keep the lock")
	}
	a.Release() // node-1 went down
	if !b.IsLeader(ctx) {
		t.Fatal("another node must take over after the checker is gone")
	}
}
