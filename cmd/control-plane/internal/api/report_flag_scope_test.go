// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// B1 (2.0.139 round 8): a stored flag column (MATERIALIZED) used over a "SELECT *" subquery gave "Unknown identifier is_failed". Rule:
// a flag column is allowed only on the base table or in a subquery that selects them explicitly; otherwise the computed expression runs.

func TestColdSubSelectsFlags(t *testing.T) {
	hot := "SELECT *" + flagUnionHot() + " FROM global_db_activity_logs FINAL WHERE sql_timestamp >= 1"
	cold := "SELECT a" + flagUnionCold() + " FROM x WHERE 1"
	for sub, want := range map[string]bool{
		hot:                     true,
		hot + coldHotSep + cold: true,
		cold:                    true,
		"SELECT * FROM global_db_activity_logs FINAL WHERE 1":                     false,
		hot + coldHotSep + "SELECT a FROM x":                                      false,
		"SELECT * FROM global_db_activity_logs FINAL WHERE 1" + coldHotSep + cold: false,
	} {
		if got := coldSubSelectsFlags(sub); got != want {
			t.Errorf("coldSubSelectsFlags(%.80q) = %v, beklenen %v", sub, got, want)
		}
	}
	if !coldCtxHasFlags(context.Background()) {
		t.Error("yeniden yazıcı yokken taban tablo: bayrak kullanılabilir olmalı")
	}
}

