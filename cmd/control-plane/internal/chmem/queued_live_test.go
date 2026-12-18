// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Live (lab) test: DROP PARTITION, OPTIMIZE, TRUNCATE and a lightweight DELETE FROM through the wrapper on a replicated and on a plain MergeTree table. Each statement must be finished
// when Exec returns (the same guarantee alter_sync = 1 gave) although the server was asked not to wait. Skipped without a ClickHouse (liveConn) and, for the replicated part, without Keeper.
// NOT RUN ON THE MAC: it needs the lab ClickHouse.
func TestLiveQueuedStatementsAreFinishedWhenExecReturns(t *testing.T) {
	raw := liveConn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var zk uint64
	replicated := raw.QueryRow(ctx, "SELECT count() FROM system.zookeeper WHERE path = '/'").Scan(&zk) == nil
	w := Wrap(raw)
	count := func(tbl string) uint64 {
		var n uint64
		if err := raw.QueryRow(ctx, "SELECT count() FROM "+tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	parts := func(tbl string) uint64 {
		var n uint64
		if err := raw.QueryRow(ctx, "SELECT count() FROM system.parts WHERE database = currentDatabase() AND table = ? AND active", tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	kinds := []string{"plain"}
	if replicated {
		kinds = append(kinds, "replicated")
	} else {
		t.Log("no Keeper: only the plain MergeTree table is tested")
	}
	for _, kind := range kinds {
		tbl := fmt.Sprintf("qs_chmem_queued_%s_%d", kind, time.Now().UnixNano())
		engine := "MergeTree"
		if kind == "replicated" {
			engine = "ReplicatedMergeTree('/clickhouse/tables/qs_chmem_test/" + tbl + "', 'r1')"
		}
		if err := raw.Exec(ctx, "CREATE TABLE "+tbl+" (d Date, k UInt64) ENGINE = "+engine+" PARTITION BY toYYYYMM(d) ORDER BY k"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = raw.Exec(context.Background(), "DROP TABLE IF EXISTS "+tbl+" SYNC") })
		for _, m := range []string{"2026-01-15", "2026-02-15", "2026-03-15"} {
			// three inserts per month so that OPTIMIZE ... FINAL has something to merge
			for i := 0; i < 3; i++ {
				if err := raw.Exec(ctx, fmt.Sprintf("INSERT INTO %s SELECT toDate('%s'), number + %d FROM numbers(10)", tbl, m, i*10)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if n := count(tbl); n != 90 {
			t.Fatalf("%s: setup rows %d", kind, n)
		}
		// lightweight DELETE FROM: the rows are gone when Exec returns. k = number + i*10 with number 0..9: only the first insert of each month holds k < 5 (k = 0..4),
		// so 5 rows per month and 15 in all are deleted (90 - 15 = 75).
		if err := w.Exec(ctx, "DELETE FROM "+tbl+" WHERE k < 5"); err != nil {
			t.Fatalf("%s: lightweight delete: %v", kind, err)
		}
		if n := count(tbl); n != 75 {
			t.Fatalf("%s: rows after the lightweight delete: %d (want 75)", kind, n)
		}
		// OPTIMIZE ... FINAL: one part per partition when Exec returns
		if err := w.Exec(ctx, "OPTIMIZE TABLE "+tbl+" FINAL"); err != nil {
			t.Fatalf("%s: optimize: %v", kind, err)
		}
		if n := parts(tbl); n != 3 {
			t.Fatalf("%s: active parts after OPTIMIZE FINAL: %d (want 3, one per month)", kind, n)
		}
		// DROP PARTITION: the partition is gone when Exec returns
		if err := w.Exec(ctx, "ALTER TABLE "+tbl+" DROP PARTITION ID '202601'"); err != nil {
			t.Fatalf("%s: drop partition: %v", kind, err)
		}
		if n := parts(tbl); n != 2 {
			t.Fatalf("%s: active parts after DROP PARTITION: %d (want 2)", kind, n)
		}
		// TRUNCATE: empty when Exec returns
		if err := w.Exec(ctx, "TRUNCATE TABLE "+tbl); err != nil {
			t.Fatalf("%s: truncate: %v", kind, err)
		}
		if n := count(tbl); n != 0 {
			t.Fatalf("%s: rows after TRUNCATE: %d", kind, n)
		}
	}
}
