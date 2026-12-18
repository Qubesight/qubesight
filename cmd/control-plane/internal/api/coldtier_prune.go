// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"hash/fnv"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Archive day pruning. When a report range extends into the locked archive SourceSQL reads all the daily Parquet files of the range: in a 17-month
// range a report with a user + SQL filter hit the 50 s query limit (2.0.35 lab: ROOT + DROP TABLE). The dashboard summary
// (dash_facts_hourly) keeps the whole history as hour x user x client x database x request type x operation class x success x source:
// the days where a match could exist for the report's filters that fall on these columns are found from there and only those days' files are read.
//
// Correctness rules (the set of days read is always a superset of what is needed):
//   - A day can be pruned only if the summary's total for that day is EQUAL to the row count in the archive (cold_days.rows). If not equal (the summary is missing or
//     duplicated) or if it is absent from the summary the day is always read. Lab: 487 of 490 days were equal.
//   - Unmerged block files are always read (coldDayFiles).
//   - Only filters that have an exact counterpart in the summary are used; derived filters or ones not in the summary, such as verb, object, SQL text, do not take part in pruning
//     (only more days are read). The operation class is filled in the summary only on SQL rows: hours with no SQL remain candidates.
//     The summary writes some EXCEPTION rows with the derived LOGIN_FAILED type: the request-type filter is also tested as EXCEPTION on these rows.

type coldDaysKey struct{}

// coldPrune: the pruning of a request. If coldDays is not nil only the files of these days are read from the archive; if hotCond is not empty the hot tier is read
// only from these time ranges (the sort key starts with sql_timestamp: the parts of other days are not touched).
type coldPrune struct {
	coldDays map[string]bool
	hotCond  string
	// hotDays: the day set of hotCond (the hot days to read).
	hotDays map[string]bool
	// rawDays: all the days that may have rows in a raw read (recorded archive days, unmerged block days, hot days); blockDays are those of them
	// that have unmerged block files (the files of these days are always read, there is no per-day row count).
	rawDays, blockDays map[string]bool
	// exact: the days for which the summary gives exactly the same count as a raw read: the summary total equals the archive's row count (cold_days) or
	// the hot tier's FINAL count, the day is in a single tier and there is no unmerged block file. Question-answering reads these days' totals from the summary.
	exact map[string]bool
	// dimsExact: of the exact days, those where the dimension summary's (dash_dims_hourly) total equals the dashboard summary's SQL total (dash_dims.go).
	dimsExact map[string]bool
	// dayTotals: the hourly facts' event total of every day of the window (all SQL events of the day, not only the matching ones): an upper bound of
	// the rows a read of that day touches. The question's newest-events list sizes its day windows with it (askEventWindowEnd). Nil: unknown.
	dayTotals map[string]uint64
}

// coldDaysFrom is the pruned archive days in the context (nil: no pruning).
func coldDaysFrom(ctx context.Context) map[string]bool {
	if p, _ := ctx.Value(coldDaysKey{}).(*coldPrune); p != nil {
		return p.coldDays
	}
	return nil
}

// hotPruneFrom is the time range condition for the hot tier ("": no pruning).
func hotPruneFrom(ctx context.Context) string {
	if p, _ := ctx.Value(coldDaysKey{}).(*coldPrune); p != nil {
		return p.hotCond
	}
	return ""
}

// factsPred: the counterpart of the report filter on the dashboard summary (report column expression -> summary expression). nil: does not take part in pruning.
func factsPred(cleanK, resolvedCol, op, operand string, members []string) (string, []any, bool) {
	var col string
	switch {
	case cleanK == "dbusername" || cleanK == "dbuser" || cleanK == "dbuserlike" || cleanK == "user":
		col = "toString(db_user)"
	case cleanK == "clientip" || cleanK == "clientiplike":
		col = "toString(client_ip)"
	case cleanK == "databasename" || cleanK == "dbname":
		col = "toString(db_name)"
	case cleanK == "commandclass":
		var c []string
		var a []interface{}
		appendColumnPredicate(&c, &a, "toString(cls)", op, operand, members)
		if len(c) != 1 {
			return "", nil, false
		}
		return "(" + c[0] + " OR request_type NOT IN ('DB_SQL','DB_ACCESS'))", a, true
	case resolvedCol == "request_type":
		var c []string
		var a []interface{}
		appendColumnPredicate(&c, &a, "toString(request_type)", op, operand, members)
		appendColumnPredicate(&c, &a, "if(request_type = 'LOGIN_FAILED', 'EXCEPTION', toString(request_type))", op, operand, members)
		if len(c) != 2 {
			return "", nil, false
		}
		return "(" + c[0] + " OR " + c[1] + ")", a, true
	case resolvedCol == "succeeded":
		col = "toString(succeeded)"
	default:
		return "", nil, false
	}
	var c []string
	var a []interface{}
	appendColumnPredicate(&c, &a, col, op, operand, members)
	if len(c) != 1 {
		return "", nil, false
	}
	return c[0], a, true
}

