// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Session report: ONE row per session (2.0.140, the owner's decision "Merge into one row").
//
// Row = a session: open, close, duration, user, client, server, database, application, result. There is no separate DISCONNECT row.
//
// Counting definition: a session is listed ONCE if its open OR close record (or failed login record) is inside the chosen period and matches the active filters.
// A session opened before the period / closed inside it (or the reverse) also comes once, with both times filled: the partner record is looked up in db_session_events_v1
// (a small copy of the CONNECT/DISCONNECT events) on both sides of the period by sessionLookaround. A session that stayed open throughout the period and neither
// opened nor closed within it is not listed (this prevents "open forever" ghosts where the source lost the DISCONNECT). Page, count, export, PDF, scheduled
// delivery, report alarm and compliance evidence all go through the same execution handler: they share the same definition.
//
// Row types:
//   - matched/open-only/close-only sessions (db_session_events_v1; the open-close pair on the same key with ASOF: a close belongs to the latest
//     open before it; PID/SPID reuse is therefore not a problem),
//   - failed logins (session not opened): a separate row, result FALSE, no close,
//   - sources with no session record at all (live Guardium stream: session information is carried in the SQL rows): the session's first SQL record counts as the open, the close is
//     "not recorded",
//   - a Guardium LOGIN_FAILED exception with no partner: a separate failed login row,
//   - a CONNECT/DISCONNECT record with no session id: cannot be matched, it is its own row.
const (
	sessionsSummaryKind = "sessions"
	sessionLookaround   = 31 * 24 * time.Hour
)

// sessionsHeaders: the result headers of the session report (in order).
var sessionsHeaders = []string{"Session ID", "Session Start", "Session End", "Duration", "State", "Login Succeeded", "DB User Name", "OS User",
	"Client IP", "Client Host Name", "Server IP", "Server Host Name", "Database Name", "Service Name", "Source Program"}

// sessionStates: the values of the State column (the UI translates these on screen).
var sessionStates = []string{"closed", "open", "failed", "close_not_recorded", "open_not_recorded"}

const sessZero = "toDateTime64(0, 3)"

// sessionsSortExpr: sortable headers -> inner field. An unknown header falls to the default (event time).
var sessionsSortExpr = map[string]string{
	"sessionstart": "k_t0", "sessionend": "k_t1", "duration": "dur_s", "state": "state", "dbusername": "db_user", "dbuser": "db_user",
	"osuser": "os_user", "clientip": "client_ip", "clienthostname": "client_host", "serverip": "server_ip", "serverhostname": "server_host",
	"databasename": "db_name", "dbname": "db_name", "servicename": "service", "sourceprogram": "program", "sessionid": "sid", "loginsucceeded": "ok",
	"time": "k_time", "sqltimestamp": "k_time", "timestamp": "k_time",
}

