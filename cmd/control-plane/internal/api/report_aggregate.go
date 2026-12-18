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

	"github.com/qubesight/control-plane/internal/db"
)

// Report count mode (group_by): not row by row, but event counts grouped by the chosen dimension (user, object, database, server, client IP, program, operation type). The report's filters and time range are applied
// as they are; instead of the time column the dimension, the event count and the first/last seen come. The "most ..." answer of the question-answer opens in the same dimension with "Open in report" (assistant_report.go: AskReport.GroupBy).
//
// Counting: the event count is the execution count (sum(event_count); a DB_ACCESS row that is not a full SQL record represents several executions). The "Event
// Count" column and the summary counts of the question-answer are the same.
//
// Fast path (object, database, client, user, operation type): if the whole history is requested and the filters are only SQL events + (optionally) the exact user name, the count is read from the
// dashboard summary that the question-answer uses (aggFastSource): "Open in report" shows the same numbers as in the answer and does not scan the raw table from end to end.

// aggDim is a dimension of the count mode.
type aggDim struct {
	label string // column name (the same name as qubesightColumnLabels / the UI translation)
	expr  string // ham tablodaki ifade
	cond  string // condition excluding empty values (none if empty)
}

// aggDims: the same names as the question-answer's group_by values (assistant_plan.go).
var aggDims = map[string]aggDim{
	"user":      {label: "DB User Name", expr: "if(toString(db_user) = '', '—', toString(db_user))"},
	"object":    {label: "Object Name", expr: "arrayJoin(" + objectsListExpr + ")", cond: "objects != ''"},
	"database":  {label: "Database Name", expr: "toString(db_name)", cond: "db_name != ''"},
	"server":    {label: "Server", expr: assetExpr},
	"client":    {label: "Client IP", expr: db.ClientKeySQL("client_ip")}, // empty/placeholder values form a single "Unknown" row (db.ClientKeySQL); it holds the total event count
	"program":   {label: "Source Program", expr: "if(toString(source_program) != '', toString(source_program), toString(program))"},
	"operation": {label: "Operation", expr: "if(verb = '', toString(request_type), upper(verb))"},
}

// AggregateColumns, the columns of the count mode (dimension, event count, first and last seen).
func aggregateColumns(d aggDim) []string {
	return []string{d.label, "Event Count", "First Seen", "Last Seen"}
}

// aggAllHistoryFrom: a range starting before this date counts as "whole history" (the UI's "All" range is 2020-01-01).
var aggAllHistoryFrom = time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC)

// aggFastSource: the summary query of the fast path (the same sources and counting as the question-answer's summaryTop). users: lowercase user names.
// ok=false: the dimension has no counterpart in the summary.
func aggFastSource(dim string, users []string) (q string, args []any, ok bool) {
	userCond := ""
	if len(users) > 0 {
		userCond = " AND has(arrayMap(u -> " + foldSQL("u") + ", ?), " + foldSQL("db_user") + ")" // lowercase + Turkish i folding (report_fold.go)
		args = append(args, users)
	}
	switch dim {
	case "object":
		return `SELECT obj AS k, toUInt64(sum(events)) AS c, min(first_ts) AS f, max(last_ts) AS l FROM dash_object_access WHERE obj != ''` + userCond + ` GROUP BY k`, args, true
	case "database":
		return `SELECT toString(db_name) AS k, toUInt64(sum(execs)) AS c, min(hour) AS f, max(hour) AS l FROM dash_facts_hourly
			WHERE request_type IN ('DB_SQL','DB_ACCESS') AND db_name != ''` + userCond + ` GROUP BY k`, args, true
	case "client":
		return `SELECT ` + aggDims["client"].expr + ` AS k, toUInt64(sum(execs)) AS c, min(hour) AS f, max(hour) AS l FROM dash_facts_hourly
			WHERE request_type IN ('DB_SQL','DB_ACCESS')` + userCond + ` GROUP BY k`, args, true
	case "user", "operation":
		return `SELECT ` + aggDims[dim].expr + ` AS k, toUInt64(sum(execs)) AS c, min(hour) AS f, max(hour) AS l FROM dash_facts_hourly
			WHERE request_type IN ('DB_SQL','DB_ACCESS')` + userCond + ` GROUP BY k`, args, true
	}
	return "", nil, false
}

