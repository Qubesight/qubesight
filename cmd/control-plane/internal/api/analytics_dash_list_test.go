// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The inventory list is in the same scope as the first 10 on the dashboard (the first 10 rows are exactly the same), and also gives more than 10; search, page and CSV.
func TestDashListMatchesAuditTopListsAndPages(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	var evs []testEvent
	// 12 users (u00...u11), u00 the most; each in a separate database and client; the "?" user is not counted.
	for i := 0; i < 12; i++ {
		for k := 0; k <= 12-i; k++ {
			evs = append(evs, testEvent{ts: fmt.Sprintf("2026-10-01 10:%02d:%02d", i, k), reqType: "DB_SQL", user: fmt.Sprintf("u%02d", i), verb: "SELECT",
				sql: "SELECT 1 FROM t", objects: fmt.Sprintf("public.tab%02d", i), db: fmt.Sprintf("DB%02d", i), ip: fmt.Sprintf("10.0.0.%d", i+1)})
		}
	}
	evs = append(evs, testEvent{ts: "2026-10-01 11:00:00", reqType: "DB_SQL", user: "?", verb: "SELECT", sql: "SELECT 2", db: "?", ip: "10.0.0.99"})
	// Login attempts and errors (Login Analysis, Most Frequent Errors).
	evs = append(evs,
		testEvent{ts: "2026-10-01 12:00:00", reqType: "SESSION_CONNECT", user: "u01", ip: "10.0.0.2", sessionID: "s1"},
		testEvent{ts: "2026-10-01 12:01:00", reqType: "SESSION_CONNECT", user: "bob", ip: "10.0.0.7", succeeded: "0", sessionID: "s2"},
		testEvent{ts: "2026-10-01 12:02:00", reqType: "EXCEPTION", user: "u01", ip: "10.0.0.2", succeeded: "FALSE", sessionID: "s1", rule: "SQL_ERROR", errText: "ORA-00942: table or view does not exist"},
	)
	insertEvents(t, conn, evs)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	win := "&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z"
	rg := dashRange{From: parseTS(t, "2026-10-01 00:00:00"), To: parseTS(t, "2026-10-02 00:00:00")}
	d, err := gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	type page struct {
		Total uint64          `json:"total"`
		Items []dashNameCount `json:"items"`
		From  string          `json:"from"`
	}
	get := func(qs string) page {
		t.Helper()
		rec := httptest.NewRecorder()
		gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?"+qs+win, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", qs, rec.Code, rec.Body.String())
		}
		var p page
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		return p
	}
	for list, key := range map[string]string{"dbs": "top_dbs", "users": "top_users", "objects": "top_objects", "clients": "top_clients"} {
		top := d[key].([]dashNameCount)
		p := get("list=" + list + "&limit=500")
		if len(top) != 10 || p.Total < 12 || len(p.Items) != int(p.Total) {
			t.Fatalf("%s: pano %d satır, liste toplam %d / %d satır", list, len(top), p.Total, len(p.Items))
		}
		for i := range top {
			if top[i] != p.Items[i] {
				t.Fatalf("%s: %d. satır panoda %+v, listede %+v", list, i, top[i], p.Items[i])
			}
		}
		if p.From != "2026-10-01T00:00:00Z" {
			t.Fatalf("%s: pencere %s", list, p.From)
		}
	}
	// The other lists start in the same order as on the dashboard.
	for list, key := range map[string]string{"errors": "top_errors", "log_sources": "by_source", "devices": "by_device", "logins": "logins_by_user", "failed_logins": "failed_logins_by_user"} {
		top := d[key].([]dashNameCount)
		p := get("list=" + list + "&limit=500")
		if len(top) == 0 || int(p.Total) < len(top) {
			t.Fatalf("%s: pano %+v, liste %+v", list, top, p)
		}
		for i := range top {
			if top[i] != p.Items[i] {
				t.Fatalf("%s: %d. satır panoda %+v, listede %+v", list, i, top[i], p.Items[i])
			}
		}
	}
	if p := get("list=failed_logins"); p.Total != 1 || p.Items[0] != (dashNameCount{"bob", 1}) {
		t.Fatalf("başarısız girişler: %+v", p)
	}
	// FB1 (2.0.139): the "Successful logins" tile opens a list with the tile's exact filter (no failed attempts); its sum is the tile.
	if p := get("list=logins_ok&limit=500"); p.Total != 1 || p.Items[0] != (dashNameCount{"u01", 1}) || d["logins_ok"].(uint64) != 1 {
		t.Fatalf("successful logins list: %+v tile %v", p, d["logins_ok"])
	}
	if p := get("list=verbs"); p.Total != d["summary"].(map[string]interface{})["query_types"].(uint64) {
		t.Fatalf("sorgu tipleri kartla aynı sayıda olmalı: %+v %v", p, d["summary"])
	}
	// Sessions: the session of the "?" user is in the "(unknown)" row (the card counts it too).
	if p := get("list=sessions"); p.Total != 14 || !slices.ContainsFunc(p.Items, func(x dashNameCount) bool { return x.Name == "(bilinmeyen)" }) {
		t.Fatalf("oturumlar: %+v", p)
	}
	// The fixed key of the SQL class distribution slices (the UI slice links to the report).
	b, _ := json.Marshal(d["sql_classes"])
	if !strings.Contains(string(b), `"key":"SELECT"`) || !strings.Contains(string(b), `"key":"LOGIN"`) || !strings.Contains(string(b), `"key":"ERROR"`) {
		t.Fatalf("sınıf anahtarları: %s", b)
	}
	// u01: 12 SQL + session + error = 14 events; bob only a failed login; "?" is not counted.
	if p := get("list=users"); p.Total != 13 || p.Items[0] != (dashNameCount{"u01", 14}) || p.Items[1] != (dashNameCount{"u00", 13}) {
		t.Fatalf("kullanıcılar ('?' sayılmaz): %+v", p)
	}
	if p := get("list=users&limit=5&offset=10"); p.Total != 13 || len(p.Items) != 3 || p.Items[0].Name != "u10" || p.Items[2].Name != "bob" {
		t.Fatalf("sayfa: %+v", p)
	}
	if p := get("list=dbs&q=db0"); p.Total != 10 {
		t.Fatalf("arama (büyük/küçük harf duyarsız): %+v", p)
	}
	// CSV: all of them, no page limit.
	rec := httptest.NewRecorder()
	gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?list=clients&format=csv&limit=1"+win, nil))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || !strings.Contains(rec.Header().Get("Content-Disposition"), "qubesight-clients-20261001T00-20261002T00.csv") {
		t.Fatalf("CSV başlıkları: %d %v", rec.Code, rec.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rec.Body.String(), "\xef\xbb\xbf"))).ReadAll()
	if err != nil || len(rows) != 14 || rows[0][0] != "name" || rows[1][0] != "10.0.0.1" || rows[1][1] != "13" {
		t.Fatalf("CSV: %v %v", rows, err)
	}
	for _, bad := range []string{"list=x", ""} {
		rec := httptest.NewRecorder()
		gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?"+bad, nil))
		if rec.Code != 400 {
			t.Fatalf("%q: %d", bad, rec.Code)
		}
	}
}
