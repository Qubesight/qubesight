// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// "See in report" from the Performance dashboard: the dashboard's number and the report's row count must be the same (response time buckets "range:", measured
// queries, day x hour cell "local_dow_hour", command). The UI's mapping is ui/src/components/dashboards/perfDrill.ts.
func TestPerformanceDrillReportsMatchDashboard(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	NewAssurance(gm)
	const zone = "Europe/Istanbul"
	db.SetDisplayZone(zone)
	base := time.Now().UTC().AddDate(0, 0, -2).Truncate(24 * time.Hour)
	at := func(h, m int) string {
		return base.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute).Format("2006-01-02 15:04:05")
	}
	evs := []testEvent{
		{ts: at(8, 1), verb: "SELECT", sql: "SELECT 1", responseTime: "5"},
		{ts: at(8, 2), verb: "SELECT", sql: "SELECT 2", responseTime: "50"},
		{ts: at(8, 3), verb: "UPDATE", sql: "UPDATE t SET a=1", responseTime: "99.9"},
		{ts: at(8, 4), verb: "SELECT", sql: "SELECT 3", responseTime: "500"},
		{ts: at(21, 5), verb: "DELETE", sql: "DELETE FROM t", responseTime: "5000"},
		{ts: at(21, 6), verb: "SELECT", sql: "SELECT 4", responseTime: "30000"},
		{ts: at(22, 7), verb: "SELECT", sql: "SELECT 5", responseTime: "90000"},
		{ts: at(22, 8), verb: "SELECT", sql: "SELECT 6", responseTime: "0"},
		{ts: at(22, 9), verb: "UPDATE", sql: "UPDATE t SET a=2"},
		// The same verb in a different case (the source writes lowercase): Command Distribution counts it in one row, "See in report" finds both.
		// No response time (the buckets do not change); at hour 08:0x (no new heat cell is opened).
		{ts: at(8, 10), verb: "select", sql: "select 7"},
		{ts: at(8, 11), verb: "grant", sql: "grant select on t to b"},
		{ts: at(8, 12), verb: "GRANT", sql: "GRANT SELECT ON t TO c"},
	}
	for i := range evs {
		evs[i].user, evs[i].ip = "ALI", "10.0.0.1"
	}
	insertEvents(t, conn, evs)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rg := dashRange{From: now.AddDate(0, 0, -7).Truncate(time.Hour), To: now.Truncate(time.Hour).Add(time.Hour), Hours: 168, Key: "h168", Zone: zone}
	dash, err := gm.buildOptimizationDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	rows := func(params map[string]any) int {
		t.Helper()
		params["request_type"] = sqlOnly
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
			"from_date": rg.From.Format("2006-01-02T15:04:05.000Z"), "to_date": rg.To.Format("2006-01-02T15:04:05.000Z"),
			"fetch_size": 500, "index_from": 1, "parameters": params, "sort_column": "time", "sort_order": "DESC"})
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var out struct {
			Data  []map[string]any `json:"data"`
			Error string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error != "" {
			t.Fatalf("rapor %v: %v %s", params, err, w.Body.String())
		}
		return len(out.Data)
	}

	edges := []string{"1", "10", "100", "1000", "10000", "60000", "2000000001"}
	buckets := dash["rt_buckets"].([]map[string]interface{})
	wantBuckets := []uint64{1, 2, 1, 1, 1, 1}
	for i, b := range buckets {
		n := b["count"].(uint64)
		if n != wantBuckets[i] {
			t.Fatalf("kova %d: pano %d, beklenen %d", i, n, wantBuckets[i])
		}
		if got := rows(map[string]any{"response_time": "range:" + edges[i] + ".." + edges[i+1]}); uint64(got) != n {
			t.Fatalf("kova %s: pano %d, rapor %d", b["label"], n, got)
		}
	}
	measured := dash["rt"].(map[string]interface{})["measured"].(uint64)
	if got := rows(map[string]any{"response_time": "range:1..2000000001"}); measured != 7 || uint64(got) != measured {
		t.Fatalf("ölçülen: pano %d, rapor %d", measured, got)
	}

	// Day x hour cells in the display time zone (08:0x UTC = 11:0x Istanbul; 21:0x UTC = 00:0x the next day; 22:0x = 01:0x).
	type cell struct {
		Dow   uint8  `json:"dow"`
		Hour  uint8  `json:"hour"`
		Count uint64 `json:"count"`
	}
	raw, _ := json.Marshal(dash["heat"])
	var heat []cell
	_ = json.Unmarshal(raw, &heat)
	if len(heat) != 3 {
		t.Fatalf("ısı hücreleri: %+v", heat)
	}
	for _, c := range heat {
		if got := rows(map[string]any{"local_dow_hour": fmt.Sprintf("=%d:%d", c.Dow, c.Hour)}); uint64(got) != c.Count {
			t.Fatalf("hücre %d:%d: pano %d, rapor %d", c.Dow, c.Hour, c.Count, got)
		}
	}

	// The command filter as in the UI (perfDrill.ts verbReport): case-insensitive exact match.
	verbCounts := map[string]uint64{}
	for _, v := range dash["verbs"].([]dashNameCount) {
		if v.Name != strings.ToUpper(v.Name) {
			t.Fatalf("komut dağılımında küçük harfli satır: %q", v.Name)
		}
		verbCounts[v.Name] = v.Count
		if got := rows(map[string]any{"verb": "~(?i)^" + regexp.QuoteMeta(v.Name) + "$"}); uint64(got) != v.Count {
			t.Fatalf("komut %s: pano %d, rapor %d", v.Name, v.Count, got)
		}
	}
	if verbCounts["SELECT"] != 7 || verbCounts["GRANT"] != 2 {
		t.Fatalf("komut sayıları (SELECT 7, GRANT 2 beklenir): %v", verbCounts)
	}
	// The activity dictionary (user x command) with the same key too.
	for _, p := range dash["user_activities"].([]map[string]interface{}) {
		if v := p["verb"].(string); v != strings.ToUpper(v) {
			t.Fatalf("aktivite sözlüğünde küçük harfli komut: %v", p)
		}
	}

	// An invalid day x hour filter returns 400 (the report does not widen without the filter).
	body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
		"from_date": rg.From.Format("2006-01-02T15:04:05.000Z"), "to_date": rg.To.Format("2006-01-02T15:04:05.000Z"),
		"fetch_size": 10, "index_from": 1, "parameters": map[string]any{"local_dow_hour": "=9:99"}})
	w := httptest.NewRecorder()
	gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
	if w.Code != 400 {
		t.Fatalf("geçersiz local_dow_hour: HTTP %d %s", w.Code, w.Body.String())
	}
}

