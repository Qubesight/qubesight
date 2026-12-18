// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.127 (AWS test, 1 Dec 2026): selecting the column sql_timestamp together with start_time/end_time failed with ClickHouse error 386
// ("no supertype for String, DateTime"): the display alias "formatDateTime(...) AS sql_timestamp" shadowed the real column in WHERE/ORDER BY.
func TestExecuteReportSqlTimestampColumnWithAbsoluteRangeAndRelativeRanges(t *testing.T) {
	repo := &ClickHouseRepo{Conn: testutil.ClickHouse(t)}
	seedReportRows(t, repo)
	ctx := context.Background()
	now := time.Now().UTC()
	q := ReportQuery{
		Columns:   []string{"sql_timestamp", "db_user"},
		StartTime: now.Add(-time.Hour).Format("2006-01-02T15:04:05"),
		EndTime:   now.Add(time.Hour).Format("2006-01-02T15:04:05"),
		PageSize:  10, Page: 1,
	}
	q.Sort.Column, q.Sort.Order = "sql_timestamp", "DESC"
	res, err := repo.ExecuteReport(ctx, q)
	if err != nil || len(res.Data) != 3 {
		t.Fatalf("absolute range with sql_timestamp column: %v %+v", err, res)
	}
	if ts, _ := res.Data[0]["sql_timestamp"].(string); len(ts) != 19 {
		t.Fatalf("sql_timestamp stays a display string: %v", res.Data[0]["sql_timestamp"])
	}
	// a window that excludes the rows must really filter (not compare strings in the display zone)
	q.StartTime = now.Add(-48 * time.Hour).Format("2006-01-02T15:04:05")
	q.EndTime = now.Add(-47 * time.Hour).Format("2006-01-02T15:04:05")
	if res, err = repo.ExecuteReport(ctx, q); err != nil || len(res.Data) != 0 {
		t.Fatalf("empty window: %v %+v", err, res)
	}
	// every relative range with the aliased column
	for _, tr := range []string{"1h", "24h", "7d", "30d", "90d", "365d", "all", ""} {
		r := ReportQuery{Columns: []string{"sql_timestamp", "db_user"}, TimeRange: tr, PageSize: 10, Page: 1}
		r.Sort.Column, r.Sort.Order = "sql_timestamp", "ASC"
		if res, err := repo.ExecuteReport(ctx, r); err != nil || len(res.Data) < 3 {
			t.Fatalf("range %q: %v %+v", tr, err, res)
		}
	}
}

// 2.0.141 HANA live test (F7): an aggregated report whose request names the group-by columns only in group_by (columns empty) returned rows with just the count,
// although the result "columns" list the group-by columns. The rows must carry them, with and without the columns also listed (no duplicate in the SELECT).
func TestExecuteReportAggregatedRowsCarryTheGroupByColumns(t *testing.T) {
	repo := &ClickHouseRepo{Conn: testutil.ClickHouse(t)}
	seedReportRows(t, repo)
	ctx := context.Background()
	for _, cols := range [][]string{nil, {}, {"db_user"}} {
		var q ReportQuery
		q.IsAggregated = true
		q.Columns = cols
		q.GroupBy = []string{"db_user", "log_source"}
		q.Aggregations = append(q.Aggregations, struct {
			Func  string `json:"func"`
			Alias string `json:"alias"`
		}{Func: "COUNT", Alias: "n"})
		q.Sort.Column, q.Sort.Order = "n", "DESC"
		q.TimeRange = "1h"
		res, err := repo.ExecuteReport(ctx, q)
		if err != nil || len(res.Data) != 2 {
			t.Fatalf("columns=%v: %v %+v", cols, err, res)
		}
		first := res.Data[0]
		if first["db_user"] != "alice" || first["log_source"] != "x" || first["n"] == nil {
			t.Fatalf("columns=%v: the first group must carry db_user, log_source and n: %v", cols, first)
		}
		if got := strings.Join(res.Columns, ","); got != "db_user,log_source,n" {
			t.Fatalf("columns=%v: result columns %q", cols, got)
		}
	}
	// A group-by column outside the allow list is still refused.
	var bad ReportQuery
	bad.IsAggregated = true
	bad.GroupBy = []string{"db_user; DROP TABLE x"}
	if _, err := repo.ExecuteReport(ctx, bad); err == nil {
		t.Fatal("an invalid group by column must be refused")
	}
}
