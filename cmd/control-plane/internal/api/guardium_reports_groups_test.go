// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

func TestReportKeyIsTables(t *testing.T) {
	for _, k := range []string{"affected_tables", "Affected Tables", "affectedtables"} {
		clean := strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(k), " ", ""), "_", "")
		if !reportKeyIsTables(k, clean) {
			t.Errorf("%q must be the tables column", k)
		}
	}
	for _, k := range []string{"objects", "db_user", "verb"} {
		clean := strings.ReplaceAll(strings.ToLower(k), "_", "")
		if reportKeyIsTables(k, clean) {
			t.Errorf("%q must not be the tables column", k)
		}
	}
}

func TestSensitiveGroupTablesCondIsArrayAware(t *testing.T) {
	c := sensitiveGroupTablesCond("affected_tables", "server_type")
	if !strings.Contains(c, "arrayMap(x ->") || strings.Contains(c, "splitByChar") {
		t.Fatalf("array column must not be split as a string: %s", c)
	}
	if !strings.Contains(c, "concat(toString(db_name), char(31), o)") {
		t.Fatalf("must use the same db+object key as the objects filter: %s", c)
	}
	if strings.Count(c, "has(?") != 1 {
		t.Fatalf("one key-list placeholder expected: %s", c)
	}
	o := sensitiveGroupObjectsCond("objects", "server_type")
	if !strings.Contains(o, "splitByChar") {
		t.Fatalf("objects filter splits the comma list: %s", o)
	}
}

func TestAppendArrayGroupPredicate(t *testing.T) {
	var cl []string
	var args []interface{}
	appendArrayGroupPredicate(&cl, &args, "affected_tables", "ingroup", []string{"customers", "pay%"})
	if len(cl) != 1 || !strings.HasPrefix(cl[0], "arrayExists(e -> ") || !strings.Contains(cl[0], foldSQL("e")+" IN") {
		t.Fatalf("clauses: %v", cl)
	}
	if len(args) != 2 {
		t.Fatalf("args: %v", args)
	}
	cl, args = nil, nil
	appendArrayGroupPredicate(&cl, &args, "affected_tables", "notin", []string{"a"})
	if len(cl) != 1 || !strings.HasPrefix(cl[0], "NOT arrayExists(") {
		t.Fatalf("notin: %v", cl)
	}
	cl, args = nil, nil
	appendArrayGroupPredicate(&cl, &args, "affected_tables", "ingroup", nil)
	if len(cl) != 1 || cl[0] != "1=0" {
		t.Fatalf("empty ingroup: %v", cl)
	}
	cl, args = nil, nil
	appendArrayGroupPredicate(&cl, &args, "affected_tables", "notin", nil)
	if len(cl) != 0 {
		t.Fatalf("empty notin must not restrict: %v", cl)
	}
}

func TestGroupWarnText(t *testing.T) {
	var g groupWarn
	g.addEmpty("X")
	tr, en := g.text()
	if !strings.Contains(tr, "X") || !strings.Contains(en, "no members") {
		t.Fatalf("%q %q", tr, en)
	}
}

