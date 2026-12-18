// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auditoff

import (
	"regexp"
	"testing"
)

func TestDetectPositives(t *testing.T) {
	cases := []struct{ sql, rule string }{
		{"NOAUDIT SELECT TABLE BY hr", "ora_noaudit"},
		{"alter system set audit_trail=none scope=spfile", "ora_audit_trail"},
		{"ALTER SYSTEM SET audit_trail = 'FALSE'", "ora_audit_trail"},
		{"DROP AUDIT POLICY ora_secure_config", "ora_drop_policy"},
		{"EXEC DBMS_AUDIT_MGMT.CLEAN_AUDIT_TRAIL(audit_trail_type=>1)", "ora_clean_trail"},
		{"DELETE FROM sys.aud$ WHERE ntimestamp# < sysdate-30", "ora_aud_delete"},
		{"ALTER SERVER AUDIT [Audit-Logins] WITH (STATE = OFF)", "mssql_audit_off"},
		{"alter server audit specification srv_audit_spec with (state=off)", "mssql_audit_off"},
		{"DROP SERVER AUDIT SPECIFICATION x", "mssql_drop_audit"},
		{"ALTER DATABASE AUDIT SPECIFICATION [dbspec] WITH (STATE = OFF)", "mssql_db_audit_off"},
		{"EXEC sp_configure 'c2 audit mode', 0", "mssql_c2"},
		{"ALTER SYSTEM SET pgaudit.log = 'none'", "pg_pgaudit_off"},
		{"ALTER ROLE app SET pgaudit.log TO 'none'", "pg_pgaudit_off"},
		{"SET pgaudit.log = 'none'", "pg_pgaudit_off"},
		{"ALTER SYSTEM SET log_statement = 'none'", "pg_log_statement_off"},
		{"DROP EXTENSION IF EXISTS pgaudit", "pg_drop_ext"},
		{"SET GLOBAL audit_log_policy = 'NONE'", "my_audit_policy"},
		{"SET PERSIST audit_log_disabled = ON", "my_audit_disabled"},
		{"UNINSTALL PLUGIN audit_log", "my_uninstall"},
		{"SET GLOBAL general_log = OFF", "my_general_log"},
		{`db.adminCommand({ setParameter: 1, auditAuthorizationSuccess: false })`, "mongo_audit_param"},
		{`db.setProfilingLevel(0)`, "mongo_profiling_off"},
		{`POST /settings/audit auditdEnabled=false&logPath=/var/log`, "cb_audit_off"},
		{"disable audit on the database", "gen_audit_off"},
		// E14: Percona audit_log / audit_log_filter
		{"SET GLOBAL audit_log_statement_policy = NONE", "my_audit_param"},
		{"SET PERSIST audit_log_connection_policy='ERRORS'", "my_audit_param"},
		{"SET GLOBAL audit_log_exclude_accounts = 'app@%'", "my_audit_param"},
		{"SET GLOBAL audit_log_filter.disable = ON", "my_filter_disable"},
		{"SELECT audit_log_filter_remove_filter('log_all')", "my_filter_remove"},
		{"SELECT audit_log_filter_remove_user('%')", "my_filter_remove"},
		{"DELETE FROM mysql.audit_log_filter WHERE name='log_all'", "my_filter_remove"},
		{"TRUNCATE TABLE `mysql`.`audit_log_user`", "my_filter_remove"},
		{"SELECT audit_log_filter_flush()", "my_filter_remove"},
		{"UNINSTALL COMPONENT 'file://component_audit_log_filter'", "my_uninstall"},
		{"SET GLOBAL audit_log_policy = NONE", "my_audit_policy"},
		// E15: ClickHouse
		{"SET log_queries = 0", "ch_log_queries_off"},
		{"SET log_queries=false", "ch_log_queries_off"},
		{"SET max_threads = 4, log_queries = 0", "ch_log_queries_off"},
		{"ALTER USER app SETTINGS log_queries = 0", "ch_log_queries_off"},
		{"SELECT 1 SETTINGS log_queries = 0", "ch_log_queries_off"},
		{"TRUNCATE TABLE system.query_log", "ch_system_log_tamper"},
		{"truncate table system.session_log", "ch_system_log_tamper"},
		{"DROP TABLE IF EXISTS system.query_log", "ch_system_log_tamper"},
		{"ALTER TABLE system.query_log MODIFY TTL event_date + INTERVAL 1 DAY", "ch_system_log_tamper"},
		{"ALTER TABLE system.query_log DELETE WHERE user = 'app'", "ch_system_log_tamper"},
		{"RENAME TABLE system.query_log TO default.q", "ch_system_log_tamper"},
		{"SYSTEM STOP MERGES system.query_log", "ch_system_stop"},
		{"SYSTEM STOP TTL MERGES system.session_log", "ch_system_stop"},
	}
	for _, c := range cases {
		hits := Detect(c.sql)
		found := false
		for _, h := range hits {
			if h.RuleID == c.rule {
				found = true
			}
		}
		if !found {
			t.Errorf("%q → %s bekleniyordu, bulunan: %+v", c.sql, c.rule, hits)
		}
	}
}

