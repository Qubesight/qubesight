// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "fmt"

// Failed login definition (dashboards, security detections, mindmap and summary tables use the expressions in this file).
//
// A login attempt is recorded in two forms:
//   - A session-open row (request_type = 'SESSION_CONNECT', succeeded false): Filebeat (MongoDB authenticate, Couchbase LOGIN),
//     RDS audit (FAILED_CONNECT), Azure/cloud audit (sign-in actions) and Guardium sessions (GDM_SESSION.LOGIN_SUCCEEDED = 0).
//     Source-specific error patterns (MySQL "Access denied", PostgreSQL "password authentication failed", MSSQL 18456 ...) are already converted to this form
//     at ingest; they are not searched for separately in the raw error text.
//   - The Guardium login failure exception (request_type = 'EXCEPTION', error 'LOGIN_FAILED: ...'). Guardium often does not know the user ("?").
//
// Guardium mostly writes the same attempt as TWO rows: the failed session row and the LOGIN_FAILED exception with the same session_id (lab 2026-10-23:
// 4,912 of 9,011 exceptions were paired this way; time difference at most 5 s). An attempt is counted once: if the session row exists it is counted, the exception is the attempt's only
// record only if it has no partner (e.g. TNS-12505: the listener does not know the service, no session was ever opened).
//
// In the summary tables (dash_facts_hourly) exceptions without a partner are kept with the derived 'LOGIN_FAILED' request_type; paired exceptions
// stay as 'EXCEPTION' (they are the error detail of the attempt and are not counted separately).

const (
	// loginFailedErrPrefix: the error text prefix of the Guardium login failure exception.
	loginFailedErrPrefix = "LOGIN_FAILED"
	// dashLoginFailedType: the derived request_type of an unpaired Guardium login failure exception in dash_facts_hourly.
	dashLoginFailedType = "LOGIN_FAILED"

	// loginFailedSession: the failed session-open row (raw table).
	loginFailedSession = "(request_type = 'SESSION_CONNECT' AND " + secFailed + ")"
	// loginFailedExc: the Guardium login failure exception (raw table; paired or not).
	loginFailedExc = "(request_type = 'EXCEPTION' AND startsWith(error, '" + loginFailedErrPrefix + "'))"
	// loginFailedRow: one of the records of an attempt (raw table). For places that need no deduplication, such as the "login failed" flag of a single session;
	// use loginFailedRaw or loginFailedAgg for counting.
	loginFailedRow = "(" + loginFailedSession + " OR " + loginFailedExc + ")"

	// dashLoginFailed: a failed login attempt in the summary table (dash_facts_hourly).
	dashLoginFailed = "((request_type = 'SESSION_CONNECT' AND succeeded IN " + dashFailedSet + ") OR request_type = '" + dashLoginFailedType + "')"
	// dashLoginTypes: a login attempt (successful or failed) in the summary table.
	dashLoginTypes = "request_type IN ('SESSION_CONNECT', '" + dashLoginFailedType + "')"

	// loginPairWindow: the largest sql_timestamp difference searched between paired rows (at most 5 s observed; bounds the search range).
	loginPairWindow = "INTERVAL 1 HOUR"
)

// loginUserKey: the user key of failed logins; empty and Guardium's "?" placeholder are collected in a single "unknown" group (empty string).
func loginUserKey(col string) string {
	return "if(" + col + " IN ('', '?'), '', " + col + ")"
}

// loginTSBound is the lower (min) or upper (max) sql_timestamp bound of the rows (pred) in the condition (cond): the partner search is pruned with this range on the primary key
// (sql_timestamp). If no row matches the condition ClickHouse returns 1970; the range stays empty.
func loginTSBound(fn, cond, pred string) string {
	op := "-"
	if fn == "max" {
		op = "+"
	}
	return fmt.Sprintf("((SELECT %s(sql_timestamp) FROM global_db_activity_logs WHERE (%s) AND %s) %s %s)", fn, cond, pred, op, loginPairWindow)
}

