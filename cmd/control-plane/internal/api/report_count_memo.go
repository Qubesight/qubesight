// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// Day memo of the exact count (2.0.140, item 13). The one-year exact count of a filtered report re-read all the days with FINAL every time
// (lab: SQL text filtered counts 15-32 s); since the range slides every day (to=now) the count cache did not hit either.
//
// Day memo: the count, per filter signature, of the FULL days read from the ClickHouse table (a full UTC day inside the range). Key:
// filter signature (reportCountScopeKey: conditions other than the time condition + values) + day + branch (hot / proven from the table) + token. The token is the part
// signature of the month partitions the day may fall in (day +/-1: time zone margin) (the same signature as hotDayCountsSnap: table identity, active part names, row total,
// last change): a late insert, delete, mutation, a merge that eliminates duplicate keys, a partition drop and a rebuild of the table change the signature and
// that day's count is redone. Only these days enter the memo:
//   - hot branch: the days after the cut day (the cut day can appear in both branches);
//   - days read from archive files (older than the cut, unproven in the table): archive files do not change; the token is the day signature (cold_days batch + key + digest);
//   - proven archive days read from the table (coldtier_tableread.go): if the day is still proven in this request. If the proof is invalidated the day is not
//     read from the table in this request (not in tableDecision.days), not read from the memo, counted directly; when it is proven again if the signature is the same the memo is valid again.
//   - days newer than 2 days (the day/month being written) NEVER enter the memo: counted live.
//
// The result is IDENTICAL to the direct count: the memo is only the day-split result of the same query (same condition, same source rewriter); the remaining days
// (those read from archive files, the cut day, the edge days of the range, young days, unmerged block days) are counted raw as before. If the condition reads a subquery or
// something outside ClickHouse (joinGet, dashboard tables) the memo is not used. Off switch: QUBESIGHT_COUNT_MEMO=0.

// countMemoMaxEntries: the most day records in memory (each about 150 bytes).
const countMemoMaxEntries = 200_000

// countMemoMinAge: days younger than this (UTC) do not enter the memo.
const countMemoMinAge = 2 * 24 * time.Hour

var countMemo = struct {
	sync.Mutex
	m map[string]uint64
}{m: map[string]uint64{}}

// Counters (for tests and logging): hit, miss (a day recomputed), day counted directly.
var countMemoHits, countMemoMisses, countMemoDirectDays atomic.Int64

func countMemoEnabled() bool { return os.Getenv("QUBESIGHT_COUNT_MEMO") != "0" }

// countMemoSafeWhere: does the condition depend only on the table's own columns and bound values (no subquery, joinGet, dashboard tables).
func countMemoSafeWhere(whereSQL string) bool {
	low := strings.ToLower(whereSQL)
	for _, bad := range []string{"select", "joinget", "dictget", " from ", "dash_", "guardium_", "qubesight_", "cold_", "now()", "today()", "currentdatabase"} {
		if strings.Contains(low, bad) {
			return false
		}
	}
	return true
}

