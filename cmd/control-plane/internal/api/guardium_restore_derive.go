// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"strings"
)

// Derives event rows from the archive mirror (ga_*) into the report table (global_db_activity_logs).
// Full SQL rows (GDM_CONSTRUCT_TEXT) and sessions without SQL come from the existing Go pipeline;
// here Guardium's other event sources are added:
//
//	POLICY_VIOLATION  GDM_POLICY_VIOLATIONS_LOG row (policy rule violation / alert)
//	EXCEPTION         GDM_EXCEPTION row (database/protocol errors, login errors)
//	DB_ACCESS         GDM_CONSTRUCT_INSTANCE executions: the part that has no Full SQL row (event_count rows)
//
// Only rows that this archive file NEWLY wrote to the mirror are processed (_archive_file = file); if the same
// file is restored again the rows change in place because the identities are the same.

// guardiumNull is Guardium's text NULL marker.
const guardiumNull = "ᴺᵁᴸᴸ"

func nz(col string) string {
	return "ifNull(nullIf(" + col + ", '" + guardiumNull + "'), '')"
}

// eventUUID builds in SQL the same 16-byte layout as restoreKeyLogID:
// [4] time (s) | [4] collector | [8] type (4 bits) + record id (60 bits).
func eventUUID(kind int, idCol, tsExpr, collectorCol string) string {
	h := fmt.Sprintf("concat(lpad(hex(toUInt32(toUnixTimestamp(%s))), 8, '0'), lpad(hex(toUInt32(toInt32OrZero(%s))), 8, '0'), lpad(hex(bitOr(bitShiftLeft(toUInt64(%d), 60), toUInt64OrZero(%s))), 16, '0'))",
		tsExpr, collectorCol, kind, idCol)
	return fmt.Sprintf("toUUID(concat(substring(%[1]s, 1, 8), '-', substring(%[1]s, 9, 4), '-', substring(%[1]s, 13, 4), '-', substring(%[1]s, 17, 4), '-', substring(%[1]s, 21, 12)))", h)
}

// hashUUID turns a 40-character content-digest id (LOGIN_ID, ACTIVITY_ID) into a UUID: the first
// 16 bytes of the digest. Since the id is already a content hash it is unique and deterministic.
func hashUUID(idCol string) string {
	h := "lower(substring(concat(" + idCol + ", '00000000000000000000000000000000'), 1, 32))"
	return fmt.Sprintf("toUUID(concat(substring(%[1]s, 1, 8), '-', substring(%[1]s, 9, 4), '-', substring(%[1]s, 13, 4), '-', substring(%[1]s, 17, 4), '-', substring(%[1]s, 21, 12)))", h)
}

// utcTS parses a MySQL TIMESTAMP (UTC text) value as a UTC instant.
func utcTS(col string) string {
	return "parseDateTime64BestEffortOrZero(" + nz(col) + ", 3, 'UTC')"
}

// localTS converts a local DATETIME value without a time zone to the UTC instant with ORIGINAL_TIMEZONE (+03:00);
// if there is no zone the value is taken as UTC without conversion.
func localTS(col, tz string) string {
	return fmt.Sprintf("if(match(%[2]s, '^[+-][0-9]{2}:[0-9]{2}$'), parseDateTime64BestEffortOrZero(concat(%[1]s, ' ', %[2]s), 3, 'UTC'), parseDateTime64BestEffortOrZero(%[1]s, 3, 'UTC'))", nz(col), nz(tz))
}

// Columns added to the report table (additive): Guardium-specific event info and identity links.
var fidelityColumns = []string{
	"event_count UInt32 DEFAULT 1",
	"policy_name LowCardinality(String) DEFAULT ''",
	"verdict LowCardinality(String) DEFAULT ''",
	"access_id LowCardinality(String) DEFAULT ''",
	"collector_id LowCardinality(String) DEFAULT ''",
	"original_timezone LowCardinality(String) DEFAULT ''",
	"guardium_gid LowCardinality(String) DEFAULT ''",
	// GDM_SESSION.LOGIN_SUCCEEDED (finding E3): the "Login Succeeded" report used to show the SQL's succeeded column.
	"login_succeeded LowCardinality(String) DEFAULT ''",
	// If the source of the field is not the session record but a derivation (like "access:server_type,os_user"; guardium_session_fields.go).
	"field_origin LowCardinality(String) DEFAULT ''",
}

func (gm *GuardiumManager) ensureFidelityColumns(ctx context.Context) error {
	for _, def := range fidelityColumns {
		if err := gm.Repo.Conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS "+def); err != nil {
			return fmt.Errorf("%s eklenemedi: %w", strings.Fields(def)[0], err)
		}
	}
	return nil
}

