// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"strings"
)

// Home page window (Activity Summary). The totals, lists, unique counts and SQL command breakdown at the top must show the count of the same window.
// Previously the totals were read from 5-minute buckets (from the first FULL bucket), and the lists/unique counts/breakdown from hourly buckets (from the first FULL hour):
// when the window started in the middle of an hour ("last 24 hours" at 07:30) the lists did not see 07:30-08:00 (lab: Databases 4 / 5, master 22 / 27, SQL 159 / 166).
//
// HomeWindow resolves the exact start (and the end of a closed range if any) once. Full buckets are read from the summaries, the leading part that does not fit a bucket exactly (and the trailing part
// in a closed range) from the raw table (at most one bucket width, with the primary key sql_timestamp): the total, list, unique count and breakdown are the same row
// set.
type HomeWindow struct {
	All        bool  // all time: no edge
	Start, End int64 // unix seconds; End 0: open ended (now)
}

// ResolveHomeWindow: the exact bounds of an hours-hour window (the exact start/end in the context if any; otherwise now-hours from the ClickHouse clock).
func (r *ClickHouseRepo) ResolveHomeWindow(ctx context.Context, hours int) (HomeWindow, error) {
	if hours >= 9999 || hours < 0 {
		return HomeWindow{All: true}, nil
	}
	if hours == 0 {
		hours = 24
	}
	var w HomeWindow
	if t, ok := WindowStart(ctx); ok {
		w.Start = t.Unix()
	} else if err := r.Conn.QueryRow(ctx, "SELECT toInt64(toUnixTimestamp("+windowStartSQL(ctx, hours)+"))").Scan(&w.Start); err != nil {
		return w, err
	}
	if t, ok := WindowEnd(ctx); ok {
		w.End = t.Unix()
	}
	return w, nil
}

func ceilTo(v, gran int64) int64 { return (v + gran - 1) / gran * gran }

// fullBuckets: the [from, to) bounds of the buckets that fit entirely in the window (to 0: open at the top); ok=false: no full bucket at all (the window is inside a bucket).
func (w HomeWindow) fullBuckets(gran int64) (from, to int64, ok bool) {
	from = ceilTo(w.Start, gran)
	if w.End == 0 {
		return from, 0, true
	}
	to = w.End / gran * gran
	return from, to, from < to
}

// BucketCond: the condition of full buckets for the bucket column (col). gran: the bucket width (seconds); iso: the column is ISO text ("2026-12-02 07:00:00": ts5_sql, hour_sql),
// otherwise DateTime. All time: "1 = 1"; no full bucket: "1 = 0".
func (w HomeWindow) BucketCond(col string, gran int64, iso bool) string {
	if w.All {
		return "1 = 1"
	}
	from, to, ok := w.fullBuckets(gran)
	if !ok {
		return "1 = 0"
	}
	lit := func(v int64) string {
		if iso {
			return fmt.Sprintf("formatDateTime(toDateTime(%d), '%%Y-%%m-%%d %%H:%%i:%%S')", v)
		}
		return fmt.Sprintf("toDateTime(%d)", v)
	}
	c := fmt.Sprintf("%s >= %s", col, lit(from))
	if to > 0 {
		c += fmt.Sprintf(" AND %s < %s", col, lit(to))
	}
	return c
}

// EdgeCond: the condition of the edge parts that do not fit the buckets exactly in the raw table (sql_timestamp): the leading [Start, first full bucket) and, in a closed range, the trailing
// [end of last full bucket, End). "1 = 0" if there is no edge.
func (w HomeWindow) EdgeCond(gran int64) string {
	if w.All {
		return "1 = 0"
	}
	from, to, ok := w.fullBuckets(gran)
	var parts []string
	if !ok {
		return fmt.Sprintf("sql_timestamp >= toDateTime(%d) AND sql_timestamp < toDateTime(%d)", w.Start, w.End)
	}
	if w.Start < from {
		parts = append(parts, fmt.Sprintf("(sql_timestamp >= toDateTime(%d) AND sql_timestamp < toDateTime(%d))", w.Start, from))
	}
	if w.End > 0 && to < w.End {
		parts = append(parts, fmt.Sprintf("(sql_timestamp >= toDateTime(%d) AND sql_timestamp < toDateTime(%d))", to, w.End))
	}
	if len(parts) == 0 {
		return "1 = 0"
	}
	return strings.Join(parts, " OR ")
}

// ExactCond: the whole of the window in the raw table (sql_timestamp); all time: "1 = 1".
func (w HomeWindow) ExactCond() string {
	if w.All {
		return "1 = 1"
	}
	c := fmt.Sprintf("sql_timestamp >= toDateTime(%d)", w.Start)
	if w.End > 0 {
		c += fmt.Sprintf(" AND sql_timestamp < toDateTime(%d)", w.End)
	}
	return c
}

// EventCond: the whole of the window for an event record (a table with a DateTime64 timestamp such as sec_hits.ts); col is the time column.
func (w HomeWindow) EventCond(col string) string {
	if w.All {
		return "1 = 1"
	}
	c := fmt.Sprintf("%s >= toDateTime(%d)", col, w.Start)
	if w.End > 0 {
		c += fmt.Sprintf(" AND %s < toDateTime(%d)", col, w.End)
	}
	return c
}
