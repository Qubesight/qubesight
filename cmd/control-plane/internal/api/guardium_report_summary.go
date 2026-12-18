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

// Summary reports: counts grouped by user / session / rule rather than row by row.
// Filters and the time range are the same as normal reports (whereSQL); only grouping is added.
type summarySpec struct {
	columns []string // visible column names (in SELECT order)
	groupBy string
	selects []string // expression for each column (before toString)
	extra   string   // extra WHERE condition
	order   string
}

// summaryOrderBy adds the group key as the last criterion to the ordering of the summary report. The ordering criteria (counts, time) can be equal;
// on ties ClickHouse need not return the row order the same on every query, and a summary read page by page with LIMIT/OFFSET (UI, export)
// would return some rows twice and some not at all (2.0.137 lab: 172 users, 140 unique rows in pages of 100).
func summaryOrderBy(spec *summarySpec) string {
	return spec.order + ", " + spec.groupBy
}

func tsFmt(expr string) string {
	return "formatDateTime(" + expr + ", '%F %T', '" + db.DisplayZone() + "')"
}

// sqlEvents are the event types counted as "SQL execution" (a DB_ACCESS row's event_count represents executions).
const sqlEvents = "request_type IN ('DB_SQL','DB_ACCESS')"

func countIfClass(cc string) string {
	return "sumIf(event_count, " + sqlEvents + " AND cc = '" + cc + "')"
}

func summarySpecFor(kind string) (*summarySpec, bool) {
	switch kind {
	case "user":
		return &summarySpec{
			columns: []string{"DB User Name", "Sessions", "Successful Logins", "Failed Logins", "SQL Executions",
				"SELECT", "DML (INSERT/UPDATE/DELETE)", "DDL (CREATE/ALTER/DROP)", "DCL (GRANT/REVOKE)", "Failed SQL", "Errors (Exceptions)",
				"Alerts (Policy Violations)", "Distinct Client IPs", "First Seen", "Last Seen"},
			groupBy: "db_user",
			selects: []string{"if(db_user = '', '—', db_user)",
				"countIf(request_type = 'SESSION_CONNECT')",
				"countIf(request_type = 'SESSION_CONNECT' AND succeeded = 'TRUE')",
				"countIf(request_type = 'SESSION_CONNECT' AND succeeded = 'FALSE')",
				"sumIf(event_count, " + sqlEvents + ")",
				countIfClass("SELECT"), countIfClass("DML"), countIfClass("DDL"), countIfClass("DCL"),
				"sumIf(event_count, " + sqlEvents + " AND succeeded IN ('FALSE','PARTIAL'))",
				"countIf(request_type = 'EXCEPTION')",
				"countIf(request_type = 'POLICY_VIOLATION')",
				"uniqExactIf(client_ip, client_ip != '')",
				tsFmt("min(sql_timestamp)"), tsFmt("max(sql_timestamp)")},
			extra: "request_type NOT LIKE 'GUARDIUM_%'",
			order: "countIf(request_type = 'POLICY_VIOLATION') DESC, countIf(request_type = 'EXCEPTION') DESC, sumIf(event_count, " + sqlEvents + ") DESC",
		}, true
	case "session":
		return &summarySpec{
			columns: []string{"Session ID", "DB User Name", "Client IP", "Source Program", "Database Name", "Session Start", "Session End",
				"Login Succeeded", "SQL Executions", "Failed SQL", "Errors (Exceptions)", "Alerts (Policy Violations)", "First Event", "Last Event"},
			groupBy: "session_id",
			selects: []string{"session_id", "any(db_user)", "any(client_ip)", "any(source_program)", "any(db_name)", "any(session_start)", "any(session_end)",
				"anyIf(succeeded, request_type = 'SESSION_CONNECT')",
				"sumIf(event_count, " + sqlEvents + ")",
				"sumIf(event_count, " + sqlEvents + " AND succeeded IN ('FALSE','PARTIAL'))",
				"countIf(request_type = 'EXCEPTION')", "countIf(request_type = 'POLICY_VIOLATION')",
				tsFmt("min(sql_timestamp)"), tsFmt("max(sql_timestamp)")},
			extra: "session_id != '' AND session_id != '0' AND request_type NOT LIKE 'GUARDIUM_%'",
			order: "min(sql_timestamp) DESC",
		}, true
	case "rule":
		return &summarySpec{
			columns: []string{"Policy Name", "Access Rule Description", "Rule ID", "Severity", "Alerts", "Distinct Users", "Distinct Sessions", "First Seen", "Last Seen"},
			groupBy: "policy_name, rule_description, rule_id, severity",
			selects: []string{"policy_name", "rule_description", "rule_id", "severity", "count()", "uniqExactIf(db_user, db_user != '')",
				"uniqExactIf(session_id, session_id != '')", tsFmt("min(sql_timestamp)"), tsFmt("max(sql_timestamp)")},
			extra: "request_type = 'POLICY_VIOLATION'",
			order: "count() DESC",
		}, true
	case "exception":
		return &summarySpec{
			columns: []string{"Exception Type", "Occurrences", "Distinct Users", "Distinct Client IPs", "First Seen", "Last Seen"},
			groupBy: "rule_description",
			selects: []string{"rule_description", "sum(event_count)", "uniqExactIf(db_user, db_user != '')",
				"uniqExactIf(client_ip, client_ip != '')", tsFmt("min(sql_timestamp)"), tsFmt("max(sql_timestamp)")},
			extra: "request_type = 'EXCEPTION'",
			order: "sum(event_count) DESC",
		}, true
	case "guardium_user":
		return &summarySpec{
			columns: []string{"Guardium User", "Logins", "Failed Logins", "Admin Actions", "Distinct Source IPs", "First Seen", "Last Seen"},
			groupBy: "db_user",
			selects: []string{"if(db_user = '', '—', db_user)",
				"countIf(request_type = 'GUARDIUM_LOGIN')", "countIf(request_type = 'GUARDIUM_LOGIN' AND succeeded = 'FALSE')",
				"countIf(request_type = 'GUARDIUM_ACTIVITY')", "uniqExactIf(client_ip, client_ip != '')",
				tsFmt("min(sql_timestamp)"), tsFmt("max(sql_timestamp)")},
			extra: "request_type LIKE 'GUARDIUM_%'",
			order: "countIf(request_type = 'GUARDIUM_LOGIN' AND succeeded = 'FALSE') DESC, count() DESC",
		}, true
	}
	return nil, false
}