func (gm *GuardiumManager) mirrorTableExists(ctx context.Context, names ...string) bool {
	for _, n := range names {
		var c uint64
		if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?", n).Scan(&c); err != nil || c == 0 {
			return false
		}
	}
	return true
}

// mirrorHasColumn returns whether the column exists in the mirror table (uncached: the mirror may gain a column with the archive of a new Guardium version).
func (gm *GuardiumManager) mirrorHasColumn(ctx context.Context, table, col string) bool {
	var c uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM system.columns WHERE database = currentDatabase() AND table = ? AND name = ?", table, col).Scan(&c); err != nil {
		return false
	}
	return c > 0
}

// mirrorColOrEmpty returns nz(alias.column) if the column exists in the mirror, otherwise an empty text expression (so that a column missing from the mirror of old archives does not
// break the whole derivation query).
func (gm *GuardiumManager) mirrorColOrEmpty(ctx context.Context, table, alias, col string) string {
	if gm.mirrorHasColumn(ctx, table, col) {
		return nz(alias + "." + col)
	}
	return "''"
}

const sessionCtxView = `CREATE OR REPLACE VIEW ga_session_ctx AS
SELECT s.SESSION_ID AS session_id, nz_(s.COLLECTOR_ID) AS s_collector, nz_(s.ACCESS_ID) AS access_id,
	nz_(s.SESSION_START) AS session_start, ifNull(s.SESSION_END, '') AS session_end, nz_(s.DB_NAME) AS db_name,
	nz_(s.SENDER_IP) AS sender_ip, nz_(s.CLIENT_PORT) AS client_port, nz_(s.SERVER_PORT) AS server_port,
	nz_(s.IGNORED_FLAG) AS ignored_flag, nz_(s.PROCESS_ID) AS process_id, nz_(s.UID_CHAIN) AS uid_chain,
	nz_(s.UID_CHAIN_COMPRESSED) AS uid_chain_c, nz_(s.ORIGINAL_TIMEZONE) AS tz, nz_(s.G_ID) AS gid, {{LOGIN}} AS login_flag,
	nz_(a.CLIENT_IP) AS client_ip, nz_(a.SERVER_IP) AS server_ip, nz_(a.DB_USER) AS db_user, nz_(a.OS_USER) AS os_user,
	nz_(a.SOURCE_PROGRAM) AS source_program, nz_(a.SERVICE_NAME) AS service_name, nz_(a.CLIENT_HOSTNAME) AS client_hostname,
	nz_(a.SERVER_HOSTNAME) AS server_hostname, nz_(a.SERVER_TYPE) AS server_type, nz_(a.DB_PROTOCOL) AS db_protocol,
	nz_(a.DB_PROTOCOL_VERSION) AS db_protocol_version, nz_(a.NET_PROTOCOL) AS network_protocol,
	nz_(a.CLIENT_MAC) AS client_mac, nz_(a.ANALYZED_CLIENT_IP) AS analyzed_client_ip
FROM (SELECT * FROM ga_gdm_session ORDER BY _version DESC, SESSION_START DESC LIMIT 1 BY SESSION_ID) AS s
LEFT JOIN (SELECT * FROM ga_gdm_access ORDER BY _version DESC LIMIT 1 BY ACCESS_ID) AS a ON a.ACCESS_ID = s.ACCESS_ID`

// sessionCtxViewSQL is the query of the session context view. If LOGIN_SUCCEEDED is missing from the mirror of old archives it is empty text: so the view does not
// break entirely (if it broke, no event would get session fields).
func (gm *GuardiumManager) sessionCtxViewSQL(ctx context.Context) string {
	login := "''"
	if gm.mirrorHasColumn(ctx, "ga_gdm_session", "LOGIN_SUCCEEDED") {
		login = "nz_(s.LOGIN_SUCCEEDED)"
	}
	return strings.ReplaceAll(sessionCtxView, "{{LOGIN}}", login)
}

