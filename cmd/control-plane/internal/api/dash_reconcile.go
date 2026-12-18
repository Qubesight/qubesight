// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strconv"
	"sync/atomic"
	"time"
)

// Regular audit of the summaries against the raw table.
//
// The summaries are additive and are repaired only by their own markers (dash_repair.go). Every case where the marker was never written would leave a permanent deviation: a late row
// that entered the table after the cursor passed (several workers or sources), a slice cut off before its marker could be written, a lost lock, the replicated table's block duplicate
// protection. The audit runs every half hour, under the summary round's single-writer lock, and compares the raw table's event count (uniqExact(log_id)) day by day with the total of
// the three summaries; it writes a day that does not match to the repair queue (reason 'reconcile') and the repair rebuilds the day from the raw table.
//
// Each summary is compared with the condition of its own feed:
//   - dash_facts_hourly: all rows;
//   - dash_asset_hourly: volumeTypesCond and the asset id (assetExpr) is not empty;
//   - dash_tuple_hourly: tupleRowsCond, up to its own cursor; days nearing the end of the retention period (dashTupleTTLDays) are not audited.
//
// Only days entirely behind the cursor are audited (the day's newest received_at <= cursor; for the tuple, its own cursor). Days with no row in the raw table are
// not audited: retention and disk protection delete the raw month, the summaries deliberately stay (docs/DATA_LIFECYCLE.md).
//
// Cost: the last dashReconcileRecentDays days are listed in a single query (by the primary key) and only days that changed or have not been audited for a long time are counted;
// older days are walked in order, a few days per audit (old data in the cold tier is not read every half hour).
// Rate limit: at most dashReconcileMaxQueue days are written to the queue in one audit; the same day is not written again before dashReconcileRequeue elapses (so that a temporary difference the repair cannot
// fix immediately, e.g. a duplicate raw row not yet merged, does not get the day rebuilt at every audit).

var (
	dashReconcileEvery        = 30 * time.Minute
	dashReconcileBudget       = 2 * time.Minute
	dashReconcileRecentDays   = 7
	dashReconcileRecheck      = 6 * time.Hour // an unchanged near day is re-audited after this long at most
	dashReconcileOlderPerRun  = 2             // the number of old days (with rows) walked in one audit
	dashReconcileOlderProbes  = 40            // the most old days probed in one audit (including empty days)
	dashReconcileMaxQueue     = 5
	dashReconcileTouchedQueue = 50             // the most days from the "last written" days that can be written to the queue in one audit
	dashReconcileTouchedStart = 48 * time.Hour // the written-range looked back over when the process starts
	dashReconcileRequeue      = 6 * time.Hour
	dashReconcileMaxMismatchN = 20 // the most differences shown in the status
)

// dashReconcileMismatch: the difference of one day's one summary from the raw table.
type dashReconcileMismatch struct {
	Day     string `json:"day"`
	Table   string `json:"table"`
	Raw     uint64 `json:"raw"`
	Summary uint64 `json:"summary"`
	Queued  bool   `json:"queued"` // written to the repair queue in this audit (false: rate limit)
}

// dashReconcileStatus: the summary of the last audit (the dashboard status API: rollup.reconcile).
type dashReconcileStatus struct {
	LastRun      time.Time
	Duration     time.Duration
	DaysEligible int // near days behind the cursor that can be audited
	DaysChecked  int
	DaysQueued   int
	Mismatches   []dashReconcileMismatch
	Err          string
}

var dashReconcileStatusVal atomic.Value // dashReconcileStatus

func currentDashReconcileStatus() dashReconcileStatus {
	if v, ok := dashReconcileStatusVal.Load().(dashReconcileStatus); ok {
		return v
	}
	return dashReconcileStatus{}
}

// apiMap: the JSON form of the status (OpenAPI: DashboardReconcileStatus).
func (s dashReconcileStatus) apiMap() map[string]any {
	last := ""
	if !s.LastRun.IsZero() {
		last = s.LastRun.UTC().Format(time.RFC3339)
	}
	mism := s.Mismatches
	if mism == nil {
		mism = []dashReconcileMismatch{}
	}
	return map[string]any{
		"last_run": last, "duration_ms": s.Duration.Milliseconds(), "interval_minutes": int(dashReconcileEvery / time.Minute),
		"days_eligible": s.DaysEligible, "days_checked": s.DaysChecked, "days_queued": s.DaysQueued, "mismatches": mism, "error": s.Err,
	}
}

