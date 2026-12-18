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

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.140 round 6 / G1 (report side): the report's exact count for "INSERT, SQL only" ("Open in report" from an assistant answer) took 42-58 s and read 8.56 GiB on
// the lab because the command class and the verb were not exact facts dimensions, so the count was a FINAL scan of the whole range. The class (cls) and the
// stored verb are in dash_facts_hourly; the count now comes from the facts for the days they hold exactly (the same day coverage as the user / database filters)
// and from the raw table for the other days. The tests assert that the number is the SAME as the report's own raw definition and that no full-range scan is issued.

// reportCountEnv: a ClickHouse + PostgreSQL report handler over the shared op seed.
// reportCountKeepCache: the count helper leaves the report and guard caches alone (a product that did not change data between two calls).
var reportCountKeepCache bool

func reportCountEnv(t *testing.T, withUnresolvedRestoreRow bool) (gm *GuardiumManager, total uint64, count func(params map[string]any, from, to string, facts bool) (uint64, map[string]any)) {
	t.Helper()
	gm, conn := testGM(t)
	ctx := context.Background()
	if withUnresolvedRestoreRow {
		ensureRestoreColumnsForTest(t, conn)
	}
	NewAssurance(gm)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, opFactsEvents(withUnresolvedRestoreRow))
	// unmerged duplicate (an unproven day: the facts counted both versions, FINAL counts one)
	if err := conn.Exec(ctx, "INSERT INTO global_db_activity_logs SELECT * FROM global_db_activity_logs WHERE sql_query = 'INSERT dup-marker'"); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs").Scan(&total); err != nil {
		t.Fatal(err)
	}
	count = func(params map[string]any, from, to string, facts bool) (uint64, map[string]any) {
		t.Helper()
		reportOpFactsCount = facts
		defer func() { reportOpFactsCount = true }()
		if !reportCountKeepCache {
			InvalidateReportExecCache()
		}
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
			"from_date": from, "to_date": to, "fetch_size": 1, "index_from": 1, "parameters": params, "count_only": true})
		deadline := time.Now().Add(90 * time.Second)
		for {
			w := httptest.NewRecorder()
			gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out["error"] != nil {
				t.Fatalf("response: %v %s", err, w.Body.String())
			}
			if exact, _ := out["total_count_exact"].(bool); exact {
				n, _ := out["total_count"].(float64)
				return uint64(n), out
			}
			if time.Now().After(deadline) {
				t.Fatalf("the count did not finish: %s", w.Body.String())
			}
			time.Sleep(300 * time.Millisecond) // the raw path counts in a background job and answers "pending"
		}
	}
	return gm, total, count
}

// opParams: the report parameters "Open in report" sends for an operation (assistant_report.go): the SQL-only request type, the command class and, for a
// part of the class, the verb pattern.
func opParams(op string) map[string]any {
	p := map[string]any{"request_type": sqlOnly}
	switch op {
	case "insert", "update", "delete":
		p["command_class"] = "=DML"
		p["verb"] = `~(?i)^(` + strings.ToUpper(op) + `)\b`
	case "grant":
		p["command_class"] = "=DCL"
		p["verb"] = `~(?i)^(GRANT)\b`
	case "select":
		p["command_class"] = "=SELECT"
	case "exec":
		p["command_class"] = "=EXEC"
		p["verb"] = `~(?i)^(EXECUTE)\b`
	case "dml":
		p["command_class"] = "=DML"
	}
	return p
}

func TestReportCountFromFactsEqualsRawForClassAndVerb(t *testing.T) {
	_, total, count := reportCountEnv(t, false)
	now := time.Now().UTC()
	fmtT := func(t time.Time) string { return t.UTC().Format(time.RFC3339) } // the UI sends ISO UTC; a bare "2006-01-02 15:04:05" is read in the display zone
	windows := map[string][2]string{
		"year": {fmtT(now.AddDate(-1, 0, 0)), fmtT(now)},
		"30d":  {fmtT(now.AddDate(0, 0, -30)), fmtT(now)},
		"1day": {now.AddDate(0, 0, -4).Format("2006-01-02") + "T00:00:00Z", now.AddDate(0, 0, -4).Format("2006-01-02") + "T23:59:59Z"},
		"2day": {now.AddDate(0, 0, -7).Format("2006-01-02") + "T00:00:00Z", now.AddDate(0, 0, -6).Format("2006-01-02") + "T23:59:59Z"},
	}
	filters := []struct {
		name string
		add  map[string]any
	}{
		{"all", nil}, {"user", map[string]any{"db_user": "=ALI"}}, {"db", map[string]any{"database_name": "=hr"}},
		{"user+db", map[string]any{"db_user": "=VELI", "database_name": "=hr"}},
	}
	nonZero := 0
	for _, op := range []string{"insert", "update", "delete", "select", "grant", "exec", "dml"} {
		for wn, w := range windows {
			for _, f := range filters {
				p := opParams(op)
				for k, v := range f.add {
					p[k] = v
				}
				name := fmt.Sprintf("%s/%s/%s", op, wn, f.name)
				raw, _ := count(p, w[0], w[1], false)
				fast, resp := count(p, w[0], w[1], true)
				if fast != raw {
					t.Fatalf("%s: facts count %d, the report's own count %d (response %v)", name, fast, raw, resp)
				}
				if raw > 0 {
					nonZero++
				}
			}
		}
	}
	if nonZero < 40 {
		t.Fatalf("only %d of the %d comparisons had a non-zero count: the seed is too thin (table %d rows)", nonZero, 7*4*4, total)
	}
}