// ClickHouse + PostgreSQL: the sensitive group filter on affected_tables matches exactly what it matches on objects; an empty group warns; a
// sensitive group on another column is a 400.
func TestReportSensitiveGroupOnTablesEqualsObjects(t *testing.T) {
	// The exact-count cache is process-wide and keyed by SQL + window: another test of the package must not see these counts (nor this one theirs).
	exactReportCounts.clear()
	t.Cleanup(exactReportCounts.clear)
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(context.Background()); err != nil {
		t.Fatal(err)
	}
	oldT := guardiumEffectiveTablesExpr
	guardiumEffectiveTablesExpr = "affected_tables"
	t.Cleanup(func() { guardiumEffectiveTablesExpr = oldT })
	ctx := context.Background()
	if err := gm.ensureGuardiumObjectLookup(ctx); err != nil {
		t.Logf("lookup: %v", err)
	}

	add := func(n int, e testEvent) []testEvent {
		out := make([]testEvent, n)
		for i := range out {
			out[i] = e
		}
		return out
	}
	var evs []testEvent
	evs = append(evs, add(7, testEvent{tsAgo: time.Hour, user: "ali", verb: "SELECT", sql: "SELECT * FROM Customers", objects: "Customers", db: "CRM", serverType: "ORACLE", serverIP: "10.0.0.5"})...)
	evs = append(evs, add(5, testEvent{tsAgo: time.Hour, user: "ali", verb: "SELECT", sql: "SELECT * FROM company", objects: "company", db: "CRM", serverType: "ORACLE", serverIP: "10.0.0.5"})...)
	evs = append(evs, add(3, testEvent{tsAgo: time.Hour, user: "ali", verb: "SELECT", sql: "SELECT * FROM Customers", objects: "Customers", db: "OTHER", serverType: "ORACLE", serverIP: "10.0.0.5"})...)
	insertEvents(t, conn, evs)
	if err := conn.Exec(ctx, `ALTER TABLE global_db_activity_logs UPDATE affected_tables = ['Customers'] WHERE objects = 'Customers' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `ALTER TABLE global_db_activity_logs UPDATE affected_tables = ['company'] WHERE objects = 'company' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}

	mk := func(id int64, name, key string) {
		if _, err := pg.Exec(`INSERT INTO qubesight_groups (group_id, description, type, kind, category, group_key, builtin) VALUES ($1,$2,'OBJECTS','dynamic','sensitive',$3,true)`, id, name, key); err != nil {
			t.Fatal(err)
		}
	}
	mk(9001, "Test sensitive group", "t.sens")
	mk(9002, "Test empty group", "t.empty")
	if _, err := pg.Exec(`INSERT INTO qs_group_objects (group_id, db_name, obj) VALUES (9001,'CRM','Customers')`); err != nil {
		t.Fatal(err)
	}

	from, to := time.Now().UTC().Add(-24*time.Hour), time.Now().UTC().Add(time.Minute)
	run := func(params map[string]any, countOnly bool) (int, map[string]any) {
		for i := 0; i < 100; i++ {
			body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)", "count_only": countOnly,
				"from_date": from.Format(time.RFC3339), "to_date": to.Format(time.RFC3339), "parameters": params})
			w := httptest.NewRecorder()
			gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
			var out map[string]any
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if w.Code != http.StatusOK {
				return w.Code, out
			}
			if p, _ := out["count_pending"].(bool); p {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			return w.Code, out
		}
		t.Fatal("count did not finish")
		return 0, nil
	}
	rows := func(out map[string]any) int {
		d, _ := out["data"].([]any)
		return len(d)
	}

	_, byObj := run(map[string]any{"objects": "group:Test sensitive group"}, false)
	_, byTbl := run(map[string]any{"affected_tables": "group:Test sensitive group"}, false)
	if rows(byObj) != 7 {
		t.Fatalf("objects filter: want 7 rows (CRM.Customers only), got %d: %v", rows(byObj), byObj)
	}
	if rows(byTbl) != rows(byObj) {
		t.Fatalf("affected_tables filter must equal objects filter: %d vs %d", rows(byTbl), rows(byObj))
	}
	_, byTblNot := run(map[string]any{"affected_tables": "!group:Test sensitive group"}, false)
	if rows(byTblNot) != 8 {
		t.Fatalf("not-in on tables: want 8 (5 company + 3 OTHER db), got %d", rows(byTblNot))
	}

	code, empty := run(map[string]any{"affected_tables": "group:Test empty group"}, false)
	if code != http.StatusOK || rows(empty) != 0 {
		t.Fatalf("empty group: %d rows=%d", code, rows(empty))
	}
	if w, _ := empty["group_warning"].(string); !strings.Contains(w, "Test empty group") {
		t.Fatalf("empty group must carry a visible warning: %v", empty)
	}
	if m, _ := empty["message_en"].(string); !strings.Contains(m, "no members") {
		t.Fatalf("the empty-result message must be the warning, got %q", m)
	}

	code, bad := run(map[string]any{"db_user": "group:Test sensitive group"}, false)
	if code != http.StatusBadRequest {
		t.Fatalf("sensitive group on a user column must be 400, got %d %v", code, bad)
	}
}