type dashReconcileSeen struct {
	n    uint64
	maxr int64
	at   time.Time
}

// The audit's in-memory state; read and written only under the summary round's lock (dashRefreshMu). It is reset when the process restarts: near days
// are audited once more, the walk of old days starts over.
var dashReconcileState = struct {
	last      time.Time
	seen      map[string]dashReconcileSeen
	queued    map[string]time.Time
	olderNext string                   // the next old day in the walk (YYYY-MM-DD); empty: start right before the near window
	touchedWm int64                    // the received_at bound (ms) processed by the "last written days" step; 0: the process has just started
	touched   map[string]bool          // days written but not yet audited (left to the next audit when the budget is full)
	auditMon  map[string]dashAuditSeen // months found consistent in the whole-day scan (dashReconcileAudit)
	auditDay  map[string]dashAuditDay  // days judged in the whole-day scan
}{seen: map[string]dashReconcileSeen{}, queued: map[string]time.Time{}, touched: map[string]bool{}, auditMon: map[string]dashAuditSeen{}, auditDay: map[string]dashAuditDay{}}

// dashReconcileReset: the summaries were reset (ResetDashRollup); the audit starts over.
func dashReconcileReset() {
	dashReconcileState.last = time.Time{}
	dashReconcileState.seen = map[string]dashReconcileSeen{}
	dashReconcileState.queued = map[string]time.Time{}
	dashReconcileState.olderNext = ""
	dashReconcileState.touchedWm = 0
	dashReconcileState.touched = map[string]bool{}
	dashReconcileState.auditMon = map[string]dashAuditSeen{}
	dashReconcileState.auditDay = map[string]dashAuditDay{}
	dashReconcileStatusVal.Store(dashReconcileStatus{})
}

// dashReconcileAuto: the summary round runs the audit by itself. Package tests turn it off (the audit running once in the process's first round would couple the tests
// to each other); the audit tests turn it on.
var dashReconcileAuto = true

// dashReconcileMaybe: runs the audit if it is time (dashReconcileEvery). Called only when the main round has caught up with the cursor (dashRefresh).
func (gm *GuardiumManager) dashReconcileMaybe(ctx context.Context, r *dashRound) {
	if !dashReconcileAuto || time.Since(dashReconcileState.last) < dashReconcileEvery || !r.canStart(ctx) {
		return
	}
	dashReconcileState.last = time.Now()
	st, err := gm.dashReconcile(ctx, r)
	if err != nil {
		st.Err = err.Error()
		log.Printf("[dash-rollup] summary check could not finish (%d days checked, %d days queued for repair): %v", st.DaysChecked, st.DaysQueued, err)
	} else if st.DaysChecked > 0 {
		log.Printf("[dash-rollup] summary check: %d days compared with the raw table, %d days queued for repair (%s)", st.DaysChecked, st.DaysQueued, st.Duration.Round(time.Millisecond))
	}
	dashReconcileStatusVal.Store(st)
}

// dashReconcileCandidate: the day to be audited; n and maxr come from the near-day list (for old days the day query fills them in).
type dashReconcileCandidate struct {
	day     string
	age     int
	n       uint64
	maxr    int64
	touched bool // rows were written to this day since the last audit (including rewrites): the rate limit is not applied
}

// dashReconcileCounts: a day's raw table and summary counts.
type dashReconcileCounts struct {
	n, all, asset, tuple uint64 // raw: rows, events (up to the cursor), asset events, tuple events (up to the tuple cursor)
	maxr                 int64
	facts, assetSum      uint64 // summary totals
	tupleSum             uint64
}

