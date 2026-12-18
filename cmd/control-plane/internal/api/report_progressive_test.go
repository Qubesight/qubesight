// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Progressive search: windows are adjacent (no row is missed, none comes twice), has_more when the page is full, a search continued with an intermediate result gives the whole list
// in the same order; ascending order too.
func TestReportProgressiveSearch(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	var evs []testEvent
	var want []string // en yeniden eskiye
	// Two rows within the last day, then sparse rows spread over 3 years; one falls on the window boundary (exactly 1 day ago).
	ages := []time.Duration{time.Hour, 23 * time.Hour, 24 * time.Hour, 3 * 24 * time.Hour, 20 * 24 * time.Hour, 80 * 24 * time.Hour, 200 * 24 * time.Hour, 500 * 24 * time.Hour, 900 * 24 * time.Hour}
	for i, a := range ages {
		u := fmt.Sprintf("U%02d", i)
		evs = append(evs, testEvent{ts: now.Add(-a).Format("2006-01-02 15:04:05.000"), user: u, verb: "SELECT", sql: "SELECT 1"})
		want = append(want, u)
	}
	insertEvents(t, conn, evs)
	run := func(order string, size int, resume string) (users []string, partial bool, next string, hasMore, exact bool) {
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
			"from_date": now.Add(-1000 * 24 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": size, "index_from": 1, "parameters": map[string]any{"request_type": sqlOnly}, "sort_column": "time", "sort_order": order,
			"progressive": true, "scan_resume": resume}
		b, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out struct {
			Data      []map[string]any `json:"data"`
			Partial   bool             `json:"partial"`
			Resume    string           `json:"scan_resume"`
			HasMore   bool             `json:"has_more"`
			Exact     bool             `json:"total_count_exact"`
			ErrorText string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ErrorText != "" {
			t.Fatalf("yanıt: %v %s", err, w.Body.String())
		}
		for _, r := range out.Data {
			users = append(users, fmt.Sprint(r["DB User Name"]))
		}
		return users, out.Partial, out.Resume, out.HasMore, out.Exact
	}
	// Ample budget: all rows in a single request, the count is exact.
	got, partial, _, more, exact := run("DESC", 50, "")
	if strings.Join(got, ",") != strings.Join(want, ",") || partial || more || !exact {
		t.Fatalf("tam liste: %v partial=%v more=%v exact=%v", got, partial, more, exact)
	}
	// Small page: the newest 3 rows, and there is more after.
	if got, _, _, more, _ = run("DESC", 3, ""); strings.Join(got, ",") != strings.Join(want[:3], ",") || !more {
		t.Fatalf("küçük sayfa: %v more=%v", got, more)
	}
	// Ascending order.
	rev := make([]string, len(want))
	for i := range want {
		rev[i] = want[len(want)-1-i]
	}
	if got, _, _, _, _ = run("ASC", 50, ""); strings.Join(got, ",") != strings.Join(rev, ",") {
		t.Fatalf("artan: %v", got)
	}
	// Budget zero: an intermediate result after every window; the search continued with the remaining range gives the whole list in the same order, without repeats. The report
	// result cache (30 s) holds the first requests: the resume requests must not get the first intermediate result from the cache.
	InvalidateReportExecCache()
	oldB, oldW := progressiveBudget, progressiveMaxWait
	progressiveBudget, progressiveMaxWait = 0, 0
	t.Cleanup(func() { progressiveBudget, progressiveMaxWait = oldB, oldW })
	for _, order := range []string{"DESC", "ASC"} {
		var all []string
		resume, steps := "", 0
		for {
			u, p, next, _, _ := run(order, 50, resume)
			all = append(all, u...)
			steps++
			if !p {
				break
			}
			if next == "" || steps > 20 {
				t.Fatalf("%s: sürdürme sınırı yok (%d adım)", order, steps)
			}
			resume = next
		}
		exp := want
		if order == "ASC" {
			exp = rev
		}
		if strings.Join(all, ",") != strings.Join(exp, ",") || steps < 3 {
			t.Fatalf("%s sürdürülen arama: %v (%d adım), beklenen %v", order, all, steps, exp)
		}
	}
}

// A summary report (User Activity Summary) requested in progressive mode is not split into slices: each user is a single row. Before, every time slice
// did its own grouping and rows were appended one after another; the same user appeared in several rows (2.0.74 lab: ERP three times).
func TestSummaryReportIsNotSplitIntoProgressiveSlices(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	var evs []testEvent
	// The events of two users are spread over 25 days (falling into more than one slice of the progressive mode).
	for _, a := range []time.Duration{time.Hour, 3 * 24 * time.Hour, 10 * 24 * time.Hour, 25 * 24 * time.Hour} {
		for _, u := range []string{"ERP", "ADMIN"} {
			evs = append(evs, testEvent{ts: now.Add(-a).Format("2006-01-02 15:04:05.000"), user: u, verb: "SELECT", sql: "SELECT 1"})
		}
	}
	insertEvents(t, conn, evs)
	body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "Kullanıcı Aktivite Özeti",
		"from_date": now.Add(-30 * 24 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
		"fetch_size": 250, "index_from": 1, "parameters": map[string]any{}, "sort_column": "time", "sort_order": "DESC", "progressive": true}
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("yanıt: %v %s", err, w.Body.String())
	}
	seen := map[string]int{}
	for _, r := range out.Data {
		seen[fmt.Sprint(r["DB User Name"])]++
	}
	if len(out.Data) != 2 || seen["ERP"] != 1 || seen["ADMIN"] != 1 {
		t.Fatalf("her kullanıcı bir kez olmalı: %v (%d satır)", seen, len(out.Data))
	}
	for _, r := range out.Data {
		if fmt.Sprint(r["SQL Executions"]) != "4" {
			t.Fatalf("SQL sayısı bütün dönemi kapsamalı: %v", r)
		}
	}
}
