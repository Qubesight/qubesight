// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

// Session events and statement metrics (2.0.101, docs/plans/SESSIONS_AND_SLOWLOGS_2_0_101.md).
//
// Principle: a written event row (global_db_activity_logs) is NOT REWRITTEN. Session opens/closes and statement durations go to separate tables,
// and reports/row inspector/Mindmap combine them at query time (marked with field_origin). This way log_id, received_at, the integrity evidence
// and the dashboard counts (04898570) are not affected.
//
//   - db_session_events_v1: a small copy of SESSION_CONNECT / SESSION_DISCONNECT events. It is filled from the event table by a MATERIALIZED VIEW
//     (every source, every parser, restore included - without adding code to the parser). Identity = the event's log_id: if the same event is rewritten
//     (the dashboard rule) it becomes the same row, ReplacingMergeTree deduplicates.
//     The event table was chosen instead of the "single-row db_sessions_v1" in the design document: open and close carry different fields (the close may not have the client
//     machine name); in a single row ReplacingMergeTree would overwrite one with the other and information would be lost. The matching (open <-> close)
//     is done at query time (SessionsForKeys).
//   - statement_metrics_v1: PostgreSQL duration rows, MySQL slow query log, MongoDB "Slow query". The worker writes it; the identity derives from the content
//     (the same row on redelivery).

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Table names.
const (
	SessionEventsTable    = "db_session_events_v1"
	SessionEventsMV       = "mv_db_session_events_v1"
	StatementMetricsTable = "statement_metrics_v1"
)

// sessionEventsSelect: the conversion from the event table to a session event. kind: open (successful open), fail (failed login), close (close).
// In the close row the worker writes session_end (the row time) and, if the duration is known, session_start (PostgreSQL "session time", Azure SQL LGO
// duration; 55868f49); the session duration is computed from here (response_time is the statement duration, not the session duration). -1 if unknown.
const sessionEventsSelect = `
 SELECT toString(log_id) AS event_id,
  multiIf(request_type = 'SESSION_DISCONNECT', 'close', upper(succeeded) = 'FALSE', 'fail', 'open') AS kind,
  source, log_source, server_ip, server_hostname, service_name, db_name, session_id,
  db_user, client_ip, client_hostname, source_program, os_user,
  sql_timestamp AS event_time, session_start, session_end,
  if(request_type = 'SESSION_DISCONNECT',
     ifNull(toFloat64(dateDiff('millisecond', parseDateTime64BestEffortOrNull(session_start, 3), parseDateTime64BestEffortOrNull(session_end, 3))), -1.),
     -1.) AS duration_ms,
  succeeded
 FROM %sglobal_db_activity_logs
 WHERE request_type IN ('SESSION_CONNECT', 'SESSION_DISCONNECT') AND session_id != ''`