// dashReconcile: one audit (under dashRefresh's locks).
func (gm *GuardiumManager) dashReconcile(ctx context.Context, r *dashRound) (st dashReconcileStatus, err error) {
	started := time.Now()
	st.LastRun = started
	defer func() { st.Duration = time.Since(started) }()
	conn := gm.Repo.Conn
	wm, _, err := gm.dashCheckpoint(ctx)
	if err != nil || wm == 0 {
		return st, err
	}
	wmT, err := gm.tupleWatermark(ctx)
	if err != nil {
		return st, fmt.Errorf("aktivite demeti imleci: %w", err)
	}
	pending, err := gm.dashRepairPending(ctx)
	if err != nil {
		return st, fmt.Errorf("onarım kuyruğu: %w", err)
	}
	skip := map[string]bool{}
	for _, it := range pending {
		skip[it.Day] = true // the day awaiting repair will be rebuilt anyway
	}

	// Near days: a single query, only the rows of the last days are read by the primary key (sql_timestamp).
	rows, err := conn.Query(ctx, fmt.Sprintf(`SELECT toString(d), count(), max(toUnixTimestamp64Milli(received_at)), toInt64(dateDiff('day', d, today()))
		FROM global_db_activity_logs WHERE toDate(sql_timestamp) >= today() - %d GROUP BY toDate(sql_timestamp) AS d ORDER BY d DESC`, dashReconcileRecentDays))
	if err != nil {
		return st, fmt.Errorf("gün listesi: %w", err)
	}
	var recent []dashReconcileCandidate
	for rows.Next() {
		var c dashReconcileCandidate
		var age int64
		if err := rows.Scan(&c.day, &c.n, &c.maxr, &age); err != nil {
			rows.Close()
			return st, err
		}
		c.age = int(age)
		if c.maxr <= wm && !skip[c.day] {
			recent = append(recent, c)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return st, err
	}
	st.DaysEligible = len(recent)
	// First days that changed (a new row came) or were never audited, then those not audited for a long time; in both, the newer day first.
	now := time.Now()
	var due []dashReconcileCandidate
	for _, c := range recent {
		s, ok := dashReconcileState.seen[c.day]
		if !ok || s.n != c.n || s.maxr != c.maxr || now.Sub(s.at) >= dashReconcileRecheck {
			due = append(due, c)
		}
	}
	sort.SliceStable(due, func(i, j int) bool {
		si, oki := dashReconcileState.seen[due[i].day]
		sj, okj := dashReconcileState.seen[due[j].day]
		ci := !oki || si.n != due[i].n || si.maxr != due[i].maxr
		cj := !okj || sj.n != due[j].n || sj.maxr != due[j].maxr
		if ci != cj {
			return ci
		}
		return due[i].day > due[j].day
	})

	deadline := now.Add(dashReconcileBudget)
	var toQueue []string
	queueLimit := dashReconcileTouchedQueue
	judged := false // did the last check call settle the day (equal, written to the queue, rate-limited, an archive day, or no raw rows)
	check := func(c dashReconcileCandidate) (bool, error) {
		judged = false
		if st.DaysChecked > 0 && (time.Now().After(deadline) || !r.canStart(ctx)) {
			return false, nil
		}
		// Archive day: its raw rows are in the locked files; if it were compared with its rows in the hot table (old rows restored later) and repaired, the summary would
		// lose the rows in the archive. The summaries of these days are tested in the day equality with the raw read (cold_days, coldtier_prune.go).
		if _, cold := gm.dashColdDay(ctx, c.day); cold {
			judged = true
			return true, nil
		}
		cnt, err := gm.dashReconcileDay(ctx, c.day, wm, wmT)
		if err != nil {
			return false, fmt.Errorf("gün %s: %w", c.day, err)
		}
		if cnt.n == 0 || cnt.maxr > wm {
			judged = cnt.n == 0
			return true, nil // on old days: there is no row or it is not behind the cursor
		}
		st.DaysChecked++
		var mism []dashReconcileMismatch
		if cnt.facts != cnt.all {
			mism = append(mism, dashReconcileMismatch{Day: c.day, Table: "dash_facts_hourly", Raw: cnt.all, Summary: cnt.facts})
		}
		if cnt.assetSum != cnt.asset {
			mism = append(mism, dashReconcileMismatch{Day: c.day, Table: "dash_asset_hourly", Raw: cnt.asset, Summary: cnt.assetSum})
		}
		// Tuple summary: the day must also be behind its own cursor; on days at the end of the retention period the TTL may have deleted rows.
		if wmT > 0 && cnt.maxr <= wmT && c.age < dashTupleTTLDays-1 && cnt.tupleSum != cnt.tuple {
			mism = append(mism, dashReconcileMismatch{Day: c.day, Table: "dash_tuple_hourly", Raw: cnt.tuple, Summary: cnt.tupleSum})
		}
		seen := dashReconcileSeen{n: cnt.n, maxr: cnt.maxr, at: time.Now()}
		if len(mism) == 0 {
			dashReconcileState.seen[c.day] = seen
			judged = true
			return true, nil
		}
		queue := false
		last, recently := dashReconcileState.queued[c.day]
		switch {
		case recently && time.Since(last) < dashReconcileRequeue && !c.touched:
			log.Printf("[dash-rollup] summary check: day %s still does not match (%s); it was queued for repair %s ago and is not queued again before %s has passed",
				c.day, dashMismatchText(mism), time.Since(last).Round(time.Minute), dashReconcileRequeue)
			dashReconcileState.seen[c.day] = seen
			judged = true
		case len(toQueue) < queueLimit:
			queue = true
			judged = true
			toQueue = append(toQueue, c.day)
			dashReconcileState.seen[c.day] = seen
			log.Printf("[dash-rollup] summary check: day %s does not match the raw table (%s); queueing it for repair", c.day, dashMismatchText(mism))
		default:
			// This audit's repair limit is full: the day is not counted as "audited", it is handled first in the next audit.
			log.Printf("[dash-rollup] summary check: day %s does not match the raw table (%s); this check's repair limit (%d days) was reached, it follows in the next check",
				c.day, dashMismatchText(mism), queueLimit)
		}
		for i := range mism {
			mism[i].Queued = queue
			if len(st.Mismatches) < dashReconcileMaxMismatchN {
				st.Mismatches = append(st.Mismatches, mism[i])
			}
		}
		return true, nil
	}
	// Last written days (whatever their age): the days of the rows whose received_at advanced since the last audit. A row rewritten in place
	// (the same log_id, a new received_at) is counted a second time in the incremental round; if the old version merged and disappeared the slice check (dashMarkRewrites) cannot
	// see it. Here the count is compared with the raw table's distinct count per log_id: it is independent of merging. There is no rate limit on these days
	// (the day was rewritten) and up to dashReconcileTouchedQueue days are written to the queue in one audit; days that do not fit in the budget are left to the next audit.
	if err := gm.dashReconcileTouched(ctx, wm, skip); err != nil {
		return st, gm.dashReconcileQueue(ctx, r, &st, toQueue, err)
	}
	var touchedDays []string
	for d := range dashReconcileState.touched {
		touchedDays = append(touchedDays, d)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(touchedDays)))
	handled := map[string]bool{}
	for _, d := range touchedDays {
		if skip[d] {
			delete(dashReconcileState.touched, d) // a repair is already waiting
			continue
		}
		dt, perr := time.Parse("2006-01-02", d)
		if perr != nil {
			delete(dashReconcileState.touched, d)
			continue
		}
		cont, err := check(dashReconcileCandidate{day: d, age: int(now.Sub(dt).Hours() / 24), touched: true})
		if err != nil {
			return st, gm.dashReconcileQueue(ctx, r, &st, toQueue, err)
		}
		if !cont {
			break
		}
		if judged {
			delete(dashReconcileState.touched, d)
			handled[d] = true
		}
	}
	queueLimit = len(toQueue) + dashReconcileMaxQueue

	for _, c := range due {
		if handled[c.day] {
			continue
		}
		cont, err := check(c)
		if err != nil {
			return st, gm.dashReconcileQueue(ctx, r, &st, toQueue, err)
		}
		if !cont {
			break
		}
	}

	// Old days: in order, a few days per audit (empty days are probed quickly). A day settled as "last written" in this audit is not counted again.
	for d := range handled {
		skip[d] = true
	}
	// All days: every day whose raw row count deviates from the summary (whatever its age) is judged in order without waiting (dashReconcileAudit).
	if err := gm.dashReconcileAudit(ctx, wm, skip, check, &judged); err != nil {
		return st, gm.dashReconcileQueue(ctx, r, &st, toQueue, err)
	}
	if err := gm.dashReconcileOlder(ctx, skip, check); err != nil {
		return st, gm.dashReconcileQueue(ctx, r, &st, toQueue, err)
	}
	return st, gm.dashReconcileQueue(ctx, r, &st, toQueue, nil)
}

