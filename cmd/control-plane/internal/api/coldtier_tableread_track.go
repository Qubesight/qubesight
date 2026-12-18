// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// Proofs of the running month (2.0.139, round 14): the validity of a proof NO LONGER depends on the partition's (month's) row total/block range.
//
// In round 13 the fingerprint in the proof row carried the partition's "rows.smallestBlock.largestBlock" value and the validity test was its equality. Since every insert into the running month changed this value
// all the exported days of that month were re-proven every 3-4 minutes (each a full content digest). Now:
//
//   - The fingerprint stored in the row stays in the same form (tp-v2 rows stay valid, no third bulk re-proof) but the validity test compares only the STABLE part
//     (fpStable: table identity + mutation trace). The block range part (fpBlocks) is only a hint that "the partition has not changed since the proof" (verification without a query at startup for closed months).
//   - In every round the watcher compares the partition's active parts with the previous round (tableTrackParts, in memory only, no extra query). Only these make a day "unverified":
//     blocks not seen in the previous round (a new insert or a merge mixed with new blocks) AND the part's time range intersecting that exported day; coverage
//     shrinking (a part/partition dropped or split); a new "DELETE WHERE" mutation; the table being rebuilt. Today's rows (new parts that intersect no exported
//     day) change nothing.
//   - A SINGLE light verification runs for an unverified day (lightVerify; in the same single worker as the proof worker, one month at a time): the day's FINAL row count + the (log_id,
//     sql_timestamp, received_at) digest are compared with the values the proof row stored (table_rows, arch_r). A day that matches becomes "verified" without a row write and without computing the content digest;
//     a day that does not match gets a full re-proof.
//   - The request path reads a day from the table only if the proof row is proven AND the "verified" flag this node holds in memory is on (after startup: the archive until the hint or the light verification
//     finishes).
//
// The power the light verification derives from the stored facts is limited: on the table side the day's content digest is not stored, only the row count and the received_at digest. An insert that leaves the (log_id,
// sql_timestamp, received_at) triple the same and changes another column is not caught by the count; UPDATE/MATERIALIZE mutations are caught by the trace.

// partInfo: an active part from system.parts.
type partInfo struct {
	name       string
	minB, maxB int64
	rows       uint64
	minT, maxT int64 // the smallest/largest value of the partition key's time column (unix s); 0: unknown
}

var fpBlocksRe = regexp.MustCompile(`:(\d+\.-?\d+\.-?\d+)\.m`)

// fpStable: the stable part of the fingerprint (block range removed): table identity + mutation trace. The old form of tp-v2 rows is also read with this function.
func fpStable(fp string) string { return fpBlocksRe.ReplaceAllString(fp, ":m") }

// fpBlocks: the per-partition "rows.smallestBlock.largestBlock" part of the fingerprint (only a hint).
func fpBlocks(fp string) string {
	var b []string
	for _, m := range fpBlocksRe.FindAllStringSubmatch(fp, -1) {
		b = append(b, m[1])
	}
	return strings.Join(b, ";")
}

// tableSeq: the generation counter of the daily verification flags (process-wide, never goes back).
var tableSeq atomic.Uint64

type dayV struct {
	valid bool
	gen   uint64
}

// lvDay: a day's light verification plan (the facts the watcher read from the proof row in that round).
type lvDay struct {
	day    string
	n      int64
	archR  string
	proven bool
}

// lvFact: the table facts of a day measured in the light verification that does not match the row (if the proof job sees a record written by another node it computes no digest).
type lvFact struct {
	n    uint64
	r    string
	node string
	gen  uint64 // the day flag generation at the moment it was measured: it is not measured again for the same invalidation (a full re-proof is in the queue)
}

type trackState struct {
	mu      sync.Mutex
	pt      map[string][]partInfo // partition -> the active parts in the previous round
	uuid    string
	dels    map[string]bool
	dv      map[string]*dayV
	plan    map[string][]lvDay // partition (the day's first partition) -> the days to verify
	facts   map[string]lvFact
	lvRuns  atomic.Int64 // test/diagnostics: the number of light verification queries
	lvDays  atomic.Int64 // test/diagnostics: the number of days light-verified
	started bool
}

func (t *trackState) invalidateLocked(day string) {
	if t.dv == nil {
		t.dv = map[string]*dayV{}
	}
	t.dv[day] = &dayV{valid: false, gen: tableSeq.Add(1)}
}

func (t *trackState) gen(day string) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if v := t.dv[day]; v != nil {
		return v.gen
	}
	return 0
}

// mark: makes the day "verified"; does not if the flag was invalidated since gen.
func (t *trackState) mark(day string, gen uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dv == nil {
		t.dv = map[string]*dayV{}
	}
	v := t.dv[day]
	if v == nil {
		v = &dayV{}
		t.dv[day] = v
	}
	if v.gen != gen {
		return false
	}
	v.valid = true
	delete(t.facts, day)
	return true
}

