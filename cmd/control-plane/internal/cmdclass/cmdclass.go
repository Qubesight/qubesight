// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package cmdclass is the classification table of database commands: it is the ONLY source that says which operation
// class a command (the verb or the start of the SQL/command text) falls into. Two layers derive from this table and thus put the same command into the same class:
//
//   - Read time (internal/api, ClickHouse expression): the Assurance Center's operation class (SELECT/INSERT/UPDATE/DELETE/TRUNCATE/DDL/DCL/EXEC/
//     TCL/SESSION/PROC/ADMIN) and the command class of dashboards/reports (SELECT/DML/DDL/DCL/TCL/EXEC/SESSION/PROC/ADMIN). The patterns
//     are applied with ClickHouse match() to the uppercased verb.
//   - Write time (internal/worker): the row's query_category value (DQL_SELECT/DML_MODIFY/DDL/DCL/TCL/EXEC/SESSION/PROC/ADMIN). The patterns
//     are applied with Go regexp to the uppercased SQL/command text (when the SQL parser cannot give the type).
//
// Classes (by command class name):
//
//	SELECT  read (SELECT, WITH, SHOW, DESCRIBE, EXPLAIN, MongoDB find/aggregate, Couchbase get/lookupIn...)
//	DML     data write (INSERT/UPDATE/DELETE/MERGE/UPSERT/COPY...; INSERT/UPDATE/DELETE are separate in the operation class)
//	DDL     schema (CREATE/ALTER/DROP/RENAME/COMMENT/TRUNCATE...; TRUNCATE is separate in the operation class)
//	DCL     privilege (GRANT/REVOKE/DENY, SET PASSWORD, MongoDB user/role commands)
//	EXEC    procedure/command execution (EXEC/EXECUTE/CALL/sp_/xp_, a T-SQL procedure call starting with a bracketed name [db].[schema].sp_x,
//	        a statement consisting of a single bare name: in T-SQL this is a procedure call)
//	TCL     transaction control (BEGIN/START/COMMIT/ROLLBACK/SAVEPOINT/RELEASE/END/ABORT, SET TRANSACTION, XA, LOCK/UNLOCK,
//	        MongoDB startTransaction/commitTransaction/abortTransaction). BEGIN is always TCL: the Guardium verb says only "BEGIN",
//	        T-SQL/PL-SQL cannot tell a "BEGIN ... END" block from "BEGIN TRAN" (user decision, 9 November). BEGIN TRY/CATCH is flow (PROC).
//	SESSION session/environment (SET, USE, ALTER SESSION, RESET, DISCARD, PREPARE/DEALLOCATE, REVERT, LISTEN/NOTIFY, driver handshake and
//	        heartbeat: hello/isMaster/ping, authentication steps saslStart/saslContinue, endSessions, Couchbase bucket selection...)
//	PROC    flow/block (IF/ELSE/WHILE/DECLARE/DO/LOOP/RETURN/PRINT/RAISERROR/THROW/WAITFOR, cursor OPEN/FETCH/CLOSE, anonymous blocks)
//	ADMIN   administration/monitoring (DBCC, BACKUP/RESTORE, STARTUP/SHUTDOWN, FLUSH, ANALYZE/VACUUM/OPTIMIZE/REINDEX, CHECKPOINT, KILL,
//	        RECONFIGURE, INSTALL/UNINSTALL PLUGIN, ALTER SYSTEM, MongoDB server/statistics commands, Couchbase __CB REST and
//	        eventing management requests)
//
// OTHER is only a theoretical fallback (unrecognized text of several words, garbage); every observed command must fall into a class.
// When the table changes the summaries at read time stay with the old class: the version mark in internal/api/command_class.go is incremented and the previous
// table is kept frozen there (to find the days to repair).
package cmdclass

import (
	"regexp"
	"strings"
)