// loginFailedUnpairedExc, for the rows in the condition (cond): the row is a Guardium login failure exception and the failed session
// row of the same session does not exist in the raw table (regardless of received_at). This exception is the attempt's only record and is counted.
func loginFailedUnpairedExc(cond string) string {
	lo, hi := loginTSBounds(cond, loginFailedExc)
	return fmt.Sprintf(`(%s AND NOT (session_id != '' AND session_id IN (SELECT session_id FROM global_db_activity_logs
		WHERE %s AND session_id != '' AND sql_timestamp >= %s AND sql_timestamp <= %s)))`,
		loginFailedExc, loginFailedSession, lo, hi)
}

// loginTSBounds: the same two bounds as loginTSBound("min") and loginTSBound("max"), but in ONE scan: both are taken from the (min, max) pair of a single scalar subquery with the same text
// (ClickHouse runs an identical scalar subquery once per query). If no row matches, the aggregate still gives a single row
// (1970, 1970): the same value as the old two subqueries.
func loginTSBounds(cond, pred string) (lo, hi string) {
	pair := fmt.Sprintf("(SELECT (min(sql_timestamp), max(sql_timestamp)) FROM global_db_activity_logs WHERE (%s) AND %s)", cond, pred)
	return fmt.Sprintf("(tupleElement(%s, 1) - %s)", pair, loginPairWindow), fmt.Sprintf("(tupleElement(%s, 2) + %s)", pair, loginPairWindow)
}

// loginFailedRaw selects the failed login attempts counted from the raw rows in the condition (cond) (paired exceptions excluded).
func loginFailedRaw(cond string) string {
	return "(" + loginFailedSession + " OR " + loginFailedUnpairedExc(cond) + ")"
}

// loginFailedAgg: the number of failed login attempts in a GROUP BY group (e.g. the rows of a user) (aggregate expression). Paired exceptions
// are deduplicated within the group: session rows + exceptions whose session has no failed session row in the group.
func loginFailedAgg() string {
	return "(countIf(" + loginFailedSession + ") + length(arrayFilter(s -> s = '' OR NOT has(groupUniqArrayIf(session_id, " + loginFailedSession +
		" AND session_id != ''), s), groupArrayIf(session_id, " + loginFailedExc + "))))"
}

// dashFactsRequestType: the request_type written to dash_facts_hourly (an unpaired login failure exception becomes 'LOGIN_FAILED').
func dashFactsRequestType(cond string) string {
	return "if(" + loginFailedUnpairedExc(cond) + ", '" + dashLoginFailedType + "', request_type)"
}

// loginPairRepairSQL writes the days of the partner exceptions of the failed session rows in the slice (lo, hi] that were processed in an earlier slice (received_at <= lo) to the summary
// repair queue. Guardium writes the two rows a few seconds apart and in undetermined order; if the exception was summarized before the session row it was counted as "no partner" and
// was counted twice together with the session row. The repair rebuilds that day from the raw table.
func loginPairRepairSQL(sliceCond string, lo int64) string {
	sess := "(" + sliceCond + ") AND " + loginFailedSession + " AND session_id != ''"
	return fmt.Sprintf(`INSERT INTO dash_repair_queue SELECT DISTINCT toDate(sql_timestamp), now64(3), 'login_pair' FROM global_db_activity_logs
		WHERE %s AND session_id != '' AND toUnixTimestamp64Milli(received_at) <= %d AND sql_timestamp >= %s AND sql_timestamp <= %s
		AND session_id IN (SELECT session_id FROM global_db_activity_logs WHERE %s)`,
		loginFailedExc, lo, loginTSBound("min", sliceCond, loginFailedSession), loginTSBound("max", sliceCond, loginFailedSession), sess)
}

// loginFailedBackfillDays: the number of days whose summaries are rebuilt when the failed login definition changes (v1: Guardium LOGIN_FAILED exceptions are also counted).
const loginFailedBackfillDays = 30
