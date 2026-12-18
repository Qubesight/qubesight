// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// A single "unknown client" label: the dashboard list, the "See in report" filter and the report count mode give the SAME row with the same count; real local values such as "local machine"
// stay separate; the row total holds the event total.
func TestClientLabelListDrilldownAndAggregateAgree(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	ips := map[string]int{"": 2, "Unknown": 4, "(none)": 1, "N/A": 1, "local machine": 3, "localhost": 1, "10.0.0.1": 5}
	var evs []testEvent
	n := 0
	for ip, c := range ips {
		for k := 0; k < c; k++ {
			n++
			evs = append(evs, testEvent{ts: fmt.Sprintf("2026-10-01 10:%02d:%02d", n/60, n%60), reqType: "DB_SQL", user: "u", verb: "SELECT", sql: "SELECT 1", db: "d", ip: ip})
		}
	}
	insertEvents(t, conn, evs)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	win := "&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z"
	rec := httptest.NewRecorder()
	gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?list=clients&limit=500"+win, nil))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var p struct {
		Items []dashNameCount `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &p)
	got := map[string]uint64{}
	var sum uint64
	for _, it := range p.Items {
		got[it.Name] = it.Count
		sum += it.Count
	}
	want := map[string]uint64{db.UnknownClient: 8, "local machine": 3, "localhost": 1, "10.0.0.1": 5}
	if len(got) != len(want) {
		t.Fatalf("liste %v, beklenen %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("liste %v, beklenen %v", got, want)
		}
	}
	if sum != uint64(n) {
		t.Fatalf("satır toplamı %d, olay %d", sum, n)
	}
	// The dashboard's top list uses the same keys as the list.
	d, err := gm.buildAuditDash(ctx, dashRange{From: parseTS(t, "2026-10-01 00:00:00"), To: parseTS(t, "2026-10-02 00:00:00")})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range d["top_clients"].([]dashNameCount) {
		if got[it.Name] != it.Count {
			t.Fatalf("pano %+v listede yok: %v", it, got)
		}
	}
	// The "See in report" filter (the regular expression the UI sends) gives the exact count on the raw table; "local machine" the exact-match count.
	var drill, local uint64
	if err := conn.QueryRow(ctx, `SELECT countIf(match(client_ip, ?)), countIf(client_ip = 'local machine') FROM global_db_activity_logs`, db.UnknownClientRegex()).Scan(&drill, &local); err != nil {
		t.Fatal(err)
	}
	if drill != got[db.UnknownClient] || local != got["local machine"] {
		t.Fatalf("süzgeç %d (liste %d), local %d (liste %d)", drill, got[db.UnknownClient], local, got["local machine"])
	}
	// Report count mode: the fast path (summary) and the raw path give the same label and count.
	agg := func(q string) map[string]uint64 {
		rows, err := conn.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		m := map[string]uint64{}
		for rows.Next() {
			var k string
			var c uint64
			if err := rows.Scan(&k, &c); err != nil {
				t.Fatal(err)
			}
			m[k] = c
		}
		return m
	}
	rawAgg := agg("SELECT " + aggDims["client"].expr + " AS k, toUInt64(sum(event_count)) FROM global_db_activity_logs GROUP BY k")
	fq, _, ok := aggFastSource("client", nil)
	if !ok {
		t.Fatal("hızlı yol yok")
	}
	fastAgg := agg("SELECT k, c FROM (" + fq + ")")
	for k, v := range want {
		if rawAgg[k] != v || fastAgg[k] != v {
			t.Fatalf("%s: ham %d, özet %d, beklenen %d (%v / %v)", k, rawAgg[k], fastAgg[k], v, rawAgg, fastAgg)
		}
	}
	// The assistant's "most client" expression is the same key.
	ask := agg("SELECT " + askGroupExprs["client"] + " AS k, toUInt64(sum(event_count)) FROM global_db_activity_logs GROUP BY k")
	for k, v := range want {
		if ask[k] != v {
			t.Fatalf("asistan %s: %d, beklenen %d", k, ask[k], v)
		}
	}
	// The home page list (raw path) and the "All" window use the same key.
	dim, err := gm.Repo.GetDashboardDimension(ctx, "clients", 9999, 1, 100, "", true)
	if err != nil {
		t.Fatal(err)
	}
	gotDim := map[string]uint64{}
	for _, it := range dim.Items {
		gotDim[it.Name] = it.Count
	}
	// An empty client is not counted in this window (the raw column is empty): unknown = 8 - 2 empty.
	if gotDim[db.UnknownClient] != 6 || gotDim["local machine"] != 3 || len(gotDim) != 4 {
		t.Fatalf("boyut listesi %v", gotDim)
	}
}

// Activity Summary (the pre-summary path): "Unknown", "(none)" and "N/A" are a single row; "local machine" separate; an empty client is not in the summary (column-level restriction).
// Session connection events are also counted (4 failed logins like "Unknown").
func TestClientLabelHomeOverview(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.Repo.EnsureAggregateTables(ctx); err != nil {
		t.Fatal(err)
	}
	var evs []testEvent
	add := func(ip, rt string, c int) {
		for k := 0; k < c; k++ {
			evs = append(evs, testEvent{tsAgo: 30 * time.Minute, receivedAgo: 2 * time.Minute, reqType: rt, user: "u", db: "d", ip: ip, source: "filebeat:x"})
		}
	}
	add("Unknown", "SESSION_CONNECT", 4)
	add("(none)", "DB_SQL", 1)
	add("N/A", "DB_SQL", 1)
	add("local machine", "DB_SQL", 3)
	add("10.0.0.1", "DB_SQL", 2)
	insertEvents(t, conn, evs)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	gm.Repo.InvalidateDashCache()
	ov, err := gm.Repo.GetDashboardOverview(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]uint64{}
	for _, c := range ov.TopClients {
		got[c.Name] = c.Count
	}
	if len(got) != 3 || got[db.UnknownClient] != 6 || got["local machine"] != 3 || got["10.0.0.1"] != 2 {
		t.Fatalf("top clients %+v", ov.TopClients)
	}
	if ov.TopClients[0].Name != db.UnknownClient {
		t.Fatalf("sıra: %+v", ov.TopClients)
	}
}
