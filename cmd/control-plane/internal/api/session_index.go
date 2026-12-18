// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Session id skip index (2.0.105).
//
// The report search looks for the session id directly in the session_id column (report_search.go); since the table is in (sql_timestamp, log_id) order
// a search without an index scans all the parts. The bloom_filter index lets granules that do not contain the id be skipped.
//
// In old installations the table was created without an index: at startup the index is added (an additional change; IF NOT EXISTS, running again is harmless).
// On a Replicated table an ALTER metadata change is propagated to all replicas through Keeper; ON CLUSTER is not needed (like the fidelity columns).
// The index is computed only in newly written and merged parts; it is not computed automatically on old data (since it is a heavy job on a big table
// MATERIALIZE is not done at startup). The administrator can run it manually at a quiet hour if they wish:
//
//	ALTER TABLE global_db_activity_logs MATERIALIZE INDEX idx_session_id;
const (
	sessionIDIndexName = "idx_session_id"
	sessionIDIndexDDL  = "ALTER TABLE %s ADD INDEX IF NOT EXISTS " + sessionIDIndexName + " session_id TYPE bloom_filter GRANULARITY 4"
)

// EnsureSessionIDIndex adds the session id index to the global_db_activity_logs table. An error is written only to the log (a restricted DBA account
// may not have ALTER permission; the index is only for speed, it does not affect correctness).
func EnsureSessionIDIndex(ctx context.Context, conn driver.Conn) {
	if err := ensureSessionIDIndexOn(ctx, conn, "global_db_activity_logs"); err != nil {
		log.Printf("[session-index] could not add %s (permission/schema): %v", sessionIDIndexName, err)
	}
}

func ensureSessionIDIndexOn(ctx context.Context, conn driver.Conn, table string) error {
	// table comes only from constants in this package (not user input).
	return conn.Exec(ctx, fmt.Sprintf(sessionIDIndexDDL, table))
}