// constructInfo returns the SQL template, verb and objects for the construct ids in the given subquery.
func constructInfo(idSubquery string) string {
	return fmt.Sprintf(`(SELECT c.CONSTRUCT_ID AS construct_id, c.tmpl AS tmpl, ifNull(v.verb, '') AS verb, ifNull(o.objects, '') AS objects, ifNull(o.otypes, '') AS otypes, ifNull(o.names, []) AS names
FROM (SELECT CONSTRUCT_ID, argMax(%[2]s, _version) AS tmpl FROM ga_gdm_construct WHERE CONSTRUCT_ID IN (%[1]s) GROUP BY CONSTRUCT_ID) AS c
LEFT JOIN (SELECT CONSTRUCT_ID,
	arraySort(groupArray(tuple(toUInt32OrZero(DEPTH), %[3]s))) AS arr,
	arr[1].1 AS md,
	arrayDistinct(arrayMap(x -> x.2, arrayFilter(x -> x.1 = md, arr))) AS vs,
	if(length(vs) = 1, vs[1], '') AS verb
	FROM ga_gdm_sentence WHERE CONSTRUCT_ID IN (%[1]s) GROUP BY CONSTRUCT_ID) AS v ON v.CONSTRUCT_ID = c.CONSTRUCT_ID
LEFT JOIN (SELECT CONSTRUCT_ID,
	arrayStringConcat(arraySort(groupUniqArray(%[4]s)), ', ') AS objects,
	arrayStringConcat(arraySort(groupUniqArray(%[5]s)), ', ') AS otypes,
	groupUniqArray(%[4]s) AS names
	FROM ga_gdm_object WHERE CONSTRUCT_ID IN (%[1]s) GROUP BY CONSTRUCT_ID) AS o ON o.CONSTRUCT_ID = c.CONSTRUCT_ID)`,
		idSubquery, "coalesce(nullIf(nullIf(ORIGINAL_SQL, '"+guardiumNull+"'), ''), nullIf(nullIf(FULL_SQL, '"+guardiumNull+"'), ''), '')",
		nz("VERB"), nz("OBJECT_NAME"), nz("OBJECT_TYPE"))
}

type derivedCol struct{ col, expr string }

func insertSelect(cols []derivedCol, from string) string {
	names := make([]string, len(cols))
	exprs := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.col
		exprs[i] = c.expr + " AS `" + c.col + "`"
	}
	return "INSERT INTO global_db_activity_logs (" + strings.Join(names, ", ") + ")\nSELECT " + strings.Join(exprs, ",\n ") + "\n" + from
}

// insertSelectOnce: the re-runnable form of insertSelect (2.0.140). If the same archive file is processed a second time (a half-done/taken-over restore) the derived events
// are not rewritten: a row whose identity (log_id) already exists in the table for this file and this request type is skipped. Previously each repeat wrote the same event once more with a new received_at;
// until ClickHouse merged both were visible, and in blocks transferred to the archive it stayed as a permanent duplicate key (lab 2026-09-06/07, 7,454 rows).
func insertSelectOnce(cols []derivedCol, from, fileLit string) string {
	rt := ""
	for _, c := range cols {
		if c.col == "request_type" {
			rt = c.expr
		}
	}
	if rt == "" || fileLit == "" {
		return insertSelect(cols, from)
	}
	names := make([]string, len(cols))
	exprs := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.col
		exprs[i] = c.expr + " AS `" + c.col + "`"
	}
	return "INSERT INTO global_db_activity_logs (" + strings.Join(names, ", ") + ")\nSELECT " + strings.Join(names, ", ") + " FROM (SELECT " + strings.Join(exprs, ",\n ") + "\n" + from + ")\n" +
		"WHERE log_id NOT IN (SELECT log_id FROM global_db_activity_logs WHERE source_file = " + fileLit + " AND request_type = " + rt + ")"
}

func insertSelectOnceIf(once bool, cols []derivedCol, from, fileLit string) string {
	if once {
		return insertSelectOnce(cols, from, fileLit)
	}
	return insertSelect(cols, from)
}

// sessionCols are the common columns copied from the session context (c = ga_session_ctx alias).
func sessionCols(tz string) []derivedCol {
	return []derivedCol{
		{"session_start", "c.session_start"}, {"session_end", "c.session_end"}, {"db_name", "c.db_name"},
		{"sender_ip", "c.sender_ip"}, {"client_port", "c.client_port"}, {"server_port", "c.server_port"},
		{"session_ignored", sessionIgnoredExpr("c.ignored_flag")}, {"process_id", "c.process_id"},
		{"uid_chain", "c.uid_chain"}, {"compressed_uid_chain", "c.uid_chain_c"},
		{"client_ip", "c.client_ip"}, {"server_ip", "c.server_ip"}, {"db_user", "c.db_user"}, {"os_user", "c.os_user"},
		{"source_program", "c.source_program"}, {"service_name", "c.service_name"}, {"client_hostname", "c.client_hostname"},
		{"server_hostname", "c.server_hostname"}, {"server_type", "c.server_type"}, {"db_protocol", "c.db_protocol"},
		{"db_protocol_version", "c.db_protocol_version"}, {"network_protocol", "c.network_protocol"},
		{"client_mac", "c.client_mac"}, {"analyzed_client_ip", "c.analyzed_client_ip"},
		{"access_id", "c.access_id"}, {"guardium_gid", "c.gid"},
		// E3: the login result of the session (GDM_SESSION.LOGIN_SUCCEEDED 0/1 -> FALSE/TRUE; empty if there is no session record).
		{"login_succeeded", "multiIf(c.login_flag = '', '', c.login_flag = '0', 'FALSE', 'TRUE')"},
	}
}

