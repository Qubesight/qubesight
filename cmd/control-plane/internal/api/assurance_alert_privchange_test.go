// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
	"testing"
)

// 2.0.110 AWS RDS/Aurora PostgreSQL test: "CREATE ROLE qs_app LOGIN PASSWORD <REDACTED>" (pgaudit ROLE class) raised no
// privilege/account-change alert, because the rule only looked at op = 'DCL' and the command-class table puts CREATE/ALTER/DROP in DDL.
func TestPrivChangeCondCoversAccountStatements(t *testing.T) {
	re := regexp.MustCompile(accountChangePattern)
	hit := []string{
		"CREATE ROLE qs_app LOGIN PASSWORD <REDACTED>",
		"CREATE ROLE rds_pgaudit;",
		"CREATE USER 'app'@'%' IDENTIFIED BY '***'",
		"ALTER ROLE qs_app SUPERUSER",
		"ALTER USER app IDENTIFIED BY x",
		"DROP ROLE qs_analyst",
		"DROP USER IF EXISTS app",
		"CREATE LOGIN app WITH PASSWORD = 'x'",
		"CREATE\tROLE tabbed",
		"ALTER ROLE",
	}
	miss := []string{
		"CREATE TABLE customers (id int)",
		"CREATE ROLES_AUDIT_TABLE (x int)",
		"CREATE USERS (id int)",
		"ALTER TABLE users ADD COLUMN role text",
		"SELECT * FROM pg_roles",
		"DROP TABLE role_x",
		"CREATE INDEX role_idx ON t (role)",
	}
	for _, s := range hit {
		if !re.MatchString(strings.ToUpper(strings.TrimLeft(s, " \t\n"))) {
			t.Errorf("account statement not matched: %q", s)
		}
	}
	for _, s := range miss {
		if re.MatchString(strings.ToUpper(s)) {
			t.Errorf("non-account statement matched: %q", s)
		}
	}
	cond := privChangeCond()
	if !strings.Contains(cond, "op = 'DCL'") || !strings.Contains(cond, accountChangePattern) || strings.Contains(accountChangePattern, `\`) {
		t.Fatalf("unexpected condition: %s", cond)
	}
}

// 2.0.110 AWS test: the failed login density alarm recounted the whole window every round and added it to the counter (12 attempts -> 36).
// In a live round only the new attempts in the (lo, hi] range are counted; preview/backtest (lo = 0) counts the whole window.
func TestLoginBurstCountsOnlyFreshAttempts(t *testing.T) {
	if got := freshCount(0, 0); got != "count()" {
		t.Fatalf("lo=0: %s", got)
	}
	got := freshCount(1000, 2000)
	if got != "countIf(toUnixTimestamp64Milli(received_at) > 1000 AND toUnixTimestamp64Milli(received_at) <= 2000)" {
		t.Fatalf("lo/hi: %s", got)
	}
	if got := freshCount(1000, 0); got != "countIf(toUnixTimestamp64Milli(received_at) > 1000)" {
		t.Fatalf("hi yok: %s", got)
	}
}

// N1 (2.0.111 RDS/Aurora test): when an alarm crossed the threshold with incremental attempts, event_count was only the last round's attempts (1) at opening; the text and evidence said 5.
// The opening count must be the total in the evidence; only new attempts are still added to an open alarm.
func TestMatchOpeningCountUsesEvidenceTotal(t *testing.T) {
	m := Match{Count: 1, OpenCount: 5}
	if got := m.openingCount(); got != 5 {
		t.Fatalf("opening = %d, want 5", got)
	}
	if m.Count != 1 {
		t.Fatalf("update delta must stay 1")
	}
	if got := (Match{Count: 6, OpenCount: 6}).openingCount(); got != 6 {
		t.Fatalf("one round: %d", got)
	}
	if got := (Match{Count: 3}).openingCount(); got != 3 {
		t.Fatalf("other kinds: %d", got)
	}
}

// 2.0.112 F2: the same user+client failing on two servers is a single match (the server does not enter the grouping); the servers are merged and listed in the evidence.
func TestLoginBurstSQLGroupsAcrossServers(t *testing.T) {
	q := loginBurstSQL("t WHERE 1", 0, 1000, 2000, 5)
	if !strings.Contains(q, "GROUP BY db_user, client_ip, bkt HAVING count() >= 5") {
		t.Fatalf("pre-filter must group by user+client only:\n%s", q)
	}
	if !strings.Contains(q, "countIf(toUnixTimestamp64Milli(received_at) <= 2000) AS nhi") || !strings.Contains(q, "countIf(toUnixTimestamp64Milli(received_at) <= 1000) AS nlo") {
		t.Fatalf("hi/lo counts:\n%s", q)
	}
	// O3 (2.0.139 lab round 4): in the rule's first round lo = hi; a row arriving after bound does not enter nhi (otherwise it is counted twice, at opening and in the next round).
	q1 := loginBurstSQL("t WHERE 1", 0, 2000, 2000, 2)
	if !strings.Contains(q1, "countIf(toUnixTimestamp64Milli(received_at) <= 2000) AS nhi") || strings.Contains(q1, "count() AS nhi") {
		t.Fatalf("first round must bound nhi at hi:\n%s", q1)
	}
	qb := loginBurstSQL("t WHERE 1", 10, 0, 0, 3)
	if !strings.Contains(qb, "toStartOfInterval(sql_timestamp, INTERVAL 10 MINUTE)") || !strings.Contains(qb, "count() AS nhi") {
		t.Fatalf("bucketed:\n%s", qb)
	}
}

// H9 (2.0.112 AWS HA test): the same user+client failed 4 times on RDS, 4 times on Aurora with CloudWatch and 4 with Activity Streams (the same 4 attempts):
// the real total is 8. Aurora counts as a single server with two methods (and DAS's id/instance name/IP assets); event_count is the same as the total in the evidence.
func TestLoginBurstMergeDedupesSourcesAndMatchesEvidence(t *testing.T) {
	const ls = "aws-das:cluster-ABCDEFGHIJKLMN"
	cl := map[string]string{}
	dasAddRow(cl, "POSTGRESQL", "db-ZXCVBNMASDFGH", "cluster-ABCDEFGHIJKLMN", ls)
	dasAddRow(cl, "POSTGRESQL", "172.31.14.23", "ha112-aurora", ls)
	row := func(asset, kind string, hi, lo uint64) loginBurstRow {
		return loginBurstRow{user: "fb_five", ip: "172.31.40.125", asset: asset, engine: "POSTGRESQL", kind: kind, nhi: hi, nlo: lo, first: "2026-11-26 16:26:00", last: "2026-11-26 16:27:00"}
	}
	rows := []loginBurstRow{row("ha112-pg", "log", 4, 0), row("ha112-aurora", "log", 4, 0), row("172.31.14.23", "das", 4, 0)}
	g := loginBurstMerge(rows, cl, 5)
	if len(g) != 1 || g[0].total != 8 || g[0].added != 8 || strings.Join(g[0].assets, ",") != "ha112-aurora,ha112-pg" {
		t.Fatalf("merged: %+v", g)
	}
	// Even if the DAS rows are split into id and IP assets it is a single stream: summed, the largest is taken against CloudWatch.
	rows = []loginBurstRow{row("ha112-pg", "log", 4, 0), row("ha112-aurora", "log", 4, 0), row("db-ZXCVBNMASDFGH", "das", 1, 0), row("172.31.14.23", "das", 3, 0)}
	if g = loginBurstMerge(rows, cl, 5); len(g) != 1 || g[0].total != 8 {
		t.Fatalf("das split: %+v", g)
	}
	// When there is no resolution (the cache is empty) the assets count as separate servers: the old behaviour.
	if g = loginBurstMerge(rows, nil, 5); len(g) != 1 || g[0].total != 12 {
		t.Fatalf("no cluster map: %+v", g)
	}
	// Round 1: CloudWatch is not there yet (only DAS 4) -> below the threshold. Round 2: CloudWatch arrived -> it opens (8); then 4 more DAS: the added is exactly 4, the total becomes 12, not 16.
	r1 := []loginBurstRow{row("ha112-pg", "log", 4, 4), row("ha112-aurora", "log", 4, 4), row("172.31.14.23", "das", 4, 4)}
	if g = loginBurstMerge(r1, cl, 5); len(g) != 0 {
		t.Fatalf("nothing new since lo must not match: %+v", g)
	}
	// Rows arriving AFTER hi were not counted (nhi only up to hi): the opening count is the evidence total, the next round adds only the difference.
	open := loginBurstMerge([]loginBurstRow{row("ha112-pg", "log", 4, 0), row("ha112-aurora", "log", 4, 0)}, cl, 5)
	if len(open) != 1 || open[0].total != 8 || open[0].added != 8 {
		t.Fatalf("open: %+v", open)
	}
	next := loginBurstMerge([]loginBurstRow{row("ha112-pg", "log", 4, 4), row("ha112-aurora", "log", 6, 4), row("172.31.14.23", "das", 6, 0)}, cl, 5)
	if len(next) != 1 || next[0].total != 10 || next[0].added != 2 {
		t.Fatalf("next round: %+v", next)
	}
	// Bucket: different buckets are separate groups.
	b1, b2 := row("ha112-pg", "log", 5, 0), row("ha112-pg", "log", 5, 0)
	b1.bkt, b2.bkt = "a", "b"
	if g = loginBurstMerge([]loginBurstRow{b1, b2}, nil, 5); len(g) != 2 {
		t.Fatalf("buckets: %+v", g)
	}
}

// 2.0.141 HANA live test (F6): "threshold 5" means the FIFTH failed login in the window raises the alert (this many OR MORE, like every count threshold of the
// product: the parameter hint says "This many or more failed logins within the window"), and four do not. Pinned in the SQL pre-filter and in the merge decision.
func TestLoginBurstThresholdIsInclusive(t *testing.T) {
	row := func(n uint64) loginBurstRow {
		return loginBurstRow{user: "qs_app", ip: "198.51.100.20", asset: "hxehost", engine: "HANA", kind: "log", nhi: n, nlo: 0}
	}
	if g := loginBurstMerge([]loginBurstRow{row(4)}, nil, 5); len(g) != 0 {
		t.Fatalf("4 failures must not raise a threshold-5 alert: %+v", g)
	}
	if g := loginBurstMerge([]loginBurstRow{row(5)}, nil, 5); len(g) != 1 || g[0].total != 5 || g[0].added != 5 {
		t.Fatalf("the 5th failure must raise a threshold-5 alert: %+v", g)
	}
	if g := loginBurstMerge([]loginBurstRow{row(6)}, nil, 5); len(g) != 1 {
		t.Fatalf("6 failures must raise it as well: %+v", g)
	}
	if q := loginBurstSQL("t WHERE 1", 0, 0, 0, 5); !strings.Contains(q, "HAVING count() >= 5") {
		t.Fatalf("the SQL pre-filter must be inclusive:\n%s", q)
	}
	def := -1
	for _, r := range builtinRules() {
		if r.ID == "login-burst" {
			def = pInt(r.Params, "threshold", -1)
		}
	}
	if def != 5 {
		t.Fatalf("the built-in login-burst threshold is documented as 5: %d", def)
	}
}

// O3 (2.0.139 lab round 4): 3 failed logins on SQLNODE01, alarm event_count 4. The rule was just opened; in the first round lo = hi = bound and the third attempt
// arrived AFTER bound. The old SQL counted nhi without a limit in the first round: opening 3 (including the late row) + the same row in the next round's (lo, hi] 1 = 4.
// In the new SQL the first round's nhi is up to hi: the first round does not match (no new row), the second round opens with 3; event_count = evidence = 3.
func TestLoginBurstFirstRoundLateRowCountedOnce(t *testing.T) {
	row := func(hi, lo uint64) loginBurstRow {
		return loginBurstRow{user: "usera01", ip: "192.0.2.39", asset: "SQLNODE01", engine: "MSSQL", kind: "log", nhi: hi, nlo: lo}
	}
	// Round 1 (lo = hi): 2 attempts up to bound, both up to lo: no new attempt.
	if g := loginBurstMerge([]loginBurstRow{row(2, 2)}, nil, 2); len(g) != 0 {
		t.Fatalf("first round must not match without fresh rows: %+v", g)
	}
	// Round 2: the late third attempt is inside (lo, hi].
	g := loginBurstMerge([]loginBurstRow{row(3, 2)}, nil, 2)
	if len(g) != 1 || g[0].total != 3 || g[0].added != 1 {
		t.Fatalf("second round: %+v", g)
	}
	m := Match{Count: int64(g[0].added), OpenCount: int64(g[0].total)}
	if m.openingCount() != 3 {
		t.Fatalf("opening event_count %d, evidence 3", m.openingCount())
	}
	if !strings.Contains(loginBurstSQL("t WHERE 1", 0, 5, 5, 2), "received_at) <= 5) AS nhi") {
		t.Fatal("first-round nhi unbounded")
	}
}