// sessionsInnerSQL: all session rows (WITH ... SELECT ...). where/args: the request filters (including the time range), args is repeated at every use.
// simple: if the filter is only the time range (no other filter) membership is looked up from db_session_events_v1's own time; the main table is not touched at all.
// Output columns: rid, sid, t0, t1, state, ok, db_user, os_user, client_ip, client_host, server_ip, server_host, db_name, service, program, src.
func sessionsInnerSQL(where string, args []interface{}, from, to time.Time, simple, fromLogs bool) (string, []interface{}) {
	var all []interface{}
	use := func() string {
		all = append(all, args...)
		return "(" + where + ")"
	}
	f := from.UTC().Format("2006-01-02 15:04:05")
	t := to.UTC().Format("2006-01-02 15:04:05")
	days := int(sessionLookaround.Hours() / 24)
	window := fmt.Sprintf("sql_timestamp >= toDateTime64('%s', 3) AND sql_timestamp <= toDateTime64('%s', 3)", f, t)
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
		memberO = "(" + inWin("event_time") + " OR (nk = 'close' AND " + inWin("nt") + "))"
		memberC = inWin("event_time")
		memberF = inWin("event_time")
		b.WriteString("WITH ")
	} else {
		memberO = "(event_id IN ev OR (nk = 'close' AND nid IN ev))"
		memberC = "event_id IN ev"
		memberF = "event_id IN ev"
		// ev: the in-period session events matching the filters (a single set; ClickHouse builds the set of the same subquery once).
		b.WriteString("WITH ev AS (SELECT toString(log_id) FROM global_db_activity_logs FINAL WHERE " + use() +
			" AND request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') AND session_id != ''),\n ")
	}
	failSub := "SELECT session_id FROM db_session_events_v1 WHERE kind = 'fail' AND event_time >= " + lo + " AND event_time <= " + hi
	emitCloseSub := "SELECT DISTINCT source, server_hostname, server_ip FROM db_session_events_v1 WHERE kind = 'close' AND event_time >= " + lo + " AND event_time <= " + hi
	emitSub := "SELECT source, server_hostname, server_ip, session_id FROM db_session_events_v1 WHERE event_time >= " + lo
	// Event source: the session event table (no FINAL: a duplicate row is dropped with LIMIT 1 BY by event_id; FINAL was merging all the month partitions)
	// or, if there is no table, directly the event table (slow path).
	pool := "SELECT " + poolCols + " FROM db_session_events_v1 WHERE event_time >= " + lo + " AND event_time <= " + hi + " LIMIT 1 BY event_id"
	if fromLogs {
		pool = "SELECT toString(log_id) AS event_id, multiIf(request_type = 'SESSION_DISCONNECT', 'close', upper(toString(succeeded)) IN ('FALSE', '0'), 'fail', 'open') AS kind, source, server_hostname, server_ip, session_id, " +
			"toDateTime64(sql_timestamp, 3) AS event_time, db_user, os_user, client_ip, client_hostname, source_program, db_name, service_name, toString(succeeded) AS succeeded, toFloat64(-1) AS duration_ms " +
			"FROM global_db_activity_logs FINAL WHERE request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') AND session_id != '' AND sql_timestamp >= " + lo + " AND sql_timestamp <= " + hi
		failSub = "SELECT session_id FROM pool WHERE kind = 'fail'"
		emitCloseSub = "SELECT DISTINCT source, server_hostname, server_ip FROM pool WHERE kind = 'close'"
		emitSub = "SELECT source, server_hostname, server_ip, session_id FROM pool"
		b.WriteString("pool AS (" + pool + "),\n ")
		pool = "SELECT * FROM pool"
	}
	// seq: the time order of the open and close events per key; the immediately next (nk, nid, nt, n_*) partner of each event and whether there is an open before it (po; if not, the close is without an open). An open's partner is
	// the first event after it if that is a close (a close belongs to the latest open before it: PID/SPID reuse is therefore not a problem).
	// Single pass: the previous version read the same +-31 days six times and joined with ASOF.
	b.WriteString("seq AS (SELECT " + poolCols + ",\n" +
		" leadInFrame(kind) OVER w AS nk, leadInFrame(event_id) OVER w AS nid, leadInFrame(event_time) OVER w AS nt,\n" +
		" leadInFrame(tuple(db_user, os_user, client_ip, client_hostname, source_program, db_name, service_name)) OVER w AS n_t,\n" +
		" countIf(kind = 'open') OVER wp AS po\n" +
		" FROM (" + pool + ") WHERE kind IN ('open', 'close')\n" +
		" WINDOW w AS (PARTITION BY source, server_hostname, server_ip, session_id ORDER BY event_time ASC, kind DESC ROWS BETWEEN 1 PRECEDING AND 1 FOLLOWING),\n" +
		" wp AS (PARTITION BY source, server_hostname, server_ip, session_id ORDER BY event_time ASC, kind DESC ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING))\n")
	b.WriteString("SELECT * FROM (\n")

	// P1: open (+ partner close) sessions and closes whose open could not be found (the open is not in the searched range or the source writes no open).
	b.WriteString(`SELECT event_id AS rid, session_id AS sid,
 if(kind = 'open', event_time, if(duration_ms >= 0, event_time - toIntervalMillisecond(toInt64(duration_ms)), ` + sessZero + `)) AS t0,
 if(kind = 'open', if(nk = 'close', nt, ` + sessZero + `), event_time) AS t1,
 if(kind = 'close', 'open_not_recorded', multiIf(nk = 'close', 'closed',
  nk = '' AND event_time >= now64(3) - INTERVAL ` + fmt.Sprint(days) + ` DAY AND (source, server_hostname, server_ip) IN (` + emitCloseSub + `), 'open',
  'close_not_recorded')) AS state,
 if(kind = 'close', '', if(upper(succeeded) IN ('FALSE', '0'), 'FALSE', 'TRUE')) AS ok,
 if(db_user != '' OR kind = 'close' OR nk != 'close', db_user, n_t.1) AS db_user, if(os_user != '' OR kind = 'close' OR nk != 'close', os_user, n_t.2) AS os_user,
 if(client_ip != '' OR kind = 'close' OR nk != 'close', client_ip, n_t.3) AS client_ip, if(client_hostname != '' OR kind = 'close' OR nk != 'close', client_hostname, n_t.4) AS client_host,
 server_ip, server_hostname AS server_host, if(db_name != '' OR kind = 'close' OR nk != 'close', db_name, n_t.6) AS db_name,
 if(service_name != '' OR kind = 'close' OR nk != 'close', service_name, n_t.7) AS service,
 if(source_program != '' OR kind = 'close' OR nk != 'close', source_program, n_t.5) AS program, source AS src
FROM seq
WHERE (kind = 'open' AND ` + memberO + `) OR (kind = 'close' AND po = 0 AND ` + memberC + `)
`)
	// P1c: failed logins (session not opened).
	b.WriteString(`UNION ALL
SELECT event_id AS rid, session_id AS sid, event_time AS t0, ` + sessZero + ` AS t1, 'failed' AS state, 'FALSE' AS ok, db_user, os_user,
 client_ip, client_hostname AS client_host, server_ip, server_hostname AS server_host, db_name,
 service_name AS service, source_program AS program, source AS src
FROM (` + pool + `) WHERE kind = 'fail' AND ` + memberF + `
`)
	// P2 + P3 + P4: a SINGLE scan (2.0.140 lab round 2). The previous version read the activity table (including archive branches on a cold source) in three separate subqueries; over a 1-year window
	// each read was ~5 s with FINAL and the archive branch was built three times (F3). Now the table is read once; each row is distributed with arrayJoin to the classes it belongs to:
	//   class 1 (P2): sessions with no session event at all: the session's first SQL record counts as the open; keys carrying a login failure exception are not sessions
	//                 (in Guardium data from the archive failed attempts also get a session id). Key: the session key.
	//   class 2 (P3): a Guardium login failure exception with no partner (partner: a failed login record with the same session id within +-31 days). Key: log_id (a duplicate row reduces to one).
	//   class 3 (P4): a CONNECT/DISCONNECT with no session id (cannot be matched, it is its own row). Key: log_id.
	// In the unfiltered path (only the time range) FINAL is not needed: the session key (min time, count > 0) and the log_id grouping are not affected by version duplicates; FINAL ate more than half of the scan
	// over a 1-year window (lab: 7.9 M rows, 8.9 s -> without FINAL). In the filtered path the filter condition must be tested on the NEWEST version: FINAL stays.
	// coldCandidateTable: the source subquery is written "without FINAL" (the same path the candidate scan uses, coldSQL).
	act := "global_db_activity_logs"
	if simple && !fromLogs {
		act = coldCandidateTable
	}
	scope := "request_type IN ('DB_SQL', 'DB_ACCESS')"
	sidOK := "session_id NOT IN ('', '0')"
	b.WriteString(`UNION ALL
SELECT if(cls = 1, concat('s:', source, '|', server_hostname, '|', server_ip, '|', k), k) AS rid, any(session_id) AS a_sid,
 multiIf(cls = 3 AND any(request_type) = 'SESSION_DISCONNECT', ` + sessZero + `, toDateTime64(min(sql_timestamp), 3)) AS t0,
 if(cls = 3 AND any(request_type) = 'SESSION_DISCONNECT', toDateTime64(min(sql_timestamp), 3), ` + sessZero + `) AS t1,
 multiIf(cls = 1, 'close_not_recorded', cls = 2, 'failed', any(request_type) = 'SESSION_DISCONNECT', 'open_not_recorded', any(` + secFailed + `), 'failed', 'close_not_recorded') AS state,
 multiIf(cls = 1, 'TRUE', cls = 2, 'FALSE', any(request_type) = 'SESSION_DISCONNECT', '', any(` + secFailed + `), 'FALSE', 'TRUE') AS ok,
 anyIf(db_user, db_user != '') AS a_db_user, anyIf(os_user, os_user != '') AS a_os_user,
 anyIf(client_ip, client_ip != '') AS a_client_ip, anyIf(client_hostname, client_hostname != '') AS a_client_host, server_ip AS a_server_ip, server_hostname AS a_server_host,
 anyIf(db_name, db_name != '') AS a_db_name, anyIf(service_name, service_name != '') AS a_service, anyIf(source_program, source_program != '') AS a_program, source AS a_src
FROM (SELECT *, arrayJoin(multiIf(
   ` + scope + ` AND ` + sidOK + `, [toUInt8(1)],
   ` + loginFailedExc + `, arrayConcat(if(` + sidOK + `, [toUInt8(1)], emptyArrayUInt8()), if(` + window + `, [toUInt8(2)], emptyArrayUInt8())),
   request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') AND session_id = '' AND ` + window + `, [toUInt8(3)],
   emptyArrayUInt8())) AS cls
 FROM ` + act + `
 WHERE ` + use() + ` AND (` + scope + ` OR request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') OR ` + loginFailedExc + `))
GROUP BY cls, source, server_hostname, server_ip, if(cls = 1, session_id, toString(log_id)) AS k
HAVING (cls = 1 AND countIf(` + scope + `) > 0 AND countIf(` + loginFailedExc + `) = 0 AND (source, server_hostname, server_ip, k) NOT IN (` + emitSub + `))
 OR (cls = 2 AND NOT (any(session_id) != '' AND any(session_id) IN (` + failSub + `)))
 OR cls = 3
`)
	b.WriteString(")")
	return b.String(), all
}