// respondSummaryReport runs the summary report and returns it in the same format as the normal report response.
func (gm *GuardiumManager) respondSummaryReport(w http.ResponseWriter, ctx context.Context, req GuardiumReportExecuteRequest,
	def *ReportDefinition, whereSQL string, args []interface{}, fromStr, toStr string, fetchSize, indexFrom int, tStart time.Time) {
	spec, ok := summarySpecFor(def.Summary)
	if !ok {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("bilinmeyen özet türü: "+def.Summary, "unknown summary type: "+def.Summary))
		return
	}
	where := whereSQL
	if spec.extra != "" {
		where = "(" + whereSQL + ") AND " + spec.extra
	}
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		writeReportQueryError(w, ctx, err, "Guardium eşleme tabloları hazırlanamadı: ", "Guardium mapping tables could not be prepared: ")
		return
	}
	// The command class is computed once (WITH), the summary expressions use it.
	with := "WITH " + commandClassExpr() + " AS cc"
	offset := indexFrom - 1
	if offset < 0 {
		offset = 0
	}
	if req.CountOnly {
		var n uint64
		q := fmt.Sprintf("SELECT count() FROM (SELECT 1 FROM global_db_activity_logs FINAL WHERE %s GROUP BY %s LIMIT 100000) SETTINGS max_execution_time = 50", where, spec.groupBy)
		if err := gm.Repo.Conn.QueryRow(ctx, coldSQL(ctx, q), args...).Scan(&n); err != nil {
			writeReportQueryError(w, ctx, err, "Özet sayımı başarısız: ", "Summary count failed: ")
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "success", "total_count": n, "total_count_exact": n < 100000, "duration_ms": time.Since(tStart).Milliseconds()})
		return
	}
	exprs := make([]string, len(spec.selects))
	for i, e := range spec.selects {
		exprs[i] = "toString(" + e + ")"
	}
	query := fmt.Sprintf("%s SELECT %s FROM global_db_activity_logs FINAL WHERE %s GROUP BY %s ORDER BY %s LIMIT %d OFFSET %d SETTINGS max_execution_time = 50",
		with, strings.Join(exprs, ", "), where, spec.groupBy, summaryOrderBy(spec), fetchSize+1, offset)
	chRows, err := gm.Repo.Conn.Query(ctx, coldSQL(ctx, query), args...)
	if err != nil {
		writeReportQueryError(w, ctx, err, "ClickHouse sorgu hatası: ", "ClickHouse query error: ")
		return
	}
	defer chRows.Close()
	var rows []map[string]interface{}
	for chRows.Next() {
		vals := make([]string, len(spec.columns))
		ptrs := make([]interface{}, len(vals))
		for i := range ptrs {
			ptrs[i] = &vals[i]
		}
		if chRows.Scan(ptrs...) != nil {
			continue
		}
		row := make(map[string]interface{}, len(vals))
		for i, c := range spec.columns {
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
		"index_from": indexFrom, "fetch_size": fetchSize, "columns": spec.columns, "data": rows,
	}
	if len(rows) == 0 {
		resp["message"] = "Seçilen tarih aralığında ve filtre kriterlerinde kayıt bulunamadı."
		resp["message_en"] = "No records found for the selected date range and filter criteria."
	}
	if coldUsed(ctx) {
		resp["cold_source"] = true
	}
	withSourceInfo(ctx, resp, false)
	json.NewEncoder(w).Encode(resp)
}