// Rule is a row of the ordered table. A text falls into Class if it starts with a phrase in Words (followed by a non-name character or the end of the text)
// or with a prefix in Prefixes (unbounded) or with Pattern. Order matters: the first matching rule wins.
type Rule struct {
	Class    string   // operation class: SELECT, INSERT, UPDATE, DELETE, TRUNCATE, DCL, DDL, EXEC, TCL, SESSION, PROC, ADMIN
	Words    []string // uppercase keywords/phrases ("ALTER SESSION")
	Prefixes []string // unbounded prefixes (SP_, XP_)
	Pattern  string   // extra RE2 pattern (anchored at the start; a backslash is written once, contains no single quote)
	Tokens   []string // words that must appear in a text matching Pattern (cheap pre-filter)
	Override bool     // priority phrase: in the worker it also overrides the type from the SQL parser ("select bucket" is not a SELECT)
}

// Rules: the classification table. The first section (priority phrases) overrides the class of a more general word ("ALTER SESSION" != DDL);
// the second section is the v2 table (SELECT...EXEC, unchanged); the third section is the classes added in v3.
var Rules = []Rule{
	// Priority phrases.
	{Class: "SESSION", Words: []string{"ALTER SESSION", "SELECT BUCKET", "SELECT_BUCKET", "THE SPECIFIED BUCKET WAS SELECTED"}, Override: true},
	{Class: "ADMIN", Words: []string{"ALTER SYSTEM", "START SLAVE", "START REPLICA", "START GROUP_REPLICATION"}, Override: true},

	// v2 table (SQL verbs, MongoDB and Couchbase data commands).
	{Class: "SELECT", Words: []string{"SELECT", "WITH", "UNION", "SHOW", "DESCRIBE", "DESC", "EXPLAIN", "FIND", "AGGREGATE", "COUNT", "DISTINCT", "GET", "READ", "QUERY",
		"GETMORE", "CURSOR", "LISTCOLLECTIONS", "LISTINDEXES", "LISTDATABASES", "LOOKUPIN"}},
	{Class: "INSERT", Words: []string{"INSERT", "REPLACE", "UPSERT", "INSERTONE", "INSERTMANY", "LOAD", "COPY"}},
	{Class: "UPDATE", Words: []string{"UPDATE", "MERGE", "UPDATEONE", "UPDATEMANY", "FINDANDMODIFY", "FINDONEANDUPDATE", "FINDONEANDREPLACE", "SAVE", "MUTATEIN"}},
	{Class: "DELETE", Words: []string{"DELETE", "REMOVE", "DELETEONE", "DELETEMANY", "FINDONEANDDELETE"}},
	{Class: "TRUNCATE", Words: []string{"TRUNCATE"}},
	{Class: "DCL", Words: []string{"GRANT", "REVOKE", "DENY", "CREATEUSER", "DROPUSER", "UPDATEUSER", "GRANTROLESTOUSER", "REVOKEROLESFROMUSER", "CREATEROLE", "DROPROLE",
		"GRANTPRIVILEGESTOROLE", "SET PASSWORD", "UPDATEROLE", "REVOKEPRIVILEGESFROMROLE", "GRANTROLESTOROLE", "REVOKEROLESFROMROLE", "DROPALLUSERSFROMDATABASE",
		"DROPALLROLESFROMDATABASE"}},
	{Class: "DDL", Words: []string{"CREATE", "ALTER", "DROP", "RENAME", "COMMENT", "CREATEINDEX", "CREATEINDEXES", "DROPINDEX", "DROPINDEXES", "DROPDATABASE",
		"DROPCOLLECTION", "CREATECOLLECTION", "COLLMOD", "RENAMECOLLECTION", "CREATEVIEW", "CONVERTTOCAPPED"}},
	{Class: "EXEC", Prefixes: []string{"EXEC", "EXECUTE", "CALL", "SP_", "XP_"}},

	// v3: a T-SQL procedure call starting with a bracketed name ("[Alexdb].[sys].sp_schemata_rowset ''").
	{Class: "EXEC", Pattern: `\[`, Tokens: []string{"["}},
	// v3: flow/block. Before TCL: "BEGIN TRY" is a block, "BEGIN" alone is TCL.
	{Class: "PROC", Words: []string{"BEGIN TRY", "BEGIN CATCH", "END TRY", "END CATCH", "END IF", "END LOOP", "END WHILE", "IF", "ELSE", "ELSIF", "ELSEIF", "DECLARE",
		"WHILE", "DO", "LOOP", "REPEAT", "GOTO", "RETURN", "PRINT", "RAISERROR", "THROW", "WAITFOR", "BREAK", "CONTINUE", "LEAVE", "ITERATE", "SIGNAL", "RESIGNAL",
		"OPEN", "FETCH", "CLOSE"}},
	// v3: transaction control. Before SESSION: "SET TRANSACTION" != SET.
	{Class: "TCL", Words: []string{"COMMIT", "ROLLBACK", "SAVEPOINT", "BEGIN", "START", "END", "RELEASE", "ABORT", "XA", "LOCK", "UNLOCK", "SET TRANSACTION",
		"SET AUTOCOMMIT", "SET IMPLICIT_TRANSACTIONS", "PREPARE TRANSACTION", "COMMITTRANSACTION", "ABORTTRANSACTION", "STARTTRANSACTION"}},
	// v3: session/environment (including the driver handshake, heartbeat and authentication steps).
	{Class: "SESSION", Words: []string{"SET", "USE", "RESET", "DISCARD", "PREPARE", "DEALLOCATE", "REVERT", "LISTEN", "UNLISTEN", "NOTIFY", "CONNECT", "DISCONNECT",
		"LOGIN", "LOGON", "LOGOUT", "LOGOFF", "SESSION_STARTED", "SESSION_ENDED", "HELLO", "ISMASTER", "PING", "SASLSTART", "SASLCONTINUE", "AUTHENTICATE", "GETNONCE",
		"ENDSESSIONS", "STARTSESSION", "REFRESHSESSIONS", "WHATSMYURI", "CONNECTIONSTATUS", "KILLCURSORS"}},
	// v3: mongosh handshake, as command text in the verb field ("ADMIN.$CMD.FIND({'ISMASTER':1,...").
	{Class: "SESSION", Pattern: `[A-Z0-9_-]+\.\$CMD\.FIND\(\{.(ISMASTER|HELLO)`, Tokens: []string{"$CMD"}},
	// v3: administration/monitoring.
	{Class: "ADMIN", Words: []string{"DBCC", "BACKUP", "RESTORE", "STARTUP", "SHUTDOWN", "FLUSH", "ANALYZE", "ANALYSE", "VACUUM", "CHECKPOINT", "KILL", "RECONFIGURE",
		"INSTALL", "UNINSTALL", "OPTIMIZE", "CHECK", "REPAIR", "CHECKSUM", "CLUSTER", "REINDEX", "COMPACT", "STOP", "PURGE", "CHANGE", "AUDIT", "NOAUDIT",
		"ADMINISTER", "CACHE", "BINLOG",
		// Couchbase: REST calls (__CB GET /pools..., /_prometheusMetrics...) and eventing management requests ("Request to fetch eventing functions", "List Function").
		"__CB", "REQUEST", "LIST",
		// MongoDB server/monitoring commands.
		"BUILDINFO", "HOSTINFO", "SERVERSTATUS", "GETPARAMETER", "SETPARAMETER", "GETCMDLINEOPTS", "GETLOG", "REPLSETGETSTATUS", "REPLSETGETCONFIG",
		"REPLSETINITIATE", "REPLSETRECONFIG", "COLLSTATS", "DBSTATS", "DATASIZE", "VALIDATE", "PROFILE", "CURRENTOP", "KILLOP", "KILLSESSIONS", "FSYNC", "TOP",
		"FEATURES", "LOCKINFO", "USERSINFO", "ROLESINFO", "LOGROTATE", "ATLASVERSION", "LISTCOMMANDS", "GETFREEMONITORINGSTATUS", "GETDEFAULTRWCONCERN",
		"GETCLUSTERPARAMETER", "SERVERINFO"}},
}

