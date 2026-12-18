// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package auditoff detects attempts to TURN OFF, reduce or delete the audit / logging feature in a database from the SQL/command text. The aim is to give a provable answer to
// the question "do we get an alarm if audit is turned off in MongoDB?". The patterns are per engine; overly general matches (e.g. just the word
// "audit") are deliberately not used, and to prevent false positives the whole turn-off/configuration
// expression is searched for.
package auditoff

import (
	"regexp"
	"strings"
)

// Rule is a detection rule.
type Rule struct {
	ID      string
	Engine  string // Oracle | SQL Server | PostgreSQL | MySQL | ClickHouse | MongoDB | Couchbase | Genel
	Title   string
	Pattern *regexp.Regexp
}

// Hit is a match.
type Hit struct {
	RuleID  string `json:"rule_id"`
	Engine  string `json:"engine"`
	Title   string `json:"title"`
	Matched string `json:"matched"`
}

func rx(p string) *regexp.Regexp { return regexp.MustCompile(`(?is)` + p) }

// Rules are all the rules (the same patterns are used in ClickHouse with RE2).
var Rules = []Rule{
	// Oracle
	{"ora_noaudit", "Oracle", "NOAUDIT ile denetim kapatma", rx(`\bNOAUDIT\b\s+(?:POLICY\s+)?[A-Z_]`)},
	{"ora_audit_trail", "Oracle", "audit_trail parametresini kapatma", rx(`\bALTER\s+SYSTEM\s+SET\s+audit_trail\s*=\s*'?(?:NONE|FALSE)\b`)},
	{"ora_audit_sys_ops", "Oracle", "audit_sys_operations kapatma", rx(`\bALTER\s+SYSTEM\s+SET\s+audit_sys_operations\s*=\s*'?FALSE\b`)},
	{"ora_drop_policy", "Oracle", "Unified Audit politikasını silme", rx(`\bDROP\s+AUDIT\s+POLICY\b`)},
	{"ora_clean_trail", "Oracle", "Denetim kaydını temizleme", rx(`\bDBMS_AUDIT_MGMT\s*\.\s*(?:CLEAN_AUDIT_TRAIL|DEINIT_CLEANUP)\b`)},
	{"ora_aud_delete", "Oracle", "AUD$ tablosundan silme", rx(`\b(?:DELETE\s+FROM|TRUNCATE\s+TABLE)\s+(?:SYS\s*\.\s*)?AUD\$`)},
	// SQL Server
	{"mssql_audit_off", "SQL Server", "SERVER AUDIT durumunu OFF yapma", rx(`\bALTER\s+SERVER\s+AUDIT\s+(?:SPECIFICATION\s+)?\[?[\w\- ]+\]?\s+WITH\s*\(\s*STATE\s*=\s*OFF\s*\)`)},
	{"mssql_db_audit_off", "SQL Server", "DATABASE AUDIT SPECIFICATION kapatma", rx(`\bALTER\s+DATABASE\s+AUDIT\s+SPECIFICATION\s+\[?[\w\- ]+\]?\s+WITH\s*\(\s*STATE\s*=\s*OFF\s*\)`)},
	{"mssql_drop_audit", "SQL Server", "SERVER/DATABASE AUDIT silme", rx(`\bDROP\s+(?:SERVER\s+AUDIT(?:\s+SPECIFICATION)?|DATABASE\s+AUDIT\s+SPECIFICATION)\b`)},
	{"mssql_c2", "SQL Server", "C2 audit mode kapatma", rx(`\bsp_configure\s+'?c2\s+audit\s+mode'?\s*,\s*0\b`)},
	// PostgreSQL
	{"pg_pgaudit_off", "PostgreSQL", "pgaudit.log'u kapatma", rx(`\b(?:ALTER\s+(?:SYSTEM|DATABASE\s+\S+|ROLE\s+\S+)\s+SET|SET(?:\s+(?:SESSION|LOCAL))?)\s+pgaudit\.log\s*(?:=|TO)\s*'?(?:none|off|-all)'?`)},
	{"pg_log_statement_off", "PostgreSQL", "log_statement'i none yapma", rx(`\bALTER\s+(?:SYSTEM|DATABASE\s+\S+|ROLE\s+\S+)\s+SET\s+log_statement\s*(?:=|TO)\s*'?none'?`)},
	{"pg_drop_ext", "PostgreSQL", "pgaudit eklentisini kaldırma", rx(`\bDROP\s+EXTENSION\s+(?:IF\s+EXISTS\s+)?pgaudit\b`)},
	{"pg_logging_collector", "PostgreSQL", "logging_collector kapatma", rx(`\bALTER\s+SYSTEM\s+SET\s+logging_collector\s*(?:=|TO)\s*'?off'?`)},
	// SAP HANA
	{"hana_audit_off", "SAP HANA", "HANA denetimini kapatma / denetim kaydını temizleme", rx(`\bALTER\s+AUDIT\s+POLICY\s+\S+\s+DISABLE\b|\bglobal_auditing_state\b.{0,60}\b(?:false|off)\b|\bALTER\s+SYSTEM\s+CLEAR\s+AUDIT\s+LOG\b`)},
	// MySQL / MariaDB
	{"my_audit_policy", "MySQL", "audit_log_policy'yi NONE yapma", rx(`\bSET\s+(?:GLOBAL\s+|PERSIST\s+)?audit_log_policy\s*=\s*'?NONE'?`)},
	{"my_audit_disabled", "MySQL", "audit log'u devre dışı bırakma", rx(`\bSET\s+(?:GLOBAL\s+|PERSIST\s+)?(?:audit_log_disabled\s*=\s*(?:ON|1|TRUE)|server_audit_logging\s*=\s*(?:OFF|0))`)},
	{"my_uninstall", "MySQL", "Audit eklentisini kaldırma", rx(`\bUNINSTALL\s+(?:PLUGIN|COMPONENT)\s+'?(?:audit_log|server_audit|file://component_audit_log)`)},
	{"my_general_log", "MySQL", "general_log kapatma", rx(`\bSET\s+(?:GLOBAL\s+)?general_log\s*=\s*(?:OFF|0)\b`)},
	// Percona Server / MySQL audit_log + audit_log_filter (lab E2E E14): these statements are only visible where the server writes them to its own audit log
	// (the audit_log_filter_remove_*() calls and direct edits of the filter tables are; some variable changes are applied before they are logged).
	{"my_audit_param", "MySQL", "audit_log politika/hesap değişkenlerini azaltma", rx(`\bSET\s+(?:GLOBAL\s+|PERSIST\s+|PERSIST_ONLY\s+)?audit_log_(?:statement_policy|connection_policy)\s*=\s*'?(?:NONE|ERRORS)\b|\bSET\s+(?:GLOBAL\s+|PERSIST\s+|PERSIST_ONLY\s+)?audit_log_(?:include|exclude)_accounts\b`)},
	{"my_filter_disable", "MySQL", "audit_log_filter bileşenini devre dışı bırakma", rx(`\bSET\s+(?:GLOBAL\s+|PERSIST\s+|PERSIST_ONLY\s+)?audit_log_filter\.disable\s*=\s*(?:ON|1|TRUE)\b`)},
	{"my_filter_remove", "MySQL", "audit_log_filter filtresini/kullanıcı atamasını silme", rx(`\baudit_log_filter_(?:remove_filter|remove_user)\s*\(|\b(?:DELETE\s+FROM|TRUNCATE(?:\s+TABLE)?|DROP\s+TABLE)\s+(?:IF\s+EXISTS\s+)?` + "`?" + `mysql` + "`?" + `\s*\.\s*` + "`?" + `audit_log_(?:filter|user)\b|\baudit_log_filter_flush\s*\(`)},
	// ClickHouse: the audit trail is system.query_log / system.session_log (lab E2E E15)
	{"ch_log_queries_off", "ClickHouse", "log_queries'i kapatma", rx(`\b(?:SET|SETTINGS)\b[^;]{0,200}?\blog_queries\s*=\s*(?:0|false|'0'|'false')\b`)},
	{"ch_system_log_tamper", "ClickHouse", "system.query_log / session_log tablosunu silme, kırpma ya da değiştirme", rx(`\b(?:TRUNCATE(?:\s+TABLE)?|DROP\s+TABLE|DETACH\s+TABLE|RENAME\s+TABLE|ALTER\s+TABLE|DELETE\s+FROM)\s+(?:IF\s+EXISTS\s+)?` + "`?" + `system` + "`?" + `\s*\.\s*` + "`?" + `(?:query_log|session_log|query_thread_log|query_views_log)\b`)},
	{"ch_system_stop", "ClickHouse", "sistem günlüklerinin yazımını durdurma", rx(`\bSYSTEM\s+STOP\s+(?:[A-Z]+\s+){0,3}(?:` + "`?" + `system` + "`?" + `\s*\.\s*)?` + "`?" + `(?:query_log|session_log|query_thread_log)\b|\bSYSTEM\s+STOP\s+(?:LOGS|LOGGING)\b`)},
	// MongoDB
	{"mongo_audit_param", "MongoDB", "auditAuthorizationSuccess kapatma", rx(`\bsetParameter\b.{0,80}\bauditAuthorizationSuccess\b\W{1,6}(?:false|0)\b`)},
	{"mongo_profiling_off", "MongoDB", "Profiler'ı kapatma", rx(`\bsetProfilingLevel\s*\(\s*0\b`)},
	{"mongo_audit_dest", "MongoDB", "Audit hedefini/filtresini değiştirme", rx(`\b(?:auditLog\.(?:destination|filter)|setAuditConfig|auditFilter)\b`)},
	// Couchbase
	{"cb_audit_off", "Couchbase", "Couchbase audit'i kapatma", rx(`/settings/audit\b.{0,200}\bauditdEnabled\s*[=:]\s*(?:false|0)\b|\bauditdEnabled\s*[=:]\s*(?:false|0)\b.{0,200}/settings/audit`)},
	// Genel
	{"gen_audit_off", "Genel", "Audit kapatma ifadesi", rx(`\b(?:disable|stop|turn\s+off|switch\s+off)\s+(?:the\s+)?(?:database\s+)?audit(?:ing)?\b|\baudit(?:ing)?\s+(?:disable|off|stop)\b`)},
}

