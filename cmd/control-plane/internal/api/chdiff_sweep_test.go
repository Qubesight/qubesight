// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chmirror"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// ClickHouse version differential (docs/testing/2.0.141/clickhouse-26.8/README.md). Runs only in a build with -tags chmirror and QUBESIGHT_TEST_CH_OLD_ADDR set:
// every ClickHouse statement of the product then also runs on the old server and every result is compared (internal/chmirror). This test loads data shaped to hit
// pruning and bucketing edges (many one-event parts around local midnight, Sunday->Monday, month and year ends and DST changes of ten display zones, Turkish
// I/i letters, emoji, empty strings, identical and extreme timestamps, very long SQL) and then drives the product's own read paths over it: every report in the
// catalogue, the report filters and operators, count mode, sorting, paging, the day x hour cells, the three dashboards and their lists in every display zone.
// Nothing is retyped: the SQL is whatever the product builds. The test fails when any statement answers differently on the two servers.
func TestCHDifferentialEdgeSweep(t *testing.T) {
	if !chmirror.Enabled() {
		t.Skip("needs -tags chmirror and QUBESIGHT_TEST_CH_OLD_ADDR (ClickHouse version differential)")
	}
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	NewAssurance(gm)

	// The installed schema has source_file (EnsureResolvedMetadataColumn adds it at start); the dashboard's slow-query detail reads it.
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS source_file LowCardinality(String) DEFAULT ''"); err != nil {
		t.Fatal(err)
	}
	evs := edgeEvents(t)
	insertEvents(t, conn, evs)
	t.Logf("%d events, one part each", len(evs))
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2025, 12, 30, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

	zones := make([]string, 0, len(supportedDisplayTimeZones))
	for z := range supportedDisplayTimeZones {
		zones = append(zones, z)
	}
	// ------------------------------------------------------------------------------------------------ dashboards and lists, every zone and several windows
	windows := [][2]time.Time{{from, to}, {time.Date(2026, 3, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 30, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)}, {time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC), time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)}}
	for _, z := range zones {
		db.SetDisplayZone(z)
		for _, w := range windows {
			rg := dashRange{From: w[0], To: w[1], Custom: true, Key: w[0].Format("20060102T15") + "-" + w[1].Format("20060102T15"), Zone: z}
			for _, sys := range []bool{false, true} {
				if _, err := gm.buildSecurityDash(ctx, rg, sys); err != nil {
					t.Errorf("security dashboard %s %v: %v", z, w, err)
				}
			}
			if _, err := gm.buildOptimizationDash(ctx, rg); err != nil {
				t.Errorf("optimization dashboard %s: %v", z, err)
			}
			if _, err := gm.buildAuditDash(ctx, rg); err != nil {
				t.Errorf("audit dashboard %s: %v", z, err)
			}
			for list := range dashListSpecs {
				q := url.Values{"list": {list}, "limit": {"500"}, "from": {rg.From.Format(time.RFC3339)}, "to": {rg.To.Format(time.RFC3339)}}
				for _, search := range []string{"", "ı", "İ", "😀", "ali"} {
					q.Set("q", search)
					rec := httptest.NewRecorder()
					gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?"+q.Encode(), nil))
					if rec.Code != 200 {
						t.Errorf("list %s: HTTP %d %s", list, rec.Code, rec.Body.String())
					}
				}
			}
		}
	}

	// ------------------------------------------------------------------------------------------------ reports
	names := []string{}
	defs, err := gm.ReportCatalog.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range defs {
		names = append(names, d.Name)
	}
	t.Logf("%d report definitions", len(names))
	run := func(name string, z string, w [2]time.Time, params map[string]any, extra map[string]any) {
		t.Helper()
		db.SetDisplayZone(z)
		req := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": name,
			"from_date": w[0].Format("2006-01-02T15:04:05.000Z"), "to_date": w[1].Format("2006-01-02T15:04:05.000Z"),
			"fetch_size": 200, "index_from": 1, "parameters": params, "sort_column": "time", "sort_order": "DESC"}
		for k, v := range extra {
			req[k] = v
		}
		body, _ := json.Marshal(req)
		rec := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(rec, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		if rec.Code >= 500 {
			t.Errorf("report %q %s %v %v: HTTP %d %s", name, z, params, extra, rec.Code, clipStr(rec.Body.String(), 300))
		}
	}
	reportZones := []string{"UTC", "Europe/Istanbul", "Europe/Berlin", "America/New_York"}
	for _, name := range names {
		for _, z := range reportZones {
			for _, w := range windows[:2] {
				run(name, z, w, map[string]any{}, nil)
			}
		}
	}
	main := "SQL Aktivitesi (Tümü)"
	// filters and operators on the main activity report
	operands := []string{"ali", "ALİ", "ıŞIK", "ISIK", "İSMAİL", "ismail", "😀", "Ünal", "ÇAĞLAR", "SELECT", "select", "gr", "%", "_", "a%", "%li", "%a%i%", "", "192.0.2.1", "SALES", "İşçi"}
	cols := []string{"db_user", "os_user", "verb", "db_name", "objects", "sql_query", "client_ip", "source_program", "rule_description", "severity", "succeeded", "session_id", "error", "server_ip"}
	ops := []string{"", "=", "!=", "~", "~(?i)^", "~(?i)", "~^(DB_SQL|DB_ACCESS)$"}
	w0 := windows[0]
	n := 0
	for _, c := range cols {
		for _, o := range ops {
			for _, v := range operands {
				val := o + v
				if o == "~(?i)^" {
					val = o + v + "$"
				}
				run(main, "Europe/Istanbul", w0, map[string]any{c: val, "request_type": sqlOnly}, nil)
				n++
			}
		}
	}
	t.Logf("%d filter runs", n)
	for _, rt := range []string{"range:1..10", "range:10..1000", "range:..5", "range:1000..", "range:abc", "range:0..2000000001"} {
		for _, z := range reportZones {
			run(main, z, w0, map[string]any{"response_time": rt, "request_type": sqlOnly}, nil)
		}
	}
	for _, z := range zones {
		for dow := 1; dow <= 7; dow++ {
			for h := 0; h < 24; h++ {
				run(main, z, w0, map[string]any{"local_dow_hour": fmt.Sprintf("=%d:%d", dow, h), "request_type": sqlOnly}, nil)
			}
		}
		for _, f := range []string{"=1:0", "=7:23", ">5:0", "<=5:12", "!=1:0"} {
			run(main, z, w0, map[string]any{"local_dow_hour": f, "request_type": sqlOnly}, nil)
		}
	}
	for _, grp := range []string{"user", "object", "database", "server", "client", "program", "operation"} {
		for _, z := range reportZones {
			for _, w := range windows {
				run(main, z, w, map[string]any{"request_type": sqlOnly}, map[string]any{"group_by": grp})
			}
		}
		run(main, "UTC", w0, map[string]any{"request_type": sqlOnly, "db_user": "=ali"}, map[string]any{"group_by": grp})
	}
	for _, sc := range []string{"time", "db_user", "verb", "objects", "sql_query", "response_time", "client_ip", "db_name", "event_count"} {
		for _, so := range []string{"ASC", "DESC"} {
			for _, idx := range []int{1, 51, 150} {
				run(main, "UTC", w0, map[string]any{"request_type": sqlOnly}, map[string]any{"sort_column": sc, "sort_order": so, "index_from": idx, "fetch_size": 50})
			}
		}
	}
	for _, s := range []string{"ali", "İSMAİL", "ısık", "😀", "select", "SELECT ÇŞĞÜİ", "%", "_", "a b", "\\"} {
		run(main, "UTC", w0, map[string]any{"request_type": sqlOnly}, map[string]any{"search": s})
		run(main, "UTC", w0, map[string]any{}, map[string]any{"search": s, "count_only": true})
	}
	run(main, "UTC", w0, map[string]any{}, map[string]any{"count_only": true})
	run(main, "UTC", w0, map[string]any{}, map[string]any{"progressive": true})
	run(main, "UTC", w0, map[string]any{}, map[string]any{"to_exclusive": true})
	run(main, "UTC", w0, map[string]any{}, map[string]any{"full_sql_only": true})

	if d := chmirror.Divergences(); len(d) > 0 {
		if len(d) > 60 {
			d = d[:60]
		}
		t.Fatalf("%d statements answered differently on the old and the new ClickHouse (see QUBESIGHT_TEST_CH_DIFF_LOG for the full list):\n%s", len(chmirror.Divergences()), strings.Join(d, "\n"))
	}
}

