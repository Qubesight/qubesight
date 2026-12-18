// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"fmt"
	"os"
	"sort"
	"testing"
)

// Proof helper for export files produced by the real job on a real engine (2.0.115 records): every line must be recognised as an Oracle
// event or counted as an implicit row, never unparsed, and every stored event must have its own identity.
//
//	QS_ORACLE_EXPORT_FILE=/path/oracle-audit.jsonl go test ./internal/worker/ -run TestOracleExportFileFromEnv -v
//
// Skipped when the variable is not set.
func TestOracleExportFileFromEnv(t *testing.T) {
	file := os.Getenv("QS_ORACLE_EXPORT_FILE")
	if file == "" {
		t.Skip("QS_ORACLE_EXPORT_FILE not set")
	}
	lines := readLines(t, file)
	tl := tallyOracleExport(t, file)
	ids := map[string]bool{}
	for _, r := range tl.logs {
		ids[r.SequenceOrOffset] = true
	}
	var verbs []string
	for v, n := range tl.byVerb {
		verbs = append(verbs, fmt.Sprintf("%s=%d", v, n))
	}
	sort.Strings(verbs)
	t.Logf("lines=%d events=%d implicit-ignored=%d unknown=%d distinct-identities=%d types=%v verbs=%v", len(lines), tl.events, tl.skipped, tl.unknown, len(ids), tl.byType, verbs)
	if tl.unknown != 0 || tl.events+tl.skipped != len(lines) || len(ids) != tl.events {
		t.Fatalf("lines %d != events %d + implicit %d, unknown %d, identities %d", len(lines), tl.events, tl.skipped, tl.unknown, len(ids))
	}
}