// Access and Activity -> Query Type card and list: the verb is converted to upper case and counted (SELECT and select are one row); every row of the list
// finds the same number of events with the UI's "See in report" (Tüm Aktivite (Özet), verb ~(?i)^VERB$ — lib/verbFilter.ts); the card counts the same as the list.
func TestAuditVerbListMatchesReport(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	NewAssurance(gm)
	base := time.Now().UTC().AddDate(0, 0, -2).Truncate(24 * time.Hour)
	at := func(m int) string {
		return base.Add(9*time.Hour + time.Duration(m)*time.Minute).Format("2006-01-02 15:04:05")
	}
	evs := []testEvent{
		{ts: at(1), verb: "SELECT", sql: "SELECT 1"},
		{ts: at(2), verb: "SELECT", sql: "SELECT 2"},
		{ts: at(3), verb: "select", sql: "select 3"},
		{ts: at(4), verb: "Select", sql: "Select 4"},
		{ts: at(5), verb: "SELECT INTO", sql: "SELECT INTO t2 FROM t"},
		{ts: at(6), verb: "grant", sql: "grant select on t to b"},
		{ts: at(7), verb: "GRANT", sql: "GRANT SELECT ON t TO c"},
		{ts: at(8), verb: "UPDATE", sql: "UPDATE t SET a=1"},
	}
	for i := range evs {
		evs[i].reqType, evs[i].user, evs[i].ip, evs[i].db = "DB_SQL", "ALI", "10.0.0.1", "SALES"
	}
	insertEvents(t, conn, evs)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rg := dashRange{From: now.AddDate(0, 0, -7).Truncate(time.Hour), To: now.Truncate(time.Hour).Add(time.Hour)}
	from, to := rg.From.Format(time.RFC3339), rg.To.Format(time.RFC3339)
	d, err := gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?list=verbs&limit=500&from="+from+"&to="+to, nil))
	if rec.Code != 200 {
		t.Fatalf("liste: %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Total uint64          `json:"total"`
		Items []dashNameCount `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	got := map[string]uint64{}
	for _, it := range list.Items {
		if it.Name != strings.ToUpper(it.Name) {
			t.Fatalf("sorgu tipi listesinde küçük harfli satır: %+v", list.Items)
		}
		got[it.Name] = it.Count
	}
	if got["SELECT"] != 4 || got["GRANT"] != 2 || got["SELECT INTO"] != 1 || got["UPDATE"] != 1 || len(got) != 4 {
		t.Fatalf("sorgu tipleri (SELECT 4, GRANT 2, SELECT INTO 1, UPDATE 1 beklenir): %v", got)
	}
	if qt := d["summary"].(map[string]interface{})["query_types"].(uint64); qt != list.Total || qt != 4 {
		t.Fatalf("Sorgu Tipi kartı %d, liste %d (4 beklenir)", qt, list.Total)
	}
	for _, it := range list.Items {
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "Tüm Aktivite (Özet)",
			"from_date": rg.From.Format("2006-01-02T15:04:05.000Z"), "to_date": rg.To.Format("2006-01-02T15:04:05.000Z"),
			"fetch_size": 500, "index_from": 1, "parameters": map[string]any{"verb": "~(?i)^" + regexp.QuoteMeta(it.Name) + "$"},
			"sort_column": "time", "sort_order": "DESC"})
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var out struct {
			Data  []map[string]any `json:"data"`
			Error string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error != "" {
			t.Fatalf("rapor %s: %v %s", it.Name, err, w.Body.String())
		}
		if uint64(len(out.Data)) != it.Count {
			t.Fatalf("sorgu tipi %s: liste %d, rapor %d", it.Name, it.Count, len(out.Data))
		}
	}
}
