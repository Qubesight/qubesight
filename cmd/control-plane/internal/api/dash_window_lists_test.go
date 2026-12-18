// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// "Top Errors" / "Accessed Objects" give the count of the window shown (lab 2026-12-02: "Last 24 hours" counted the whole of the previous UTC day,
// 123 errors instead of 99, sys.columns 13 instead of 26). The window starts and ends in the middle of a day: events of the same UTC day outside the window are not counted.
func TestDashErrorAndObjectListsCountExactlyTheWindow(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	errTxt := "LOGIN_FAILED: Login failed for user 'usera01'."
	evs := []testEvent{}
	add := func(ts string, n int) {
		for i := 0; i < n; i++ {
			evs = append(evs,
				testEvent{ts: ts, reqType: "EXCEPTION", user: "usera01", succeeded: "FALSE", errText: errTxt, db: "master"},
				testEvent{ts: ts, reqType: "DB_SQL", user: "app", verb: "SELECT", sql: "SELECT * FROM sys.columns", objects: "sys.columns", db: "master"})
		}
	}
	// Window 2026-10-01 12:00 - 2026-10-02 12:00 (UTC). In the middle of a day: 06:00 the previous day (outside, same UTC day) and 20:00 the next day (outside, same UTC day).
	add("2026-10-01 06:00:00", 3)
	add("2026-10-01 14:00:00", 2)
	add("2026-10-02 03:00:00", 4)
	add("2026-10-02 20:00:00", 5)
	insertEvents(t, conn, evs)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rg := dashRange{From: parseTS(t, "2026-10-01 12:00:00"), To: parseTS(t, "2026-10-02 12:00:00"), Custom: true}
	d, err := gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	errs, objs := d["top_errors"].([]dashNameCount), d["top_objects"].([]dashNameCount)
	if len(errs) != 1 || errs[0].Count != 6 {
		t.Fatalf("hata listesi %+v, penceredeki 6 olay bekleniyordu (gün özeti 14 verirdi)", errs)
	}
	if len(objs) != 1 || objs[0].Count != 6 {
		t.Fatalf("nesne listesi %+v, penceredeki 6 olay bekleniyordu (gün özeti 14 verirdi)", objs)
	}
	if d["day_lists"].(bool) {
		t.Fatalf("kısa pencere ham okunur, day_lists false olmalı")
	}
	// The same count matches the failed-login card of the same window.
	if failed := d["logins_failed"].(uint64); failed != 6 {
		t.Fatalf("başarısız giriş kartı %d, 6 bekleniyordu", failed)
	}
	// The "All" list gives the same count too.
	for list, want := range map[string]uint64{"errors": 6, "objects": 6} {
		rec := httptest.NewRecorder()
		gm.DashListHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/list?list="+list+"&from=2026-10-01T12:00:00Z&to=2026-10-02T12:00:00Z", nil))
		var p struct {
			Items    []dashNameCount `json:"items"`
			DayBased bool            `json:"day_based"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != 200 {
			t.Fatalf("%s: %d %s", list, rec.Code, rec.Body.String())
		}
		if len(p.Items) != 1 || p.Items[0].Count != want || p.DayBased {
			t.Fatalf("%s: %+v day_based=%v, bekleneni %d", list, p.Items, p.DayBased, want)
		}
	}
	// A long window (7 days) is read from the daily summary and reports it: whole UTC days (14 events).
	long := dashRange{From: parseTS(t, "2026-09-26 12:00:00"), To: parseTS(t, "2026-10-03 12:00:00"), Custom: true}
	d, err = gm.buildAuditDash(ctx, long)
	if err != nil {
		t.Fatal(err)
	}
	errs = d["top_errors"].([]dashNameCount)
	if len(errs) != 1 || errs[0].Count != 14 || !d["day_lists"].(bool) {
		t.Fatalf("uzun pencere: %+v day_lists=%v, günlük özetten 14 ve ipucu bekleniyordu", errs, d["day_lists"])
	}
	// If the raw table is empty (retention deleted) the short window falls back to the daily summary.
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE 1 SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	d, err = gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	errs = d["top_errors"].([]dashNameCount)
	if len(errs) != 1 || errs[0].Count != 14 || !d["day_lists"].(bool) {
		t.Fatalf("ham silinince: %+v day_lists=%v, günlük özet 14 ve ipucu bekleniyordu", errs, d["day_lists"])
	}
}
