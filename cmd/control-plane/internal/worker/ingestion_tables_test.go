// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"reflect"
	"testing"
)

// Table names must also be extracted from texts such as T-SQL that the MySQL-grammar parser cannot resolve: sensitive object alarms rely on the table name.
func TestParseQueryExtractsTablesFromUnparsableSQL(t *testing.T) {
	cases := []struct {
		name, sql, server string
		category          string
		tables            []string
	}{
		{"T-SQL TOP", "SELECT TOP 5 * FROM customers WHERE id > 3", "MSSQL", "DQL_SELECT", []string{"customers"}},
		{"köşeli adlar", "SELECT name FROM [crm].[dbo].[Customers] WITH (NOLOCK) WHERE x = 1", "MSSQL", "DQL_SELECT", []string{"crm.dbo.Customers"}},
		{"JOIN", "SELECT TOP 1 a.x FROM [dbo].[orders] a INNER JOIN dbo.payments p ON p.id = a.id", "MSSQL", "DQL_SELECT", []string{"dbo.orders", "dbo.payments"}},
		{"DELETE", "DELETE TOP (100) FROM [dbo].[customers] WHERE id < 100", "MSSQL", "DML_MODIFY", []string{"dbo.customers"}},
		{"INSERT INTO", "INSERT INTO [payments] (a) OUTPUT inserted.id VALUES (1)", "MSSQL", "DML_MODIFY", []string{"payments"}},
		{"UPDATE", "UPDATE TOP (10) salary SET amount = 0", "MSSQL", "DML_MODIFY", []string{"salary"}},
		{"TRUNCATE", "TRUNCATE TABLE dbo.payments", "MSSQL", "DDL", []string{"dbo.payments"}},
		{"DROP TABLE", "DROP TABLE IF EXISTS [hr].[salary];", "MSSQL", "DDL", []string{"hr.salary"}},
		{"yorumlar yok sayılır", "/* FROM fake */ SELECT TOP 2 * FROM real_table -- FROM comment_table", "MSSQL", "DQL_SELECT", []string{"real_table"}},
		{"geçici tablo ve alt sorgu atlanır", "SELECT TOP 1 * FROM (SELECT 1 AS x) q JOIN #tmp t ON 1=1 JOIN customers c ON 1=1", "MSSQL", "DQL_SELECT", []string{"customers"}},
	}
	for _, c := range cases {
		cat, tables, _, _ := ParseQuery(c.sql, c.server)
		if cat != c.category || !reflect.DeepEqual(tables, c.tables) {
			t.Errorf("%s: kategori=%s tablolar=%v (beklenen %s %v)", c.name, cat, tables, c.category, c.tables)
		}
	}
	// Standard SQL the parser can resolve stays the same.
	if cat, tables, _, err := ParseQuery("SELECT * FROM customers WHERE id = 1", "MYSQL"); err != nil || cat != "DQL_SELECT" || !reflect.DeepEqual(tables, []string{"customers"}) {
		t.Fatalf("standart SQL: %s %v %v", cat, tables, err)
	}
}

// Even in statements the MySQL grammar can resolve, the tables inside JOIN, subquery, derived table, INSERT ... SELECT and UNION must be found; otherwise a DB_ALERT rule such as "salary"
// misses a query that reads the sensitive table via JOIN.
func TestParseQueryFindsTablesInJoinsSubqueriesAndUnions(t *testing.T) {
	cases := []struct {
		name, sql string
		category  string
		tables    []string
	}{
		{"JOIN", "SELECT o.id FROM orders o JOIN salary s ON s.id = o.id", "DQL_SELECT", []string{"orders", "salary"}},
		{"LEFT JOIN USING", "SELECT * FROM orders LEFT JOIN salary USING (id)", "DQL_SELECT", []string{"orders", "salary"}},
		{"üç tablo, şema nitelikli", "SELECT 1 FROM a JOIN hr.salary s ON 1=1 JOIN c ON 1=1", "DQL_SELECT", []string{"a", "hr.salary", "c"}},
		{"virgüllü FROM", "SELECT * FROM a, b WHERE a.id = b.id", "DQL_SELECT", []string{"a", "b"}},
		{"WHERE ... IN (SELECT ...)", "SELECT name FROM customers WHERE id IN (SELECT cid FROM salary)", "DQL_SELECT", []string{"customers", "salary"}},
		{"EXISTS alt sorgusu", "SELECT 1 FROM customers c WHERE EXISTS (SELECT 1 FROM salary s WHERE s.cid = c.id)", "DQL_SELECT", []string{"customers", "salary"}},
		{"türetilmiş tablo", "SELECT * FROM (SELECT * FROM salary) t", "DQL_SELECT", []string{"salary"}},
		{"UNION", "SELECT a FROM t1 UNION SELECT b FROM salary", "DQL_SELECT", []string{"t1", "salary"}},
		{"INSERT ... SELECT", "INSERT INTO t1 SELECT * FROM salary", "DML_MODIFY", []string{"t1", "salary"}},
		{"UPDATE ... JOIN", "UPDATE orders o JOIN salary s ON s.id = o.id SET o.x = 1", "DML_MODIFY", []string{"orders", "salary"}},
		{"DELETE alt sorgusu", "DELETE FROM orders WHERE cid IN (SELECT id FROM salary)", "DML_MODIFY", []string{"orders", "salary"}},
		{"kendine JOIN tekrarsız", "SELECT * FROM a JOIN a b ON 1=1", "DQL_SELECT", []string{"a"}},
		{"takma ad tablo sayılmaz", "SELECT s.id FROM salary s", "DQL_SELECT", []string{"salary"}},
		{"değişmeyen basit sorgu", "SELECT * FROM customers WHERE id = 1", "DQL_SELECT", []string{"customers"}},
		{"INSERT hedefi", "INSERT INTO audit_log (a) VALUES (1)", "DML_MODIFY", []string{"audit_log"}},
	}
	for _, c := range cases {
		cat, tables, _, err := ParseQuery(c.sql, "MYSQL")
		if err != nil {
			t.Errorf("%s: ayrıştırma hatası %v", c.name, err)
			continue
		}
		if cat != c.category || !reflect.DeepEqual(tables, c.tables) {
			t.Errorf("%s: kategori=%s tablolar=%v (beklenen %s %v)", c.name, cat, tables, c.category, c.tables)
		}
	}
}
