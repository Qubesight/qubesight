// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Counters are accumulated in PostgreSQL per hour bucket + kind + rule (each worker adds its own pending counts; in a cluster nodes add to the same row).
func TestDropCountersFlushAndAccumulateInPostgres(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	countDrop(DropKindPolicy, "Prod #1 batch", 3)
	countDrop(DropKindPolicy, "Prod #1 batch", 2)
	countDrop(DropKindRaw, "Yoksay: scanner", 1)
	flushDropCounters(ctx, pg)
	countDrop(DropKindPolicy, "Prod #1 batch", 4) // the second node / the next round adds to the same row
	flushDropCounters(ctx, pg)
	sum := func(kind, rule string) int64 {
		var n int64
		if err := pg.QueryRow(`SELECT COALESCE(SUM(n), 0) FROM pipeline_drop_counts WHERE kind = $1 AND rule = $2`, kind, rule).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := sum(DropKindPolicy, "Prod #1 batch"); got != 9 {
		t.Fatalf("policy = %d, 9 bekleniyordu", got)
	}
	if got := sum(DropKindRaw, "Yoksay: scanner"); got != 1 {
		t.Fatalf("raw = %d", got)
	}
	if m := takeDrops(); len(m) != 0 {
		t.Fatalf("yazılan sayaç bellekte kalmamalı: %v", m)
	}
}

// If there is no database the counters are not lost, they are kept for the next round.
func TestDropCountersSurviveAMissingDatabase(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	countDrop(DropKindBuiltin, "aws_rdsadmin", 2)
	flushDropCounters(context.Background(), nil)
	if n := dropsFor(DropKindBuiltin, "aws_rdsadmin"); n != 2 {
		t.Fatalf("bekleyen sayaç = %d, 2 bekleniyordu", n)
	}
}
