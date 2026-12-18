// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// dimensionFromSummary: the dimension list of a custom range longer than 1 year (2.0.141). The raw table is not scanned: full hour / 5-minute buckets come from the summaries
// (activity_stats_dim_v2 for user / database / client, activity_stats_v2 for the device/source), and only the leading and trailing part that does not fit a bucket (at most one
// bucket width each, a sql_timestamp range of the sorting key) from the raw rows - the same row set as the overview's lists (getOverviewFromStats).
// The counts are summary states (uniqCombined64, about +-0.5 %); the "related" count (distinct databases per user ...) is not kept in the summaries and is not returned.
func (r *ClickHouseRepo) dimensionFromSummary(ctx context.Context, field, relatedLabel string, hours int) ([]DimensionItem, uint64, error) {
	win, err := r.ResolveHomeWindow(ctx, hours)
	if err != nil {
		return nil, 0, err
	}
	const g5, g60 = int64(300), int64(3600)
	b5, e5 := win.BucketCond("ts5_sql", g5, true), win.EdgeCond(g5)
	bH, eH := win.BucketCond("hour_sql", g60, true), win.EdgeCond(g60)
	statsSQL := dimensionSummaryQuery(field, b5, e5, bH, eH)

	var windowTotal uint64
	totalQ := fmt.Sprintf(`SELECT (SELECT coalesce(sum(cnt), 0) FROM activity_stats_v2 WHERE %s) + (SELECT uniqExact(log_id) FROM global_db_activity_logs WHERE %s)`, b5, e5)
	if err := r.Conn.QueryRow(ctx, totalQ).Scan(&windowTotal); err != nil {
		return nil, 0, fmt.Errorf("dimension window total failed: %w", err)
	}
	if windowTotal == 0 {
		windowTotal = 1
	}
	rows, err := r.Conn.Query(ctx, statsSQL)
	if err != nil {
		return nil, 0, fmt.Errorf("dimension %s summary query failed: %w", field, err)
	}
	defer rows.Close()
	items := make([]DimensionItem, 0)
	for rows.Next() {
		var val string
		var cnt uint64
		var minT, maxT time.Time
		if err := rows.Scan(&val, &cnt, &minT, &maxT); err != nil {
			return nil, 0, fmt.Errorf("dimension %s scan failed: %w", field, err)
		}
		if cnt > windowTotal { // an HLL estimate can sit a few events above the total
			cnt = windowTotal
		}
		it := DimensionItem{Name: val, RawValue: val, Count: cnt, Percentage: float64(cnt) / float64(windowTotal) * 100.0, RelatedLabel: relatedLabel}
		if field == "source" {
			if idx := strings.Index(val, ":"); idx > 0 {
				it.Kind, it.Name = val[:idx], val[idx+1:]
			}
		}
		if !minT.IsZero() {
			it.FirstSeen = minT.Format(time.RFC3339)
		}
		if !maxT.IsZero() {
			it.LastSeen = maxT.Format(time.RFC3339)
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("dimension %s summary query failed: %w", field, err)
	}
	return items, windowTotal, nil
}

// dimensionSummaryQuery builds the (val, count, first, last) query of one dimension: summary buckets UNION ALL the raw edge rows.
func dimensionSummaryQuery(field, b5, e5, bH, eH string) string {
	switch field {
	case "source":
		return fmt.Sprintf(`SELECT val, sum(c) AS cnt, min(mn), max(mx) FROM (
			SELECT source AS val, sum(cnt) AS c, min(parseDateTimeBestEffort(ts5_sql)) AS mn, max(parseDateTimeBestEffort(ts5_sql)) AS mx FROM activity_stats_v2 WHERE %s AND source != '' GROUP BY val
			UNION ALL
			SELECT source AS val, uniqExact(log_id) AS c, min(toDateTime(sql_timestamp)) AS mn, max(toDateTime(sql_timestamp)) AS mx FROM global_db_activity_logs WHERE (%s) AND source != '' GROUP BY val
		) GROUP BY val ORDER BY cnt DESC`, b5, e5)
	}
	dim, rawCol, extra := "user", "db_user", " AND db_user != 'unknown'"
	switch field {
	case "db_name":
		dim, rawCol, extra = "db", "db_name", ""
	case "client_ip":
		dim, rawCol, extra = "client", "client_ip", ""
	}
	sv, rv := "val", rawCol
	if dim == "client" {
		sv, rv = ClientKeySQL("val"), ClientKeySQL(rawCol)
	}
	userStats := ""
	if dim == "user" {
		userStats = " AND val != 'unknown'"
	}
	return fmt.Sprintf(`SELECT val, sum(c) AS cnt, min(mn), max(mx) FROM (
			SELECT %s AS val, sum(cnt) AS c, min(parseDateTimeBestEffort(hour_sql)) AS mn, max(parseDateTimeBestEffort(hour_sql)) AS mx FROM activity_stats_dim_v2 WHERE dim = '%s' AND %s AND val != ''%s GROUP BY val
			UNION ALL
			SELECT %s AS val, uniqExact(log_id) AS c, min(toDateTime(sql_timestamp)) AS mn, max(toDateTime(sql_timestamp)) AS mx FROM global_db_activity_logs WHERE (%s) AND %s != ''%s GROUP BY val
		) GROUP BY val ORDER BY cnt DESC`, sv, dim, bH, userStats, rv, eH, rawCol, extra)
}
