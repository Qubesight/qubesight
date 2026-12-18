// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 2.0.140 lab round 6 / G1: operation-count questions ("how many INSERTs in the last year?") took 60-120 s on a 7.5 M row year because the answer
// scanned the base table with FINAL several times. The totals and breakdowns now come from the hourly facts table for the days it provably holds
// exactly (same rule as the user/database/client questions), the raw table is read only for the remaining days. These tests assert that the answer
// is the SAME as the raw read (the report's definition), that the facts path really is used, and that no scan of the whole range is issued.

// opFactsEvents: the seed rows of opFactsSeed (also used by the report count tests).
func opFactsEvents(withUnresolvedRestoreRow bool) []testEvent {
	day := func(n int, hm string) string {
		return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") + " " + hm + ":00"
	}
	var evs []testEvent
	verbs := []struct{ verb, sql string }{
		{"INSERT", "INSERT INTO t VALUES (1)"}, {"UPDATE", "UPDATE t SET a = 1"}, {"DELETE", "DELETE FROM t"}, {"SELECT", "SELECT 1 FROM t"},
		{"GRANT", "GRANT SELECT ON t TO u1"}, {"EXECUTE", "EXECUTE sp_x"},
	}
	for d := 2; d <= 44; d += 2 {
		for i, v := range verbs {
			user, db := "ALI", "crm"
			if (d/2+i)%2 == 1 {
				user, db = "VELI", "hr"
			}
			src := "test"
			if d%6 == 0 {
				src = "restore:dev1"
			}
			evs = append(evs, testEvent{ts: day(d, fmt.Sprintf("%02d:%02d", 8+i, d%60)), user: user, db: db, verb: v.verb, sql: v.sql, source: src, receivedAgo: time.Hour})
		}
		// text-less SQL events (Oracle SYS style records): counted by the facts and the report, never by the digest
		evs = append(evs, testEvent{ts: day(d, "07:30"), user: "SYS", db: "crm", verb: "GRANT", sql: "", receivedAgo: time.Hour},
			testEvent{ts: day(d, "07:31"), user: "SYS", db: "crm", verb: "INSERT", sql: "", receivedAgo: time.Hour})
	}
	evs = append(evs,
		testEvent{ts: day(10, "12:00"), user: "ALI", db: "crm", verb: "INSERT", sql: "INSERT INTO t VALUES (2)", eventCount: 5, receivedAgo: time.Hour},
		testEvent{ts: day(10, "12:05"), user: "ALI", db: "crm", verb: "INSERT", sql: "INSERT dup-marker", receivedAgo: time.Hour},
		// today: the day is not complete, it is read raw
		testEvent{tsAgo: time.Minute, user: "ALI", db: "crm", verb: "INSERT", sql: "INSERT INTO t VALUES (3)", receivedNow: true},
		testEvent{tsAgo: 2 * time.Minute, user: "VELI", db: "hr", verb: "GRANT", sql: "GRANT ALL ON t TO u2", receivedNow: true},
	)
	if withUnresolvedRestoreRow {
		// A restore row whose stored verb is empty: the effective verb (first SQL word) is INSERT, the facts hold verb ''.
		evs = append(evs, testEvent{ts: day(9, "10:10"), user: "ALI", db: "crm", verb: "", sql: "INSERT INTO t VALUES (9)", source: "restore:dev2", receivedAgo: time.Hour})
	}
	return evs
}

