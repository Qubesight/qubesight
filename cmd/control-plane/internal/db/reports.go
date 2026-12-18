// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// reportAliasRe: the aggregation alias enters the SELECT list and the ORDER BY as an IDENTIFIER; only a plain identifier is accepted (reject, not sanitize:
// if the sanitized text is compared raw somewhere else an injection path remains).
var reportAliasRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// reportTimeRe: the report start/end time enters the SQL text; only an ISO-8601 formatted value is accepted (no other character, quotes included, can enter the query).
var reportTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}([T ]\d{2}:\d{2}(:\d{2}(\.\d{1,9})?)?)?(Z|[+-]\d{2}:?\d{2})?$`)

// chLiteralReplacer: in a ClickHouse single-quoted string literal the backslash is also an escape character; doubling the quote (""") alone is not enough (...\') OR 1=1 -- breaks the statement). In a single pass every
// special character is converted to its escape sequence.
var chLiteralReplacer = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`, "\r", `\r`, "\x00", `\0`)

// chLiteral converts a text to the content of a ClickHouse single-quoted literal ("'" + chLiteral(s) + "'").
func chLiteral(s string) string { return chLiteralReplacer.Replace(s) }

type ReportQuery struct {
	IsAggregated bool     `json:"is_aggregated"`
	Columns      []string `json:"columns"`
	Aggregations []struct {
		Func  string `json:"func"`
		Alias string `json:"alias"`
	} `json:"aggregations"`
	GroupBy []string `json:"group_by"`
	Sort    struct {
		Column string `json:"column"`
		Order  string `json:"order"`
	} `json:"sort"`
	TimeRange string            `json:"time_range"`
	StartTime string            `json:"start_time,omitempty"`
	EndTime   string            `json:"end_time,omitempty"`
	Filters   map[string]string `json:"filters,omitempty"`
	Search    string            `json:"search,omitempty"`
	Page      int               `json:"page,omitempty"`
	PageSize  int               `json:"page_size,omitempty"`
	Limit     int               `json:"limit"`
}

type ReportResult struct {
	Data []map[string]interface{} `json:"data"`
	// Columns echoes the requested projection in order, so clients can render
	// the table in the user-chosen column order (map JSON would be alphabetical).
	Columns    []string `json:"columns,omitempty"`
	TotalCount uint64   `json:"total_count"`
	Page       int      `json:"page"`
	PageSize   int      `json:"page_size"`
	TotalPages int      `json:"total_pages"`
}

// Allowed columns for reports to prevent SQL Injection
var allowedColumns = map[string]bool{
	"log_id": true, "signature_hash": true, "source": true, "received_at": true, "log_source": true, "query_category": true,
	"affected_tables": true, "affected_columns": true, "risk_score": true, "sql_hash": true,
	"sql_timestamp": true, "rule_id": true,
	"rule_description": true, "severity": true, "violation_id": true, "client_ip": true,
	"analyzed_client_ip": true, "client_port": true, "client_hostname": true, "server_ip": true,
	"sender_ip": true, "server_port": true, "server_hostname": true, "server_type": true,
	"service_name": true, "app_user_name": true, "source_program": true, "program": true,
	"process_id": true, "db_user": true, "current_db_user": true, "os_user": true,
	"end_user": true, "cics_user": true, "db_name": true, "db_protocol": true,
	"db_protocol_version": true, "network_protocol": true, "session_id": true, "session_start": true,
	"session_end": true, "session_ignored": true,
	"session_start_mills": true, "request_type": true, "sql_query": true, "sql_no_value": true,
	"verb": true, "construct_id": true, "classification": true, "category": true,
	"objects": true, "object_type": true, "records_affected": true, "response_length": true, "response_time": true,
	"returned_data_count": true, "succeeded": true, "login_succeeded": true, "field_origin": true, "error": true, "compressed_uid_chain": true,
	"uid_chain": true, "app_event_type": true, "event_date": true, "event_value_num": true,
	"event_value_str": true, "event_count": true, "policy_name": true, "verdict": true, "access_id": true, "collector_id": true, "original_timezone": true, "guardium_gid": true, "command_class": true, "authorization_code": true, "bind_var_val": true, "client_acctng": true,
	"client_applname": true, "client_wrkstn": true, "client_mac": true, "ims_part_area": true, "unit_of_work": true,
	"subject_tag": true, "vendor": true, "product": true, "version": true, "raw_payload": true, "additional_info": true,
}

