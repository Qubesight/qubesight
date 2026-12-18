// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The requested row limit (Limit) is not exceeded on the last page either: with 3 rows, limit=2, page size=1 page 2 is 1 row, and when page 3 (beyond the limit)
// is requested it is squeezed to the last valid page (2) and again 1 row is returned. Previously LIMIT was always the page size: with limit=250/page=100
// page 3 gave 200-299. A count error is not swallowed either (cancelled context below): a "0 records, page 1" result is not returned.
func TestExecuteReportHonoursTheLimitOnTheLastPageAndReportsCountErrors(t *testing.T) {
	repo := &ClickHouseRepo{Conn: testutil.ClickHouse(t)}
	seedReportRows(t, repo)
	ctx := context.Background()

	q := ReportQuery{Columns: []string{"db_user"}, TimeRange: "1h", Limit: 2, PageSize: 1}
	for page, want := range map[int]int{1: 1, 2: 1, 3: 1} {
		q.Page = page
		res, err := repo.ExecuteReport(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		if res.TotalPages != 2 || len(res.Data) != want {
			t.Fatalf("sayfa %d: %d satır, %d sayfa (1 satır, 2 sayfa beklenirdi)", page, len(res.Data), res.TotalPages)
		}
	}
	// limit=2, page size=3: 2 rows on a single page, not 3.
	q = ReportQuery{Columns: []string{"db_user"}, TimeRange: "1h", Limit: 2, PageSize: 3, Page: 1}
	res, err := repo.ExecuteReport(ctx, q)
	if err != nil || len(res.Data) != 2 {
		t.Fatalf("sınır sayfa boyundan küçükken satır sayısı sınırı aşmamalı: %v %v", res, err)
	}
	// Negative control: with an unlimited request all rows come.
	q = ReportQuery{Columns: []string{"db_user"}, TimeRange: "1h", PageSize: 10, Page: 1}
	if res, err := repo.ExecuteReport(ctx, q); err != nil || len(res.Data) != 3 {
		t.Fatalf("sınırsız rapor 3 satır vermeli: %v %v", res, err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if res, err := repo.ExecuteReport(cctx, q); err == nil {
		t.Fatalf("sayım hatası yutulmamalı: %+v", res)
	}
}