func (t *trackState) isValid(day string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.dv[day]
	return v != nil && v.valid
}

// DayValidated: whether the day has been verified on this node as "the proof row matches today's table" (in memory only).
func (s *ColdTierService) dayValidated(day string) bool { return s.track.isValid(day) }

// classifyParts: the time ranges affected by the part difference between two rounds (unix s; [0,0] = unknown: the whole partition).
//   - if no current part covers the block range of a part in prev (drop/split): that part's range;
//   - a current part whose name is not in prev: only if it is not a pure merge (its blocks exceed prev's largest block, it contains no prev part, or its rows exceed the total of
//     prev's parts) that part's range. A pure merge (one that does not increase rows, including ones that eliminate a duplicate key) changes nothing.
func classifyParts(prev, cur []partInfo) [][2]int64 {
	var out [][2]int64
	rng := func(p partInfo) [2]int64 {
		if p.minT <= 0 || p.maxT <= 0 || p.maxT < p.minT {
			return [2]int64{0, 0}
		}
		return [2]int64{p.minT, p.maxT}
	}
	prevByName := make(map[string]bool, len(prev))
	prevMax := int64(-1)
	for _, p := range prev {
		prevByName[p.name] = true
		prevMax = max(prevMax, p.maxB)
	}
	for _, p := range prev {
		covered := false
		for _, c := range cur {
			if c.minB <= p.minB && c.maxB >= p.maxB {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, rng(p))
		}
	}
	for _, c := range cur {
		if prevByName[c.name] {
			continue
		}
		var inside int
		var sum uint64
		for _, p := range prev {
			if c.minB <= p.minB && p.maxB <= c.maxB {
				inside++
				sum += p.rows
			}
		}
		if inside > 0 && c.maxB <= prevMax && c.rows <= sum {
			continue // a pure merge (or a part rewritten by a mutation in the same range)
		}
		out = append(out, rng(c))
	}
	return out
}

func utcDayOf(unix int64) string { return time.Unix(unix, 0).UTC().Format("20060102") }

// tableTrackParts: the watcher's part comparison (in memory only; no extra query). It makes the affected exported (cand) days "unverified".
// The first round (startup), the table being rebuilt (the local uuid changed) and a new "DELETE WHERE" mutation make all days unverified.
func (s *ColdTierService) tableTrackParts(st tableState, cand []string, loc *time.Location) {
	t := &s.track
	t.mu.Lock()
	defer t.mu.Unlock()
	invalidateAll := func() {
		for _, d := range cand {
			t.invalidateLocked(d)
		}
	}
	next := make(map[string][]partInfo, len(st.parts))
	for pid, ps := range st.parts {
		next[pid] = ps
	}
	defer func() { t.pt, t.uuid, t.dels, t.started = next, st.luuid, st.dels, true }()
	if !t.started || t.uuid != st.luuid {
		invalidateAll()
		return
	}
	for id := range st.dels {
		if !t.dels[id] {
			invalidateAll() // a new delete: which days it deleted rows from cannot be told from the parts; days whose hint does not match are light-verified
			return
		}
	}
	susp := map[string]bool{}
	addRange := func(pid string, r [2]int64) {
		if r[0] == 0 {
			for _, d := range cand {
				for _, p := range partitionIDsOfDay(d, loc) {
					if p == pid {
						susp[d] = true
					}
				}
			}
			return
		}
		da, db := utcDayOf(r[0]), utcDayOf(r[1])
		for i := sort.SearchStrings(cand, da); i < len(cand) && cand[i] <= db; i++ {
			susp[cand[i]] = true
		}
	}
	for pid, cur := range st.parts {
		for _, r := range classifyParts(t.pt[pid], cur) {
			addRange(pid, r)
		}
	}
	for pid, prev := range t.pt {
		if _, ok := st.parts[pid]; !ok {
			for _, r := range classifyParts(prev, nil) {
				addRange(pid, r)
			}
		}
	}
	for d := range susp {
		t.invalidateLocked(d)
	}
}

// markHint: if the proof row matches the partition's current row/block facts (the partition has not changed since the proof) it makes the day "verified" without a query.
func (s *ColdTierService) markHint(day string) {
	t := &s.track
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dv == nil {
		t.dv = map[string]*dayV{}
	}
	v := t.dv[day]
	if v == nil {
		v = &dayV{}
		t.dv[day] = v
	}
	v.valid = true
}

const lvPrefix = "lv:"

