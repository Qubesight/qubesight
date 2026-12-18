// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"strings"
	"time"
)

// v1 of the session SQL (2.0.140 first round): pairs the whole +-31 day look-around of the session-event table. Kept in the test only, as the
// reference the faster v2 (report_sessions.go) must equal row for row (TestSessionsV2EqualsV1).
// sessionsInnerSQLv1: all session rows (WITH ... SELECT ...). where/args: the request filters (including the time range), args is repeated at every use.
// simple: if the filter is only the time range (no other filter) membership is looked up from db_session_events_v1's own time; the main table is not touched at all.
// Output columns: rid, sid, t0, t1, state, ok, db_user, os_user, client_ip, client_host, server_ip, server_host, db_name, service, program, src.
func sessionsInnerSQLv1(where string, args []interface{}, from, to time.Time, simple, fromLogs bool) (string, []interface{}) {
	var all []interface{}
	use := func() string {
		all = append(all, args...)
		return "(" + where + ")"
	}
	f := from.UTC().Format("2006-01-02 15:04:05")
	t := to.UTC().Format("2006-01-02 15:04:05")
	days := int(sessionLookaround.Hours() / 24)
	lo := fmt.Sprintf("toDateTime64('%s', 3) - INTERVAL %d DAY", f, days)
	hi := fmt.Sprintf("toDateTime64('%s', 3) + INTERVAL %d DAY", t, days)
	poolCols := "event_id, kind, source, server_hostname, server_ip, session_id, event_time, db_user, os_user, client_ip, client_hostname, source_program, db_name, service_name, succeeded, duration_ms"
	const key = "c.source = o.source AND c.server_hostname = o.server_hostname AND c.server_ip = o.server_ip AND c.session_id = o.session_id"
	inWin := func(col string) string {
		return fmt.Sprintf("(%s >= toDateTime64('%s', 3) AND %s <= toDateTime64('%s', 3))", col, f, col, t)
	}
	// Membership: whether the session's open or close (or failed login) record is one of the in-period records matching the filters.
	var memberO, memberC, memberF string
	var b strings.Builder
	if simple {
		memberO = "(" + inWin("o.event_time") + " OR (c.event_id != '' AND " + inWin("c.event_time") + "))"
		memberC = inWin("c.event_time")
		memberF = inWin("f.event_time")
		b.WriteString("WITH ")
	} else {
		memberO = "(o.event_id IN ev OR c.event_id IN ev)"
		memberC = "c.event_id IN ev"
		memberF = "f.event_id IN ev"
		// ev: the in-period session events matching the filters (a single set; ClickHouse builds the set of the same subquery once).
		b.WriteString("WITH ev AS (SELECT toString(log_id) FROM global_db_activity_logs FINAL WHERE " + use() +
			" AND request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') AND session_id != ''),\n ")
	}
	failSub := "SELECT session_id FROM db_session_events_v1 WHERE kind = 'fail' AND event_time >= " + lo + " AND event_time <= " + hi
	emitSub := "SELECT source, server_hostname, server_ip, session_id FROM db_session_events_v1 WHERE event_time >= " + lo
	if fromLogs {
		// db_session_events_v1 does not exist (the schema is managed by the DBA or the table could not be created): partner records are read directly from the event table (slow path).
		b.WriteString("pool AS (SELECT toString(log_id) AS event_id, multiIf(request_type = 'SESSION_DISCONNECT', 'close', upper(toString(succeeded)) IN ('FALSE', '0'), 'fail', 'open') AS kind, source, server_hostname, server_ip, session_id, " +
			"toDateTime64(sql_timestamp, 3) AS event_time, db_user, os_user, client_ip, client_hostname, source_program, db_name, service_name, toString(succeeded) AS succeeded, toFloat64(-1) AS duration_ms " +
			"FROM global_db_activity_logs FINAL WHERE request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') AND session_id != '' AND sql_timestamp >= " + lo + " AND sql_timestamp <= " + hi + "),\n")
		failSub = "SELECT session_id FROM pool WHERE kind = 'fail'"
		emitSub = "SELECT source, server_hostname, server_ip, session_id FROM pool"
	} else {
		b.WriteString("pool AS (SELECT " + poolCols + " FROM db_session_events_v1 FINAL WHERE event_time >= " + lo + " AND event_time <= " + hi + "),\n")
	}
	b.WriteString(" c2o AS (SELECT c.event_id AS cid, o.event_id AS oid FROM (SELECT * FROM pool WHERE kind = 'close') AS c ASOF LEFT JOIN (SELECT * FROM pool WHERE kind = 'open') AS o ON " +
		key + " AND c.event_time >= o.event_time),\n")
	b.WriteString(" o2c AS (SELECT oid, min(cid) AS cid FROM c2o WHERE oid != '' GROUP BY oid),\n")
	// lastopen: the key's latest open. If a new open with the same key came AFTER an open without a close, the old session has ended (PID/SPID was reused).
	b.WriteString(" lastopen AS (SELECT source, server_hostname, server_ip, session_id, max(event_time) AS lt FROM pool WHERE kind = 'open' GROUP BY source, server_hostname, server_ip, session_id)\n")
	b.WriteString("SELECT * FROM (\n")

	// P1: open (+ partner close) sessions.
	b.WriteString(`SELECT o.event_id AS rid, o.session_id AS sid, o.event_time AS t0, c.event_time AS t1,
 multiIf(c.event_id != '', 'closed',
  o.event_time = l.lt AND o.event_time >= now64(3) - INTERVAL ` + fmt.Sprint(days) + ` DAY AND (o.source, o.server_hostname, o.server_ip) IN (SELECT source, server_hostname, server_ip FROM pool WHERE kind = 'close'), 'open',
  'close_not_recorded') AS state,
 if(upper(o.succeeded) IN ('FALSE', '0'), 'FALSE', 'TRUE') AS ok,
 if(o.db_user != '', o.db_user, c.db_user) AS db_user, if(o.os_user != '', o.os_user, c.os_user) AS os_user,
 if(o.client_ip != '', o.client_ip, c.client_ip) AS client_ip, if(o.client_hostname != '', o.client_hostname, c.client_hostname) AS client_host,
 o.server_ip AS server_ip, o.server_hostname AS server_host, if(o.db_name != '', o.db_name, c.db_name) AS db_name,
 if(o.service_name != '', o.service_name, c.service_name) AS service, if(o.source_program != '', o.source_program, c.source_program) AS program, o.source AS src
FROM (SELECT * FROM pool WHERE kind = 'open') AS o
LEFT JOIN o2c AS p ON o.event_id = p.oid
LEFT JOIN lastopen AS l ON o.source = l.source AND o.server_hostname = l.server_hostname AND o.server_ip = l.server_ip AND o.session_id = l.session_id
LEFT JOIN (SELECT * FROM pool WHERE kind = 'close') AS c ON c.event_id = p.cid
WHERE ` + memberO + `
`)
	// P1b: closes whose open could not be found (the open is not in the searched range or the source writes no open).
	b.WriteString(`UNION ALL
SELECT c.event_id AS rid, c.session_id AS sid,
 if(c.duration_ms >= 0, c.event_time - toIntervalMillisecond(toInt64(c.duration_ms)), ` + sessZero + `) AS t0, c.event_time AS t1,
 'open_not_recorded' AS state, '' AS ok, c.db_user AS db_user, c.os_user AS os_user, c.client_ip AS client_ip, c.client_hostname AS client_host,
 c.server_ip AS server_ip, c.server_hostname AS server_host, c.db_name AS db_name, c.service_name AS service, c.source_program AS program, c.source AS src
FROM (SELECT * FROM pool WHERE kind = 'close') AS c
WHERE c.event_id IN (SELECT cid FROM c2o WHERE oid = '') AND ` + memberC + `
`)
	// P1c: failed logins (session not opened).
	b.WriteString(`UNION ALL
SELECT f.event_id AS rid, f.session_id AS sid, f.event_time AS t0, ` + sessZero + ` AS t1, 'failed' AS state, 'FALSE' AS ok, f.db_user AS db_user, f.os_user AS os_user,
 f.client_ip AS client_ip, f.client_hostname AS client_host, f.server_ip AS server_ip, f.server_hostname AS server_host, f.db_name AS db_name,
 f.service_name AS service, f.source_program AS program, f.source AS src
FROM (SELECT * FROM pool WHERE kind = 'fail') AS f
WHERE ` + memberF + `
`)
	// P2: sessions with no session event (open/close/failed login) at all (their key is not in db_session_events_v1 in the searched range): the session's first SQL record counts as the open. Keys carrying a login failure exception are not sessions
	// (in Guardium data from the archive failed attempts also get a session id). A single scan.
	b.WriteString(`UNION ALL
SELECT concat('s:', source, '|', server_hostname, '|', server_ip, '|', session_id) AS rid, session_id AS a_sid, toDateTime64(min(sql_timestamp), 3) AS t0, ` + sessZero + ` AS t1,
 'close_not_recorded' AS state, 'TRUE' AS ok, anyIf(db_user, db_user != '') AS a_db_user, anyIf(os_user, os_user != '') AS a_os_user,
 anyIf(client_ip, client_ip != '') AS a_client_ip, anyIf(client_hostname, client_hostname != '') AS client_host, server_ip AS a_server_ip, server_hostname AS server_host,
 anyIf(db_name, db_name != '') AS a_db_name, anyIf(service_name, service_name != '') AS service, anyIf(source_program, source_program != '') AS program, source AS src
FROM global_db_activity_logs
WHERE ` + use() + ` AND (request_type IN ('DB_SQL', 'DB_ACCESS') OR ` + loginFailedExc + `) AND session_id NOT IN ('', '0')
 AND (source, server_hostname, server_ip, session_id) NOT IN (` + emitSub + `)
GROUP BY source, server_hostname, server_ip, session_id
HAVING countIf(request_type IN ('DB_SQL', 'DB_ACCESS')) > 0 AND countIf(` + loginFailedExc + `) = 0
`)
	// P3+P4: (a) a Guardium login failure exception with no partner (partner: a failed login record with the same session id within +-1 hour), (b) a CONNECT/DISCONNECT with no
	// session id (cannot be matched, it is its own row). A single scan.
	b.WriteString(`UNION ALL
SELECT toString(log_id) AS rid, session_id AS sid,
 multiIf(request_type = 'SESSION_DISCONNECT', ` + sessZero + `, toDateTime64(sql_timestamp, 3)) AS t0,
 if(request_type = 'SESSION_DISCONNECT', toDateTime64(sql_timestamp, 3), ` + sessZero + `) AS t1,
 multiIf(request_type = 'EXCEPTION', 'failed', request_type = 'SESSION_DISCONNECT', 'open_not_recorded', ` + secFailed + `, 'failed', 'close_not_recorded') AS state,
 multiIf(request_type = 'EXCEPTION', 'FALSE', request_type = 'SESSION_DISCONNECT', '', ` + secFailed + `, 'FALSE', 'TRUE') AS ok,
 db_user, os_user, client_ip, client_hostname AS client_host, server_ip, server_hostname AS server_host, db_name, service_name AS service, source_program AS program, source AS src
FROM global_db_activity_logs FINAL
WHERE ` + use() + ` AND ((request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') AND session_id = '')
 OR (` + loginFailedExc + ` AND NOT (session_id != '' AND session_id IN (` + failSub + `))))
`)
	b.WriteString(")")
	return b.String(), all
}
