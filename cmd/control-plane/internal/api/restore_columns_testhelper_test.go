// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// ensureRestoreColumnsForTest calls EnsureResolvedMetadataColumn and restores its process-global state (the column flags and the verb/object/table/type expressions) at the end of the test.
// In production this call is made once at startup and is permanent; in a test, if the flags stay on, a test that runs later in the same process and writes to a table that does NOT have these columns
// ("No such column source_file") fails only in the full package: fragility that depends on run order.
func ensureRestoreColumnsForTest(t *testing.T, conn driver.Conn) {
	t.Helper()
	oldMeta, oldSource, oldFidelity := resolvedMetadataColumns.Load(), sourceFileColumn.Load(), fidelityColumnsReady.Load()
	oldVerb, oldObjects, oldTables, oldTypes := guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr, guardiumEffectiveTablesExpr, guardiumEffectiveObjectTypesExpr
	t.Cleanup(func() {
		resolvedMetadataColumns.Store(oldMeta)
		sourceFileColumn.Store(oldSource)
		fidelityColumnsReady.Store(oldFidelity)
		guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr, guardiumEffectiveTablesExpr, guardiumEffectiveObjectTypesExpr = oldVerb, oldObjects, oldTables, oldTypes
	})
	EnsureResolvedMetadataColumn(context.Background(), conn)
}
