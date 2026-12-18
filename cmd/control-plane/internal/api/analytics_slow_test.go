// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Slowest queries: in the detail, who, when, from where, on which server/database and the source of the duration (the archive's full SQL record, the average of an access record
// without full SQL, or the duration the source reported).
func TestSlowestQueriesCarryWhoWhereAndDurationSource(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	ensureRestoreColumnsForTest(t, conn)
	day := func(hm string) string {
		return time.Now().UTC().AddDate(0, 0, -2).Format("2006-01-02") + " " + hm + ":00"
	}
	insertEvents(t, conn, []testEvent{
		{ts: day("10:00"), user: "SYS", ip: "10.0.0.1", db: "ORCL", verb: "SELECT", sql: "select 1 from dual", serverIP: "10.9.0.1", program: "sqlplus",
			source: "restore:collector1", responseTime: "2155000", recordsAffected: "12"},
		{ts: day("10:05"), reqType: "DB_ACCESS", user: "APP", ip: "10.0.0.2", db: "ORCL", verb: "UPDATE", sql: "UPDATE t SET a = ?", serverIP: "10.9.0.1",
			source: "restore:collector1", responseTime: "900000", eventCount: 40},
		{ts: day("10:10"), user: "WEB", ip: "10.0.0.3", db: "SHOP", verb: "SELECT", sql: "SELECT * FROM orders", serverIP: "10.9.0.2", source: "filebeat:web", responseTime: "5000"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := gm.buildOptimizationDash(ctx, dashRange{From: time.Now().UTC().AddDate(0, 0, -7), To: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(d["slowest_queries"])
	var slow []map[string]any
	if err := json.Unmarshal(raw, &slow); err != nil || len(slow) != 3 {
		t.Fatalf("en yavaş sorgular: %s", raw)
	}
	want := []struct{ user, ip, server, program, src, rec string }{
		{"SYS", "10.0.0.1", "10.9.0.1", "sqlplus", "archive_sql", "12"},
		{"APP", "10.0.0.2", "10.9.0.1", "", "archive_avg", ""},
		{"WEB", "10.0.0.3", "10.9.0.2", "", "reported", ""},
	}
	for i, w := range want {
		s := slow[i]
		if s["user"] != w.user || s["ip"] != w.ip || s["server"] != w.server || s["program"] != w.program || s["rt_source"] != w.src || s["records_affected"] != w.rec || s["db"] == "" || s["time"] == "" {
			t.Fatalf("%d. sorgu: %+v (beklenen %+v)", i+1, s, w)
		}
	}
	if slow[0]["rt_ms"].(float64) != 2155000 || slow[0]["response_time"] != "2155000" || slow[0]["source"] != "restore:collector1" {
		t.Fatalf("süre ve kaynak: %+v", slow[0])
	}
	if slow[1]["event_count"].(float64) != 40 {
		t.Fatalf("erişim kaydının yürütme sayısı: %+v", slow[1])
	}
}
