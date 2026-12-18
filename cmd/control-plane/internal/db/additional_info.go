// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"log"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// additional_info: the column where the keys of the Guardium alarm template that map to no column (correlation alert values: alertQueryValue,
// alertThreshold...; custom keys the customer added to the template) are stored as a JSON object. On new installations the table comes
// with the definition; on old installations it is added at startup. If there is no privilege (the installation wizard's DBA package) while the column is absent ingest continues with the old
// INSERT: no event is rejected because of this, only the extra keys are not written to the table (the raw text stays in raw_payload).
const additionalInfoColumnDDL = "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS additional_info String CODEC(ZSTD(3))"

// HasAdditionalInfoColumn says whether the additional_info column exists in the event table of the connection's current database.
// On a query error it returns false (ingest continues with the old INSERT).
func HasAdditionalInfoColumn(ctx context.Context, conn driver.Conn) bool {
	var n uint64
	err := conn.QueryRow(ctx, `SELECT count() FROM system.columns
		WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND name = 'additional_info'`).Scan(&n)
	return err == nil && n > 0
}

// EnsureAdditionalInfoColumn tries to add the column (idempotent; a privilege/schema error is only written to the log) and returns whether the column
// exists.
func EnsureAdditionalInfoColumn(ctx context.Context, conn driver.Conn) bool {
	if err := conn.Exec(ctx, additionalInfoColumnDDL); err != nil {
		log.Printf("[schema] could not add the additional_info column (permission/schema): %v", err)
	}
	has := HasAdditionalInfoColumn(ctx, conn)
	if !has {
		log.Printf("[schema] no additional_info column; unmapped keys in the alert template will not be written to the table (the raw text stays in raw_payload)")
	}
	return has
}
