// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"
)

// 2.0.120 fix-C SQL on REAL ClickHouse: (1) the "failed login" filter (askLoginFailedCond): the answer's count must be THE SAME as the report's (Failed Login
// Attempts, login_attempt=failed) total; a paired Guardium exception is not counted a second time, a failed SQL and a successful login are not counted.
// (2) group_count: the number of distinct groups in a grouped answer must equal the number of rows "Open the report" shows in count mode.
// Skipped if ClickHouse or PostgreSQL is missing.

func fix120TopPlan(by string) assistantPlan {
	p := emptyPlan()
	p.Answer, p.GroupBy = "top", by
	return p
}

func TestLoginFailedFilterMatchesReportTotalOnClickHouse(t *testing.T) {
	q := "failed logins in the last 7 days"
	env, seed := newConceptEnv(t, q)
	env.fake.mu.Lock()
	env.fake.plans[q] = emptyPlan()
	env.fake.mu.Unlock()
	base := testEvent{db: "crm", serverType: "ORACLE", serverIP: "10.0.0.5"}
	at := func(min int) string {
		return time.Now().UTC().Add(-48*time.Hour + time.Duration(min)*time.Minute).Format("2006-01-02 15:04:05")
	}
	login := func(user, ip, ts, ok, sid string) testEvent {
		e := base
		e.reqType, e.verb, e.sql, e.user, e.ip, e.ts, e.succeeded, e.sessionID = "SESSION_CONNECT", "CONNECT", "LOGIN", user, ip, ts, ok, sid
		return e
	}
	exc := func(user, ip, ts, sid string) testEvent {
		e := base
		e.reqType, e.verb, e.sql, e.user, e.ip, e.ts, e.sessionID, e.errText = "EXCEPTION", "", "", user, ip, ts, sid, "LOGIN_FAILED: ORA-01017"
		return e
	}
	sqlFail := base
	sqlFail.reqType, sqlFail.verb, sqlFail.sql, sqlFail.user, sqlFail.ip, sqlFail.ts, sqlFail.succeeded = "DB_SQL", "SELECT", "SELECT 1 FROM nope", "a", "10.9.0.1", at(20), "FALSE"
	evs := []testEvent{
		login("a", "10.9.0.1", at(0), "FALSE", "f1"), login("a", "10.9.0.1", at(1), "FALSE", "f2"), login("a", "10.9.0.1", at(2), "FALSE", "f3"),
		login("b", "10.9.0.2", at(3), "FALSE", "f4"), login("b", "10.9.0.2", at(4), "FALSE", "f5"),
		exc("?", "10.9.0.3", at(5), "u1"),                                                          // no pair: counted
		exc("a", "10.9.0.1", at(0), "f1"),                                                          // paired (f1 failed session row): not counted a second time
		login("a", "10.9.0.1", at(6), "TRUE", "ok1"), login("c", "10.9.0.4", at(7), "TRUE", "ok2"), // successful login
		sqlFail, // a failed SQL is not a login
	}
	seed(evs)
	const want = 6 // 5 failed session rows + 1 unpaired exception
	res, err := env.s.ask(env.ctx, q, map[string]bool{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	if ccFilter(res, "loginfailed") == nil {
		t.Fatalf("giriş süzgeci yok: %+v / %+v", res.Plan.Filters, res.Unsupported)
	}
	if res.Total != want {
		t.Fatalf("cevap toplamı %d, beklenen %d (süzgeç %+v)", res.Total, want, ccFilter(res, "loginfailed"))
	}
	if res.Report == nil || res.Report.Name != askRepLoginFailed {
		t.Fatalf("rapor: %+v", res.Report)
	}
	rows := env.reportRows(t, res.Report)
	if len(rows) != int(res.Total) {
		t.Fatalf("rapor toplamı %d satır, cevap %d (params %v)", len(rows), res.Total, res.Report.Params)
	}
	for _, r := range rows {
		if strings.Contains(ccStr(r["Full Sql"]), "nope") {
			t.Fatalf("başarısız SQL rapora girdi: %v", r)
		}
	}
}

func TestGroupCountEqualsViewerRowsOnClickHouse(t *testing.T) {
	qs := []string{"Which users had the most failed logins in the last 7 days", "Which users ran the most DDL statements in the last 7 days"}
	env, seed := newConceptEnv(t, qs...)
	env.fake.mu.Lock()
	for _, q := range qs {
		env.fake.plans[q] = fix120TopPlan("user")
	}
	env.fake.mu.Unlock()
	base := testEvent{db: "crm", serverType: "ORACLE", serverIP: "10.0.0.5"}
	at := func(min int) string {
		return time.Now().UTC().Add(-48*time.Hour + time.Duration(min)*time.Minute).Format("2006-01-02 15:04:05")
	}
	var evs []testEvent
	n := 0
	for u, cnt := range map[string]int{"u1": 4, "u2": 3, "u3": 2, "u4": 1, "u5": 1} {
		for i := 0; i < cnt; i++ {
			n++
			e := base
			e.reqType, e.verb, e.sql, e.user, e.ip, e.ts, e.succeeded = "SESSION_CONNECT", "CONNECT", "LOGIN", u, "10.9.0.1", at(n), "FALSE"
			e.sessionID = "g" + u + string(rune('a'+i))
			evs = append(evs, e)
			d := base
			d.reqType, d.verb, d.sql, d.user, d.ip, d.ts, d.succeeded = "DB_SQL", "CREATE", "CREATE TABLE t_"+u, u, "10.9.0.1", at(n), "TRUE"
			if u == "u5" { // u5 does no DDL: groups vary from question to question
				continue
			}
			evs = append(evs, d)
		}
	}
	seed(evs)
	for _, q := range qs {
		res, err := env.s.ask(env.ctx, q, map[string]bool{}, 500)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if res.Report == nil || res.Report.GroupBy == "" {
			t.Fatalf("%s: sayım kipi yok: %+v", q, res.Report)
		}
		rep := env.reportRows(t, groupedReport(res.Report))
		if res.GroupCount == 0 || res.GroupCount != len(rep) {
			t.Fatalf("%s: group_count %d, görüntüleyici satırı %d (params %v)", q, res.GroupCount, len(rep), res.Report.Params)
		}
		var sum uint64
		for _, b := range res.ByGroup {
			sum += b.Count
		}
		if sum != res.Total {
			t.Fatalf("%s: grup toplamı %d, cevap toplamı %d", q, sum, res.Total)
		}
	}
}

// groupedReport: "Open the report" opens the count mode with the group_by parameter (as in the UI).
func groupedReport(r *AskReport) *AskReport {
	c := *r
	c.Params = append(append([]GuardiumReportParamItem{}, r.Params...), GuardiumReportParamItem{Key: "group_by", Value: r.GroupBy})
	return &c
}