// partitionSigs: the part signatures of the month partitions [lo, hi] (YYYYMM) (the same signature as hotDayCountsSnap).
func (gm *GuardiumManager) partitionSigs(ctx context.Context, lo, hi string) (map[string]uint64, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT partition_id, cityHash64(any(t.uuid), arraySort(groupArray(p.name)), sum(p.rows), max(p.modification_time))
		FROM system.parts AS p INNER JOIN (SELECT uuid, database, name FROM system.tables WHERE database = currentDatabase() AND name = 'global_db_activity_logs') AS t
		ON p.database = t.database AND p.table = t.name
		WHERE p.active AND p.database = currentDatabase() AND p.table = 'global_db_activity_logs' AND p.partition_id >= ? AND p.partition_id <= ? GROUP BY partition_id`, lo, hi)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]uint64{}
	for rows.Next() {
		var id string
		var sig uint64
		if err := rows.Scan(&id, &sig); err != nil {
			return nil, err
		}
		out[id] = sig
	}
	return out, rows.Err()
}

type memoDay struct {
	day string // YYYYMMDD (UTC)
	key string
}

// memoizedExactCount: the exact count (FINAL) of whereSQL, with the day memo. used=false: the memo could not be applied, the caller counts directly. reqCtx is the request's context (pruning and
// resource accounting are on it); runCtx is the context (job) that runs the query.
func (gm *GuardiumManager) memoizedExactCount(runCtx, reqCtx context.Context, whereSQL string, args []any, scopeKey, fromStr, toStr string) (total uint64, used bool, err error) {
	if !countMemoEnabled() || gm.Repo == nil || gm.Repo.Conn == nil || !countMemoSafeWhere(whereSQL) {
		return 0, false, nil
	}
	p, _ := reqCtx.Value(coldDaysKey{}).(*coldPrune)
	if p == nil {
		return 0, false, nil
	}
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil {
		return 0, false, nil
	}
	var dec *tableDecision
	if a, _ := reqCtx.Value(srcAcctKey{}).(*sourceAcct); a != nil {
		dec = a.dec
	}
	var cutoffDay time.Time // zero: no cut (all hot)
	if dec != nil && !dec.cutoff.IsZero() {
		c := dec.cutoff.UTC()
		cutoffDay = time.Date(c.Year(), c.Month(), c.Day(), 0, 0, 0, 0, time.UTC)
	}
	// All the days read (pruned): hot, cold and unmerged block days.
	rawDays := map[string]bool{}
	for _, m := range []map[string]bool{p.coldDays, p.hotDays, p.blockDays} {
		for d := range m {
			rawDays[d] = true
		}
	}
	if len(rawDays) == 0 {
		return 0, false, nil
	}
	youngest := time.Now().UTC().Add(-countMemoMinAge)
	arm := map[string]string{}
	var days []string
	for d := range rawDays {
		t, perr := time.Parse("20060102", d)
		if perr != nil || p.blockDays[d] {
			continue
		}
		if t.Before(from) || t.Add(24*time.Hour-time.Millisecond).After(to) || !t.Add(24*time.Hour).Before(youngest) {
			continue // an edge day of the range or a young day
		}
		switch {
		case (cutoffDay.IsZero() || t.After(cutoffDay)) && p.hotDays[d]:
			arm[d] = "h"
		case !cutoffDay.IsZero() && t.Before(cutoffDay) && dec != nil && dec.days[d] && p.coldDays[d] && !p.hotDays[d]:
			arm[d] = "t"
		case !cutoffDay.IsZero() && t.Before(cutoffDay) && p.coldDays[d] && !p.hotDays[d]:
			arm[d] = "a" // a day read from archive files (unproven): files do not change, the token is the archive signature
		default:
			continue
		}
		days = append(days, d)
	}
	if len(days) == 0 {
		return 0, false, nil
	}
	sort.Strings(days)
	// Part signatures (read BEFORE counting: an insert that arrives during the count changes the signature at the next read).
	var tblDays []string
	for _, d := range days {
		if arm[d] != "a" {
			tblDays = append(tblDays, d)
		}
	}
	sigs := map[string]uint64{}
	if len(tblDays) > 0 {
		lo, _ := time.Parse("20060102", tblDays[0])
		hi, _ := time.Parse("20060102", tblDays[len(tblDays)-1])
		var serr error
		if sigs, serr = gm.partitionSigs(runCtx, lo.AddDate(0, 0, -1).Format("200601"), hi.AddDate(0, 0, 1).Format("200601")); serr != nil {
			sigs = map[string]uint64{} // signature could not be read: table days are counted directly
		}
	}
	var archDays []string
	for _, d := range days {
		if arm[d] == "a" {
			archDays = append(archDays, d)
		}
	}
	var archSigs map[string]string
	if len(archDays) > 0 {
		if db := gm.getDB(); db != nil {
			archSigs, _ = daySignatures(runCtx, db, archDays)
		}
	}
	var eligible []memoDay
	mset := map[string]bool{}
	for _, d := range days {
		if arm[d] == "a" { // archive day: the token is the file signature (cold_days: batch + key + digest); if there is no signature the day is counted directly
			if sg := archSigs[d]; sg != "" {
				eligible = append(eligible, memoDay{day: d, key: scopeKey + "|" + d + "|a|" + sg})
				mset[d] = true
			}
			continue
		}
		t, _ := time.Parse("20060102", d)
		h := sha256.New()
		okTok := true
		for _, m := range []string{t.AddDate(0, 0, -1).Format("200601"), t.Format("200601"), t.AddDate(0, 0, 1).Format("200601")} {
			s, ok := sigs[m]
			if !ok && m == t.Format("200601") {
				okTok = false // the day has no partition of its own
			}
			fmt.Fprintf(h, "%s=%d;", m, s)
		}
		if !okTok {
			continue
		}
		eligible = append(eligible, memoDay{day: d, key: scopeKey + "|" + d + "|" + arm[d] + "|" + hex.EncodeToString(h.Sum(nil)[:8])})
		mset[d] = true
	}
	if len(eligible) == 0 {
		return 0, false, nil
	}
	// Memo: hits are collected, missed days are counted with a single grouped query.
	var missed []string
	countMemo.Lock()
	for _, e := range eligible {
		if n, ok := countMemo.m[e.key]; ok {
			total += n
			countMemoHits.Add(1)
		} else {
			missed = append(missed, e.day)
		}
	}
	countMemo.Unlock()
	if len(missed) > 0 {
		counts, cerr := gm.countDaysGrouped(runCtx, reqCtx, whereSQL, args, missed, fromStr, toStr)
		if cerr != nil {
			return 0, true, cerr
		}
		countMemo.Lock()
		if len(countMemo.m) > countMemoMaxEntries {
			i := 0
			for k := range countMemo.m { // roughly a tenth is dropped
				delete(countMemo.m, k)
				if i++; i > countMemoMaxEntries/10 {
					break
				}
			}
		}
		byDay := map[string]string{}
		for _, e := range eligible {
			byDay[e.day] = e.key
		}
		for _, d := range missed {
			countMemo.m[byDay[d]] = counts[d]
			total += counts[d]
			countMemoMisses.Add(1)
		}
		countMemo.Unlock()
	}
	// The remaining days are counted raw as before.
	rest := map[string]bool{}
	for d := range rawDays {
		if !mset[d] {
			rest[d] = true
		}
	}
	if len(rest) > 0 {
		countMemoDirectDays.Add(int64(len(rest)))
		rctx := gm.withColdRange(context.WithValue(runCtx, coldDaysKey{}, &coldPrune{coldDays: rest, hotCond: dayRangesCond(rest), hotDays: rest}), fromStr, toStr)
		// The day condition is written explicitly: even if there is no source rewriter (cold tier off) only the remaining days are read (the days in the memo are not counted twice).
		q := "SELECT count() FROM global_db_activity_logs FINAL WHERE " + whereSQL + " AND " + dayRangesCond(rest) +
			" SETTINGS do_not_merge_across_partitions_select_final = 1, max_execution_time = 600"
		var n uint64
		if err := gm.Repo.Conn.QueryRow(chmem.Threads(rctx, 4), coldSQL(rctx, q), args...).Scan(&n); err != nil {
			return 0, true, err
		}
		total += n
	}
	return total, true, nil
}

// countDaysGrouped: the filtered FINAL count of the days (YYYYMMDD), grouped by day in a single query; a day with no rows is 0.
func (gm *GuardiumManager) countDaysGrouped(runCtx, reqCtx context.Context, whereSQL string, args []any, days []string, fromStr, toStr string) (map[string]uint64, error) {
	set := make(map[string]bool, len(days))
	nums := make([]string, 0, len(days))
	for _, d := range days {
		set[d] = true
		nums = append(nums, d)
	}
	sort.Strings(nums)
	rctx := gm.withColdRange(context.WithValue(runCtx, coldDaysKey{}, &coldPrune{coldDays: set, hotCond: dayRangesCond(set), hotDays: set}), fromStr, toStr)
	q := "SELECT toString(toYYYYMMDD(sql_timestamp, 'UTC')) AS d, count() FROM global_db_activity_logs FINAL WHERE " + whereSQL +
		" AND " + dayRangesCond(set) + " AND toYYYYMMDD(sql_timestamp, 'UTC') IN (" + strings.Join(nums, ",") + ") GROUP BY d" +
		" SETTINGS do_not_merge_across_partitions_select_final = 1, max_execution_time = 600"
	rows, err := gm.Repo.Conn.Query(chmem.Threads(rctx, 4), coldSQL(rctx, q), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]uint64, len(days))
	for rows.Next() {
		var d string
		var n uint64
		if err := rows.Scan(&d, &n); err != nil {
			return nil, err
		}
		if _, perr := strconv.Atoi(d); perr == nil && set[d] {
			out[d] = n
		}
	}
	return out, rows.Err()
}
