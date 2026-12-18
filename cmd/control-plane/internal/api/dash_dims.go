// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/chmut"
)

// Dimension summary (dash_dims_hourly): the hourly count of SQL executions, with the dimensions that are not in the dashboard summary (dash_facts_hourly): server (address, name,
// asset id), engine, program, client name. Question answering answers the questions filtered by server/engine/client name and grouped by server/program from here
// (2.0.64 lab: "the programs that run the most queries" read 24 M rows). SQL executions only: the row count is 14% more than the dashboard summary's (lab).
//
// Fed the same way as the dashboard summary: the incremental round (dashInsertCond) and day repair (dashRepairOneDay). For past days it has its own backfill
// (dimsBackfillRound): a day that does not match the summary is rebuilt from scratch. The source is the raw read's source for that day: on a hot day the table with FINAL, on an archive day
// the locked daily files (days dropped from the hot tier are filled too).
//
// Correctness: a day is used only if the dashboard summary is exact for that day (coldPrune.exact) AND the dimension summary's total for that day equals the dashboard summary's SQL total
// (coldPrune.dimsExact).

const dashDimsDDL = `CREATE TABLE IF NOT EXISTS dash_dims_hourly (
	hour DateTime, request_type LowCardinality(String), db_user LowCardinality(String), client_ip LowCardinality(String),
	client_hostname LowCardinality(String), db_name LowCardinality(String), server_ip LowCardinality(String), server_hostname LowCardinality(String),
	asset LowCardinality(String), engine LowCardinality(String), prog LowCardinality(String), verb LowCardinality(String), succeeded LowCardinality(String),
	events SimpleAggregateFunction(sum, UInt64), execs SimpleAggregateFunction(sum, UInt64)
) ENGINE = AggregatingMergeTree PARTITION BY toYYYYMM(hour)
ORDER BY (hour, request_type, db_user, client_ip, client_hostname, db_name, server_ip, server_hostname, asset, engine, prog, verb, succeeded)`

// dashDimsProgExpr: the "top program" dimension (the same as askGroupExprs["program"]).
const dashDimsProgExpr = "if(toString(source_program) != '', toString(source_program), toString(program))"

// dashDimsSQL: the INSERT that adds the hourly dimension summary of the SQL executions in source src that match the condition (cond).
func dashDimsSQL(src, cond string) string {
	return `INSERT INTO dash_dims_hourly
		SELECT toStartOfHour(sql_timestamp) AS hour, request_type, db_user, client_ip, client_hostname, db_name, server_ip, server_hostname,
		       ` + assetExpr + ` AS asset, ` + engineExpr + ` AS engine, ` + dashDimsProgExpr + ` AS prog, verb, succeeded,
		       count() AS events, sum(event_count) AS execs
		FROM ` + src + ` WHERE (` + cond + `) AND request_type IN ('DB_SQL','DB_ACCESS')
		GROUP BY hour, request_type, db_user, client_ip, client_hostname, db_name, server_ip, server_hostname, asset, engine, prog, verb, succeeded`
}

// askDimsGroupExprs: the expressions of the "top" dimensions in the dimension summary (the same values as askGroupExprs).
var askDimsGroupExprs = map[string]string{
	"user":      "if(toString(db_user) = '', '—', toString(db_user))",
	"database":  "toString(db_name)",
	"server":    "toString(asset)",
	"client":    "toString(client_ip)",
	"program":   "toString(prog)",
	"operation": "if(verb = '', toString(request_type), upper(verb))",
}

// askDimsCond: the filter's condition in the dimension summary; ok=false: not in the summary. The engine filter is computed from server_type on the raw table; in the summary it is the engine column.
func askDimsCond(f askFilter) (string, bool) {
	switch f.Key {
	case "user", "database", "client", "server", "status":
		return f.cond, true
	case "engine":
		if c, ok := strings.CutPrefix(f.cond, engineExpr); ok {
			return "engine" + c, true
		}
	}
	return "", false
}

// dimsBackfillRetry: the same day is not rebuilt again within this time (so that if the source does not match the summary it is not rebuilt from scratch every round).
const dimsBackfillRetry = 6 * time.Hour

// dimsBackfillBudget: the longest time allotted to dimension summary backfill in one round.
var dimsBackfillBudget = time.Minute

var dimsBackfillTried = map[string]time.Time{} // only under the summary round's lock