// opFactsSeed fills a year-like range with every kind of row that can make the facts differ from the raw read: text-less SQL events (the digest never
// sees them), restore rows, an event with several executions, an unmerged duplicate (the facts counted both versions, FINAL counts one), a row today
// (the day is not complete: raw) and rows of two users and two databases.
func opFactsSeed(t *testing.T, withUnresolvedRestoreRow bool) (svc *AssistantService, ask func(q string, facts bool) askResult, plans map[string]assistantPlan) {
	t.Helper()
	gm, conn := testGM(t)
	ctx := context.Background()
	if withUnresolvedRestoreRow {
		ensureRestoreColumnsForTest(t, conn)
	}
	evs := opFactsEvents(withUnresolvedRestoreRow)
	insertEvents(t, conn, evs)
	// unmerged duplicate: a second version of the same key (the rollup reads both, FINAL counts one)
	if err := conn.Exec(ctx, "INSERT INTO global_db_activity_logs SELECT * FROM global_db_activity_logs WHERE sql_query = 'INSERT dup-marker'"); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	plans = map[string]assistantPlan{}
	llm := &fakeLLM{plans: plans}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	svc = NewAssistantService(NewAssurance(gm))
	ask = func(q string, facts bool) askResult {
		t.Helper()
		askFactsEnabled = facts
		defer func() { askFactsEnabled = true }()
		res, err := svc.ask(ctx, q, map[string]bool{}, 4)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return res
	}
	return svc, ask, plans
}

type opAnswerView struct {
	Total                    uint64
	ByVerb, ByUser, ByPeriod []askBucket
	ByGroup                  []askBucket
	Period                   string
	Events                   []AskEvent
}

func opView(r askResult) string {
	b, _ := json.Marshal(opAnswerView{r.Total, r.ByVerb, r.ByUser, r.ByPeriod, r.ByGroup, r.Period, r.Events})
	return string(b)
}

func TestAskOpCountsFromFactsEqualRawRead(t *testing.T) {
	_, ask, plans := opFactsSeed(t, false)
	now := time.Now().UTC()
	win := map[string][2]string{
		"year":  {"", ""},
		"30d":   {now.AddDate(0, 0, -30).Format("2006-01-02"), now.Format("2006-01-02")},
		"1day":  {now.AddDate(0, 0, -4).Format("2006-01-02"), now.AddDate(0, 0, -4).Format("2006-01-02")},
		"1dayB": {now.AddDate(0, 0, -6).Format("2006-01-02"), now.AddDate(0, 0, -6).Format("2006-01-02")},
	}
	type filt struct {
		name   string
		user   string
		dbname string
	}
	filters := []filt{{"all", "", ""}, {"user", "ALI", ""}, {"db", "", "hr"}, {"user+db", "VELI", "hr"}}
	factsUsed := 0
	for _, op := range []string{"insert", "update", "delete", "select", "grant", "exec"} {
		for wn, w := range win {
			for _, f := range filters {
				q := fmt.Sprintf("count-%s-%s-%s", op, wn, f.name)
				p := emptyPlan()
				p.Operations, p.Answer, p.From, p.To = []string{op}, "count", w[0], w[1]
				if f.user != "" {
					p.Users = []string{f.user}
				}
				if f.dbname != "" {
					p.Databases = []string{f.dbname}
				}
				plans[q] = p
				fast, raw := ask(q, true), ask(q, false)
				if raw.factsDays != 0 {
					t.Fatalf("%s: facts path used while disabled", q)
				}
				if opView(fast) != opView(raw) {
					t.Fatalf("%s: facts answer differs from the raw read\nfacts: %s\nraw:   %s", q, opView(fast), opView(raw))
				}
				// A single explicit day is never a full day inside [from, to] (to is its last second): it is read raw, which is cheap by construction.
				if fast.Total > 0 && !strings.HasPrefix(wn, "1day") {
					if fast.factsDays == 0 {
						t.Fatalf("%s: the operation question did not use the facts table (total %d)", q, fast.Total)
					}
					factsUsed++
				}
			}
		}
	}
	if factsUsed == 0 {
		t.Fatal("no question used the facts table")
	}
}