// sessionIgnoredExpr turns the GDM_SESSION.IGNORED_FLAG text into the live report's "Session Ignored" value (the same as yesNoStr in the Go path):
// empty (no session record or flag NULL) -> ", 0 -> 'No', other -> 'Yes'. Previously 'No' was also written on a row whose session was not found (LEFT JOIN empty)
// (independent verifier finding E6: an unsourced 'No'); this value was also carried through the orphan-session path to the Full SQL rows of the same session.
func sessionIgnoredExpr(flag string) string {
	return "multiIf(" + flag + " = '', '', toInt64OrZero(" + flag + ") = 0, 'No', 'Yes')"
}

// deriveEventsFromMirror produces event rows from the rows an archive file newly wrote to the mirror.
// An error does not stop the restore; the mirror already keeps the full data. The returned numbers are the derived row counts.
func (gm *GuardiumManager) deriveEventsFromMirror(ctx context.Context, device, fileName string) (violations, exceptions, access uint64) {
	if err := gm.ensureFidelityColumns(ctx); err != nil {
		log.Printf("[restore-derive] %s: extra columns: %v", fileName, err)
		return
	}
	hasCtx := gm.mirrorTableExists(ctx, "ga_gdm_session", "ga_gdm_access")
	if hasCtx {
		view := strings.ReplaceAll(gm.sessionCtxViewSQL(ctx), "nz_(", "ifNull(nullIf(")
		// complete the closings for nz_(x) -> ifNull(nullIf(x, 'ᴺᵁᴸᴸ'), '')
		view = fixNZ(view)
		if err := gm.Repo.Conn.Exec(ctx, view); err != nil {
			log.Printf("[restore-derive] %s: session context view: %v", fileName, err)
			hasCtx = false
		}
	}
	ctxJoin := ""
	ctxSel := func(tz string) []derivedCol { return nil }
	if hasCtx {
		ctxJoin = "LEFT JOIN ga_session_ctx AS c ON c.session_id = %s"
		ctxSel = sessionCols
	}
	src := "'restore:" + escapeCH(device) + "'"
	logSrc := "'guardium:" + escapeCH(device) + "'"
	file := "'" + escapeCH(fileName) + "'"
	base := func(kind int, rt string) []derivedCol {
		return []derivedCol{
			{"received_at", "now64(3)"}, {"log_source", logSrc}, {"source", src}, {"source_file", file},
			{"request_type", "'" + rt + "'"}, {"meta_resolved", "1"},
		}
	}

	// --- Politika ihlalleri ---
	if gm.mirrorTableExists(ctx, "ga_gdm_policy_violations_log", "ga_gdm_construct", "ga_gdm_sentence", "ga_gdm_object") {
		cols := append(base(3, "POLICY_VIOLATION"), []derivedCol{
			{"log_id", eventUUID(3, "v.POLICY_VIOLATION_LOG_ID", utcTS("v.TIMESTAMP"), "v.COLLECTOR_ID")},
			{"sql_timestamp", utcTS("v.TIMESTAMP")},
			{"session_id", nz("v.SESSION_ID")},
			{"rule_id", nz("v.RULE")}, {"rule_description", nz("v.ACCESS_RULE_DESC")}, {"policy_name", nz("v.POLICY_DESC")},
			{"severity", nz("v.SEVERITY")}, {"verdict", nz("v.VERDICT")}, {"violation_id", "v.POLICY_VIOLATION_LOG_ID"},
			{"category", nz("v.CATEGORY_NAME")}, {"classification", nz("v.CLASSIFICATION_NAME")},
			{"construct_id", nz("v.CONSTRUCT_ID")},
			{"sql_query", "if(" + nz("v.SQL_STRING") + " != '', " + nz("v.SQL_STRING") + ", ifNull(k.tmpl, ''))"},
			{"verb", "ifNull(k.verb, '')"}, {"objects", "ifNull(k.objects, '')"}, {"object_type", "ifNull(k.otypes, '')"},
			{"affected_tables", "ifNull(k.names, [])"},
			{"event_count", "toUInt32OrZero(v.`COUNT`)"},
			{"collector_id", nz("v.COLLECTOR_ID")}, {"original_timezone", nz("v.ORIGINAL_TIMEZONE")},
			{"response_time", "''"},
			// E5: the violation's own application user (filled in 5.86 M of 6.95 M violations); empty if the column is missing in the mirror of old archives.
			{"app_user_name", gm.mirrorColOrEmpty(ctx, "ga_gdm_policy_violations_log", "v", "APP_USER_NAME")},
		}...)
		cols = append(cols, ctxSel("")...)
		from := "FROM ga_gdm_policy_violations_log AS v\nLEFT JOIN " + constructInfo("SELECT DISTINCT CONSTRUCT_ID FROM ga_gdm_policy_violations_log WHERE _archive_file = "+file) + " AS k ON k.construct_id = v.CONSTRUCT_ID\n"
		if hasCtx {
			from += fmt.Sprintf(ctxJoin, "v.SESSION_ID") + "\n"
		}
		from += "WHERE v._archive_file = " + file
		// SQL metadata (query_category, columns; tables/objects if there is no Guardium object): the same parser as the live path.
		pvSQL := "if(" + nz("v.SQL_STRING") + " != '', " + nz("v.SQL_STRING") + ", ifNull(k.tmpl, ''))"
		cols = withCols(cols, gm.sqlMetaColsFor(ctx, fileName, "politika ihlalleri", pvSQL, "", from, "ifNull(k.names, [])", "ifNull(k.objects, '')"))
		if err := gm.Repo.Conn.Exec(sqlMetaContext(ctx), insertSelectOnce(cols, from, file)); err != nil {
			log.Printf("[restore-derive] %s: policy violations: %v", fileName, err)
		} else {
			_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM ga_gdm_policy_violations_log WHERE _archive_file = ?", fileName).Scan(&violations)
		}
	}

	// --- Hatalar (exception) ---
	if gm.mirrorTableExists(ctx, "ga_gdm_exception") {
		excMeta := gm.sqlMetaColsFor(ctx, fileName, "hatalar", nz("e.SQL_STRING"), nz("e.DB_PROTOCOL"), "FROM ga_gdm_exception AS e\nWHERE e._archive_file = "+file, "", "")
		if err := gm.Repo.Conn.Exec(sqlMetaContext(ctx), exceptionInsertSQLWith(device, fileName, excSQLOpts{hasCtx: hasCtx, errorCause: gm.mirrorHasColumn(ctx, "ga_gdm_exception", "ERROR_CAUSE"), sqlMeta: excMeta, once: true})); err != nil {
			log.Printf("[restore-derive] %s: errors: %v", fileName, err)
		} else {
			_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM ga_gdm_exception WHERE _archive_file = ?", fileName).Scan(&exceptions)
		}
	}

	// --- Executions (instance): the part that has no Full SQL row ---
	if gm.mirrorTableExists(ctx, "ga_gdm_construct_instance", "ga_gdm_construct_text", "ga_gdm_construct", "ga_gdm_sentence", "ga_gdm_object") {
		ts := localTS("i.PERIOD_START", "i.ORIGINAL_TIMEZONE")
		residual := "greatest(toInt64(toUInt32OrZero(i.`COUNT`)) - toInt64(ifNull(t.n, 0)), 0)"
		cols := append(base(5, "DB_ACCESS"), []derivedCol{
			{"log_id", eventUUID(5, "i.INSTANCE_ID", ts, "i.COLLECTOR_ID")},
			{"sql_timestamp", ts},
			{"session_id", nz("i.SESSION_ID")},
			{"construct_id", nz("i.CONSTRUCT_ID")},
			{"sql_query", "ifNull(k.tmpl, '')"},
			{"verb", "ifNull(k.verb, '')"}, {"objects", "ifNull(k.objects, '')"}, {"object_type", "ifNull(k.otypes, '')"},
			{"affected_tables", "ifNull(k.names, [])"},
			{"event_count", "toUInt32(" + residual + ")"},
			{"succeeded", "if(toUInt32OrZero(i.COUNT_FAILED) = 0, 'TRUE', if(toUInt32OrZero(i.COUNT_FAILED) >= toUInt32OrZero(i.`COUNT`), 'FALSE', 'PARTIAL'))"},
			{"response_time", nz("i.AVG_EXECUTION_TIME")}, {"records_affected", nz("i.RECORDS_AFFECTED")},
			{"response_length", nz("i.RESPONSE_LENGTH")}, {"app_user_name", nz("i.APP_USER_NAME")},
			{"collector_id", nz("i.COLLECTOR_ID")}, {"original_timezone", nz("i.ORIGINAL_TIMEZONE")},
		}...)
		cols = append(cols, ctxSel("")...)
		from := "FROM ga_gdm_construct_instance AS i\n" +
			"LEFT JOIN (SELECT INSTANCE_ID, count() AS n FROM ga_gdm_construct_text WHERE _archive_file = " + file + " GROUP BY INSTANCE_ID) AS t ON t.INSTANCE_ID = i.INSTANCE_ID\n" +
			"LEFT JOIN " + constructInfo("SELECT DISTINCT CONSTRUCT_ID FROM ga_gdm_construct_instance WHERE _archive_file = "+file) + " AS k ON k.construct_id = i.CONSTRUCT_ID\n"
		if hasCtx {
			from += fmt.Sprintf(ctxJoin, "i.SESSION_ID") + "\n"
		}
		from += "WHERE i._archive_file = " + file + " AND " + residual + " > 0"
		cols = withCols(cols, gm.sqlMetaColsFor(ctx, fileName, "yürütmeler", "ifNull(k.tmpl, '')", "", from, "ifNull(k.names, [])", "ifNull(k.objects, '')"))
		if err := gm.Repo.Conn.Exec(sqlMetaContext(ctx), insertSelectOnce(cols, from, file)); err != nil {
			log.Printf("[restore-derive] %s: executions: %v", fileName, err)
		} else {
			_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM ga_gdm_construct_instance WHERE _archive_file = ?", fileName).Scan(&access)
		}
	}
	gm.deriveSelfAudit(ctx, device, fileName, false)
	log.Printf("[restore-derive] %s: violation=%d error=%d execution(instance)=%d", fileName, violations, exceptions, access)
	return
}