// dashReconcileTouched adds the days of the rows written in the range (previous bound, cursor] to the days to be audited. If the process has just started it looks back
// dashReconcileTouchedStart. The raw table's received_at column is scanned (the same cost as the incremental round's slice count).
func (gm *GuardiumManager) dashReconcileTouched(ctx context.Context, wm int64, skip map[string]bool) error {
	from := dashReconcileState.touchedWm
	if from == 0 {
		from = wm - dashReconcileTouchedStart.Milliseconds()
	}
	if from >= wm {
		return nil
	}
	rows, err := gm.Repo.Conn.Query(ctx, fmt.Sprintf(`SELECT DISTINCT toString(toDate(sql_timestamp)) FROM global_db_activity_logs
		WHERE toUnixTimestamp64Milli(received_at) > %d AND toUnixTimestamp64Milli(received_at) <= %d`, from, wm))
	if err != nil {
		return fmt.Errorf("son yazılan günler: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return err
		}
		if !skip[d] {
			dashReconcileState.touched[d] = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	dashReconcileState.touchedWm = wm
	return nil
}

// dashReconcileOlder walks the days older than the near window in order (newer to older, then from the start).
func (gm *GuardiumManager) dashReconcileOlder(ctx context.Context, skip map[string]bool, check func(dashReconcileCandidate) (bool, error)) error {
	var oldest, today string
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT toString(toDate(min(sql_timestamp))), toString(today()) FROM global_db_activity_logs`).Scan(&oldest, &today); err != nil {
		return fmt.Errorf("en eski gün: %w", err)
	}
	todayT, err := time.Parse("2006-01-02", today)
	if err != nil {
		return err
	}
	start := todayT.AddDate(0, 0, -(dashReconcileRecentDays + 1))
	oldestT, err := time.Parse("2006-01-02", oldest)
	if err != nil || oldestT.After(start) {
		return nil // the raw table holds only the near days
	}
	next := start
	if t, err := time.Parse("2006-01-02", dashReconcileState.olderNext); err == nil && !t.After(start) && !t.Before(oldestT) {
		next = t
	}
	done := 0
	for probes := 0; probes < dashReconcileOlderProbes && done < dashReconcileOlderPerRun; probes++ {
		if next.Before(oldestT) {
			next = start // the walk is finished: from the start
			break
		}
		day := next.Format("2006-01-02")
		if !skip[day] {
			before := dashReconcileState.seen[day]
			cont, err := check(dashReconcileCandidate{day: day, age: int(todayT.Sub(next).Hours() / 24)})
			if err != nil {
				return err
			}
			if !cont {
				break
			}
			if after, ok := dashReconcileState.seen[day]; ok && !after.at.Equal(before.at) {
				done++
			}
		}
		next = next.AddDate(0, 0, -1)
	}
	dashReconcileState.olderNext = next.Format("2006-01-02")
	return nil
}

// dashReconcileDay reads a day's raw table counts and summary totals. The raw rows are narrowed to that day by the primary key (sql_timestamp). The event count
// (the same as uniqExact(log_id)) is counted by grouping by log_id: a single hash table and grouping spills to disk if needed (chmem); three separate uniqExact
// sets would fill memory on a busy day.
func (gm *GuardiumManager) dashReconcileDay(ctx context.Context, day string, wm, wmT int64) (dashReconcileCounts, error) {
	var c dashReconcileCounts
	if _, err := time.Parse("2006-01-02", day); err != nil {
		return c, fmt.Errorf("geçersiz gün %q", day)
	}
	dayExpr := "toDate('" + day + "')"
	err := gm.Repo.Conn.QueryRow(ctx, fmt.Sprintf(`SELECT sum(n), max(mr), countIf(a), countIf(b), countIf(c)
		FROM (SELECT log_id, count() AS n, max(rcv) AS mr, max(rcv <= %d) AS a, max(rcv <= %d AND vol AND asset != '') AS b, max(rcv <= %d AND tup) AS c
		      FROM (SELECT log_id, toUnixTimestamp64Milli(received_at) AS rcv, (%s) AS vol, (%s) AS tup, %s AS asset
		            FROM global_db_activity_logs WHERE toDate(sql_timestamp) = %s)
		      GROUP BY log_id)`, wm, wm, wmT, volumeTypesCond, tupleRowsCond, assetExpr, dayExpr)).
		Scan(&c.n, &c.maxr, &c.all, &c.asset, &c.tuple)
	if err != nil || c.n == 0 {
		return c, err
	}
	err = gm.Repo.Conn.QueryRow(ctx, fmt.Sprintf(`SELECT
		(SELECT sum(events) FROM dash_facts_hourly WHERE toDate(hour) = %[1]s),
		(SELECT sum(events) FROM dash_asset_hourly WHERE toDate(hour) = %[1]s),
		(SELECT sum(events) FROM dash_tuple_hourly WHERE toDate(hour) = %[1]s)`, dayExpr)).Scan(&c.facts, &c.assetSum, &c.tupleSum)
	return c, err
}

// dashReconcileQueue writes the days that do not match to the repair queue (after the lock is checked) and completes the status; cause is the audit's own error.
func (gm *GuardiumManager) dashReconcileQueue(ctx context.Context, r *dashRound, st *dashReconcileStatus, days []string, cause error) error {
	if len(days) > 0 {
		if !r.held(ctx) {
			return errDashLockLost
		}
		for _, day := range days {
			if err := gm.Repo.Conn.Exec(ctx, "INSERT INTO dash_repair_queue (day, marked, reason) VALUES (toDate(?), now64(3), 'reconcile')", day); err != nil {
				delete(dashReconcileState.seen, day) // in the next audit this day first
				for i := range st.Mismatches {
					if st.Mismatches[i].Day == day {
						st.Mismatches[i].Queued = false
					}
				}
				if cause == nil {
					cause = fmt.Errorf("gün %s onarım kuyruğuna yazılamadı: %w", day, err)
				}
				continue
			}
			dashReconcileState.queued[day] = time.Now()
			st.DaysQueued++
		}
	}
	return cause
}

func dashMismatchText(ms []dashReconcileMismatch) string {
	out := ""
	for i, m := range ms {
		if i > 0 {
			out += ", "
		}
		out += fmt.Sprintf("%s ham %d / özet %d", m.Table, m.Raw, m.Summary)
	}
	return out
}

// Whole-day scan (2.0.138). The walk of old days (dashReconcileOlder) is in memory and probes a few days per audit: when the process restarts (every update)
// the walk starts again from the near window, and a day tens of days behind may not be probed for weeks. Lab 2026-12-03: the restore's single INSERT ... SELECT took 65 s,
// wrote the query's START moment as received_at into all rows (now64); the rows became visible part by part, the summary round advanced its cursor with a 20 s safety margin and the
// rows that became visible later (4.2 M of the 6.45 M rows) were left behind the cursor: a deviation no round saw, with no marker. The day 2026-09-07 (outside the audit window by ~85 days)
// showed 2.23 M events on the dashboards and in question answering, 6.45 M in the raw table.
//
// The scan is not expensive: first the monthly (partition) row counts are read from the system.parts header (the raw table is not scanned) and compared with the month's summary total (dash_facts_hourly);
// only the days of the months that do not match (and changed since the last scan) are queried (a month's sql_timestamp partition); days whose day count is not equal to the summary total
// (duplicate row versions also fall here) are put through the exact check (check: the distinct count per log_id, three summaries) and those that do not match are written
// to the repair queue. The exact check's result (day, raw count, cursor, summary total) is kept in memory: an unchanged day is not counted a second time.

// dashAuditSeen: the raw row count and summary total at the moment a month was found consistent.
type dashAuditSeen struct{ raw, facts uint64 }

// dashAuditDay: the raw row count, newest received_at and summary total at the moment a day passed the exact check.
type dashAuditDay struct {
	n, facts uint64
	maxr     int64
}

// dashReconcileAudit: gives the deviating days in the months whose monthly partition counts do not match the summary to the exact check. judged is the result of check's last call
// (whether the day was judged). If the budget or the repair limit is full the remaining days are left to the next audit.
func (gm *GuardiumManager) dashReconcileAudit(ctx context.Context, wm int64, skip map[string]bool, check func(dashReconcileCandidate) (bool, error), judged *bool) error {
	conn := gm.Repo.Conn
	rawMonths := map[string]uint64{}
	rows, err := conn.Query(ctx, `SELECT partition, sum(rows) FROM system.parts WHERE active AND database = currentDatabase() AND table = 'global_db_activity_logs' GROUP BY partition`)
	if err != nil {
		return fmt.Errorf("monthly raw row count: %w", err)
	}
	for rows.Next() {
		var m string
		var n uint64
		if err := rows.Scan(&m, &n); err != nil {
			rows.Close()
			return err
		}
		rawMonths[m] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	factMonths := map[string]uint64{}
	frows, err := conn.Query(ctx, `SELECT toString(toYYYYMM(hour)), sum(events) FROM dash_facts_hourly GROUP BY 1`)
	if err != nil {
		return fmt.Errorf("monthly summary total: %w", err)
	}
	for frows.Next() {
		var m string
		var n uint64
		if err := frows.Scan(&m, &n); err != nil {
			frows.Close()
			return err
		}
		factMonths[m] = n
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return err
	}
	var months []string
	for m, n := range rawMonths {
		if n > 0 && n != factMonths[m] && dashReconcileState.auditMon[m] != (dashAuditSeen{raw: n, facts: factMonths[m]}) {
			months = append(months, m)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(months)))
	for _, m := range months {
		ok, err := gm.dashAuditMonth(ctx, m, wm, skip, check, judged)
		if err != nil {
			return err
		}
		if !ok {
			return nil // the budget or the repair limit is full: the month is handled again in the next audit
		}
		dashReconcileState.auditMon[m] = dashAuditSeen{raw: rawMonths[m], facts: factMonths[m]}
	}
	return nil
}

// dashAuditMonth: compares a month's day counts with the summary and gives the days that do not match (largest difference first) to the exact check. ok: all the days of the month were judged.
func (gm *GuardiumManager) dashAuditMonth(ctx context.Context, month string, wm int64, skip map[string]bool, check func(dashReconcileCandidate) (bool, error), judged *bool) (bool, error) {
	conn := gm.Repo.Conn
	if _, err := strconv.Atoi(month); err != nil {
		return true, nil
	}
	facts := map[string]uint64{}
	frows, err := conn.Query(ctx, fmt.Sprintf(`SELECT toString(toDate(hour)), sum(events) FROM dash_facts_hourly WHERE toYYYYMM(hour) = %s GROUP BY 1`, month))
	if err != nil {
		return false, fmt.Errorf("month %s summary days: %w", month, err)
	}
	for frows.Next() {
		var d string
		var n uint64
		if err := frows.Scan(&d, &n); err != nil {
			frows.Close()
			return false, err
		}
		facts[d] = n
	}
	frows.Close()
	if err := frows.Err(); err != nil {
		return false, err
	}
	rows, err := conn.Query(ctx, fmt.Sprintf(`SELECT toString(d), n, mr, toInt64(dateDiff('day', d, today())) FROM (
		SELECT toDate(sql_timestamp) AS d, count() AS n, max(toUnixTimestamp64Milli(received_at)) AS mr FROM global_db_activity_logs
		WHERE toYYYYMM(sql_timestamp) = %s GROUP BY d) ORDER BY d DESC`, month))
	if err != nil {
		return false, fmt.Errorf("month %s raw days: %w", month, err)
	}
	var cands []dashReconcileCandidate
	for rows.Next() {
		var c dashReconcileCandidate
		var age int64
		if err := rows.Scan(&c.day, &c.n, &c.maxr, &age); err != nil {
			rows.Close()
			return false, err
		}
		c.age = int(age)
		// Near days are within the regular audit's scope; a day not behind the cursor is handled in the next round; a day awaiting repair will be rebuilt anyway.
		if c.age <= dashReconcileRecentDays || c.maxr > wm || skip[c.day] || c.n == facts[c.day] {
			continue
		}
		if a, ok := dashReconcileState.auditDay[c.day]; ok && a == (dashAuditDay{n: c.n, facts: facts[c.day], maxr: c.maxr}) {
			continue // as it stands it has already passed the exact check (e.g. duplicate row versions: the raw row count is greater than the distinct count)
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	gap := func(c dashReconcileCandidate) uint64 {
		if c.n > facts[c.day] {
			return c.n - facts[c.day]
		}
		return facts[c.day] - c.n
	}
	sort.SliceStable(cands, func(i, j int) bool { return gap(cands[i]) > gap(cands[j]) })
	for _, c := range cands {
		cont, err := check(c)
		if err != nil {
			return false, err
		}
		if !cont || !*judged {
			return false, nil
		}
		dashReconcileState.auditDay[c.day] = dashAuditDay{n: c.n, facts: facts[c.day], maxr: c.maxr}
	}
	return true, nil
}