// sessionsOuterSQL: converts the inner query to screen columns, sort and page.
func sessionsOuterSQL(inner string, sortHeader, sortOrder string, limit, offset int) string {
	order := "DESC"
	if strings.EqualFold(strings.TrimSpace(sortOrder), "ASC") {
		order = "ASC"
	}
	sk := "k_time"
	if e, ok := sessionsSortExpr[strings.ToLower(strings.NewReplacer(" ", "", "_", "", "-", "").Replace(strings.TrimSpace(sortHeader)))]; ok {
		sk = e
	}
	// Unknown times (0) go last in the sort; on a tie paging stays stable with rid (the same row does not appear on two pages).
	orderBy := sk + " " + order
	if sk == "k_t0" || sk == "k_t1" || sk == "k_time" {
		orderBy = "(" + sk + " = " + sessZero + ") ASC, " + sk + " " + order
	}
	dur := "multiIf(state = 'open' AND t0 != " + sessZero + ", dateDiff('second', t0, now64(3)), t0 != " + sessZero + " AND t1 != " + sessZero + " AND t1 >= t0, dateDiff('second', t0, t1), -1)"
	ts := func(col string) string {
		return "if(" + col + " = " + sessZero + ", '', " + tsFmt(col) + ")"
	}
	durText := "if(dur_s < 0, '', concat(toString(intDiv(dur_s, 3600)), ':', lpad(toString(intDiv(dur_s % 3600, 60)), 2, '0'), ':', lpad(toString(dur_s % 60), 2, '0')))"
	return "SELECT sid, " + ts("t0") + ", " + ts("t1") + ", " + durText + ", state, ok, db_user, os_user, client_ip, client_host, server_ip, server_host, db_name, service, program FROM (\n" +
		"SELECT *, " + dur + " AS dur_s, t0 AS k_t0, t1 AS k_t1, if(t0 != " + sessZero + ", t0, t1) AS k_time FROM (" + inner + "))\n" +
		"ORDER BY " + orderBy + ", rid " + order + fmt.Sprintf(" LIMIT %d OFFSET %d SETTINGS max_execution_time = 50", limit, offset)
}