// exceptionInsertSQL is the INSERT ... SELECT that produces EXCEPTION events from the GDM_EXCEPTION rows of an archive file.
//
// The error's own fields (client/server IP and port, database user, application user, server type) are always
// written; the session context (GDM_SESSION x GDM_ACCESS) only completes those left empty. 2026-11-17 lab: in the archives of collector1
// GDM_SESSION/GDM_ACCESS arrive empty (Guardium's own AGG_EXPORT_INFO counter is also 0); since SOURCE_PORT/TARGET_PORT/DB_PROTOCOL
// were never mapped, Client Port, Server Port and Server Type stayed empty in the report row. GDM_EXCEPTION.DB_PROTOCOL
// carries the server type in Guardium (ORACLE, MS SQL SERVER, MYSQL ...), not the wire protocol (TNS, TDS): it is written to server_type.
// The identity (log_id) comes from the archive key; if the same file is processed again the row changes in place (ReplacingMergeTree).
func exceptionInsertSQL(device, fileName string, hasCtx bool) string {
	return exceptionInsertSQLWith(device, fileName, excSQLOpts{hasCtx: hasCtx})
}

// excSQLOpts: hasCtx = the session context view exists; errorCause = the mirror has the GDM_EXCEPTION.ERROR_CAUSE column (absent in old archive versions).
type excSQLOpts struct {
	hasCtx, errorCause bool
	// once: normal restore (if the same file is processed a second time it is not rewritten). The repair path (restore-repair) deliberately re-derives the row in place: once=false.
	once bool
	// sqlMeta: SQL metadata columns (sqlMetaMap.cols); not written if empty.
	sqlMeta []derivedCol
}