func clipStr(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// edgeEvents builds the deterministic data set: for each of ten display zones and a list of local boundaries (midnight, Sunday->Monday, month/quarter/year ends,
// DST changes, hour edges) two events around the boundary with several gaps, so the part covering them has a short min-max range crossing the boundary.
func edgeEvents(t *testing.T) []testEvent {
	t.Helper()
	zones := []string{"UTC", "Europe/Istanbul", "Europe/Berlin", "America/New_York", "Asia/Dubai", "Asia/Singapore", "Asia/Tokyo", "America/Chicago", "America/Los_Angeles", "Europe/London"}
	edges := []string{"2025-12-31 24:00:00", "2026-01-04 24:00:00", "2026-01-31 24:00:00", "2026-02-28 24:00:00", "2026-03-31 24:00:00", "2026-06-30 24:00:00", "2026-12-13 24:00:00", "2026-03-29 02:00:00", "2026-10-25 03:00:00", "2026-03-08 02:00:00", "2026-11-01 02:00:00", "2026-07-15 11:00:00"}
	users := []string{"ALİ", "ali", "ALI", "ıŞIK", "ISIK", "İSMAİL", "ismail", "Ünal", "ÇAĞLAR", "😀user", "", "DBA_ÇAĞRI"}
	verbs := []string{"SELECT", "select", "GRANT", "DELETE", "", "Insert", "UPDATE"}
	dbs := []string{"SALES", "sales", "İNSAN", "", "ÖDEME"}
	objs := []string{"sales.orders", "hr.İşçi", "", "a.b,c.d", "ödeme.kart"}
	rts := []string{"0", "5", "50", "500", "5000", "90000", ""}
	gaps := []time.Duration{30 * time.Second, 13 * time.Hour}
	// A session belongs to one user, client and database (the session summary shows any() of them, which is arbitrary on every ClickHouse version when a
	// session mixes values): 420 = lcm(12 users, 7 x 140 client addresses, 5 databases), so i%420 keeps those three constant inside a session.
	var out []testEvent
	i := 0
	add := func(ts time.Time) {
		i++
		e := testEvent{ts: ts.UTC().Format("2006-01-02 15:04:05"), user: users[i%len(users)], ip: fmt.Sprintf("10.0.%d.%d", i%7, i%140), verb: verbs[i%len(verbs)],
			sql: "SELECT " + fmt.Sprint(i), db: dbs[i%len(dbs)], objects: objs[i%len(objs)], responseTime: rts[i%len(rts)], eventCount: i%5 + 1,
			succeeded: []string{"TRUE", "FALSE", "true", "0"}[i%4], severity: []string{"", "HIGH", "low"}[i%3], rule: []string{"", "Kural İ", "rule ı"}[i%3],
			source: "edge", sessionID: fmt.Sprintf("s%d", i%420), receivedAgo: 10 * time.Minute}
		if i%17 == 0 {
			e.sql = "SELECT " + strings.Repeat("ÇŞĞÜİ😀 ", 12000)
		}
		if i%13 == 0 {
			e.reqType = "DB_ACCESS"
		}
		out = append(out, e)
	}
	for _, z := range zones {
		loc, err := time.LoadLocation(z)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			day := strings.Fields(e)[0]
			hms := strings.Fields(e)[1]
			d, _ := time.ParseInLocation("2006-01-02", day, loc)
			var b time.Time
			if hms == "24:00:00" {
				b = d.AddDate(0, 0, 1)
			} else {
				hh := int(hms[0]-'0')*10 + int(hms[1]-'0')
				b = time.Date(d.Year(), d.Month(), d.Day(), hh, 0, 0, 0, loc)
			}
			for _, ga := range gaps {
				for _, gb := range gaps {
					add(b.Add(-ga))
					add(b.Add(gb))
				}
			}
		}
	}
	// identical timestamps, extremes
	same := time.Date(2026, 5, 5, 5, 5, 5, 0, time.UTC)
	add(same)
	add(same)
	add(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC))
	add(time.Date(2100, 12, 31, 23, 59, 59, 0, time.UTC))
	return out
}
