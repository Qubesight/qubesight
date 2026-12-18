// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The session index is added to an old table created without an index; the second call is harmless; the production schema (init.sql) already contains the index.
func TestEnsureSessionIDIndexAddsToLegacyTableIdempotently(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	if err := conn.Exec(ctx, `CREATE TABLE legacy_activity (log_id UUID, sql_timestamp DateTime64(3), session_id String)
		ENGINE = ReplacingMergeTree ORDER BY (sql_timestamp, log_id)`); err != nil {
		t.Fatal(err)
	}
	count := func(table string) uint64 {
		var n uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM system.data_skipping_indices
			WHERE database = currentDatabase() AND table = ? AND name = ? AND type = 'bloom_filter' AND expr = 'session_id'`, table, sessionIDIndexName).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("legacy_activity") != 0 {
		t.Fatal("legacy table unexpectedly has the index")
	}
	for i := 0; i < 2; i++ {
		if err := ensureSessionIDIndexOn(ctx, conn, "legacy_activity"); err != nil {
			t.Fatalf("ensure #%d: %v", i+1, err)
		}
	}
	if count("legacy_activity") != 1 {
		t.Fatal("index not added to legacy table")
	}
	if count("global_db_activity_logs") != 1 {
		t.Fatal("init.sql schema lacks idx_session_id")
	}
	// Calling again on the production table does not give an error either.
	EnsureSessionIDIndex(ctx, conn)
	if err := ensureSessionIDIndexOn(ctx, conn, "global_db_activity_logs"); err != nil {
		t.Fatal(err)
	}
}