var allowedAggFuncs = map[string]bool{
	"COUNT": true,
	"SUM":   true,
	"MIN":   true,
	"MAX":   true,
	"AVG":   true,
}

var displayZone atomic.Value

// The initial value is UTC; the control-plane writes the installation's time zone at startup (api: defaultDisplayTimeZone) and the value in Settings once the setting is read.
func init() { displayZone.Store("UTC") }

// SetDisplayZone saves the "Display time zone" value in Settings for the report time display
// (the caller validates against the allowed list; the value is embedded in SQL).
func SetDisplayZone(zone string) {
	if zone != "" && displayZoneRe.MatchString(zone) {
		displayZone.Store(zone)
	}
}

// displayZoneRe: the time zone name is embedded in SQL (formatDateTime(..., '<name>')); in addition to the callers' validation the setter also accepts only the IANA name format (letters, digits, "_", "+", "-", "/").
var displayZoneRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+\-/]{0,63}$`)

// DisplayZone is the time zone in which report times are displayed.
func DisplayZone() string { return displayZone.Load().(string) }

// DisplayTimestampExpr shows the event time in the time zone in Settings. DB_SQL rows
// are stored as a real instant (UTC): the MySQL TIMESTAMP column carries a time zone and is
// read as UTC on restore. The SESSION_START value of session rows is converted to the real UTC instant with the archive's ORIGINAL_TIMEZONE
// during restore; this way all event types are shown according to the setting.
func DisplayTimestampExpr() string {
	return "formatDateTime(sql_timestamp, '%F %T', '" + DisplayZone() + "')"
}

// systemReportDisplayExpr shows the time column with DisplayTimestampExpr. The alias keeps the original column key
// in the result JSON; filtering and sorting work on the raw column.
func systemReportDisplayExpr(col string) string {
	if col == "sql_timestamp" {
		return DisplayTimestampExpr() + " AS sql_timestamp"
	}
	return col
}

func (r *ClickHouseRepo) ExecuteReport(ctx context.Context, req ReportQuery) (*ReportResult, error) {
	if req.Limit < 0 {
		// Limitsiz (Unlimited)
		req.Limit = -1
	} else if req.Limit == 0 {
		req.Limit = 100
	} else if req.Limit > 100000 {
		req.Limit = 100000
	}

	for _, agg := range req.Aggregations {
		if !reportAliasRe.MatchString(agg.Alias) {
			return nil, fmt.Errorf("invalid aggregation alias: %q (letters, digits and underscore only, max 64 characters)", agg.Alias)
		}
	}

	var selectParts []string

	// Validate and add columns
	for _, col := range req.Columns {
		if !allowedColumns[col] {
			return nil, fmt.Errorf("invalid column: %s", col)
		}
		selectParts = append(selectParts, systemReportDisplayExpr(col))
	}

	// An aggregated report always returns its group-by columns (the result "columns" list names them): a request that lists them only in group_by and not in
	// columns used to get rows with just the aggregate (2.0.141 HANA live test, F7).
	if req.IsAggregated {
		inColumns := map[string]bool{}
		for _, col := range req.Columns {
			inColumns[col] = true
		}
		for _, gb := range req.GroupBy {
			if !allowedColumns[gb] {
				return nil, fmt.Errorf("invalid group by column: %s", gb)
			}
			if !inColumns[gb] {
				inColumns[gb] = true
				selectParts = append(selectParts, systemReportDisplayExpr(gb))
			}
		}
	}

	// Validate and add aggregations
	if req.IsAggregated {
		for _, agg := range req.Aggregations {
			funcName := strings.ToUpper(agg.Func)
			if !allowedAggFuncs[funcName] {
				return nil, fmt.Errorf("invalid aggregation function: %s", funcName)
			}
			alias := agg.Alias // verified above with reportAliasRe

			if funcName == "COUNT" {
				selectParts = append(selectParts, fmt.Sprintf("count() AS `%s`", alias))
			} else {
				// SUM, MIN, MAX usually need a column. In this basic version we can just count
				return nil, fmt.Errorf("only COUNT is fully supported without column target in this MVP")
			}
		}
	}

	if len(selectParts) == 0 {
		selectParts = append(selectParts, "*")
	}
	// Query-time filling (S5): if the displayed session/performance columns are empty they are filled from session events and statement metrics.
	// The key columns are added with hidden aliases and removed from the result (the column list and export format do not change).
	enrichOut := map[string]string{}
	if !req.IsAggregated {
		for _, col := range req.Columns {
			if EnrichableColumns[col] {
				enrichOut[col] = col
			}
		}
		if len(enrichOut) > 0 {
			selectParts = append(selectParts, "source AS __qs_k_src", "server_hostname AS __qs_k_sh", "server_ip AS __qs_k_si",
				"session_id AS __qs_k_sid", "toString(sql_timestamp) AS __qs_k_ts")
			for _, f := range metricFields {
				if enrichOut[f] != "" {
					selectParts = append(selectParts, "sql_query AS __qs_k_sql")
					break
				}
			}
		}
	}

	query := fmt.Sprintf("SELECT %s FROM global_db_activity_logs", strings.Join(selectParts, ", "))

	var conditions []string

	// 2.0.127: "sql_timestamp" is shown in the selected columns with the alias "formatDateTime(...) AS sql_timestamp" (text); the bare name in WHERE/ORDER BY
	// points to the alias (ClickHouse 386 "no supertype for String, DateTime", and comparison against the text in the display time zone). A name qualified with the table
	// name is always the real column.
	timeExpr := "global_db_activity_logs.sql_timestamp"

	if req.StartTime != "" && req.EndTime != "" {
		if !reportTimeRe.MatchString(req.StartTime) || !reportTimeRe.MatchString(req.EndTime) {
			return nil, fmt.Errorf("invalid start_time/end_time (ISO-8601 expected)")
		}
		st := strings.ReplaceAll(req.StartTime, "T", " ")
		et := strings.ReplaceAll(req.EndTime, "T", " ")
		conditions = append(conditions, fmt.Sprintf("%s >= parseDateTimeBestEffortOrZero('%s') AND %s <= parseDateTimeBestEffortOrZero('%s')", timeExpr, st, timeExpr, et))
	} else {
		switch req.TimeRange {
		case "1h":
			conditions = append(conditions, fmt.Sprintf("%s >= now() - INTERVAL 1 HOUR", timeExpr))
		case "24h":
			conditions = append(conditions, fmt.Sprintf("%s >= now() - INTERVAL 24 HOUR", timeExpr))
		case "7d":
			conditions = append(conditions, fmt.Sprintf("%s >= now() - INTERVAL 7 DAY", timeExpr))
		case "30d":
			conditions = append(conditions, fmt.Sprintf("%s >= now() - INTERVAL 30 DAY", timeExpr))
		case "90d":
			conditions = append(conditions, fmt.Sprintf("%s >= now() - INTERVAL 90 DAY", timeExpr))
		case "365d", "1y":
			conditions = append(conditions, fmt.Sprintf("%s >= now() - INTERVAL 365 DAY", timeExpr))
		case "all":
			// No time restriction
		default:
			conditions = append(conditions, fmt.Sprintf("%s >= now() - INTERVAL 30 DAY", timeExpr))
		}
	}

	for col, val := range req.Filters {
		val = strings.TrimSpace(val)
		if val == "" || val == "all" || !allowedColumns[col] {
			continue
		}
		// LIKE semantics: if the value contains % or _ it is used as it is
		// (%hmet -> every value ending with "hmet"), if it does not it is wrapped as contains with
		// %value%. Thanks to ILIKE it is case-insensitive.
		pattern := chLiteral(val)
		if !strings.ContainsAny(val, "%_") {
			pattern = "%" + pattern + "%"
		}
		// toString: so that the filter works on non-String columns such as time/sql_timestamp too
		conditions = append(conditions, fmt.Sprintf("toString(%s) ILIKE '%s'", col, pattern))
	}

	if strings.TrimSpace(req.Search) != "" {
		safeSearch := chLiteral(strings.TrimSpace(req.Search))
		conditions = append(conditions, fmt.Sprintf("(sql_query ILIKE '%%%s%%' OR db_user ILIKE '%%%s%%' OR client_ip ILIKE '%%%s%%' OR objects ILIKE '%%%s%%')", safeSearch, safeSearch, safeSearch, safeSearch))
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = " WHERE " + strings.Join(conditions, " AND ")
		query += whereClause
	}

	var groupParts []string
	if req.IsAggregated && len(req.GroupBy) > 0 {
		for _, gb := range req.GroupBy {
			if !allowedColumns[gb] {
				return nil, fmt.Errorf("invalid group by column: %s", gb)
			}
			groupParts = append(groupParts, gb)
		}
		query += " GROUP BY " + strings.Join(groupParts, ", ")
	}

	// echo the effective projection order so clients render columns in the
	// user-chosen order instead of the JSON map's alphabetical order
	var resultCols []string
	if req.IsAggregated {
		resultCols = append(resultCols, req.GroupBy...)
		for _, agg := range req.Aggregations {
			resultCols = append(resultCols, agg.Alias)
		}
	} else {
		resultCols = append(resultCols, req.Columns...)
	}

	// 1. Calculate Exact Total Count via Optimized ClickHouse count()
	// A count error is not swallowed: if it were counted as 0 the page would be squeezed to page 1 and the user would see "0 records".
	var totalCount uint64
	countQuery := fmt.Sprintf("SELECT count() FROM global_db_activity_logs%s", whereClause)
	if req.IsAggregated && len(groupParts) > 0 {
		countQuery = fmt.Sprintf("SELECT count() FROM (SELECT 1 FROM global_db_activity_logs%s GROUP BY %s)", whereClause, strings.Join(groupParts, ", "))
	}
	if err := r.Conn.QueryRow(ctx, countQuery).Scan(&totalCount); err != nil {
		return nil, fmt.Errorf("failed to count report rows: %w", err)
	}

	// 2. Sorting
	if req.Sort.Column != "" {
		sortCol := req.Sort.Column
		isAlias := false
		if !allowedColumns[sortCol] {
			for _, agg := range req.Aggregations {
				if req.Sort.Column == agg.Alias {
					isAlias = true
					break
				}
			}
			if !isAlias {
				return nil, fmt.Errorf("invalid sort column: %s", sortCol)
			}
		}

		order := strings.ToUpper(req.Sort.Order)
		if order != "ASC" && order != "DESC" {
			order = "DESC"
		}
		if sortCol == "time" || sortCol == "sql_timestamp" {
			query += fmt.Sprintf(" ORDER BY %s %s", timeExpr, order)
		} else if isAlias {
			query += fmt.Sprintf(" ORDER BY `%s` %s", sortCol, order) // verified alias
		} else {
			query += fmt.Sprintf(" ORDER BY %s %s", sortCol, order)
		}
	} else if !req.IsAggregated {
		query += fmt.Sprintf(" ORDER BY %s DESC", timeExpr)
	}

	// 3. Pagination calculation
	effectiveTotal := totalCount
	if req.Limit > 0 && effectiveTotal > uint64(req.Limit) {
		effectiveTotal = uint64(req.Limit)
	}

	pageSize := req.PageSize
	if pageSize <= 0 {
		if req.Limit > 0 && req.Limit <= 500 {
			pageSize = req.Limit
		} else {
			pageSize = 100
		}
	}
	if pageSize > 5000 {
		pageSize = 5000
	}

	totalPages := 1
	if effectiveTotal > 0 {
		totalPages = int(math.Ceil(float64(effectiveTotal) / float64(pageSize)))
	}

	page := req.Page
	if page <= 0 {
		page = 1
	}
	if page > totalPages && totalPages > 0 {
		page = totalPages
	}

	offset := (page - 1) * pageSize
	// The requested row limit (Limit) is not exceeded on the last page either: with limit=250, page size=100, page 3 is 200-249, not 200-299.
	rowsThisPage := pageSize
	if req.Limit > 0 {
		if remaining := int(effectiveTotal) - offset; remaining < rowsThisPage {
			rowsThisPage = remaining
		}
		if rowsThisPage < 0 {
			rowsThisPage = 0
		}
	}
	query += fmt.Sprintf(" LIMIT %d OFFSET %d", rowsThisPage, offset)

	// 4. Fetch the paginated records
	rows, err := r.Conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to execute report query: %w", err)
	}
	defer rows.Close()

	colTypes := rows.ColumnTypes()
	results := make([]map[string]interface{}, 0)

	for rows.Next() {
		rowMap := make(map[string]interface{})
		values := make([]interface{}, len(colTypes))
		for i, ct := range colTypes {
			values[i] = reflect.New(ct.ScanType()).Interface()
		}

		if err := rows.Scan(values...); err != nil {
			return nil, err
		}

		for i, col := range colTypes {
			val := reflect.ValueOf(values[i]).Elem().Interface()
			if t, ok := val.(time.Time); ok {
				rowMap[col.Name()] = t.Format(time.RFC3339)
			} else {
				rowMap[col.Name()] = val
			}
		}
		results = append(results, rowMap)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read report rows: %w", err)
	}
	if len(enrichOut) > 0 {
		EnrichRows(ctx, r.Conn, results, EnrichInputs{Source: "__qs_k_src", ServerHostname: "__qs_k_sh", ServerIP: "__qs_k_si", SessionID: "__qs_k_sid",
			Timestamp: "__qs_k_ts", SQL: "__qs_k_sql"}, enrichOut, time.Now().UTC())
		for _, row := range results {
			for _, k := range []string{"__qs_k_src", "__qs_k_sh", "__qs_k_si", "__qs_k_sid", "__qs_k_ts", "__qs_k_sql"} {
				delete(row, k)
			}
		}
	}

	return &ReportResult{
		Data:       results,
		Columns:    resultCols,
		TotalCount: totalCount,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

// SuggestColumnValues produces autocomplete suggestions for filter inputs:
// it returns the first `limit` distinct values that match the pattern (like ILIKE "%hmet%") in the given column and occur most often in the optional time range.
// If the pattern does not contain % or _ it is wrapped as contains.
func (r *ClickHouseRepo) SuggestColumnValues(ctx context.Context, column, q string, limit int, fromStr, toStr string) ([]string, error) {
	if !allowedColumns[column] {
		return nil, fmt.Errorf("invalid column: %s", column)
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}

	pattern := strings.TrimSpace(q)
	pattern = strings.ReplaceAll(pattern, `\`, `\\`)
	pattern = strings.ReplaceAll(pattern, "'", "''")
	if pattern == "" || pattern == "%" {
		pattern = "%"
	} else if !strings.ContainsAny(pattern, "%_") {
		pattern = "%" + pattern + "%"
	}

	fromStr = strings.TrimSpace(fromStr)
	toStr = strings.TrimSpace(toStr)

	cacheKey := fmt.Sprintf("%s|%s|%s|%s|%d", column, pattern, suggestWindowKey(fromStr), suggestWindowKey(toStr), limit)
	if cached, ok := suggestCache.get(cacheKey); ok {
		return cached, nil
	}

	// The suggestion is only a helper feature; every query has a row/time upper limit
	// and when exceeded ClickHouse does not raise an error, it returns the result up to that point
	// (break). FINAL is not used: ReplacingMergeTree dedup precision is not needed.
	type suggestCount struct {
		v string
		c uint64
	}
	run := func(winFrom, winTo string, maxRows, maxSec int) ([]suggestCount, error) {
		clauses := []string{
			fmt.Sprintf("toString(%s) != ''", column),
			fmt.Sprintf("toString(%s) ILIKE ?", column),
		}
		args := []interface{}{pattern}
		switch {
		case winFrom != "" && winTo != "":
			clauses = append(clauses, "sql_timestamp >= parseDateTime64BestEffortOrZero(?, 3) AND sql_timestamp <= parseDateTime64BestEffortOrZero(?, 3)")
			args = append(args, winFrom, winTo)
		case winFrom != "":
			clauses = append(clauses, "sql_timestamp >= parseDateTime64BestEffortOrZero(?, 3)")
			args = append(args, winFrom)
		case winTo != "":
			clauses = append(clauses, "sql_timestamp <= parseDateTime64BestEffortOrZero(?, 3)")
			args = append(args, winTo)
		}
		query := fmt.Sprintf(
			"SELECT toString(%s) AS v, count() AS c FROM global_db_activity_logs WHERE %s GROUP BY v ORDER BY c DESC, v LIMIT %d "+
				"SETTINGS max_execution_time = %d, timeout_overflow_mode = 'break', "+
				"max_rows_to_read = %d, read_overflow_mode = 'break', max_threads = 4",
			column, strings.Join(clauses, " AND "), limit, maxSec, maxRows)
		rows, err := r.Conn.Query(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("suggest query failed: %w", err)
		}
		defer rows.Close()
		out := make([]suggestCount, 0, limit)
		for rows.Next() {
			var v string
			var c uint64
			if err := rows.Scan(&v, &c); err == nil && v != "" {
				out = append(out, suggestCount{v, c})
			}
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("suggest query failed: %w", err)
		}
		return out, nil
	}

	suggestions := []string{}
	winFrom, fromOK := parseSuggestTime(fromStr)
	winTo, toOK := parseSuggestTime(toStr)
	if fromOK && toOK && winTo.After(winFrom) {
		// The WHOLE of the selected range is scanned, but with disjoint windows going
		// back from the newest period: a narrow new window is cheap and gives the first response fast, it stops
		// once enough (limit) distinct values are found. A single wide query would start from the OLDEST rows in primary key
		// order, hit the row limit and never see the new
		// values.
		boundaries := []time.Time{winTo}
		for _, back := range []time.Duration{7 * 24 * time.Hour, 60 * 24 * time.Hour} {
			if edge := winTo.Add(-back); edge.After(winFrom) {
				boundaries = append(boundaries, edge)
			}
		}
		boundaries = append(boundaries, winFrom)
		budgets := []struct{ maxRows, maxSec int }{{20000000, 2}, {30000000, 3}, {60000000, 4}}
		totals := make(map[string]uint64)
		for i := 0; i+1 < len(boundaries); i++ {
			upper, lower := boundaries[i], boundaries[i+1]
			budget := budgets[i]
			got, err := run(lower.UTC().Format(time.RFC3339), upper.UTC().Format(time.RFC3339), budget.maxRows, budget.maxSec)
			if err != nil {
				return nil, err
			}
			for _, g := range got {
				totals[g.v] += g.c
			}
			if len(totals) >= limit || ctx.Err() != nil {
				break
			}
		}
		type kv struct {
			v string
			c uint64
		}
		merged := make([]kv, 0, len(totals))
		for v, c := range totals {
			merged = append(merged, kv{v, c})
		}
		sort.Slice(merged, func(i, j int) bool {
			if merged[i].c != merged[j].c {
				return merged[i].c > merged[j].c
			}
			return merged[i].v < merged[j].v
		})
		for i := 0; i < len(merged) && i < limit; i++ {
			suggestions = append(suggestions, merged[i].v)
		}
	} else {
		got, err := run(fromStr, toStr, 20000000, 3)
		if err != nil {
			return nil, err
		}
		for _, g := range got {
			suggestions = append(suggestions, g.v)
		}
	}
	suggestCache.set(cacheKey, suggestions)
	return suggestions, nil
}

// parseSuggestTime parses the date formats sent by the UI.
func parseSuggestTime(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// suggestWindowKey rounds the date bounds that change every second with "now" to the minute in the cache
// key; otherwise every keystroke would produce a new key.
func suggestWindowKey(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 16 {
		return v[:16]
	}
	return v
}

type suggestCacheEntry struct {
	values  []string
	expires time.Time
}

// suggestCacheStore keeps the suggestion results in memory for a short time; repeated focus/typing
// for the same column and range does not go to ClickHouse.
type suggestCacheStore struct {
	mu      sync.Mutex
	entries map[string]suggestCacheEntry
}

const (
	suggestCacheTTL     = 2 * time.Minute
	suggestCacheMaxKeys = 512
)

var suggestCache = &suggestCacheStore{entries: make(map[string]suggestCacheEntry)}

func (c *suggestCacheStore) get(key string) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expires) {
		delete(c.entries, key)
		return nil, false
	}
	return append([]string(nil), e.values...), true
}

func (c *suggestCacheStore) set(key string, values []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= suggestCacheMaxKeys {
		now := time.Now()
		for k, e := range c.entries {
			if now.After(e.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= suggestCacheMaxKeys {
			c.entries = make(map[string]suggestCacheEntry)
		}
	}
	c.entries[key] = suggestCacheEntry{values: append([]string(nil), values...), expires: time.Now().Add(suggestCacheTTL)}
}