// exceptionErrorExpr is the "error" text of the error row: TYPE: DESCRIPTION, with " (CAUSE)" appended if ERROR_CAUSE is filled (finding E4: the cause, filled in 328,807 of
// 382,424 errors, was never written).
func exceptionErrorExpr(errorCause bool) string {
	base := nz("e.EXCEPTION_TYPE_ID") + ", ': ', " + nz("e.DESCRIPTION")
	if !errorCause {
		return "concat(" + base + ")"
	}
	cause := nz("e.ERROR_CAUSE")
	return "concat(" + base + ", if(" + cause + " != '', concat(' (', " + cause + ", ')'), ''))"
}

func exceptionInsertSQLWith(device, fileName string, o excSQLOpts) string {
	hasCtx := o.hasCtx
	src := "'restore:" + escapeCH(device) + "'"
	logSrc := "'guardium:" + escapeCH(device) + "'"
	file := "'" + escapeCH(fileName) + "'"
	own := func(col string) string { return nz("e." + col) }
	// pick: the error's own value, if empty (when there is a context) the session context.
	pick := func(ownCol, ctxCol string) string {
		if !hasCtx {
			return own(ownCol)
		}
		return "if(" + own(ownCol) + " != '', " + own(ownCol) + ", c." + ctxCol + ")"
	}
	cols := []derivedCol{
		{"received_at", "now64(3)"}, {"log_source", logSrc}, {"source", src}, {"source_file", file},
		{"request_type", "'EXCEPTION'"}, {"meta_resolved", "1"},
		{"log_id", eventUUID(4, "e.EXCEPTION_ID", utcTS("e.TIMESTAMP"), "e.COLLECTOR_ID")},
		{"sql_timestamp", utcTS("e.TIMESTAMP")},
		{"session_id", own("SESSION_ID")},
		{"rule_description", own("EXCEPTION_TYPE_ID")},
		{"error", exceptionErrorExpr(o.errorCause)},
		{"sql_query", own("SQL_STRING")},
		{"succeeded", "'FALSE'"},
		{"event_count", "toUInt32OrZero(e.`COUNT`)"},
		{"collector_id", own("COLLECTOR_ID")}, {"original_timezone", own("ORIGINAL_TIMEZONE")},
		{"app_user_name", own("APP_USER_NAME")},
		// The error's own fields take precedence over the session context.
		{"client_ip", pick("SOURCE_IP", "client_ip")},
		{"server_ip", pick("TARGET_IP", "server_ip")},
		{"client_port", pick("SOURCE_PORT", "client_port")},
		{"server_port", pick("TARGET_PORT", "server_port")},
		{"db_user", pick("DB_USER", "db_user")},
		{"guardium_gid", pick("G_ID", "gid")},
	}
	if hasCtx {
		// For the server type the session's (GDM_ACCESS.SERVER_TYPE) dictionary takes precedence; if absent the error's DB_PROTOCOL.
		cols = append(cols, derivedCol{"server_type", "if(c.server_type != '', c.server_type, " + own("DB_PROTOCOL") + ")"})
		done := map[string]bool{}
		for _, c := range cols {
			done[c.col] = true
		}
		for _, c := range sessionCols("") {
			if !done[c.col] {
				cols = append(cols, c)
			}
		}
	} else {
		cols = append(cols, derivedCol{"server_type", own("DB_PROTOCOL")})
	}
	cols = withCols(cols, o.sqlMeta)
	from := "FROM ga_gdm_exception AS e\n"
	if hasCtx {
		from += "LEFT JOIN ga_session_ctx AS c ON c.session_id = e.SESSION_ID\n"
	}
	from += "WHERE e._archive_file = " + file
	if o.once {
		return insertSelectOnce(cols, from, file)
	}
	return insertSelect(cols, from)
}