func TestDetectNegatives(t *testing.T) {
	benign := []string{
		"SELECT * FROM audit_log WHERE user_id = 5",
		"INSERT INTO audit_trail (user_name, action) VALUES ('a','b')",
		"ALTER SERVER AUDIT [Audit-Logins] WITH (STATE = ON)",
		"ALTER SYSTEM SET pgaudit.log = 'all'",
		"SET pgaudit.log = 'read, write'",
		"SET GLOBAL audit_log_policy = 'ALL'",
		"ALTER SYSTEM SET audit_trail = DB",
		"CREATE AUDIT POLICY p ACTIONS SELECT ON hr.employees",
		"db.setProfilingLevel(2)",
		"db.adminCommand({ setParameter: 1, auditAuthorizationSuccess: true })",
		"AUDIT SELECT ON hr.employees BY ACCESS",
		"POST /settings/audit auditdEnabled=true",
		"select 'audit disabled' as note from dual where 1=0 -- audit report",
		"SELECT COUNT(*) FROM sys.server_audits WHERE is_state_enabled = 0",
		"SET GLOBAL general_log = ON",
		"SELECT xp_cmdshell_proxy FROM sys.credentials",
		"SET GLOBAL audit_log_statement_policy = ALL",
		"SET GLOBAL audit_log_filter.disable = OFF",
		"SELECT audit_log_filter_set_user('%', 'log_all'", "SELECT audit_log_filter_set_filter('log_all', '{\"filter\": {\"log\": true}}')",
		"SELECT * FROM mysql.audit_log_filter",
		"SET log_queries = 1",
		"SET max_threads = 4",
		"SELECT count() FROM system.query_log WHERE event_date = today()",
		"SELECT user FROM system.session_log SETTINGS max_threads = 2",
		"SYSTEM FLUSH LOGS",
		"SYSTEM STOP MERGES default.events",
		"OPTIMIZE TABLE system.query_log",
		"SET log_queries_min_type = 'QUERY_FINISH'",
	}
	for _, s := range benign {
		if hits := Detect(s); len(hits) > 0 {
			t.Errorf("yanlış pozitif: %q → %+v", s, hits)
		}
	}
}

func TestCombinedPatternMatchesSameAsDetect(t *testing.T) {
	re, err := regexp.Compile(CombinedPattern())
	if err != nil {
		t.Fatalf("birleşik desen derlenemedi: %v", err)
	}
	for _, s := range []string{"ALTER SERVER AUDIT a WITH (STATE = OFF)", "db.setProfilingLevel(0)", "SET GLOBAL audit_log_policy='NONE'"} {
		if !re.MatchString(s) {
			t.Errorf("birleşik desen eşleşmedi: %q", s)
		}
	}
	for _, s := range []string{"SELECT 1", "SET GLOBAL audit_log_policy='ALL'"} {
		if re.MatchString(s) {
			t.Errorf("birleşik desen yanlış eşleşti: %q", s)
		}
	}
}
