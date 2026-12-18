// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmem"
)

// V2 unions event identities, rather than summing insert counts. Arrival time is
// deliberately absent from the grouping key: replay in another hour is the same
// event. These HyperLogLog-based states (uniqCombined64, ~0.2% error) use near-constant space;
// they avoid reading SQL payloads and stay replay-safe (a set union, not a sum).
const activityMainSelect = `
 SELECT formatDateTime(toStartOfFiveMinute(sql_timestamp), '%%Y-%%m-%%d %%H:%%i:%%S') AS ts5_sql,
 source, log_source,
 uniqCombined64State(log_id) AS cnt,
 uniqCombined64IfState(log_id, request_type = 'DB_SQL' OR sql_query != '') AS sqls,
 uniqCombined64IfState(log_id, request_type = 'SESSION_CONNECT' OR (sql_query = '' AND session_id != '')) AS sessions,
 uniqCombined64IfState(log_id, succeeded IN ('0','FALSE','false')) AS errors
 FROM global_db_activity_logs %s
 GROUP BY ts5_sql, source, log_source`

const activityDimSelect = `
 SELECT formatDateTime(toStartOfHour(sql_timestamp), '%%Y-%%m-%%d %%H:%%i:%%S') AS hour_sql,
 dim, val, uniqCombined64State(log_id) AS cnt
 FROM global_db_activity_logs
 ARRAY JOIN ['user','db','client'] AS dim, [db_user, db_name, client_ip] AS val
 WHERE val != '' AND NOT (dim = 'user' AND val = 'unknown') %s
 GROUP BY hour_sql, dim, val`