// identTail: characters that cannot follow a keyword (meaning the name continues).
const identTail = `([^A-Z0-9_]|$)`

// RE is the rule's RE2 pattern anchored at the start (applied to uppercase text; backslashes written once).
func (r Rule) RE() string {
	var alts []string
	if len(r.Words) > 0 {
		alts = append(alts, "("+strings.Join(quoteAll(r.Words), "|")+")"+identTail)
	}
	if len(r.Prefixes) > 0 {
		alts = append(alts, "("+strings.Join(quoteAll(r.Prefixes), "|")+")")
	}
	if r.Pattern != "" {
		alts = append(alts, r.Pattern)
	}
	if len(alts) == 1 {
		return "^" + alts[0]
	}
	return "^(" + strings.Join(alts, "|") + ")"
}

func quoteAll(ws []string) []string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = regexp.QuoteMeta(w)
	}
	return out
}

// PrefilterTokens are the words that must appear in a verb that matches the rule or in the first word of the query (the first word of every phrase, the prefixes,
// the words of Pattern). The cheap pre-filter at read time (substring search) uses them; being a superset is enough.
func (r Rule) PrefilterTokens() []string {
	seen := map[string]bool{}
	var out []string
	add := func(t string) {
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, w := range r.Words {
		add(strings.Fields(w)[0])
	}
	for _, p := range r.Prefixes {
		add(p)
	}
	for _, t := range r.Tokens {
		add(t)
	}
	return out
}

// CommandClass: operation class -> command class (the coarse class of dashboards/reports).
func CommandClass(opClass string) string {
	switch opClass {
	case "INSERT", "UPDATE", "DELETE":
		return "DML"
	case "TRUNCATE":
		return "DDL"
	}
	return opClass
}

// WorkerCategory: operation class -> the worker's query_category value. The worker's AUTH value (login/logout events, MongoDB
// saslStart/authenticate) corresponds to the SESSION class at read time.
func WorkerCategory(opClass string) string {
	switch opClass {
	case "SELECT":
		return "DQL_SELECT"
	case "INSERT", "UPDATE", "DELETE":
		return "DML_MODIFY"
	case "TRUNCATE", "DDL":
		return "DDL"
	case "":
		return ""
	}
	return opClass
}

// WorkerCategories: all query_category values the worker can produce (ALERT: a correlation warning without SQL; UNKNOWN: empty or garbage text).
var WorkerCategories = []string{"DQL_SELECT", "DML_MODIFY", "DDL", "DCL", "TCL", "EXEC", "SESSION", "PROC", "ADMIN", "AUTH", "ALERT", "UNKNOWN"}

var compiled = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(Rules))
	for i, r := range Rules {
		out[i] = regexp.MustCompile(r.RE())
	}
	return out
}()

