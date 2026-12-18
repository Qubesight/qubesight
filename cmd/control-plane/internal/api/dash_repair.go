// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/chmut"
)

// Repair of the summary tables after the live <-> archive merge.
//
// The dashboards read not the raw table but the summary tables (dash_*) fed ADDITIVELY by its received_at cursor, and the activity states (activity_*_v2) fed at insert time. A live row is
// summarised during the day; the SAME event that returns from the archive the next day is summarised a second time with a new received_at. The merge deletes the live row only from the raw table, while the summaries cannot undo the count
// (totals are additive; an element cannot be removed from a HyperLogLog state): the event would appear twice on the dashboards (violation/failed-login counts, object and error lists, asset/user totals).
//
// Repair: BEFORE the merge deletes a live row, that row's day (the sql_timestamp day, in ClickHouse's own time zone) is written to dash_repair_queue. The summary round (dashRefresh), the single writer of the summaries,
// deletes the summaries of the queued days and rebuilds them from the raw table up to the processed cursor bound (received_at <= cursor); the rows ahead of the cursor are added by the ordinary incremental round
// afterwards. So the order (whether the archive row was summarised before or after the merge, whether the live row was ever summarised) does not matter: the result is always the raw table's current state. The queue is persistent:
// even if the process is interrupted the marker stays, the repair continues in the next round. The marker is deleted only for those written BEFORE the repair STARTED (a new marker that arrives while the repair runs is kept).
//
// The queue's other writers (reason): a slice cut off (slice_retry, tuple_slice_retry), a slice left unfinished from the previous round (slice_interrupted,
// tuple_slice_interrupted: the in-flight slice record), a slice whose cursor could not be written (checkpoint_failed, tuple_checkpoint_failed), a round that lost the single-writer lock while
// a slice ran (lock_lost) and the regular audit that compares the summaries with the raw table (reconcile, dash_reconcile.go).

const dashRepairQueueDDL = `CREATE TABLE IF NOT EXISTS dash_repair_queue (day Date, marked DateTime64(3), reason LowCardinality(String)) ENGINE = MergeTree ORDER BY (day, marked)`

// dashRepairBudget: the longest time allotted to repair in one summary round. Days are divided across rounds; at least one day is repaired in each round.
const dashRepairBudget = 5 * time.Minute

// A day whose repair keeps failing (permission, timeout ...) must not be rebuilt and deleted from scratch every round (45 s): after a failure the wait starts at 5 min and doubles (at most 6 h).
// The state is in memory and is read and written only under the summary round's lock; it is reset when the process restarts.
type dashRepairRetry struct {
	fails int
	next  time.Time
}

var dashRepairBackoff = map[string]dashRepairRetry{}

func dashRepairBackoffFor(fails int) time.Duration {
	d := 5 * time.Minute
	for i := 1; i < fails && d < 6*time.Hour; i++ {
		d *= 2
	}
	if d > 6*time.Hour {
		d = 6 * time.Hour
	}
	return d
}

// markDashRepair writes the days of the rows matching the (where) condition to the repair queue. It must be called BEFORE the rows are deleted; if it returns an error the deletion must not be done.
func (gm *GuardiumManager) markDashRepair(ctx context.Context, reason, where string, args ...interface{}) error {
	if err := gm.Repo.Conn.Exec(ctx, dashRepairQueueDDL); err != nil {
		return err
	}
	return gm.Repo.Conn.Exec(ctx, "INSERT INTO dash_repair_queue SELECT DISTINCT toDate(sql_timestamp), now64(3), ? FROM global_db_activity_logs WHERE "+where,
		append([]interface{}{reason}, args...)...)
}

type dashRepairItem struct {
	Day    string // YYYY-MM-DD (ClickHouse's day)
	Marked int64  // the newest marker seen for this day (ms)
}

