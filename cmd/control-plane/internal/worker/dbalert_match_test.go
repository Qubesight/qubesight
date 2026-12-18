// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"testing"
)

func TestTableConditionMatches(t *testing.T) {
	cases := []struct {
		rule, affected string
		want           bool
	}{
		{"salary", "salary", true},
		{"salary", "Salary", true},
		{"salary", "dbo.salary", true},    // it must not be possible to bypass the rule by qualifying with a schema
		{"salary", "hr.dbo.salary", true}, // three-part T-SQL name
		{"salary", "public.salary", true}, // PostgreSQL
		{"salary", "hr.salary", true},     // MySQL
		{"dbo.salary", "dbo.salary", true},
		{"dbo.salary", "hr.dbo.salary", true},
		{"dbo.salary", "salary", false},    // default schema is unknown
		{"dbo.salary", "hr.salary", false}, // other schema
		{"[dbo].[Salary]", "dbo.salary", true},
		{"`hr`.`salary`", "hr.salary", true},
		{`"public"."salary"`, "public.salary", true},
		{"salary", "salaryhistory", false}, // the last segment must match exactly
		{"salary", "dbo.salary_archive", false},
		{"alary", "salary", false},
		{"", "salary", false}, // an empty rule must match nothing
		{" ", "salary", false},
		{"salary", "", false},
		{".", "dbo.salary", false}, // empty parts do not match
		{"dbo.", "dbo.salary", false},
	}
	for _, c := range cases {
		if got := tableConditionMatches(c.rule, c.affected); got != c.want {
			t.Errorf("tableConditionMatches(%q, %q) = %v, beklenen %v", c.rule, c.affected, got, c.want)
		}
	}
}

// End to end: a single DB_ALERT rule written without a schema ("salary") must also make schema-qualified T-SQL queries (dbo.salary, hr.dbo.salary) critical.
func TestFlushBatchDBAlertMatchesSchemaQualifiedTables(t *testing.T) {
	mockCH := &mockCHConn{}
	w := &IngestionWorker{chConn: mockCH, dbAlertRules: []DBAlertRule{{Name: "salary-delete", Severity: "CRITICAL",
		Condition: DBAlertCondition{QueryCategory: "DML_MODIFY", AffectedTables: []string{"salary"}}}}}
	mk := func(sql string) RawLog {
		return RawLog{Source: "eventhub:x", LogSource: "eventhub:x", IntegrationID: "i1", SqlTimestamp: "2026-10-17 10:00:00.000", ReceivedAt: "2026-10-17T10:00:01.000Z",
			DbUser: "mallory", SqlQuery: sql, ServerType: "AZURE SQL", IsParsed: true}
	}
	cases := []struct {
		sql  string
		risk uint8
	}{
		{"DELETE FROM salary WHERE id < 100", 100},
		{"DELETE FROM dbo.salary WHERE id < 100", 100},
		{"DELETE FROM hr.dbo.salary WHERE id < 100", 100},
		{"DELETE FROM dbo.salary_archive WHERE id < 100", 0},
		{"SELECT * FROM dbo.salary", 0}, // the rule is only for DML_MODIFY
	}
	batch := make([]RawLog, len(cases))
	for i, c := range cases {
		batch[i] = mk(c.sql)
	}
	if err := w.flushBatch(context.Background(), batch, nil); err != nil {
		t.Fatal(err)
	}
	if mockCH.batch == nil || len(mockCH.batch.appended) != len(cases) {
		t.Fatalf("%d satır yazılmalıydı: %+v", len(cases), mockCH.batch)
	}
	for i, c := range cases {
		row := mockCH.batch.appended[i]
		if got := row[6].(uint8); got != c.risk {
			t.Errorf("%q: risk_score %d, beklenen %d", c.sql, got, c.risk)
		}
		wantSev := ""
		if c.risk == 100 {
			wantSev = "CRITICAL"
		}
		if got := row[11].(string); got != wantSev {
			t.Errorf("%q: severity %q, beklenen %q", c.sql, got, wantSev)
		}
	}
}

// End to end: a DB_ALERT rule on the "salary" table must also make queries critical that read the table via JOIN, subquery, derived table, INSERT ... SELECT or UNION
// (previously only the tables in the top-level FROM list were seen, and JOIN bypassed the rule).
func TestFlushBatchDBAlertSeesSensitiveTableThroughJoinsAndSubqueries(t *testing.T) {
	mockCH := &mockCHConn{}
	w := &IngestionWorker{chConn: mockCH, dbAlertRules: []DBAlertRule{{Name: "salary-any-access", Severity: "CRITICAL",
		Condition: DBAlertCondition{AffectedTables: []string{"salary"}}}}}
	mk := func(sql string) RawLog {
		return RawLog{Source: "kafka:raw-db-logs", LogSource: "MYSQL", SqlTimestamp: "2026-10-17 10:00:00.000", ReceivedAt: "2026-10-17T10:00:01.000Z",
			DbUser: "mallory", SqlQuery: sql, ServerType: "MYSQL", IsParsed: true}
	}
	cases := []struct {
		sql  string
		risk uint8
	}{
		{"SELECT * FROM salary", 100},
		{"SELECT o.id FROM orders o JOIN salary s ON s.id = o.id", 100},
		{"SELECT o.id FROM orders o LEFT JOIN hr.salary s USING (id)", 100},
		{"SELECT name FROM customers WHERE id IN (SELECT cid FROM salary)", 100},
		{"SELECT * FROM (SELECT * FROM salary) t", 100},
		{"INSERT INTO t1 SELECT * FROM salary", 100},
		{"UPDATE orders o JOIN salary s ON s.id = o.id SET o.x = 1", 100},
		{"SELECT a FROM t1 UNION SELECT b FROM salary", 100},
		{"SELECT o.id FROM orders o JOIN salary_archive s ON s.id = o.id", 0},
		{"SELECT * FROM orders", 0},
	}
	batch := make([]RawLog, len(cases))
	for i, c := range cases {
		batch[i] = mk(c.sql)
	}
	if err := w.flushBatch(context.Background(), batch, nil); err != nil {
		t.Fatal(err)
	}
	if mockCH.batch == nil || len(mockCH.batch.appended) != len(cases) {
		t.Fatalf("%d satır yazılmalıydı: %+v", len(cases), mockCH.batch)
	}
	for i, c := range cases {
		if got := mockCH.batch.appended[i][6].(uint8); got != c.risk {
			t.Errorf("%q: risk_score %d, beklenen %d", c.sql, got, c.risk)
		}
	}
}