// queueLightVerify: queues the partition's unverified days (the plan) to the proof worker's queue (the same partition once).
func (s *ColdTierService) queueLightVerify(plan map[string][]lvDay) {
	if len(plan) == 0 {
		return
	}
	t := &s.track
	t.mu.Lock()
	t.plan = plan
	t.mu.Unlock()
	if !s.tableReadEnabled(context.Background()) {
		return
	}
	dayVerifyState.Lock()
	for pid := range plan {
		dayVerifyState.proveQueued[lvPrefix+pid] = true
	}
	start := !dayVerifyState.running
	dayVerifyState.running = true
	dayVerifyState.Unlock()
	if start {
		go func() {
			time.Sleep(dayVerifyStartDelay)
			s.dayVerifyWorker()
		}()
	}
}

// lightVerify: compares a partition's unverified days with the proof rows with a single FINAL query (row count per day + received_at digest). A day that matches
// becomes "verified" without a row write; a day that does not match is queued for a full re-proof. One partition at a time, at the same rate as the proof worker.
func (s *ColdTierService) lightVerify(ctx context.Context, pid string) error {
	t := &s.track
	t.mu.Lock()
	var days []lvDay
	gens := map[string]uint64{}
	for _, p := range t.plan[pid] {
		if v := t.dv[p.day]; v == nil || !v.valid {
			var g uint64
			if v != nil {
				g = v.gen
			}
			if f, ok := t.facts[p.day]; ok && f.gen == g {
				continue // the table facts for this invalidation were already measured and the day is in the full re-proof queue
			}
			days = append(days, p)
			gens[p.day] = g
		}
	}
	t.mu.Unlock()
	if len(days) == 0 {
		return nil
	}
	st := s.tableStateFresh(ctx, tableStateMaxAge)
	if !st.ok {
		return errLf("tablo durumu uygun değil: %s", "the table state is not suitable: %s", st.why)
	}
	set := map[string]bool{}
	for _, p := range days {
		set[p.day] = true
	}
	q := "SELECT toYYYYMMDD(sql_timestamp, 'UTC') AS d, count(), sum(r), groupBitXor(r) FROM (SELECT sql_timestamp, " + tableRKeyExpr + " AS r FROM " + coldActivityTbl +
		" FINAL WHERE " + dayRangesCond(set) + ") GROUP BY d SETTINGS max_threads = 2"
	t.lvRuns.Add(1)
	rows, err := s.a.GM.Repo.Conn.Query(chmem.Threads(chmem.WithLevel(ctx, chmem.MaxLevel), 2), q)
	if err != nil {
		return err
	}
	type dg struct{ n, sum, x uint64 }
	got := map[string]dg{}
	for rows.Next() {
		var d uint32
		var g dg
		if err := rows.Scan(&d, &g.n, &g.sum, &g.x); err != nil {
			rows.Close()
			return err
		}
		got[fmt.Sprintf("%08d", d)] = g
	}
	rows.Close()
	if rows.Err() != nil {
		return rows.Err()
	}
	if tableStateEpoch.Load() != st.epoch {
		return errLf("tablo doğrulama sırasında değişti", "the table changed while verifying")
	}
	var bad []string
	for _, p := range days {
		g := got[p.day]
		ok := int64(g.n) == p.n && (!p.proven || fmtDigest(g.n, g.sum, g.x) == p.archR)
		if ok {
			t.mark(p.day, gens[p.day])
			continue
		}
		bad = append(bad, p.day)
		t.mu.Lock()
		if t.facts == nil {
			t.facts = map[string]lvFact{}
		}
		t.facts[p.day] = lvFact{n: g.n, r: fmtDigest(g.n, g.sum, g.x), node: st.node, gen: gens[p.day]}
		t.mu.Unlock()
	}
	t.lvDays.Add(int64(len(days)))
	if len(bad) > 0 {
		s.queueTableProof(bad)
	}
	return nil
}

// confirmFromFacts: if the facts the light verification measured match the proof row (another node may have re-proven in the meantime) it makes the day "verified"
// without computing the content digest. true if the day should not be re-proven.
func (s *ColdTierService) confirmFromFacts(ctx context.Context, day, node, sig, fp string, gen uint64) bool {
	t := &s.track
	t.mu.Lock()
	f, ok := t.facts[day]
	t.mu.Unlock()
	if !ok || f.node != node {
		return false
	}
	rows, err := s.loadProofs(ctx, node, []string{day})
	if err != nil {
		return false
	}
	r, have := rows[day]
	if !have || r.sig != sig || !proofVerCurrent(r) || r.fp == "invalidated" || fpStable(r.fp) != fpStable(fp) || r.rows != int64(f.n) || (r.proven && r.archR != f.r) {
		return false
	}
	if r.proven && !t.mark(day, gen) {
		return false
	}
	t.mu.Lock()
	delete(t.facts, day)
	t.mu.Unlock()
	return true
}