func (gm *GuardiumManager) dashRepairPending(ctx context.Context) ([]dashRepairItem, error) {
	rows, err := gm.Repo.Conn.Query(ctx, "SELECT toString(day), toUnixTimestamp64Milli(max(marked)) FROM dash_repair_queue GROUP BY day ORDER BY day")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dashRepairItem
	for rows.Next() {
		var it dashRepairItem
		if err := rows.Scan(&it.Day, &it.Marked); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// dashRepairCond selects an hour's (sql_timestamp hour) raw rows processed up to the cursor bound: for each event (log_id) ONLY the newest version counts,
// session rows included. The raw table is ReplacingMergeTree(received_at): reports and FINAL reads see the newest version; the summary must be exactly the same.
// (Previously for session rows the OLDEST version counted: the incremental round added a session with the version it first saw, and the new state of a row enriched later - user, client
// address, database filled in - never entered the summary; the 82 session openings of the restored day 2026-11-19 stayed without a user in the summary,
// and since the repair rebuilt the same old version they were "repaired" twice without changing.)
func dashRepairCond(hourStart int64, wm int64) string {
	return dashRepairCondRange(hourStart, hourStart+3600, wm)
}

// dashRepairCondRange: dashRepairCond's form for the [lo, hi) sql_timestamp range (unix seconds). All the versions of an event have the same sql_timestamp
// (the sort key is sql_timestamp, log_id), so splitting the hour into slices does not break picking the newest version per event; the summaries are hour-keyed and additive.
func dashRepairCondRange(lo, hi int64, wm int64) string {
	rng := fmt.Sprintf("sql_timestamp >= toDateTime(%d) AND sql_timestamp < toDateTime(%d)", lo, hi)
	return fmt.Sprintf(`%[1]s AND toUnixTimestamp64Milli(received_at) <= %[2]d
		AND (log_id, received_at) IN (
			SELECT log_id, max(received_at) FROM global_db_activity_logs
			WHERE %[1]s AND toUnixTimestamp64Milli(received_at) <= %[2]d GROUP BY log_id)`, rng, wm)
}

// dashRepairSplitRows: the most rows of an hour that are read in one INSERT ... SELECT during repair. A busier hour is split into adjacent minute slices (each slice at most this many rows,
// a single minute alone if it is busier than this): the hash table of the "newest version per log_id" subquery and the aggregations stay bounded by the slice size
// (lab 2026-09-07: 4.9 M rows in a single hour, 2.1 M in one 5 minutes; 3.2 GiB memory limit).
var dashRepairSplitRows uint64 = 1_500_000

// dashRepairSlices returns the repair conditions for the hours that have the day's rows (processed up to the cursor bound): a busy hour is split into minute slices.
func (gm *GuardiumManager) dashRepairSlices(ctx context.Context, dayExpr string, wm int64) ([]string, error) {
	type hourN struct {
		h int64
		n uint64
	}
	rows, err := gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT toUInt32(toStartOfHour(sql_timestamp)) AS h, count() FROM global_db_activity_logs
		WHERE toDate(sql_timestamp) = %s AND toUnixTimestamp64Milli(received_at) <= %d GROUP BY h ORDER BY h`, dayExpr, wm))
	if err != nil {
		return nil, err
	}
	var hours []hourN
	for rows.Next() {
		var h uint32
		var n uint64
		if err := rows.Scan(&h, &n); err != nil {
			rows.Close()
			return nil, err
		}
		hours = append(hours, hourN{int64(h), n})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	for _, hn := range hours {
		if hn.n <= dashRepairSplitRows {
			out = append(out, dashRepairCond(hn.h, wm))
			continue
		}
		mrows, err := gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT toUInt32(toStartOfMinute(sql_timestamp)) AS m, count() FROM global_db_activity_logs
			WHERE sql_timestamp >= toDateTime(%d) AND sql_timestamp < toDateTime(%d) AND toUnixTimestamp64Milli(received_at) <= %d GROUP BY m ORDER BY m`, hn.h, hn.h+3600, wm))
		if err != nil {
			return nil, err
		}
		start, acc := hn.h, uint64(0) // the slice's start and the row count in it
		for mrows.Next() {
			var m uint32
			var n uint64
			if err := mrows.Scan(&m, &n); err != nil {
				mrows.Close()
				return nil, err
			}
			if acc > 0 && acc+n > dashRepairSplitRows {
				out = append(out, dashRepairCondRange(start, int64(m), wm)) // [start, bu dakika)
				start, acc = int64(m), 0
			}
			acc += n
		}
		mrows.Close()
		if err := mrows.Err(); err != nil {
			return nil, err
		}
		out = append(out, dashRepairCondRange(start, hn.h+3600, wm))
	}
	return out, nil
}

