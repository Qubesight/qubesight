// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"time"
)

// SystemPolicy is a system policy (PostgreSQL system_policies; saving and reading in internal/api/policies.go).
type SystemPolicy struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	RegexPattern  string    `json:"regex_pattern"`
	PolicyType    string    `json:"policy_type"`
	Severity      string    `json:"severity"`
	FieldMappings string    `json:"field_mappings"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type RecentLog struct {
	LogID      string    `json:"log_id"`
	EventTime  time.Time `json:"event_time"`
	Source     string    `json:"source"`
	RawPayload string    `json:"raw_payload"`
	IsParsed   bool      `json:"is_parsed"`
	QueryType  string    `json:"query_type,omitempty"`
	SqlStmt    string    `json:"sql_statement,omitempty"`
	// The product (Guardium, MongoDB...) and the log source (DB type or rule name) of the parsed row: shows which parser recognized the row.
	Product   string `json:"product,omitempty"`
	LogSource string `json:"log_source,omitempty"`
}

// RecentLogScope: the scope of the Unrecognized logs list.
const (
	// RecentLogsAll: the quarantine queue + the newest rows of the event table (old behavior).
	RecentLogsAll = ""
	// RecentLogsUnrecognized: the quarantine queue (rows no parser recognized) + events whose type could not be determined (UNKNOWN).
	RecentLogsUnrecognized = "unrecognized"
	// RecentLogsQueue: only the quarantine queue (rows NOT written to the event table). Pipeline -> Parsing -> Unrecognized logs reads this: events whose type could not be determined
	// have been saved and must not stay in the "not saved" list (they appear in Diagnostics).
	RecentLogsQueue = "queue"
)

// recentLogsQuery produces the Unrecognized logs query. In ClickHouse the ORDER BY/LIMIT at the end of a UNION ALL applies ONLY TO THE LAST SELECT (unlike standard SQL):
// the old query returned the WHOLE queue without a limit, and the ordering worked only on the event table part. The union is put in a subquery; each branch is also
// limited (the event table branch is read by the sort key sql_timestamp, it is fast even at 94 M rows).
func recentLogsQuery(scope string) string {
	activityFilter := ""
	if scope == RecentLogsUnrecognized {
		activityFilter = "WHERE sql_timestamp > now() - INTERVAL 7 DAY AND query_category = 'UNKNOWN'"
	}
	if scope == RecentLogsQueue {
		// The event table branch returns empty (the same column layout and the three limit parameters are kept).
		activityFilter = "WHERE 0"
	}
	return `
		SELECT log_id, event_time, source, raw_payload, is_parsed, query_type, sql_statement, product, log_source FROM (
			SELECT * FROM (
				SELECT
					CAST(log_id AS String) AS log_id, event_time, source, raw_payload, toUInt8(0) AS is_parsed, '' AS query_type, '' AS sql_statement,
					'' AS product, '' AS log_source
				FROM unparsed_logs_queue
				ORDER BY event_time DESC
				LIMIT ?
			)
			UNION ALL
			SELECT * FROM (
				SELECT
					CAST(log_id AS String) AS log_id, sql_timestamp AS event_time, client_ip AS source, raw_payload,
					toUInt8(1) AS is_parsed, query_category AS query_type, sql_query AS sql_statement, product, log_source
				FROM global_db_activity_logs
				` + activityFilter + `
				ORDER BY sql_timestamp DESC
				LIMIT ?
			)
		)
		ORDER BY event_time DESC
		LIMIT ?
	`
}

// GetRecentLogs reads the Pipeline -> Parsing rules -> Unrecognized logs list (scope: RecentLogsAll or RecentLogsUnrecognized).
func (r *ClickHouseRepo) GetRecentLogs(ctx context.Context, limit int, scope ...string) ([]RecentLog, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	sc := RecentLogsAll
	if len(scope) > 0 {
		sc = scope[0]
	}
	query := recentLogsQuery(sc)
	rows, err := r.Conn.Query(ctx, query, limit, limit, limit)
	if err != nil {
		return nil, fmt.Errorf("query recent logs: %w", err)
	}
	defer rows.Close()

	logs := make([]RecentLog, 0)
	for rows.Next() {
		var l RecentLog
		var isParsed uint8
		if err := rows.Scan(&l.LogID, &l.EventTime, &l.Source, &l.RawPayload, &isParsed, &l.QueryType, &l.SqlStmt, &l.Product, &l.LogSource); err != nil {
			return nil, fmt.Errorf("scan recent log: %w", err)
		}
		// The rows of global_db_activity_logs have been parsed and written to columns; only those in unparsed_logs_queue could not be parsed. The query type may be UNKNOWN
		// (a non-SQL command, an unknown language): this means "type could not be determined", not "could not be parsed", and is reported separately with the query_type field. (Previously UNKNOWN rows
		// were shown as "could not be parsed": even correctly parsed MongoDB commands looked like that.)
		l.IsParsed = isParsed == 1
		logs = append(logs, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("recent logs: %w", err)
	}
	return logs, nil
}