// SessionMetricsDDL sets up the two tables and the view of session events (additive, can be re-run). The current database if database is empty;
// ON CLUSTER if clusterName is set (DBA package).
func SessionMetricsDDL(database, clusterName string) []string {
	prefix := ""
	if database != "" {
		prefix = database + "."
	}
	cc := ""
	if clusterName != "" {
		cc = " ON CLUSTER " + clusterName
	}
	return []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s%s%s (
 event_id String,
 kind LowCardinality(String),
 source LowCardinality(String),
 log_source LowCardinality(String),
 server_ip String, server_hostname String, service_name String, db_name String,
 session_id String,
 db_user String, client_ip String, client_hostname String, source_program String, os_user String,
 event_time DateTime64(3),
 session_start String,
 session_end String,
 duration_ms Float64 DEFAULT -1,
 succeeded LowCardinality(String),
 inserted_at DateTime64(3) DEFAULT now64(3),
 INDEX idx_session_id session_id TYPE bloom_filter GRANULARITY 4
 ) ENGINE = ReplacingMergeTree(inserted_at)
 PARTITION BY toYYYYMM(event_time)
 ORDER BY (event_id)`, prefix, SessionEventsTable, cc),
		fmt.Sprintf(`CREATE MATERIALIZED VIEW IF NOT EXISTS %s%s%s TO %s%s AS`, prefix, SessionEventsMV, cc, prefix, SessionEventsTable) +
			fmt.Sprintf(sessionEventsSelect, prefix),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s%s%s (
 metric_id String,
 kind LowCardinality(String),
 source LowCardinality(String),
 log_source LowCardinality(String),
 server_ip String, server_hostname String, db_name String, session_id String,
 db_user String, client_ip String, client_hostname String, source_program String,
 event_time DateTime64(3),
 query_hash String,
 sql_text String CODEC(ZSTD(3)),
 duration_ms Float64,
 lock_ms Float64 DEFAULT -1,
 rows_returned Int64 DEFAULT -1,
 rows_examined Int64 DEFAULT -1,
 rows_affected Int64 DEFAULT -1,
 keys_examined Int64 DEFAULT -1,
 plan_summary String DEFAULT '',
 raw_payload String CODEC(ZSTD(3)),
 inserted_at DateTime64(3) DEFAULT now64(3),
 INDEX idx_session_id session_id TYPE bloom_filter GRANULARITY 4
 ) ENGINE = ReplacingMergeTree(inserted_at)
 PARTITION BY toYYYYMM(event_time)
 ORDER BY (metric_id)`, prefix, StatementMetricsTable, cc),
	}
}

// sessionEventsBackfillMarker: marks that the historical opens/closes in the event table have been transferred to the session table once.
const sessionEventsBackfillMarker = "session_events_v1_backfill"

// EnsureSessionMetricTables sets up the tables and the view (best effort: without privilege or if the schema is managed by the DBA it writes to the log,
// ingestion does not stop - these tables are derived information, the event itself is in the event table in every case). The view is needed locally on every node
// (each node's worker writes to its own ClickHouse); for this reason it is called at control-plane and worker startup. At first installation the historical opens/
// closes are transferred once (since log_id is the identity, running again does not produce duplicate rows).
func EnsureSessionMetricTables(ctx context.Context, conn driver.Conn) bool {
	ok := true
	for _, stmt := range SessionMetricsDDL("", "") {
		if err := conn.Exec(ctx, stmt); err != nil {
			log.Printf("[schema] could not create the session/metric table (permission/schema): %v", err)
			ok = false
		}
	}
	if !ok {
		return false
	}
	backfillSessionEvents(ctx, conn)
	return true
}

func backfillSessionEvents(ctx context.Context, conn driver.Conn) {
	var done uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM activity_migrations WHERE name = ?", sessionEventsBackfillMarker).Scan(&done); err != nil {
		return // no activity_migrations (managed schema): the transfer is done in the DBA package
	}
	if done != 0 {
		return
	}
	q := "INSERT INTO " + SessionEventsTable + " (event_id, kind, source, log_source, server_ip, server_hostname, service_name, db_name, session_id," +
		" db_user, client_ip, client_hostname, source_program, os_user, event_time, session_start, session_end, duration_ms, succeeded)" + fmt.Sprintf(sessionEventsSelect, "")
	if err := conn.Exec(ctx, q); err != nil {
		log.Printf("[schema] could not migrate the historical session events (will retry at the next start): %v", err)
		return
	}
	if err := conn.Exec(ctx, "INSERT INTO activity_migrations VALUES (?, now64(3))", sessionEventsBackfillMarker); err != nil {
		log.Printf("[schema] could not write the session migration marker: %v", err)
	}
}

// HasStatementMetricsTable: does the statement metric table exist (the worker write is skipped if the table does not exist).
func HasStatementMetricsTable(ctx context.Context, conn driver.Conn) bool {
	var n uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?", StatementMetricsTable).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// sessionDDLOneLine: a helper for tests (checks that there is no unexpected statement in the DDL).
func sessionDDLOneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