func escapeCH(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `'`, `\'`)
}

// fixNZ completes the closings of nz_( calls that were turned into the "ifNull(nullIf(x" form:
// ifNull(nullIf(x, 'ᴺᵁᴸᴸ'), ").
func fixNZ(view string) string {
	var b strings.Builder
	i := 0
	const open = "ifNull(nullIf("
	for {
		j := strings.Index(view[i:], open)
		if j < 0 {
			b.WriteString(view[i:])
			break
		}
		j += i
		b.WriteString(view[i : j+len(open)])
		k := j + len(open)
		depth := 1
		end := k
		for end < len(view) && depth > 0 {
			switch view[end] {
			case '(':
				depth++
			case ')':
				depth--
			}
			end++
		}
		// view[k:end-1] is the body of the expression; end-1 is the closing parenthesis
		b.WriteString(view[k : end-1])
		b.WriteString(", '" + guardiumNull + "'), '')")
		i = end
	}
	return b.String()
}

// deriveSelfAudit writes the Guardium self-audit events (UI/CLI/API logins and administrator operations)
// from the mirror to the report table. all=true processes the whole mirror (the source file is read from the row); since the identities come
// from the content digest, rerunning is safe (changes in place).
func (gm *GuardiumManager) deriveSelfAudit(ctx context.Context, device, fileName string, all bool) {
	if err := gm.ensureFidelityColumns(ctx); err != nil {
		return
	}
	pick := func(alias string) (src, logSrc, file, where string) {
		if all {
			dev := "extract(" + alias + "._archive_file, '^[0-9]+-(.+?)-w[0-9]{8}')"
			return "concat('restore:', " + dev + ")", "concat('guardium:', " + dev + ")", alias + "._archive_file", "1"
		}
		f := "'" + escapeCH(fileName) + "'"
		return "'restore:" + escapeCH(device) + "'", "'guardium:" + escapeCH(device) + "'", f, alias + "._archive_file = " + f
	}
	base := func(rt, alias string) []derivedCol {
		src, logSrc, file, _ := pick(alias)
		return []derivedCol{
			{"received_at", "now64(3)"}, {"log_source", logSrc}, {"source", src}, {"source_file", file},
			{"request_type", "'" + rt + "'"}, {"meta_resolved", "1"},
		}
	}
	if gm.mirrorTableExists(ctx, "ga_guard_user_login") {
		_, _, _, where := pick("l")
		cols := append(base("GUARDIUM_LOGIN", "l"), []derivedCol{
			{"log_id", hashUUID("l.LOGIN_ID")},
			{"sql_timestamp", localTS("l.LOGIN_DATETIME", "l.ORIGINAL_TIMEZONE")},
			{"db_user", nz("l.USER_NAME")}, {"client_ip", nz("l.REMOTE_ADDR")},
			{"server_hostname", "trimBoth(" + nz("l.HOSTNAME") + ")"},
			{"session_start", nz("l.LOGIN_DATETIME")}, {"session_end", nz("l.LOGOUT_DATETIME")},
			{"succeeded", "multiIf(" + nz("l.SUCCEDED") + " = '1', 'TRUE', " + nz("l.SUCCEDED") + " = '0', 'FALSE', '')"},
			{"rule_description", "'Guardium Login'"},
			{"event_count", "toUInt32OrZero(l.`COUNT`)"},
			{"collector_id", nz("l.COLLECTOR_ID")}, {"original_timezone", nz("l.ORIGINAL_TIMEZONE")}, {"guardium_gid", nz("l.G_ID")},
		}...)
		if err := gm.Repo.Conn.Exec(ctx, insertSelectOnceIf(!all, cols, "FROM ga_guard_user_login AS l\nWHERE "+where, "'"+escapeCH(fileName)+"'")); err != nil {
			log.Printf("[restore-derive] guardium logins: %v", err)
		}
	}
	if gm.mirrorTableExists(ctx, "ga_guard_user_activity_audit") {
		_, _, _, where := pick("a")
		cols := append(base("GUARDIUM_ACTIVITY", "a"), []derivedCol{
			{"log_id", hashUUID("a.ACTIVITY_ID")},
			{"sql_timestamp", utcTS("a.TIMESTAMP")},
			{"db_user", nz("a.USER_NAME")}, {"client_ip", nz("a.REMOTE_ADDR")},
			{"server_hostname", "trimBoth(" + nz("a.HOSTNAME") + ")"},
			{"objects", nz("a.OBJECT_KEY")}, {"object_type", nz("a.OBJECT")},
			{"sql_query", nz("a.OBJECT_DESCRIPTION")}, {"app_event_type", nz("a.ACTIVITY_TYPE")},
			{"event_value_str", nz("a.ALL_VALUES")},
			{"rule_description", "concat('Guardium ', " + nz("a.OBJECT") + ")"},
			{"event_count", "toUInt32OrZero(a.`COUNT`)"},
			{"collector_id", nz("a.COLLECTOR_ID")}, {"original_timezone", nz("a.ORIGINAL_TIMEZONE")}, {"guardium_gid", nz("a.G_ID")},
		}...)
		if err := gm.Repo.Conn.Exec(ctx, insertSelectOnceIf(!all, cols, "FROM ga_guard_user_activity_audit AS a\nWHERE "+where, "'"+escapeCH(fileName)+"'")); err != nil {
			log.Printf("[restore-derive] guardium admin operations: %v", err)
		}
	}
}

// BackfillSelfAudit completes the Guardium self-audit events of previously restored archives (including those loaded before this
// layer was added) into the report table. It runs only if there are no records at all.
func (gm *GuardiumManager) BackfillSelfAudit(ctx context.Context) {
	if !gm.mirrorTableExists(ctx, "ga_guard_user_login") {
		return
	}
	var have uint64
	_ = gm.Repo.Conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs WHERE request_type IN ('GUARDIUM_LOGIN','GUARDIUM_ACTIVITY')").Scan(&have)
	var src uint64
	_ = gm.Repo.Conn.QueryRow(ctx, "SELECT sum(rows) FROM system.parts WHERE active AND database = currentDatabase() AND table IN ('ga_guard_user_login','ga_guard_user_activity_audit')").Scan(&src)
	if have > 0 || src == 0 {
		return
	}
	log.Printf("[restore-derive] completing the Guardium self-audit events from the mirror (%d rows)", src)
	gm.deriveSelfAudit(ctx, "", "", true)
}