// aggFastUsers: is the fast path suitable? Whole history, no search and no source filter; the parameters are only SQL events (sqlOnly) and an exact user
// name (=name or the question-answer's ~(?i)^(a|b)$ form). If suitable, the users (raw spelling; the SQL side folds).
func aggFastUsers(req GuardiumReportExecuteRequest, reportParams map[string]interface{}, search, fromStr, toStr string) ([]string, bool) {
	if search != "" || req.FullSQLOnly {
		return nil, false
	}
	if t := strings.TrimSpace(req.TargetIP); strings.HasPrefix(t, "qubesight:") && t != "qubesight:all" {
		return nil, false
	}
	from, err1 := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(fromStr), time.UTC)
	to, err2 := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(toStr), time.UTC)
	if err1 != nil || err2 != nil || from.After(aggAllHistoryFrom) || to.Before(time.Now().UTC().Add(-3*time.Hour)) {
		return nil, false
	}
	var users []string
	sqlTypes := false
	for k, v := range reportParams {
		key := strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(k)), " ", ""), "_", "")
		val := strings.TrimSpace(fmt.Sprintf("%v", v))
		switch key {
		case "queryfromdate", "querytodate", "remotesource", "showaliases", "parallelquery", "fetchsize", "indexfrom", "sortcolumn", "sortorder", "groupby":
			continue
		case "requesttype":
			if val != sqlOnly {
				return nil, false
			}
			sqlTypes = true
		case "dbuser", "dbusername":
			op, operand := parseFilterValue(val)
			switch {
			case op == "eq" && operand != "" && !strings.Contains(operand, "%"):
				users = append(users, operand)
			case op == "regex" && strings.HasPrefix(strings.TrimPrefix(operand, "(?i)"), "^(") && strings.HasSuffix(operand, ")$"):
				for _, u := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(operand, "(?i)"), "^("), ")$"), "|") {
					u = strings.ReplaceAll(u, `\`, "")
					if u == "" || strings.ContainsAny(u, ".*+?[](){}^$") {
						return nil, false
					}
					users = append(users, u)
				}
			default:
				return nil, false
			}
		default:
			if val == "" || val == "%" {
				continue
			}
			return nil, false
		}
	}
	return users, sqlTypes
}

// respondAggregateReport runs the report in count mode and returns in the same form as the normal report response.
func (gm *GuardiumManager) respondAggregateReport(w http.ResponseWriter, ctx context.Context, req GuardiumReportExecuteRequest, dimName string,
	whereSQL string, args []interface{}, fastUsers []string, fast bool, fromStr, toStr string, fetchSize, indexFrom int, tStart time.Time) {
	d, ok := aggDims[dimName]
	if !ok {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen sayım boyutu: "+dimName, "unknown count dimension: "+dimName))
		return
	}
	offset := indexFrom - 1
	if offset < 0 {
		offset = 0
	}
	var inner string
	var qargs []interface{}
	fastUsed := false
	if fast {
		if q, a, ok := aggFastSource(dimName, fastUsers); ok {
			inner, qargs, fastUsed = q, a, true
		}
	}
	if !fastUsed {
		where := whereSQL
		if d.cond != "" {
			where = "(" + whereSQL + ") AND " + d.cond
		}
		// Text/operation type filter (with a cheap pre-filter; it is selective): the matching keys are first found without FINAL, and FINAL is applied only to them
		// (2.0.56 lab: the count mode "users doing the most DELETE" read the whole history with FINAL and exceeded 50 s). Address/user
		// filters can give millions of keys: for them a plain FINAL is read.
		keyed := ""
		qargs = args
		if strings.Contains(whereSQL, "multiSearch") || strings.Contains(whereSQL, "position") {
			keyed = " AND (sql_timestamp, log_id) IN (SELECT sql_timestamp, log_id FROM " + coldCandidateTable + " WHERE " + whereSQL + ")"
			qargs = append(append([]interface{}{}, args...), args...)
		}
		inner = "SELECT " + d.expr + " AS k, toUInt64(sum(event_count)) AS c, min(sql_timestamp) AS f, max(sql_timestamp) AS l FROM global_db_activity_logs FINAL WHERE " +
			where + keyed + " GROUP BY k"
	}
	run := func(q string) string {
		if fastUsed {
			return q
		}
		return coldSQL(ctx, q)
	}
	if req.CountOnly {
		var n uint64
		q := "SELECT count() FROM (" + inner + " HAVING k != '') SETTINGS max_execution_time = 50, do_not_merge_across_partitions_select_final = 1"
		if err := gm.Repo.Conn.QueryRow(ctx, run(q), qargs...).Scan(&n); err != nil {
			writeReportQueryError(w, ctx, err, "Sayım kipinde sayım başarısız: ", "Count mode count failed: ")
			return
		}
		_ = json.NewEncoder(w).Encode(withCountSource(ctx, map[string]interface{}{"status": "success", "total_count": n, "total_count_exact": true, "duration_ms": time.Since(tStart).Milliseconds()}, false))
		return
	}
	q := fmt.Sprintf("SELECT toString(k), toString(c), %s, %s FROM (%s HAVING k != '') ORDER BY c DESC, k LIMIT %d OFFSET %d SETTINGS max_execution_time = 50, do_not_merge_across_partitions_select_final = 1",
		tsFmt("f"), tsFmt("l"), inner, fetchSize+1, offset)
	chRows, err := gm.Repo.Conn.Query(ctx, run(q), qargs...)
	if err != nil {
		writeReportQueryError(w, ctx, err, "ClickHouse sorgu hatası: ", "ClickHouse query error: ")
		return
	}
	defer chRows.Close()
	cols := aggregateColumns(d)
	rows := []map[string]interface{}{}
	for chRows.Next() {
		var k, c, f, l string
		if chRows.Scan(&k, &c, &f, &l) != nil {
			continue
		}
		rows = append(rows, map[string]interface{}{cols[0]: k, cols[1]: c, cols[2]: f, cols[3]: l})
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
		"index_from": indexFrom, "fetch_size": fetchSize, "columns": cols, "data": rows, "group_by": dimName,
	}
	if fastUsed {
		resp["aggregate_source"] = "summary"
		resp["message"] = "Bütün geçmiş (kilitli arşiv dahil) analiz özetinden sayıldı; yalnız SQL olayları."
		resp["message_en"] = "Counted over all history (locked archive included) from the analysis summary; SQL events only."
	} else if len(rows) == 0 {
		resp["message"] = "Seçilen tarih aralığında ve filtre kriterlerinde kayıt bulunamadı."
		resp["message_en"] = "No records found for the selected date range and filter criteria."
	}
	if !fastUsed && coldUsed(ctx) {
		resp["cold_source"] = true
	}
	if !fastUsed {
		withSourceInfo(ctx, resp, false)
	}
	_ = json.NewEncoder(w).Encode(resp)
}