// Detect returns all the audit-disabling matches in a command text.
func Detect(sql string) []Hit {
	var hits []Hit
	if strings.TrimSpace(sql) == "" {
		return hits
	}
	for _, r := range Rules {
		if loc := r.Pattern.FindStringIndex(sql); loc != nil {
			m := sql[loc[0]:loc[1]]
			if len(m) > 160 {
				m = m[:160]
			}
			hits = append(hits, Hit{RuleID: r.ID, Engine: r.Engine, Title: r.Title, Matched: m})
		}
	}
	return hits
}

// CombinedPattern is the combination of all the rules as a single RE2 pattern (for ClickHouse match()).
func CombinedPattern() string {
	parts := make([]string, 0, len(Rules))
	for _, r := range Rules {
		// Keep the (?is) flag in every part; apply it inside the group when combining.
		src := strings.TrimPrefix(r.Pattern.String(), "(?is)")
		parts = append(parts, "(?:"+src+")")
	}
	return "(?is)" + strings.Join(parts, "|")
}

// Keywords are the keywords for a cheap substring pre-filter in ClickHouse (lower case).
func Keywords() []string {
	return []string{"audit", "setprofilinglevel", "general_log", "log_statement", "logging_collector", "c2 audit", "aud$", "log_queries", "query_log", "session_log", "query_thread_log", "system stop"}
}