// bareCallRE: a statement consisting of a single bare name ("q", "sp_who2;"). If the first statement of a T-SQL batch is a name SQL Server runs it as a procedure call
// (without EXEC); in other engines such a statement is invalid anyway.
var bareCallRE = regexp.MustCompile(BareCallSQL)

// BareCallSQL: the pattern of bareCallRE; applied unchanged to the query text with ClickHouse extract() at read time (captured group = the name).
const BareCallSQL = `^\s*([A-Za-z_][A-Za-z0-9_]*)\s*;?\s*$`

// OpClass gives the operation class of the case-insensitive command text (the verb or the start of the SQL; leading whitespace is dropped); it returns "" if it
// matches no rule in the table.
func OpClass(text string) string {
	t := strings.ToUpper(strings.TrimSpace(text))
	if t == "" {
		return ""
	}
	for i, re := range compiled {
		if re.MatchString(t) {
			return Rules[i].Class
		}
	}
	return ""
}

// OverrideClass: the class of a priority phrase if the text starts with one (it takes precedence over the type from the SQL parser), otherwise "".
func OverrideClass(text string) string {
	t := strings.ToUpper(strings.TrimSpace(text))
	for i, re := range compiled {
		if Rules[i].Override && re.MatchString(t) {
			return Rules[i].Class
		}
	}
	return ""
}

// BareCall: is the WHOLE statement a single bare name (a procedure call, EXEC). If it is a word in the table (COMMIT, ANALYZE) OpClass wins first.
func BareCall(sql string) bool { return bareCallRE.MatchString(sql) }

// SQLOpClass is the operation class of the SQL/command text: the table, otherwise a bare name -> EXEC; "" if not recognized.
func SQLOpClass(sql string) string {
	if c := OpClass(sql); c != "" {
		return c
	}
	if BareCall(sql) {
		return "EXEC"
	}
	return ""
}