// withColdPrune puts the pruned day set in the context (called BEFORE withColdRange; SourceSQL reads the set).
func (gm *GuardiumManager) withColdPrune(ctx context.Context, fromStr, toStr string, conds []string, args []any) context.Context {
	// It works without a filter too: days are not eliminated but the days where the summary matches exactly (exact) go to the report's full count (factsHybridCount).
	if gm.ColdPrune == nil {
		return ctx
	}
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil {
		return ctx
	}
	p, ok := gm.ColdPrune(ctx, from, to, conds, args)
	if !ok {
		return ctx
	}
	return context.WithValue(ctx, coldDaysKey{}, p)
}

// PruneDays: the archive days to read and the hot tier ranges in the range [from, to]. ok=false: pruning could not be done (everything is read).
// The same equality rule in the hot tier: a day is pruned only if the summary's total equals the row count in the raw table. Rows the summary has not yet processed
// (raw more), a half-finished slice (summary missing) or a duplicate slice (summary more) break the equality; that day is read.
func (s *ColdTierService) PruneDays(ctx context.Context, from, to time.Time, conds []string, args []any) (*coldPrune, bool) {
	if !s.chReady() || !to.After(from) {
		return nil, false
	}
	var cutoff time.Time // zero: no archive, all hot
	coldOn := false
	if cfg, _, err := s.Config(ctx); err == nil && cfg.Enabled() {
		c, ok := s.hotCutoff(ctx)
		if !ok {
			return nil, false
		}
		cutoff, coldOn = c, from.Before(c)
	}
	conn := s.a.GM.Repo.Conn
	ctx2, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	dayExpr := `formatDateTime(hour, '%Y%m%d', 'UTC')`
	lo, hi := from.Add(-24*time.Hour), to.Add(24*time.Hour)
	// Four independent ClickHouse reads run at the same time (2.0.139: 4 consecutive round trips ~32 ms): the day totals, the matching days,
	// the hot tier's day counts and the dimension summary totals. None takes another's output as input; the results are combined in the same order.
	totals := map[string]uint64{}
	match := map[string]bool{}
	mcond := ""
	if len(conds) > 0 {
		mcond = " AND (" + strings.Join(conds, ") AND (") + ")"
	}
	hotFrom := from
	if hotFrom.Before(cutoff) {
		hotFrom = cutoff
	}
	hotRead := to.After(hotFrom)
	var hotRaw map[string]uint64
	var dims, facts map[string]uint64
	var dimsErr error
	if err := parallelDo(4,
		func() error {
			return scanDayCounts(ctx2, conn, `SELECT `+dayExpr+` AS d, sum(events) FROM dash_facts_hourly WHERE hour >= ? AND hour < ? GROUP BY d`, []any{lo, hi}, totals)
		},
		func() error {
			mrows, err := conn.Query(ctx2, `SELECT DISTINCT `+dayExpr+` AS d FROM dash_facts_hourly WHERE hour >= ? AND hour < ?`+mcond,
				append([]any{lo, hi}, args...)...)
			if err != nil {
				return err
			}
			defer mrows.Close()
			for mrows.Next() {
				var d string
				if err := mrows.Scan(&d); err != nil {
					return err
				}
				match[d] = true
			}
			return mrows.Err()
		},
		func() error {
			if !hotRead {
				return nil
			}
			dStart := time.Date(hotFrom.UTC().Year(), hotFrom.UTC().Month(), hotFrom.UTC().Day(), 0, 0, 0, 0, time.UTC)
			dEnd := time.Date(to.UTC().Year(), to.UTC().Month(), to.UTC().Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
			var err error
			hotRaw, err = hotDayCountsSnap(ctx2, conn, dStart, dEnd, s.hotSigsFromSnapshot(dStart, dEnd))
			return err
		},
		func() error { // a dimension summary error is not fatal (it was ignored before too)
			dims, facts, dimsErr = dimsDayTotals(ctx2, s.a.GM, lo, hi)
			return nil
		},
	); err != nil {
		return nil, false
	}
	out := &coldPrune{rawDays: map[string]bool{}, blockDays: map[string]bool{}, exact: map[string]bool{}, dayTotals: totals}
	// sides: the number of tiers in which the day appears in a raw read; equal: in that tier the summary total equals the raw count.
	sides, equal := map[string]int{}, map[string]bool{}
	note := func(raw map[string]uint64) {
		for d, n := range raw {
			out.rawDays[d] = true
			sides[d]++
			if t, ok := totals[d]; ok && t == n {
				equal[d] = true
			}
		}
	}
	var coldN, coldAll, coldUnsure int
	if coldOn {
		coldTo := to
		if coldTo.After(cutoff) {
			coldTo = cutoff
		}
		rows, err := s.db().QueryContext(ctx, `SELECT day, sum(rows) FROM cold_days WHERE day >= $1 AND day <= $2 GROUP BY day`,
			from.Add(-24*time.Hour).UTC().Format("20060102"), coldTo.Add(24*time.Hour).UTC().Format("20060102"))
		if err != nil {
			return nil, false
		}
		archived := map[string]uint64{}
		for rows.Next() {
			var d string
			var n int64
			if err := rows.Scan(&d, &n); err != nil {
				rows.Close()
				return nil, false
			}
			archived[strings.TrimSpace(d)] = uint64(n)
		}
		rows.Close()
		if rows.Err() != nil {
			return nil, false
		}
		// Days with repeated versions: with a current verification record the facts are compared with the distinct key count (coldtier_dayverify.go); without
		// one the day stays unproven as before and is queued for verification. Both the prune decision and exactness use the same number (effective: the
		// verified distinct keys, else the raw archive rows).
		verified, todo := s.verifiedKeyCounts(ctx, archived, totals)
		effective := archived
		if len(verified) > 0 {
			effective = make(map[string]uint64, len(archived))
			for d, n := range archived {
				effective[d] = n
			}
			for d, n := range verified {
				effective[d] = n
			}
		}
		out.coldDays, coldUnsure = pruneDecision(effective, totals, match)
		s.queueDayVerification(todo)
		coldN, coldAll = len(out.coldDays), len(archived)
		// Exactness compares the facts with the DEDUPLICATED truth of the day: the distinct-key count recorded by the day verification (cold_day_verification:
		// signature still current, file rows unchanged, every version of a key has the same dimensions) when the archive holds repeated versions of a key
		// (a Guardium restore that ran twice and was exported before the replacing merge). A day without a valid record keeps the raw archive row count, so
		// it stays "not exact" and is read raw, exactly as before. The facts hold one row per key (reconcile/repair), the report and the answer read the
		// archive deduplicated by (sql_timestamp, log_id): facts == distinct keys is the same equality that the single-version days always had.
		note(effective)
		brows, err := s.db().QueryContext(ctx, `SELECT DISTINCT d FROM (SELECT unnest(days) AS d, merged_days FROM cold_blocks
			WHERE rows > 0 AND purged_at IS NULL AND NOT (merged_days @> days)) x WHERE NOT (d = ANY(merged_days)) AND d >= $1 AND d <= $2`,
			from.Add(-24*time.Hour).UTC().Format("20060102"), coldTo.Add(24*time.Hour).UTC().Format("20060102"))
		if err != nil {
			return nil, false
		}
		for brows.Next() {
			var d string
			if err := brows.Scan(&d); err != nil {
				brows.Close()
				return nil, false
			}
			d = strings.TrimSpace(d)
			out.blockDays[d], out.rawDays[d] = true, true
		}
		brows.Close()
		if brows.Err() != nil {
			return nil, false
		}
	}
	// Hot part: [max(from, cutoff), to]. The raw daily count was read above (in parallel); it reads only sql_timestamp (the sort key).
	var hotN, hotAll, hotUnsure int
	if hotRead {
		raw := hotRaw
		keep, unsure := pruneDecision(raw, totals, match)
		hotN, hotAll, hotUnsure = len(keep), len(raw), unsure
		out.hotCond, out.hotDays = dayRangesCond(keep), keep
		note(raw)
	}
	for d := range out.rawDays {
		if sides[d] == 1 && equal[d] && !out.blockDays[d] {
			out.exact[d] = true
		}
	}
	out.dimsExact = map[string]bool{}
	if dimsErr == nil {
		for d := range out.exact {
			if dims[d] == facts[d] {
				out.dimsExact[d] = true
			}
		}
	}
	log.Printf("[cold] report pruning: archive %d/%d days (%d unverifiable), hot %d/%d days (%d unverifiable)", coldN, coldAll, coldUnsure, hotN, hotAll, hotUnsure)
	return out, true
}

// The hot tier's day counts (FINAL), cached per month partition. FINAL count: a raw read (the hot part with FINAL) counts an event once;
// two unmerged versions are two rows in a count without FINAL, and if the summary counted both (before repair) equality without FINAL would hide the summary's excess.
// Counting the whole hot tier on every question is a full scan at a billion rows: a partition's count is not redone unless the partition's active part names change.
// Every insert, delete (mutation), merge and restore produces a new part name; a partition whose signature changes is recounted. When the table is rebuilt
// (return from a backup) the table identity changes. The signature is read BEFORE the count:
// an insert arriving while counting changes the signature on the next read. The cache is in process memory (after a restart it is counted from scratch once).
var hotMonthCache = struct {
	sync.Mutex
	m map[string]hotMonthCounts
}{m: map[string]hotMonthCounts{}}

type hotMonthCounts struct {
	sig  uint64
	days map[string]uint64
}

// hotSigsFromSnapshot: when the kill switch is on and the watcher snapshot is fresh (usable: suitable state, current generation, at most tableSnapMaxAge old) the signatures of the partitions in the range [dStart, dEnd)
// are taken from the watcher's last round: no system.parts query per request. If there is no snapshot/it is stale, nil (the query is made).
// Signature = local table uuid + the watcher's partition fingerprint (row total, block range, mutation trace, ZooKeeper path if replicated): an insert, delete, mutation,
// a merge that eliminates a duplicate key and a partition drop change the signature; a merge that does not change rows does not (the FINAL count is the same). Accepted difference: an insert within the last
// 60 s is reflected in this count at the next watcher round (the old path read on every request). The count is compared with the summary only in the pruning/full-day decision; the summary can also be at most one
// round behind and a day that does not match is read raw.
func (s *ColdTierService) hotSigsFromSnapshot(dStart, dEnd time.Time) map[string]uint64 {
	if s == nil {
		return nil
	}
	sn, ok := s.tableSnapUsable()
	if !ok || sn.fps == nil || sn.luuid == "" {
		return nil
	}
	lo, hi := dStart.AddDate(0, -1, 0).Format("200601"), dEnd.AddDate(0, 1, 0).Format("200601")
	// The month being written is not taken from the snapshot: so that the last minute's inserts are not delayed in the count (those ranges read system.parts on every request).
	if hi >= time.Now().UTC().AddDate(0, 0, -2).Format("200601") {
		return nil
	}
	out := map[string]uint64{}
	for id, fp := range sn.fps {
		if id >= lo && id <= hi {
			h := fnv.New64a()
			_, _ = h.Write([]byte(sn.luuid + "|" + fp))
			out[id] = h.Sum64()
		}
	}
	return out
}

// hotDayCounts: the FINAL row counts in the hot tier of the UTC days [dStart, dEnd) (day key YYYYMMDD).
func hotDayCounts(ctx context.Context, conn driver.Conn, dStart, dEnd time.Time) (map[string]uint64, error) {
	return hotDayCountsSnap(ctx, conn, dStart, dEnd, nil)
}

// hotDayCountsSnap: hotDayCounts; if snapSigs is set the partition signatures are taken from there (no system.parts query), if nil it is queried.
func hotDayCountsSnap(ctx context.Context, conn driver.Conn, dStart, dEnd time.Time, snapSigs map[string]uint64) (map[string]uint64, error) {
	// The partition key is the month in the server time zone: outside UTC a UTC day may fall into two partitions; one month before and after the range is also taken.
	lo, hi := dStart.AddDate(0, -1, 0).Format("200601"), dEnd.AddDate(0, 1, 0).Format("200601")
	sigs := snapSigs
	if sigs == nil {
		// Signature: the table's identity (return from a backup rebuilds the table, part names start over) + the active part names, the row total, the last modification.
		rows, err := conn.Query(ctx, `SELECT partition_id, cityHash64(any(t.uuid), arraySort(groupArray(p.name)), sum(p.rows), max(p.modification_time))
			FROM system.parts AS p INNER JOIN (SELECT uuid, database, name FROM system.tables WHERE database = currentDatabase() AND name = 'global_db_activity_logs') AS t
			ON p.database = t.database AND p.table = t.name
			WHERE p.active AND p.database = currentDatabase() AND p.table = 'global_db_activity_logs' AND p.partition_id >= ? AND p.partition_id <= ? GROUP BY partition_id`, lo, hi)
		if err != nil {
			return nil, err
		}
		sigs = map[string]uint64{}
		for rows.Next() {
			var id string
			var sig uint64
			if err := rows.Scan(&id, &sig); err != nil {
				rows.Close()
				return nil, err
			}
			sigs[id] = sig
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	out := map[string]uint64{}
	from, to := dStart.Format("20060102"), dEnd.Format("20060102")
	for id, sig := range sigs {
		hotMonthCache.Lock()
		c, ok := hotMonthCache.m[id]
		hotMonthCache.Unlock()
		if !ok || c.sig != sig {
			c = hotMonthCounts{sig: sig, days: map[string]uint64{}}
			// A numeric day key is faster than per-row text formatting; it is converted to text after grouping.
			if err := scanDayCounts(ctx, conn, `SELECT toString(d), c FROM (SELECT toYYYYMMDD(sql_timestamp, 'UTC') AS d, count() AS c FROM global_db_activity_logs FINAL
				WHERE _partition_id = ? GROUP BY d) SETTINGS do_not_merge_across_partitions_select_final = 1`, []any{id}, c.days); err != nil {
				return nil, err
			}
			hotMonthCache.Lock()
			hotMonthCache.m[id] = c
			hotMonthCache.Unlock()
		}
		for d, n := range c.days {
			if d >= from && d < to {
				out[d] += n
			}
		}
	}
	// Partitions no longer in the range (a dropped month) leave the cache.
	hotMonthCache.Lock()
	for id := range hotMonthCache.m {
		if _, ok := sigs[id]; !ok && id >= lo && id <= hi {
			delete(hotMonthCache.m, id)
		}
	}
	hotMonthCache.Unlock()
	return out, nil
}

func scanDayCounts(ctx context.Context, conn driver.Conn, q string, args []any, into map[string]uint64) error {
	rows, err := conn.Query(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		var n uint64
		if err := rows.Scan(&d, &n); err != nil {
			return err
		}
		into[d] = n
	}
	return rows.Err()
}

// dayRangesCond: days (YYYYMMDD, UTC) -> sql_timestamp ranges with adjacent days merged. The empty set is "0" (no rows).
func dayRangesCond(days map[string]bool) string {
	if len(days) == 0 {
		return "0"
	}
	var ts []time.Time
	for d := range days {
		if t, err := time.Parse("20060102", d); err == nil {
			ts = append(ts, t)
		}
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].Before(ts[j]) })
	var parts []string
	f := func(t time.Time) string { return "toDateTime64('" + t.Format("2006-01-02 15:04:05") + "', 3, 'UTC')" }
	for i := 0; i < len(ts); {
		start, end := ts[i], ts[i].Add(24*time.Hour)
		for i++; i < len(ts) && !ts[i].After(end); i++ {
			end = ts[i].Add(24 * time.Hour)
		}
		parts = append(parts, "(sql_timestamp >= "+f(start)+" AND sql_timestamp < "+f(end)+")")
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// pruneDecision: the archive days to read. A day whose summary total is not equal to the archive's row count (missing, duplicated or absent from the summary)
// is always read; of the equal ones only the days where the filters match.
func pruneDecision(archived, totals map[string]uint64, match map[string]bool) (map[string]bool, int) {
	allowed := map[string]bool{}
	unsure := 0
	for d, n := range archived {
		t, known := totals[d]
		switch {
		case !known || t != n:
			allowed[d] = true
			unsure++
		case match[d]:
			allowed[d] = true
		}
	}
	return allowed, unsure
}

// parallelDo runs independent reads with at most limit concurrency and waits for all of them; returns the first error (in function order).
func parallelDo(limit int, fns ...func() error) error {
	if limit < 1 {
		limit = 1
	}
	errs := make([]error, len(fns))
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, f := range fns {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					errs[i] = fmt.Errorf("parallel read panicked: %v", r)
				}
			}()
			errs[i] = f()
		}()
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
