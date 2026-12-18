// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"fmt"
	"strings"
	"testing"
)

// The cost of ParseQuery depends on the length and dialect of the SQL (it is parsed without a cache for every event). The load test's narrow/short SQL set is the lower bound of this cost;
// this comparison is meant to reflect the distribution in real traffic (long ORM queries, bulk INSERT, T-SQL) in the capacity plan (docs/PERFORMANCE.md).
func BenchmarkParseQueryByShape(b *testing.B) {
	longSelect := "SELECT " + strings.TrimSuffix(strings.Repeat("o.col_x, ", 30), ", ") +
		" FROM orders o JOIN customers c ON c.id = o.customer_id JOIN regions r ON r.id = c.region_id LEFT JOIN payments p ON p.order_id = o.id" +
		" WHERE c.region = 'EU' AND o.created_at > '2026-10-01' AND o.status IN ('new','paid','shipped') AND p.amount > 100 AND r.code <> 'XX' ORDER BY o.total DESC LIMIT 50"
	var tuples []string
	for i := 0; i < 100; i++ {
		tuples = append(tuples, fmt.Sprintf("(%d, 'user%d', 'login', '2026-10-17 10:00:%02d')", i, i, i%60))
	}
	bulkInsert := "INSERT INTO audit_log (user_id, name, action, ts) VALUES " + strings.Join(tuples, ", ")
	var ids []string
	for i := 0; i < 500; i++ {
		ids = append(ids, fmt.Sprint(100000+i*7))
	}
	inList := "SELECT id, name FROM customers WHERE id IN (" + strings.Join(ids, ",") + ") AND active = 1"
	tsql := "SELECT TOP 10 [o].[Id], [o].[Total] FROM [dbo].[Orders] AS [o] WITH (NOLOCK) JOIN [dbo].[Customers] [c] ON [c].[Id] = [o].[CustomerId] WHERE [c].[Region] = N'EU' ORDER BY [o].[Total] DESC"
	huge := "SELECT id FROM customers WHERE id = 1 /* " + strings.Repeat("x", 20000) + " */"
	short := []string{
		"SELECT id, name, email FROM customers WHERE id = 4711",
		"UPDATE orders SET status = 'shipped', updated_at = NOW() WHERE id = 99",
		"INSERT INTO audit_log (user_id, action, ts) VALUES (7, 'login', NOW())",
		"DELETE FROM sessions WHERE expires_at < NOW() - INTERVAL 7 DAY AND user_id = 12",
		"SELECT COUNT(*), day FROM events WHERE type = 'click' AND user_id = 5 GROUP BY day",
	}
	cases := []struct {
		name string
		sql  []string
		st   string
	}{
		{"short_loadtest_mix", short, "MYSQL"},
		{"orm_long_select_1KB", []string{longSelect}, "MYSQL"},
		{"bulk_insert_100_tuples", []string{bulkInsert}, "MYSQL"},
		{"in_list_500_ids", []string{inList}, "MYSQL"},
		{"tsql_parse_fails_regex_fallback", []string{tsql}, "SQLSERVER"},
		{"huge_20KB_comment", []string{huge}, "MYSQL"},
	}
	for _, tc := range cases {
		tc := tc
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			total := 0
			for i := 0; i < b.N; i++ {
				s := tc.sql[i%len(tc.sql)]
				total += len(s)
				ParseQuery(s, tc.st)
			}
			b.SetBytes(int64(total / b.N))
		})
	}
}
