// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"log"
)

// EnsureRedundantColumnsDropped removes the columns that repeat the same time from the table:
// `time` (Guardium time text) and `time_mills` (epoch ms) carried the same information as `sql_timestamp`
// (~115 MiB / 28 million rows). The single source of the event time is sql_timestamp; the text and ms value needed for the signature
// calculation are produced from this value during ingest.
// DROP COLUMN IF EXISTS is idempotent; on new installations the columns do not exist anyway.
func (r *ClickHouseRepo) EnsureRedundantColumnsDropped(ctx context.Context) {
	for _, col := range []string{"time", "time_mills"} {
		if err := r.Conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DROP COLUMN IF EXISTS "+col); err != nil {
			log.Printf("[schema] could not remove the %s column (permission/mutation): %v", col, err)
		}
	}
}
