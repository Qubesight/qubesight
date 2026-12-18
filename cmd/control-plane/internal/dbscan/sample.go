// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"fmt"
	"strings"
)

// Random sampling. "The first N rows" (LIMIT N) reads the physical start of the table: test records at the beginning, the oldest data or a newly added (still
// empty) column mislead the result. Therefore:
//   - small tables (row estimate <= shuffleMaxRows) are read shuffled (ORDER BY random() ...): an equal-probability sample from the whole table;
//   - large tables are read with the engine's block sampling (PostgreSQL TABLESAMPLE SYSTEM, SQL Server TABLESAMPLE, Oracle SAMPLE BLOCK): only the
//     selected pages are read, the cost is proportional to the sample size;
//   - if there is no row estimate, for views or if the engine does not support it (MySQL large table) the first N rows are read (old behavior).
// If the random query fails (privilege, version, syntax) the same sample is retried with the first N rows; the scan is never left without a sample.

type sampleMode int

const (
	sampleFirst   sampleMode = iota // first N rows
	sampleShuffle                   // the whole is shuffled, N rows are taken
	sampleBlocks                    // block sampling (percentage), at most N rows
)

// shuffleMaxRows: tables below this row estimate are read shuffled (the sort is in memory, under a second).
const shuffleMaxRows = 50000

// blockOversample: how many times the requested rows' worth of pages to select in block sampling (pages are not equally full).
const blockOversample = 4

func (m sampleMode) String() string {
	switch m {
	case sampleShuffle:
		return "shuffle"
	case sampleBlocks:
		return "blocks"
	}
	return "first"
}

// sampleModeFor chooses the sampling mode and the block sampling percentage according to the table type and row estimate.
func sampleModeFor(t Table, limit int, blocks bool) (sampleMode, float64) {
	if t.Type != "TABLE" || t.RowEstimate <= 0 || limit <= 0 {
		return sampleFirst, 0
	}
	if t.RowEstimate <= shuffleMaxRows {
		return sampleShuffle, 0
	}
	if !blocks {
		return sampleFirst, 0
	}
	return sampleBlocks, blockPercent(t.RowEstimate, limit)
}

// blockPercent: the percentage of pages that will cover limit rows (at least 0.0001, at most 99).
func blockPercent(rows int64, limit int) float64 {
	p := 100 * float64(limit*blockOversample) / float64(rows)
	switch {
	case p < 0.0001:
		p = 0.0001
	case p > 99:
		p = 99
	}
	return p
}

func pct(p float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.6f", p), "0"), ".")
}

// pgSampleQuery: the PostgreSQL sampling query.
func pgSampleQuery(sel, from string, limit int, m sampleMode, p float64) string {
	switch m {
	case sampleShuffle:
		return fmt.Sprintf("SELECT %s FROM %s ORDER BY random() LIMIT %d", sel, from, limit)
	case sampleBlocks:
		return fmt.Sprintf("SELECT %s FROM %s TABLESAMPLE SYSTEM (%s) LIMIT %d", sel, from, pct(p), limit)
	}
	return fmt.Sprintf("SELECT %s FROM %s LIMIT %d", sel, from, limit)
}

// mysqlSampleQuery: the MySQL/MariaDB sampling query (no block sampling; the first N rows on large tables).
func mysqlSampleQuery(sel, from string, limit int, m sampleMode) string {
	if m == sampleShuffle {
		return fmt.Sprintf("SELECT %s FROM %s ORDER BY RAND() LIMIT %d", sel, from, limit)
	}
	return fmt.Sprintf("SELECT %s FROM %s LIMIT %d", sel, from, limit)
}

// mssqlSampleQuery: the SQL Server sampling query (the lock wait limit and dirty read are kept; TABLESAMPLE comes before the table hint).
func mssqlSampleQuery(sel, from string, limit int, m sampleMode, p float64) string {
	pre := "SET LOCK_TIMEOUT 5000; SET TRANSACTION ISOLATION LEVEL READ UNCOMMITTED; "
	switch m {
	case sampleShuffle:
		return pre + fmt.Sprintf("SELECT TOP (%d) %s FROM %s WITH (NOLOCK) ORDER BY NEWID()", limit, sel, from)
	case sampleBlocks:
		return pre + fmt.Sprintf("SELECT TOP (%d) %s FROM %s TABLESAMPLE (%s PERCENT) WITH (NOLOCK)", limit, sel, from, pct(p))
	}
	return pre + fmt.Sprintf("SELECT TOP (%d) %s FROM %s WITH (NOLOCK)", limit, sel, from)
}

// oracleSampleQuery: the Oracle sampling query (with ROWNUM; 11g compatible).
func oracleSampleQuery(sel, from string, limit int, m sampleMode, p float64) string {
	switch m {
	case sampleShuffle:
		return fmt.Sprintf("SELECT * FROM (SELECT %s FROM %s ORDER BY dbms_random.value) WHERE ROWNUM <= %d", sel, from, limit)
	case sampleBlocks:
		return fmt.Sprintf("SELECT %s FROM %s SAMPLE BLOCK (%s) WHERE ROWNUM <= %d", sel, from, pct(p), limit)
	}
	return fmt.Sprintf("SELECT %s FROM %s WHERE ROWNUM <= %d", sel, from, limit)
}