// respondSessionsReport runs the session report; the response format is the same as the summary reports'.
func (gm *GuardiumManager) respondSessionsReport(w http.ResponseWriter, ctx context.Context, req GuardiumReportExecuteRequest,
	whereSQL string, args []interface{}, simple bool, fromStr, toStr string, fetchSize, indexFrom int, tStart time.Time) {
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("oturum raporu için tarih aralığı geçersiz", "the date range is not valid for the session report"))
		return
	}
	offset := indexFrom - 1
	if offset < 0 {
		offset = 0
	}
	fromLogs := false
	if req.CountOnly {
		var n uint64
		var err error
		for attempt := 0; attempt < 2; attempt++ {
			inner, qargs := sessionsInnerSQL(whereSQL, args, from, to, simple, fromLogs)
			q := "SELECT count() FROM (" + inner + ") SETTINGS max_execution_time = 50"
			if err = gm.Repo.Conn.QueryRow(ctx, coldSQL(ctx, q), qargs...).Scan(&n); err != nil && !fromLogs && sessionTableMissing(err) {
				fromLogs = true
				continue
			}
			break
		}
		if err != nil {
			writeReportQueryError(w, ctx, err, "Oturum sayımı başarısız: ", "Session count failed: ")
			return
		}
		out := map[string]interface{}{"status": "success", "total_count": n, "total_count_exact": true, "duration_ms": time.Since(tStart).Milliseconds()}
		_ = json.NewEncoder(w).Encode(withCountSource(ctx, out, coldUsed(ctx)))
		return
	}
	var chRows driver.Rows
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		inner, qargs := sessionsInnerSQL(whereSQL, args, from, to, simple, fromLogs)
		query := sessionsOuterSQL(inner, req.SortColumn, req.SortOrder, fetchSize+1, offset)
		if chRows, err = gm.Repo.Conn.Query(ctx, coldSQL(ctx, query), qargs...); err != nil && !fromLogs && sessionTableMissing(err) {
			fromLogs = true
			continue
		}
		break
	}
	if err != nil {
		writeReportQueryError(w, ctx, err, "ClickHouse sorgu hatası: ", "ClickHouse query error: ")
		return
	}
	defer chRows.Close()
	var rows []map[string]interface{}
	for chRows.Next() {
		vals := make([]string, len(sessionsHeaders))
		ptrs := make([]interface{}, len(vals))
		for i := range ptrs {
			ptrs[i] = &vals[i]
		}
		if chRows.Scan(ptrs...) != nil {
			continue
		}
		row := make(map[string]interface{}, len(vals))
		for i, c := range sessionsHeaders {
			row[c] = vals[i]
		}
		rows = append(rows, row)
	}
	if err := chRows.Err(); err != nil {
		writeReportQueryError(w, ctx, err, "ClickHouse satırları okunamadı: ", "ClickHouse rows could not be read: ")
		return
	}
	hasMore := len(rows) > fetchSize
	if hasMore {
		rows = rows[:fetchSize]
	}
	resp := map[string]interface{}{
		"status": "success", "report_name": req.ReportName, "datasource": req.TargetIP, "datasource_name": req.DatasourceName,
		"from_date": fromStr, "to_date": toStr, "duration_ms": time.Since(tStart).Milliseconds(),
		"total_count": offset + len(rows), "total_count_exact": !hasMore, "has_more": hasMore,
		"index_from": indexFrom, "fetch_size": fetchSize, "columns": sessionsHeaders, "data": rows,
	}
	if len(rows) == 0 {
		resp["message"], resp["message_en"] = emptyReportMessage(sourceInfo(ctx, false))
	}
	if coldUsed(ctx) {
		resp["cold_source"] = true
	}
	withSourceInfo(ctx, resp, false)
	_ = json.NewEncoder(w).Encode(resp)
}

// sessionTableMissing: db_session_events_v1 does not exist in this database (UNKNOWN_TABLE): the session report reads partner records from the event table.
func sessionTableMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), "db_session_events_v1") && (strings.Contains(err.Error(), "code: 60") || strings.Contains(strings.ToLower(err.Error()), "unknown table"))
}