// A restore row with an empty stored verb counts as INSERT in the report (effective verb = first SQL word) while the facts hold the empty verb. The verb filter
// must notice (verbFactsSafe) and leave the count to the raw read; the whole-class count keeps the facts (cls is computed from the effective verb).
func TestReportCountVerbLeavesToRawWhenStoredVerbIsNotTheEffectiveOne(t *testing.T) {
	gm, _, count := reportCountEnv(t, true)
	now := time.Now().UTC()
	from, to := now.AddDate(-1, 0, 0).Format(time.RFC3339), now.Format(time.RFC3339)
	raw, _ := count(opParams("insert"), from, to, false)
	fast, _ := count(opParams("insert"), from, to, true)
	// 22 days x (INSERT + text-less INSERT) + the multi-execution row (5 executions are ONE row) + dup + today + the restore row (verb '')
	if want := uint64(22*2 + 1 + 1 + 1 + 1); raw != want || fast != want {
		t.Fatalf("INSERT count: facts %d, raw %d, want %d (the restore row with an empty stored verb must count)", fast, raw, want)
	}
	// The guard itself: the same predicate on the effective and on the stored verb differs for that row.
	g := verbFactsGuard{}
	g.effCond, g.effArgs, _ = factsExactMatch("toString("+guardiumEffectiveVerbExpr+")", "regex", `^(INSERT)\b`, nil)
	g.storedCond, g.storedArgs, _ = factsExactMatch("toString(verb)", "regex", `^(INSERT)\b`, nil)
	if gm.verbFactsSafe(context.Background(), g.effCond, g.effArgs, g.storedCond, g.storedArgs) {
		t.Fatal("a restore row whose stored verb is empty and whose effective verb is INSERT must make the guard decline the facts")
	}
	if !gm.verbFactsSafe(context.Background(), "0", nil, "0", nil) {
		t.Fatal("equal predicates must be safe")
	}
	// The whole class (no verb filter) keeps the facts and still equals the raw read.
	rawC, _ := count(opParams("dml"), from, to, false)
	fastC, _ := count(opParams("dml"), from, to, true)
	if rawC != fastC {
		t.Fatalf("DML count: facts path %d, raw %d", fastC, rawC)
	}
}

// The class and verb filters need the SQL-only request type next to them: cls and verb of the facts are the SQL events'. Without it the count must not use the facts.
func TestReportCountClassWithoutSQLOnlyDoesNotUseFacts(t *testing.T) {
	_, _, count := reportCountEnv(t, false)
	now := time.Now().UTC()
	from, to := now.AddDate(-1, 0, 0).Format(time.RFC3339), now.Format(time.RFC3339)
	p := map[string]any{"command_class": "=DML", "verb": `~(?i)^(INSERT)\b`}
	raw, _ := count(p, from, to, false)
	fast, resp := count(p, from, to, true)
	if raw != fast {
		t.Fatalf("without the SQL-only filter: %d vs %d (%v)", fast, raw, resp)
	}
	// the predicates themselves
	if _, _, ok := factsExactPred("commandclass", "eq", "DML", nil); !ok {
		t.Fatal("the command class must be an exact facts predicate")
	}
	if c, a, ok := factsExactPred("verb", "regex", `^(INSERT)\b`, nil); !ok || !strings.Contains(c, "toString(verb)") || len(a) != 1 {
		t.Fatalf("verb predicate: %q %v %v", c, a, ok)
	}
	if !factsExactNeedsSQLOnly("commandclass") || !factsExactNeedsSQLOnly("sqlverb") || factsExactNeedsSQLOnly("dbuser") {
		t.Fatal("class and verb need the SQL-only filter, the user does not")
	}
}

// The count of an operation report must not scan the whole range with FINAL: the aggregate reads only the days the facts do not hold exactly.
func TestReportCountOpIssuesNoFullRangeFinalScan(t *testing.T) {
	gm, total, count := reportCountEnv(t, false)
	ctx := context.Background()
	conn := gm.Repo.Conn
	now := time.Now().UTC()
	from, to := now.AddDate(-1, 0, 0).Format(time.RFC3339), now.Format(time.RFC3339)
	if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-time.Second)
	n, _ := count(opParams("insert"), from, to, true)
	if n == 0 {
		t.Fatal("empty count")
	}
	if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `SELECT query FROM system.query_log WHERE type = 'QueryFinish' AND event_time >= ? AND current_database = currentDatabase() AND position(query, 'global_db_activity_logs') > 0
		AND position(query, 'FINAL') > 0 AND startsWith(query, 'SELECT count()')`, start)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	// The raw remainder (today, the unproven day) is bounded to an explicit list of UTC days; the old shape counted the whole range (no day list at all).
	dayList := regexp.MustCompile(`toYYYYMMDD\(sql_timestamp, 'UTC'\) IN \(([0-9,]+)\)`)
	seen := 0
	for rows.Next() {
		var q string
		if err := rows.Scan(&q); err != nil {
			t.Fatal(err)
		}
		seen++
		m := dayList.FindStringSubmatch(q)
		if m == nil {
			t.Fatalf("a FINAL count of the base table is not bounded to days (full-range scan): %s", q)
		}
		if days := strings.Count(m[1], ",") + 1; days > 4 {
			t.Fatalf("the raw remainder covers %d days, expected only today and the unproven days: %s", days, m[1])
		}
	}
	if seen == 0 {
		t.Fatal("the raw remainder was not recorded in the query log (today and the unproven day are read raw): the check is blind")
	}
	_ = total
	var factsQ uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND event_time >= ? AND current_database = currentDatabase() AND startsWith(query, 'SELECT toUInt64(sum(events)) FROM dash_facts_hourly')`, start).Scan(&factsQ); err != nil || factsQ == 0 {
		t.Fatalf("the count did not read the facts table (%d queries, %v)", factsQ, err)
	}
}