func activitySelectForDatabase(template, database, filter string) string {
	query := fmt.Sprintf(template, filter)
	if database != "" {
		query = strings.Replace(query, " FROM global_db_activity_logs", " FROM "+database+".global_db_activity_logs", 1)
	}
	lines := strings.Split(query, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.Join(lines, "\n")
}

// ActivityAggregateDDL is the admin-owned schema portion required by both
// production processes. The setup executor runs it before handing the database
// to the least-privilege runtime account.
func ActivityAggregateDDL(database, clusterName string) []string {
	prefix := ""
	if database != "" {
		prefix = database + "."
	}
	clusterClause := ""
	if clusterName != "" {
		clusterClause = " ON CLUSTER " + clusterName
	}
	events := prefix + "activity_event_states_v2"
	dimensions := prefix + "activity_dim_states_v2"
	return []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s%s (
 ts5_sql String, source LowCardinality(String), log_source LowCardinality(String),
 cnt AggregateFunction(uniqCombined64, UUID),
 sqls AggregateFunction(uniqCombined64If, UUID, UInt8),
 sessions AggregateFunction(uniqCombined64If, UUID, UInt8),
 errors AggregateFunction(uniqCombined64If, UUID, UInt8)
 ) ENGINE = AggregatingMergeTree PARTITION BY substring(ts5_sql,1,7)
 ORDER BY (ts5_sql,source,log_source)`, events, clusterClause),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s%s (
 hour_sql String, dim LowCardinality(String), val String,
 cnt AggregateFunction(uniqCombined64, UUID)
 ) ENGINE = AggregatingMergeTree PARTITION BY substring(hour_sql,1,7)
 ORDER BY (hour_sql,dim,val)`, dimensions, clusterClause),
		"CREATE MATERIALIZED VIEW IF NOT EXISTS " + prefix + "mv_activity_events_v2" + clusterClause + " TO " + events + " AS" + activitySelectForDatabase(activityMainSelect, database, ""),
		"CREATE MATERIALIZED VIEW IF NOT EXISTS " + prefix + "mv_activity_dims_v2" + clusterClause + " TO " + dimensions + " AS" + activitySelectForDatabase(activityDimSelect, database, ""),
		fmt.Sprintf(`CREATE VIEW IF NOT EXISTS %sactivity_stats_v2%s AS
 SELECT ts5_sql AS ts5, ts5_sql, substring(ts5_sql,1,13) || ':00:00' AS hour_sql, source, log_source,
 uniqCombined64Merge(cnt) AS cnt, uniqCombined64IfMerge(sqls) AS sqls,
 uniqCombined64IfMerge(sessions) AS sessions, uniqCombined64IfMerge(errors) AS errors
 FROM %s GROUP BY ts5_sql,source,log_source`, prefix, clusterClause, events),
		fmt.Sprintf(`CREATE VIEW IF NOT EXISTS %sactivity_stats_dim_v2%s AS
 SELECT hour_sql AS hour, hour_sql, dim, val, uniqCombined64Merge(cnt) AS cnt
 FROM %s GROUP BY hour_sql,dim,val`, prefix, clusterClause, dimensions),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %sactivity_migrations%s (
 name String, completed_at DateTime64(3)
 ) ENGINE = ReplacingMergeTree(completed_at) ORDER BY name`, prefix, clusterClause),
	}
}

// EnsureAggregateTables is an additive migration. Install live views FIRST;
// overlapping backfill/live records are safe because states are set unions.
// Interrupted backfills can run again without double counting. Old V1 tables
// remain available for rollback and are never renamed or truncated here.
func (r *ClickHouseRepo) EnsureAggregateTables(ctx context.Context) error {
	if err := r.migrateAggregateStatesToCombined(ctx); err != nil {
		return err
	}
	stmts := ActivityAggregateDDL("", "")
	for _, stmt := range stmts {
		if err := r.Conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("activity v2 schema: %w", err)
		}
	}
	r.migrateActivityErrorsExpr(ctx)
	var complete uint64
	if err := r.Conn.QueryRow(ctx, "SELECT count() FROM activity_migrations WHERE name = 'v2_backfill'").Scan(&complete); err != nil {
		return err
	}
	if complete != 0 {
		return nil
	}
	// Month checkpoints bound retry work and let operators resume large upgrades.
	rows, err := r.Conn.Query(ctx, "SELECT DISTINCT toYYYYMM(sql_timestamp) AS month FROM global_db_activity_logs ORDER BY month")
	if err != nil {
		return err
	}
	var months []uint32
	for rows.Next() {
		var month uint32
		if err := rows.Scan(&month); err != nil {
			rows.Close()
			return err
		}
		months = append(months, month)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, month := range months {
		name := fmt.Sprintf("v2_month_%d", month)
		var done uint64
		if err := r.Conn.QueryRow(ctx, "SELECT count() FROM activity_migrations WHERE name = ?", name).Scan(&done); err != nil {
			return err
		}
		if done != 0 {
			continue
		}
		if err := r.backfillActivityMonth(ctx, month); err != nil {
			return err
		}
		if err := r.Conn.Exec(ctx, "INSERT INTO activity_migrations VALUES (?,now64(3))", name); err != nil {
			return err
		}
	}
	if err := r.Conn.Exec(ctx, "INSERT INTO activity_migrations VALUES ('v2_backfill',now64(3))"); err != nil {
		return err
	}
	r.InvalidateDashCache()
	return nil
}

// VerifyActivityAggregateTables fails closed when setup-managed production
// schema is incomplete, without granting DDL privileges to the runtime user.
func (r *ClickHouseRepo) VerifyActivityAggregateTables(ctx context.Context) error {
	for _, table := range []string{"activity_event_states_v2", "activity_dim_states_v2", "activity_stats_v2", "activity_stats_dim_v2", "activity_migrations"} {
		if err := r.Conn.Exec(ctx, "SELECT 1 FROM "+table+" LIMIT 0"); err != nil {
			return fmt.Errorf("setup-managed activity schema is incomplete at %s: %w", table, err)
		}
	}
	return nil
}

// migrateAggregateStatesToCombined moves the old uniqExact states (they store the whole log_id set;
// ~490 MiB for 6.4M rows) to uniqCombined64 (HyperLogLog, ~2.7 MiB). The states are
// derived data: the views and tables are dropped and rebuilt, then
// EnsureAggregateTables backfills from the main table (the v2_backfill marker is deleted).
func (r *ClickHouseRepo) migrateAggregateStatesToCombined(ctx context.Context) error {
	var colType string
	err := r.Conn.QueryRow(ctx,
		"SELECT type FROM system.columns WHERE database = currentDatabase() AND table = 'activity_event_states_v2' AND name = 'cnt'").Scan(&colType)
	if err != nil || !strings.Contains(colType, "uniqExact") {
		return nil // no table (new installation) or already moved
	}
	for _, stmt := range []string{
		"DROP VIEW IF EXISTS mv_activity_events_v2",
		"DROP VIEW IF EXISTS mv_activity_dims_v2",
		"DROP VIEW IF EXISTS activity_stats_v2",
		"DROP VIEW IF EXISTS activity_stats_dim_v2",
		"DROP TABLE IF EXISTS activity_event_states_v2 SYNC",
		"DROP TABLE IF EXISTS activity_dim_states_v2 SYNC",
		"TRUNCATE TABLE IF EXISTS activity_migrations",
	} {
		if err := r.Conn.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("aggregate state migration (%s): %w", stmt, err)
		}
	}
	return nil
}

// backfillActivityMonth builds the activity states of a month. The states are log_id sets (no double counting): if the memory limit is hit the month is built
// day by day; each day is also retried with less memory on a memory error (chmem).
func (r *ClickHouseRepo) backfillActivityMonth(ctx context.Context, month uint32) error {
	ctx = chmem.Idempotent(ctx)
	insert := func(filter string) error {
		if err := r.Conn.Exec(ctx, "INSERT INTO activity_event_states_v2 "+fmt.Sprintf(activityMainSelect, "WHERE "+filter)); err != nil {
			return err
		}
		return r.Conn.Exec(ctx, "INSERT INTO activity_dim_states_v2 "+fmt.Sprintf(activityDimSelect, "AND "+filter))
	}
	err := insert(fmt.Sprintf("toYYYYMM(sql_timestamp) = %d", month))
	if !chmem.IsMemoryErr(err) {
		return err
	}
	log.Printf("[activity] could not build %d months in one go (ClickHouse memory limit); building day by day", month)
	first := time.Date(int(month/100), time.Month(month%100), 1, 0, 0, 0, 0, time.UTC)
	for d := first; d.Month() == first.Month(); d = d.AddDate(0, 0, 1) {
		if err := insert(fmt.Sprintf("toDate(sql_timestamp) = toDate('%s')", d.Format("2006-01-02"))); err != nil {
			return err
		}
	}
	return nil
}

// migrateActivityErrorsExpr (2.0.101): the mv_activity_events_v2 view of old installations counted errors only with succeeded = '0'; the 'FALSE' in the Guardium
// rule (return from archive, RDS, Azure, Event Hub...) was never counted, and the worker now converts all paths to TRUE/FALSE. The view's
// query is changed in place (ALTER ... MODIFY QUERY; since the view is not dropped and rebuilt no insert is missed in between). If the view does not exist,
// is stopped (restore DETACH) or there is no privilege, it is only written to the log and startup continues; it is retried at the next startup. Past states
// do not change: the day repair (RebuildActivityDay) rebuilds that day with the new expression.
func (r *ClickHouseRepo) migrateActivityErrorsExpr(ctx context.Context) {
	var old uint64
	if err := r.Conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = 'mv_activity_events_v2' AND position(create_table_query, 'succeeded = \\'0\\'') > 0").Scan(&old); err != nil || old == 0 {
		return
	}
	// In a view with a TO table 24.3 accepts it without the setting; older versions ask for the experimental setting. The setting is put on the context, not on the query text (a SETTINGS
	// clause would enter the view's persistent definition).
	stmt := "ALTER TABLE mv_activity_events_v2 MODIFY QUERY" + activitySelectForDatabase(activityMainSelect, "", "")
	err := r.Conn.Exec(ctx, stmt)
	if err != nil {
		err = r.Conn.Exec(chmem.WithSettings(ctx, clickhouse.Settings{"allow_experimental_alter_materialized_view_structure": 1}), stmt)
	}
	if err != nil {
		log.Printf("[activity] could not update the error counter expression (will retry at the next start): %v", err)
		return
	}
	log.Printf("[activity] mv_activity_events_v2: the error counter now counts succeeded IN ('0','FALSE','false')")
}