// dashRepairTables: every table a day repair deletes from (and rebuilds): the summary tables, the activity bucket, the activity states and the marker queue.
var dashRepairTables = []string{"dash_facts_hourly", "dash_dims_hourly", "dash_objects_daily", "dash_errors_daily", "dash_slow", "dash_sec_hits", "dash_object_access",
	"dash_asset_hourly", "dash_tuple_hourly", "activity_event_states_v2", "activity_dim_states_v2", "dash_repair_queue"}

// dashRepairQueued repairs the summaries of the queued days. It is called from inside dashRefresh (locks held) and BEFORE the incremental round: wm is the main cursor at the start of this round.
// Before each day the single-writer lock is checked (round); if the lock was lost it returns errDashLockLost and the markers stay (whoever holds the lock does the repair).
func (gm *GuardiumManager) dashRepairQueued(ctx context.Context, round *dashRound, wm int64) error {
	items, err := gm.dashRepairPending(ctx)
	if err != nil || len(items) == 0 {
		return err
	}
	// An earlier DELETE of these tables that has not finished (a table whose replication is stuck cannot run its mutations) must not be followed by a new one: the old
	// code waited for each on the server for ever and one more piled up every round (lab, December 14). The whole round is skipped before anything is deleted: a day whose
	// summaries were deleted but not yet rebuilt would show empty on the dashboards. The markers stay; the repair resumes by itself when the earlier mutation ends.
	if err := chmut.Skip(ctx, gm.Repo.Conn, "dash-rollup repair", "", dashRepairTables, "DELETE"); err != nil {
		return nil
	}
	ctx = chmut.NoStack(ctx, "dash-rollup repair")
	wmT, err := gm.tupleWatermark(ctx)
	if err != nil {
		return fmt.Errorf("aktivite demeti imleci: %w", err)
	}
	deadline := time.Now().Add(dashRepairBudget)
	var firstErr error
	repaired := 0
	for _, it := range items {
		if repaired > 0 && time.Now().After(deadline) || ctx.Err() != nil || dashStopRequested(ctx) {
			break // the remaining days in the next round
		}
		if !round.held(ctx) {
			return errDashLockLost
		}
		if r, ok := dashRepairBackoff[it.Day]; ok && time.Now().Before(r.next) {
			continue // this day failed recently; it is skipped until the wait expires
		}
		started := time.Now()
		err := gm.dashRepairOneDay(ctx, it.Day, wm, wmT)
		if chmem.IsMemoryErr(err) && chmem.LevelOf(ctx) < chmem.MaxLevel {
			// Repair is repeatable (the day is deleted and rebuilt from scratch): at the memory limit it is rebuilt immediately with the lowest memory tier.
			log.Printf("[dash-rollup] the repair of day %s hit the ClickHouse memory limit; rebuilding with the lowest memory tier", it.Day)
			err = gm.dashRepairOneDay(chmem.WithLevel(ctx, chmem.MaxLevel), it.Day, wm, wmT)
		}
		if err == nil {
			err = gm.Repo.Conn.Exec(ctx, fmt.Sprintf("ALTER TABLE dash_repair_queue DELETE WHERE day = toDate('%s') AND toUnixTimestamp64Milli(marked) <= %d SETTINGS mutations_sync = 1", it.Day, it.Marked))
			if err != nil {
				err = fmt.Errorf("işaret silinemedi: %w", err)
			}
		}
		if errors.Is(err, chmut.ErrPending) {
			// A mutation of these tables is unfinished (or this round's wait ran out): not a failure of the day, so the backoff does not grow; the markers stay and the
			// next round's pre-check (above) skips until it ends. chmut logs the state change once.
			log.Printf("[dash-rollup] the repair of day %s is paused: %v", it.Day, err)
			break
		}
		if err != nil {
			r := dashRepairBackoff[it.Day]
			r.fails++
			r.next = time.Now().Add(dashRepairBackoffFor(r.fails))
			dashRepairBackoff[it.Day] = r
			if firstErr == nil {
				firstErr = fmt.Errorf("gün %s (deneme %d, sonraki deneme %s): %w", it.Day, r.fails, r.next.Format("15:04:05"), err)
			}
			continue
		}
		delete(dashRepairBackoff, it.Day)
		repaired++
		log.Printf("[dash-rollup] the summaries of day %s were rebuilt from the raw table (%s)", it.Day, time.Since(started).Round(time.Millisecond))
	}
	if repaired > 0 {
		dashCacheClear()
		gm.Repo.InvalidateDashCache()
	}
	return firstErr
}

