// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

const (
	// cellCap is the number of characters to which a sample cell is shortened on the server (for network traffic and memory).
	cellCap = 256
	// queryTimeout is the time limit of a single metadata or sampling query.
	queryTimeout = 45 * time.Second
	// MaxSampleColumns is the maximum number of columns taken in a single sampling query.
	MaxSampleColumns = 60
)

// scanStrings converts a query result with ncols columns to a string matrix (NULL -> empty string).
func scanStrings(rows *sql.Rows, ncols int) ([][]string, error) {
	var out [][]string
	for rows.Next() {
		vals := make([]sql.NullString, ncols)
		ptrs := make([]any, ncols)
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return out, err
		}
		row := make([]string, ncols)
		for i, v := range vals {
			if v.Valid {
				row[i] = v.String
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// withTimeout produces a context with a query time limit.
func withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, queryTimeout)
}

// limitCols limits the column list to MaxSampleColumns.
func limitCols(cols []Column) []Column {
	if len(cols) > MaxSampleColumns {
		return cols[:MaxSampleColumns]
	}
	return cols
}

// groupTables collects the (schema, table, type, column, data type, nullable) rows into an ordered table list.
type colRow struct {
	schema, table, ttype, col, dtype, nullable string
}

func groupTables(rows []colRow, normType func(string) string) []Table {
	idx := map[string]int{}
	var out []Table
	for _, r := range rows {
		key := r.schema + "\x00" + r.table
		i, ok := idx[key]
		if !ok {
			i = len(out)
			idx[key] = i
			out = append(out, Table{Schema: r.schema, Name: r.table, Type: normType(r.ttype), RowEstimate: -1})
		}
		out[i].Columns = append(out[i].Columns, Column{Name: r.col, Type: r.dtype, Nullable: strings.EqualFold(r.nullable, "YES") || r.nullable == "Y"})
	}
	return out
}
