// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "testing"

// 2.0.107: the verb of a syslog/LEEF SQL line without a verb derives from the first word of the SQL; if a verb exists or the line is not SQL it is left alone.
func TestSQLVerbFallback(t *testing.T) {
	cases := []struct{ verb, rt, sql, want string }{
		{"", "DB_SQL", "SELECT * FROM customers WHERE id = 42", "SELECT"},
		{"", "DB_SQL", "UPDATE customers SET email = 'a@example.com' WHERE id = 42", "UPDATE"},
		{"", "DB_SQL", "CREATE TABLE tutorial_test (id INT)", "CREATE"},
		{"", "DB_SQL", "GRANT SELECT ON customers TO report_user", "GRANT"},
		{"", "DB_SQL", "drop table tutorial_test", "DROP"},
		{"", "DB_SQL", "/* x */ revoke all on t from u", "REVOKE"},
		{"", "DB_SQL", "admin.$cmd.hello({'hello':1})", ""},
		{"", "DB_SQL", "", ""},
		{"CREATE TABLE", "DB_SQL", "CREATE TABLE t (id INT)", "CREATE TABLE"},
		{"", "SESSION_CONNECT", "SELECT 1", ""},
	}
	for _, c := range cases {
		if got := sqlVerbFallback(c.verb, c.rt, c.sql); got != c.want {
			t.Errorf("sqlVerbFallback(%q, %q, %q) = %q, beklenen %q", c.verb, c.rt, c.sql, got, c.want)
		}
	}
}