// dashRepairOneDay deletes a day's summaries and rebuilds them from the raw table: the main summaries up to the main cursor, the activity bucket up to its own cursor; the activity states (activity_*_v2) entirely.
// The operation is repeatable: if interrupted it is deleted and rebuilt from the start. The main summaries are deleted even when the cursor is still 0 (the first slice was cut off): no row
// has been counted for that day by the cursor, and what the half slice wrote must not remain.
func (gm *GuardiumManager) dashRepairOneDay(ctx context.Context, day string, wm, wmT int64) error {
	conn := gm.Repo.Conn
	if _, err := time.Parse("2006-01-02", day); err != nil {
		return fmt.Errorf("geçersiz gün %q", day)
	}
	dayExpr := "toDate('" + day + "')"
	if src, ok := gm.dashColdDaySource(ctx, day); ok {
		return gm.dashRepairColdDay(ctx, day, src)
	}
	for _, prefix := range []string{
		"ALTER TABLE dash_facts_hourly DELETE WHERE toDate(hour) = ",
		"ALTER TABLE dash_dims_hourly DELETE WHERE toDate(hour) = ",
		"ALTER TABLE dash_objects_daily DELETE WHERE day = ",
		"ALTER TABLE dash_errors_daily DELETE WHERE day = ",
		"ALTER TABLE dash_slow DELETE WHERE day = ",
		"ALTER TABLE dash_sec_hits DELETE WHERE toDate(ts) = ",
		"ALTER TABLE dash_object_access DELETE WHERE day = ",
		"ALTER TABLE dash_asset_hourly DELETE WHERE toDate(hour) = ",
	} {
		if err := conn.Exec(ctx, prefix+dayExpr+" SETTINGS mutations_sync = 2"); err != nil {
			return fmt.Errorf("özet silinemedi: %w", err)
		}
	}
	slices, err := gm.dashRepairSlices(ctx, dayExpr, wm)
	if err != nil {
		return err
	}
	for i, cond := range slices {
		if _, err := gm.dashInsertCond(ctx, cond); err != nil {
			return fmt.Errorf("dilim %d/%d: %w", i+1, len(slices), err)
		}
	}
	if wmT > 0 {
		if err := conn.Exec(ctx, "ALTER TABLE dash_tuple_hourly DELETE WHERE toDate(hour) = "+dayExpr+" SETTINGS mutations_sync = 2"); err != nil {
			return fmt.Errorf("aktivite demeti silinemedi: %w", err)
		}
		slices, err := gm.dashRepairSlices(ctx, dayExpr, wmT)
		if err != nil {
			return err
		}
		for i, cond := range slices {
			if err := conn.Exec(ctx, tupleRollupSQL(cond)); err != nil {
				return fmt.Errorf("aktivite demeti dilim %d/%d: %w", i+1, len(slices), err)
			}
		}
	}
	if err := gm.Repo.RebuildActivityDay(ctx, day); err != nil {
		return fmt.Errorf("aktivite durumları: %w", err)
	}
	return nil
}