// A restore row with an empty stored verb counts as INSERT in the report (effective verb = first SQL word) but the facts hold an empty verb. The facts path
// must notice and leave the partial-verb question to the raw read; the whole-class question (DML) stays on the facts (cls is computed from the effective verb).
func TestAskOpPartialVerbLeavesToRawReadWhenStoredVerbIsNotTheEffectiveOne(t *testing.T) {
	_, ask, plans := opFactsSeed(t, true)
	p := emptyPlan()
	p.Operations, p.Answer = []string{"insert"}, "count"
	plans["count-insert-restore"] = p
	fast, raw := ask("count-insert-restore", true), ask("count-insert-restore", false)
	if opView(fast) != opView(raw) {
		t.Fatalf("INSERT answer differs from the raw read\nfacts: %s\nraw:   %s", opView(fast), opView(raw))
	}
	// 22 days x (INSERT + text-less INSERT) + the multi-execution row + dup + today + the restore row (verb '')
	want := uint64(22*2 + 1 + 1 + 1 + 1)
	if fast.Total != want {
		t.Fatalf("INSERT total %d, want %d (the restore row with an empty stored verb must count)", fast.Total, want)
	}
	if fast.factsDays != 0 {
		t.Fatalf("the facts hold verb '' for a row whose effective verb is INSERT: the partial-verb question must not use them")
	}
	p2 := emptyPlan()
	p2.Operations, p2.Answer = []string{"dml"}, "count"
	plans["count-dml-restore"] = p2
	f2, r2 := ask("count-dml-restore", true), ask("count-dml-restore", false)
	if opView(f2) != opView(r2) || f2.factsDays == 0 {
		t.Fatalf("DML (whole class): facts days %d, facts %s raw %s", f2.factsDays, opView(f2), opView(r2))
	}
}

// An operation-count question must not scan the whole range with FINAL: the aggregate and the event queries read only the days the facts do not hold
// exactly. The check reads system.query_log (rows read by the answer's aggregate and event queries on the base table).
func TestAskOpCountIssuesNoFullRangeFinalScan(t *testing.T) {
	svc, ask, plans := opFactsSeed(t, false)
	ctx := context.Background()
	conn := svc.a.GM.Repo.Conn
	var total uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs").Scan(&total); err != nil {
		t.Fatal(err)
	}
	p := emptyPlan()
	p.Operations, p.Answer = []string{"insert"}, "count"
	plans["count-insert-nofinal"] = p
	if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-time.Second)
	res := ask("count-insert-nofinal", true)
	if res.Total == 0 || res.factsDays == 0 {
		t.Fatalf("answer %d, facts days %d", res.Total, res.factsDays)
	}
	if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `SELECT read_rows, startsWith(query, 'SELECT count(), ') AS is_agg, position(query, 'toYYYYMMDD(sql_timestamp, \'UTC\') IN (') > 0 AS day_bound,
		substring(replaceRegexpAll(query, '\\s+', ' '), 1, 100) FROM system.query_log
		WHERE type = 'QueryFinish' AND event_time >= ? AND position(query, 'global_db_activity_logs') > 0 AND position(query, 'FINAL') > 0
		AND (startsWith(query, 'SELECT count(), ') OR startsWith(query, 'SELECT sql_timestamp, db_user'))`, start)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var read uint64
	var shapes []string
	aggs := 0
	for rows.Next() {
		var n uint64
		var agg, bound uint8
		var q string
		if err := rows.Scan(&n, &agg, &bound, &q); err != nil {
			t.Fatal(err)
		}
		shapes = append(shapes, fmt.Sprintf("%d rows agg=%d day-bound=%d: %s", n, agg, bound, q))
		if agg == 1 {
			read += n
			aggs++
		} else if bound == 0 {
			t.Fatalf("an event query is not bounded to days (whole-range FINAL listing):\n%s", strings.Join(shapes, "\n"))
		}
	}
	if len(shapes) == 0 {
		t.Fatal("no scan of the base table recorded: the query log check is blind")
	}
	// The aggregate of a facts answer reads only the days the facts do not hold exactly (today, unproven days); a scan of the range reads about `total` rows.
	if read*3 > total {
		t.Fatalf("the aggregate read %d of %d rows of the table with FINAL (%d aggregate queries; full-range scan):\n%s", read, total, aggs, strings.Join(shapes, "\n"))
	}
}