// TestReportsWithFlagsOverEveryColdWrapper: every starter template, default audit report and every filter that can use flags; on the base table, in the pruned
// hot-only subquery, in the hot+cold union and in a subquery that does not select flags (old) (fallback) gives the same rows and gives no error.
func TestReportsWithFlagsOverEveryColdWrapper(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := gm.ReportCatalog.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ReportCatalog.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	applyCommandOverrides(nil)
	if !EnsureFlagColumns(ctx, conn) {
		t.Fatal("EnsureFlagColumns")
	}
	flagCapCache.Delete(gm)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(m int) string { return now.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05.000") }
	var evs []testEvent
	for i, r := range flagRows {
		if r.source != "live" && r.source != "native_audit" && r.source != "cloudwatch" && r.source != "das" {
			continue // a restore row would close the flag scope; this test runs with the scope OPEN
		}
		evs = append(evs, testEvent{ts: at(100 - i), reqType: []string{"DB_SQL", "DB_ACCESS", "EXCEPTION", "SESSION_CONNECT", "SESSION_DISCONNECT"}[i%5], user: "u" + string(rune('a'+i)), ip: "10.0.0.1",
			verb: r.verb, sql: r.sql, objects: r.objects, succeeded: r.succeeded, errText: r.errText, sessionID: "S" + string(rune('a'+i%4)), source: r.source})
	}
	insertEvents(t, conn, evs)
	if sc := gm.flagScope(ctx); !sc.SQL || !sc.Failed || !sc.Object || !sc.Class {
		t.Fatalf("kapsam açık olmalı: %+v", sc)
	}

	cut := now.Add(-50 * time.Minute).Format("2006-01-02 15:04:05")
	hotCond := "sql_timestamp >= toDateTime64('2000-01-01 00:00:00', 3, 'UTC')"
	unionSub := func(withFlags bool) string {
		hf, cf := "", ""
		if withFlags {
			hf, cf = flagUnionHot(), flagUnionCold()
		}
		return "SELECT *" + hf + " FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64('" + cut + "', 3, 'UTC')" + coldHotSep +
			"SELECT *" + cf + " FROM (SELECT * FROM global_db_activity_logs WHERE sql_timestamp < toDateTime64('" + cut + "', 3, 'UTC'))"
	}
	modes := []struct {
		name string
		set  func()
	}{
		{"taban", func() { gm.ColdSource, gm.ColdPrune = nil, nil }},
		{"budanmis-yalniz-sicak", func() {
			gm.ColdSource = func(context.Context, time.Time, time.Time) (string, bool) { return "", false }
			gm.ColdPrune = func(context.Context, time.Time, time.Time, []string, []any) (*coldPrune, bool) {
				return &coldPrune{hotCond: hotCond}, true
			}
		}},
		{"sicak+soguk", func() {
			gm.ColdSource = func(context.Context, time.Time, time.Time) (string, bool) { return unionSub(true), true }
			gm.ColdPrune = nil
		}},
		{"sicak+soguk+budama", func() {
			gm.ColdSource = func(context.Context, time.Time, time.Time) (string, bool) { return unionSub(true), true }
			gm.ColdPrune = func(context.Context, time.Time, time.Time, []string, []any) (*coldPrune, bool) {
				return &coldPrune{hotCond: hotCond}, true
			}
		}},
		// Table mode (coldtier_tableread.go): proven days are in a third branch "older than the hot boundary but read from the table"; this branch also selects the flag columns explicitly (B1).
		{"sicak+tablo+soguk-karisik", func() {
			days := map[string]bool{now.Format("20060102"): true}
			gm.ColdSource = func(context.Context, time.Time, time.Time) (string, bool) {
				return "SELECT *" + flagUnionHot() + " FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64('" + cut + "', 3, 'UTC')" + coldHotSep +
					tableSection(flagUnionHot(), cut, days) + coldHotSep +
					"SELECT *" + flagUnionCold() + " FROM (SELECT * FROM global_db_activity_logs WHERE sql_timestamp < toDateTime64('" + cut + "', 3, 'UTC') AND toYYYYMMDD(sql_timestamp, 'UTC') != " + now.Format("20060102") + ")", true
			}
			gm.ColdPrune = nil
		}},
		{"sicak+tablo-tamami", func() {
			days := map[string]bool{now.Format("20060102"): true, now.AddDate(0, 0, -1).Format("20060102"): true}
			gm.ColdSource = func(context.Context, time.Time, time.Time) (string, bool) {
				return "SELECT *" + flagUnionHot() + " FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64('" + cut + "', 3, 'UTC')" + coldHotSep +
					tableSection(flagUnionHot(), cut, days), true
			}
			gm.ColdPrune = nil
		}},
		{"bayraksiz-alt-sorgu-geri-dusus", func() { // a source that does not select flags: the request must run again with computed expressions
			gm.ColdSource = func(context.Context, time.Time, time.Time) (string, bool) { return unionSub(false), true }
			gm.ColdPrune = nil
		}},
	}
	t.Cleanup(func() { gm.ColdSource, gm.ColdPrune = nil, nil; InvalidateReportExecCache() })

	type result struct {
		Data   []map[string]any `json:"data"`
		Total  any              `json:"total_count"`
		Err    string           `json:"error"`
		Status string           `json:"status"`
	}
	run := func(name string, params map[string]any, countOnly, progressive bool) result {
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": name,
			"from_date": now.Add(-3 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": 100, "index_from": 1, "parameters": params, "progressive": progressive, "count_only": countOnly}
		b, _ := json.Marshal(body)
		InvalidateReportExecCache()
		for attempt := 0; ; attempt++ {
			w := httptest.NewRecorder()
			gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
			var out result
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s: %v %.300s", name, err, w.Body.String())
			}
			if !countOnly || out.Status != "pending" || attempt >= 60 {
				return out
			}
			time.Sleep(150 * time.Millisecond) // the count is in the background; a ClickHouse error shows at the next poll
		}
	}
	type job struct {
		name   string
		params map[string]any
	}
	var jobs []job
	for i, defs := range [][]ReportDefinition{starterReportTemplates(), defaultAuditReportTemplates()} {
		for _, d := range defs {
			params := map[string]any{}
			for _, sp := range d.SavedParams {
				params[sp.Key] = sp.Value
			}
			name := d.Name
			if i == 1 {
				name = "Tüm Aktivite (Özet)"
			}
			jobs = append(jobs, job{name, params})
		}
	}
	for _, kv := range [][2]string{
		{"command_class", "=SELECT"}, {"command_class", "=DDL"}, {"command_class", "~^(DDL|DML)$"}, {"command_class", "!=DML"},
		{"outcome", "=failed"}, {"outcome", "=bogus"}, {"sql_query", `~\S`}, {"objects", "~."}, {"objects", "=t"},
	} {
		jobs = append(jobs, job{"Tüm Aktivite (Özet)", map[string]any{kv[0]: kv[1]}})
	}
	jobs = append(jobs, job{"Hatalar ve Başarısız İşlemler", map[string]any{"outcome": "=failed"}})
	jobs = append(jobs, job{"Tüm Aktivite (Özet)", map[string]any{"command_class": "=DML", "outcome": "=failed", "objects": "~.", "sql_query": `~\S`}})

	base := make([][2]result, len(jobs))
	for mi, m := range modes {
		m.set()
		for i, j := range jobs {
			for _, progressive := range []bool{false, true} {
				got := run(j.name, j.params, false, progressive)
				pi := 0
				if progressive {
					pi = 1
				}
				if mi == 0 {
					base[i][pi] = got
					continue
				}
				if base[i][pi].Err != "" {
					continue // the base also gives an error (e.g. a group that does not exist in this database): not the subject of this test
				}
				if got.Err != "" {
					t.Errorf("[%s] %s %v progressive=%v: hata: %.300s", m.name, j.name, j.params, progressive, got.Err)
					continue
				}
				if len(base[i][pi].Data) != len(got.Data) || (len(got.Data) > 0 && !reflect.DeepEqual(base[i][pi].Data, got.Data)) || !reflect.DeepEqual(base[i][pi].Total, got.Total) {
					t.Errorf("[%s] %s %v progressive=%v: taban tablodan farklı:\n taban %v (%v)\n bu    %v (%v)", m.name, j.name, j.params, progressive, base[i][pi].Data, base[i][pi].Total, got.Data, got.Total)
				}
			}
			if cnt := run(j.name, j.params, true, false); cnt.Err != "" && base[i][0].Err == "" {
				t.Errorf("[%s] %s %v count_only: hata: %.300s", m.name, j.name, j.params, cnt.Err)
			}
			// Count expression (lab, round 10): "sql_query ~ \S" was 2.6 times slower with translate+trimBoth on a wide-row day and made a copy per row. The count
			// expression must contain no translate in any mode; when the flag is on (except the fallback mode) it must use the stored has_sql = 1.
			if j.name == "Tüm Aktivite (Özet)" && len(j.params) == 1 && j.params["sql_query"] == `~\S` {
				if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
					t.Fatal(err)
				}
				var stmt string
				if err := conn.QueryRow(ctx, `SELECT query FROM system.query_log WHERE type = 'QueryFinish' AND current_database = currentDatabase()
					AND query LIKE 'SELECT count() FROM%global_db_activity_logs%' AND query LIKE '%sql_timestamp%' AND event_time > now() - 60
					ORDER BY event_time_microseconds DESC LIMIT 1`).Scan(&stmt); err != nil {
					t.Fatalf("[%s] sayım ifadesi query_log'da yok: %v", m.name, err)
				}
				if strings.Contains(stmt, "translate(") {
					t.Errorf("[%s] sayım ifadesi translate içermemeli: %.400s", m.name, stmt)
				}
				if m.name != "bayraksiz-alt-sorgu-geri-dusus" && !strings.Contains(stmt, "has_sql = 1") {
					t.Errorf("[%s] sayım ifadesi saklı has_sql = 1 kullanmalı: %.400s", m.name, stmt)
				}
			}
		}
	}
	// "Hatalar ve Başarısız İşlemler" must give at least one row in the fixture (otherwise the test runs empty).
	for i, j := range jobs {
		if j.name == "Hatalar ve Başarısız İşlemler" && len(base[i][0].Data) == 0 {
			t.Error("Hatalar ve Başarısız İşlemler fixture'da satır vermedi")
		}
	}
}