// dashColdDaySource: if the day is behind the hot tier (the locked archive is open, the day is before the cut) the raw read's source for that day: only the locked
// files. The raw rows of such a day are not in ClickHouse; a summary rebuilt from its rows in the hot table (old rows restored later)
// would drop all the rows in the archive from the summary (reports read that day only from the archive).
func (gm *GuardiumManager) dashColdDaySource(ctx context.Context, day string) (string, bool) {
	ds, ok := gm.dashColdDay(ctx, day)
	if !ok || gm.ColdSource == nil {
		return "", false
	}
	key := ds.Format("20060102")
	set := map[string]bool{key: true}
	pctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: set, hotCond: "0", hotDays: map[string]bool{}})
	sub, ok := gm.ColdSource(pctx, ds.UTC(), ds.Add(24*time.Hour).UTC())
	if !ok {
		return "", false
	}
	_, cold, ok := strings.Cut(sub, coldHotSep)
	if !ok {
		return "", false
	}
	return "(" + cold + ") AS global_db_activity_logs", true
}

// dashColdDay: the day (YYYY-MM-DD, ClickHouse time zone) ends before the cut; the locked archive is open. Returns the day's start.
func (gm *GuardiumManager) dashColdDay(ctx context.Context, day string) (time.Time, bool) {
	if gm.HotCutoff == nil {
		return time.Time{}, false
	}
	cutoff, ok := gm.HotCutoff(ctx)
	if !ok {
		return time.Time{}, false
	}
	ds, err := time.ParseInLocation("2006-01-02", day, cutoff.Location())
	if err != nil || ds.Add(24*time.Hour).After(cutoff) {
		return time.Time{}, false // the day does not end before the cut: hot (or the cut day)
	}
	return ds, true
}

// dashRepairColdDay: deletes an archive day's summaries and rebuilds them from the locked files (the raw read's source for that day). The activity bucket
// (with retention) and the activity states are not rebuilt on these days.
func (gm *GuardiumManager) dashRepairColdDay(ctx context.Context, day, src string) error {
	conn := gm.Repo.Conn
	dayExpr := "toDate('" + day + "')"
	for _, prefix := range []string{
		"ALTER TABLE dash_facts_hourly DELETE WHERE toDate(hour) = ",
		"ALTER TABLE dash_dims_hourly DELETE WHERE toDate(hour) = ",
		"ALTER TABLE dash_objects_daily DELETE WHERE day = ",
		"ALTER TABLE dash_errors_daily DELETE WHERE day = ",
		"ALTER TABLE dash_slow DELETE WHERE day = ",
		"ALTER TABLE dash_sec_hits DELETE WHERE toDate(ts) = ",
		"ALTER TABLE dash_object_access DELETE WHERE day = ",
		"ALTER TABLE dash_asset_hourly DELETE WHERE toDate(hour) = ",
	} {
		if err := conn.Exec(ctx, prefix+dayExpr+" SETTINGS mutations_sync = 2"); err != nil {
			return fmt.Errorf("özet silinemedi: %w", err)
		}
	}
	// Each event is counted with its newest version (like dashRepairCond, at day level): session rows included.
	cond := fmt.Sprintf(`toDate(sql_timestamp) = %[1]s AND (log_id, received_at) IN (SELECT log_id, max(received_at)
		FROM global_db_activity_logs WHERE toDate(sql_timestamp) = %[1]s GROUP BY log_id)`, dayExpr)
	if _, err := gm.dashInsertFrom(ctx, src, cond); err != nil {
		return fmt.Errorf("arşivden: %w", err)
	}
	return nil
}