// dimsBackfillRound: rebuilds from scratch the days where the dimension summary does not match the dashboard summary (SQL total), starting with the newest. Under the summary round's lock.
func (gm *GuardiumManager) dimsBackfillRound(ctx context.Context, r *dashRound) {
	wm, _, err := gm.dashCheckpoint(ctx)
	if err != nil || wm == 0 {
		return
	}
	days, err := gm.dimsMismatchDays(ctx)
	if err != nil {
		log.Printf("[dash-rollup] could not read the dimension summary days: %v", err)
		return
	}
	started := time.Now()
	done := 0
	for _, d := range days {
		if time.Since(started) > dimsBackfillBudget || !r.canStart(ctx) || !r.held(ctx) {
			break
		}
		if t, ok := dimsBackfillTried[d]; ok && time.Since(t) < dimsBackfillRetry {
			continue
		}
		dimsBackfillTried[d] = time.Now()
		if err := gm.dimsRebuildDay(chmut.NoStack(ctx, "dash-rollup dimension backfill"), d, wm); err != nil {
			if errors.Is(err, chmut.ErrPending) {
				// An earlier DELETE of dash_dims_hourly has not finished: nothing is submitted (chmut logged the state change once); the day is tried again next round, not in 6 hours.
				delete(dimsBackfillTried, d)
				break
			}
			log.Printf("[dash-rollup] could not build the dimension summary of day %s: %v", d, err)
			continue
		}
		done++
	}
	if done > 0 {
		log.Printf("[dash-rollup] dimension summary: %d days built (%d days were missing, %s)", done, len(days), time.Since(started).Round(time.Millisecond))
	}
}

// dimsMismatchDays: the UTC days (YYYYMMDD) that have SQL executions in the dashboard summary and where the dimension summary's total does not match, newest first.
func (gm *GuardiumManager) dimsMismatchDays(ctx context.Context) ([]string, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT d FROM (
			SELECT toString(toYYYYMMDD(hour, 'UTC')) AS d, toUInt64(sum(events)) AS n FROM dash_facts_hourly WHERE request_type IN ('DB_SQL','DB_ACCESS') GROUP BY d) AS f
		LEFT JOIN (SELECT toString(toYYYYMMDD(hour, 'UTC')) AS d, toUInt64(sum(events)) AS n FROM dash_dims_hourly GROUP BY d) AS x USING d
		WHERE f.n != x.n ORDER BY d DESC SETTINGS join_use_nulls = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// dimsRebuildDay: deletes a UTC day's dimension summary and rebuilds it up to the cursor from the raw read's source for that day (FINAL on hot, the locked files in the archive).
func (gm *GuardiumManager) dimsRebuildDay(ctx context.Context, day string, wm int64) error {
	ds, err := time.Parse("20060102", day)
	if err != nil {
		return fmt.Errorf("geçersiz gün %q", day)
	}
	conn := gm.Repo.Conn
	var have uint64
	if err := conn.QueryRow(ctx, "SELECT count() FROM dash_dims_hourly WHERE toYYYYMMDD(hour, 'UTC') = "+day).Scan(&have); err != nil {
		return err
	}
	if have > 0 {
		if err := conn.Exec(ctx, "ALTER TABLE dash_dims_hourly DELETE WHERE toYYYYMMDD(hour, 'UTC') = "+day+" SETTINGS mutations_sync = 2"); err != nil {
			return fmt.Errorf("eski satırlar silinemedi: %w", err)
		}
	}
	set := map[string]bool{day: true}
	pctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: set, hotCond: dayRangesCond(set), hotDays: set})
	src := "(SELECT * FROM global_db_activity_logs FINAL WHERE " + dayRangesCond(set) + ") AS global_db_activity_logs"
	if gm.ColdSource != nil {
		if sub, ok := gm.ColdSource(pctx, ds, ds.Add(24*time.Hour)); ok {
			src = "(" + sub + ") AS global_db_activity_logs"
		}
	}
	cond := fmt.Sprintf("toYYYYMMDD(sql_timestamp, 'UTC') = %s AND toUnixTimestamp64Milli(received_at) <= %d", day, wm)
	return conn.Exec(ctx, dashDimsSQL(src, cond)+" SETTINGS do_not_merge_across_partitions_select_final = 1")
}

// dimsDayTotals: the UTC day totals of the dimension summary and of the dashboard summary (SQL executions) in the range [lo, hi).
func dimsDayTotals(ctx context.Context, gm *GuardiumManager, lo, hi time.Time) (dims, facts map[string]uint64, err error) {
	dims, facts = map[string]uint64{}, map[string]uint64{}
	conn := gm.Repo.Conn
	// The two reads are independent of each other: they run at the same time.
	err = parallelDo(2,
		func() error {
			return scanDayCounts(ctx, conn, `SELECT formatDateTime(hour, '%Y%m%d', 'UTC') AS d, sum(events) FROM dash_dims_hourly WHERE hour >= ? AND hour < ? GROUP BY d`, []any{lo, hi}, dims)
		},
		func() error {
			return scanDayCounts(ctx, conn, `SELECT formatDateTime(hour, '%Y%m%d', 'UTC') AS d, sum(events) FROM dash_facts_hourly WHERE hour >= ? AND hour < ? AND request_type IN ('DB_SQL','DB_ACCESS') GROUP BY d`, []any{lo, hi}, facts)
		})
	if err != nil {
		return nil, nil, err
	}
	return dims, facts, nil
}

// sortedDays: the set of days, sorted.
func sortedDays(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for d := range m {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}
