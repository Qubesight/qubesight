// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// Dashboard pre-computation (checkpoint) layer.
//
// The raw table (global_db_activity_logs) is not scanned on every dashboard request. New rows are summarised in
// slices from a persistent checkpoint, by their received_at stamp (the time they were written to QubeSight), and ADDED to ready-made tables:
//
//	dash_facts_hourly   hourly event/execution/error/response-time/session summaries (with dimensions)
//	dash_objects_daily  the most accessed objects per day
//	dash_errors_daily   the most frequent errors per day
//	dash_slow           the ids of the 15 slowest queries per day
//	dash_sec_hits       the event ids of security detections (pattern/login failure/alarm)
//
// received_at is the write time both in the live stream and in a restore; events with a past date (restored)
// are also seen as new rows and added. Dashboard reads go only to these small tables;
// thanks to the hourly detail, custom date ranges are fast too.

const (
	dashSliceMs = int64(60 * 60 * 1000) // the received_at range processed in one round (1 hour)
)

var dashDDL = []string{
	`CREATE TABLE IF NOT EXISTS dash_checkpoint (k UInt8, watermark Int64, updated DateTime64(3), rows UInt64)
		ENGINE = ReplacingMergeTree(updated) ORDER BY k`,
	`CREATE TABLE IF NOT EXISTS dash_facts_hourly (
		hour DateTime, request_type LowCardinality(String), cls LowCardinality(String), db_user LowCardinality(String),
		client_ip LowCardinality(String), db_name LowCardinality(String), source LowCardinality(String), log_source LowCardinality(String),
		verb LowCardinality(String), succeeded LowCardinality(String), rule LowCardinality(String), policy LowCardinality(String), severity LowCardinality(String),
		events SimpleAggregateFunction(sum, UInt64), execs SimpleAggregateFunction(sum, UInt64),
		rt_n SimpleAggregateFunction(sum, UInt64), rt_sum SimpleAggregateFunction(sum, Float64), rt_max SimpleAggregateFunction(max, Float64),
		b1 SimpleAggregateFunction(sum, UInt64), b2 SimpleAggregateFunction(sum, UInt64), b3 SimpleAggregateFunction(sum, UInt64),
		b4 SimpleAggregateFunction(sum, UInt64), b5 SimpleAggregateFunction(sum, UInt64), b6 SimpleAggregateFunction(sum, UInt64),
		rt_q AggregateFunction(quantilesTDigest(0.5, 0.95, 0.99), Float64), sess AggregateFunction(uniqCombined64, String)
	) ENGINE = AggregatingMergeTree PARTITION BY toYYYYMM(hour)
	ORDER BY (hour, request_type, cls, db_user, client_ip, db_name, source, log_source, verb, succeeded, rule, policy, severity)`,
	// folded: the events QubeSight summary rows ("Summarise", noise management) carry ABOVE the record count (event_count - 1). events = the stored
	// records (integrity checks compare this with the raw row count; it does not change); the real event volume = events + folded = execs (2.0.138: the surplus of every row with event_count > 1; previously only QubeSight summary rows).
	`ALTER TABLE dash_facts_hourly ADD COLUMN IF NOT EXISTS folded SimpleAggregateFunction(sum, UInt64)`,
	`CREATE TABLE IF NOT EXISTS dash_objects_daily (day Date, obj String CODEC(ZSTD(3)), cnt UInt64)
		ENGINE = SummingMergeTree ORDER BY (day, obj)`,
	`CREATE TABLE IF NOT EXISTS dash_errors_daily (day Date, err String CODEC(ZSTD(3)), cnt UInt64)
		ENGINE = SummingMergeTree ORDER BY (day, err)`,
	`CREATE TABLE IF NOT EXISTS dash_slow (day Date, rt Float64, log_id UUID, ts DateTime64(3)) ENGINE = MergeTree ORDER BY (day, rt)`,
	`CREATE TABLE IF NOT EXISTS dash_sec_hits (ts DateTime64(3), log_id UUID, detector LowCardinality(String), db_user LowCardinality(String),
		client_ip LowCardinality(String), rule LowCardinality(String)) ENGINE = MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (detector, ts)`,
	// Pattern detection hits marked as false positives (analysis_feedback.go): moved from the hit table to here, and they return when the mark is undone.
	// fb_id: PostgreSQL threat_signal_feedback.id; qh: normalizedQueryHash(sql_query).
	`CREATE TABLE IF NOT EXISTS qs_sec_hits_suppressed (fb_id Int64, ts DateTime64(3), log_id UUID, detector LowCardinality(String), db_user LowCardinality(String),
		client_ip LowCardinality(String), rule LowCardinality(String), qh UInt64) ENGINE = MergeTree ORDER BY (fb_id, detector, ts)`,
	dashRepairQueueDDL,
	dashDimsDDL,
}

var dashTables = []string{"dash_facts_hourly", "dash_dims_hourly", "dash_objects_daily", "dash_errors_daily", "dash_slow", "dash_sec_hits", "dash_object_access", "dash_asset_hourly", "dash_tuple_hourly"}

type dashStatus struct {
	Ready     bool
	Watermark int64 // the last processed received_at (ms)
	Lag       int64 // the received_at range not yet processed (ms), approximate
	Rows      uint64
	Err       string
}

var (
	dashRefreshMu  sync.Mutex
	dashStatusVal  atomic.Value // dashStatus
	dashStarted    atomic.Bool
	dashTablesDone atomic.Bool
)

func currentDashStatus() dashStatus {
	if v, ok := dashStatusVal.Load().(dashStatus); ok {
		return v
	}
	return dashStatus{}
}

func (gm *GuardiumManager) ensureDashTables(ctx context.Context) error {
	if dashTablesDone.Load() {
		return nil
	}
	for _, ddl := range append(append([]string{}, dashDDL...), assuranceDashDDL...) {
		if err := gm.Repo.Conn.Exec(ctx, ddl); err != nil {
			return err
		}
	}
	dashTablesDone.Store(true)
	return nil
}

// dashLoopControl is the stop switches of the running pre-computation loop (StopDashRollup).
type dashLoopControl struct {
	stop   chan struct{}      // once closed no new slice is started and the loop ends at the end of the round
	cancel context.CancelFunc // interrupts the running query (when the wait time expires)
	done   chan struct{}      // closed when the loop ends
}

var (
	dashLoopMu  sync.Mutex
	dashLoopCtl *dashLoopControl
)

// dashStopKey: the loop's stop channel in the round context; dashStopRequested reads it.
type dashStopKey struct{}

// dashStopRequested: the process is shutting down; no new slice or repair is started.
func dashStopRequested(ctx context.Context) bool {
	ch, _ := ctx.Value(dashStopKey{}).(chan struct{})
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// StartDashRollup starts the pre-computation loop (once per process).
func (gm *GuardiumManager) StartDashRollup() {
	if gm == nil || gm.Repo == nil || !dashStarted.CompareAndSwap(false, true) {
		return
	}
	root, cancel := context.WithCancel(context.Background())
	ctl := &dashLoopControl{stop: make(chan struct{}), cancel: cancel, done: make(chan struct{})}
	dashLoopMu.Lock()
	dashLoopCtl = ctl
	dashLoopMu.Unlock()
	go func() {
		defer close(ctl.done)
		for {
			ctx, cancelRound := context.WithTimeout(context.WithValue(root, dashStopKey{}, ctl.stop), dashRoundTimeout)
			if err := gm.dashRefresh(ctx); err != nil {
				log.Printf("[dash-rollup] refresh error: %v", err)
				// Losing the lock is not this replica's fault: the replica that took the lock now runs the summary (this replica's state stays as in the rounds where it could not take the lock).
				if !errors.Is(err, errDashLockLost) {
					st := currentDashStatus()
					st.Err = err.Error()
					dashStatusVal.Store(st)
				}
			}
			cancelRound()
			select {
			case <-ctl.stop:
				return
			case <-time.After(45 * time.Second):
			}
		}
	}()
}

// StopDashRollup stops the pre-computation loop when the process shuts down: no new slice is started and the running slice is waited for (4/5 of wait). If it does not finish
// the query is interrupted; the days of the half slice are written to repair with a context independent of the round (the remaining 1/5). If they cannot be written the in-flight slice record does
// the same job at the next startup. It returns true if the loop finished in time.
func (gm *GuardiumManager) StopDashRollup(wait time.Duration) bool {
	dashLoopMu.Lock()
	ctl := dashLoopCtl
	dashLoopCtl = nil
	dashLoopMu.Unlock()
	if ctl == nil {
		return true
	}
	close(ctl.stop)
	finished := func() bool {
		select {
		case <-ctl.done:
			return true
		case <-time.After(wait * 4 / 5):
		}
		log.Printf("[dash-rollup] the running slice did not finish within %s; cutting the query (the days of the half slice are queued for repair)", (wait * 4 / 5).Round(time.Second))
		ctl.cancel()
		select {
		case <-ctl.done:
			return true
		case <-time.After(wait / 5):
			return false
		}
	}()
	ctl.cancel()
	if finished {
		dashStarted.Store(false)
	}
	return finished
}

// ResetDashRollup deletes the pre-computations and the checkpoint (log deletion / rebuild).
func (gm *GuardiumManager) ResetDashRollup(ctx context.Context) error {
	dashRefreshMu.Lock()
	defer dashRefreshMu.Unlock()
	if err := gm.ensureDashTables(ctx); err != nil {
		return err
	}
	for _, t := range append([]string{"dash_checkpoint", "dash_tuple_wm", "dash_repair_queue"}, dashTables...) {
		if err := gm.Repo.Conn.Exec(ctx, "TRUNCATE TABLE "+t); err != nil {
			return err
		}
	}
	for _, k := range []string{dashInflightMain, dashInflightTuple} {
		if err := gm.dashClearInflight(ctx, k); err != nil {
			return err
		}
	}
	dashReconcileReset()
	dashStatusVal.Store(dashStatus{})
	dashCacheClear()
	return nil
}

func dashCacheClear() {
	dashCacheMu.Lock()
	dashCacheStore = map[string]dashCacheEntry{}
	dashCacheMu.Unlock()
}

// dashRefresh: adds the rows that came after the checkpoint to the summary tables; then feeds the activity bucket summary up to the main cursor and (every half hour)
// compares the summaries with the raw table. All three run under the same single-writer lock, with the lock checked before every write.
func (gm *GuardiumManager) dashRefresh(ctx context.Context) error {
	if !dashRefreshMu.TryLock() {
		return nil // another refresh is running
	}
	defer dashRefreshMu.Unlock()
	// A restore of the summary tables fills them with the backup's own state; rows added in between would be counted twice.
	if restoreHold(ctx, gm.getDB(), "dashboard rollup") {
		return nil
	}
	// If another control-plane instance (e.g. the new version running side by side during an update) is computing the same summary, this round is skipped.
	lock, ok, lockErr := clusterTryLockFenced(ctx, gm.getDB(), lockDashRollup)
	if lockErr != nil {
		return lockErr
	}
	if !ok {
		return nil
	}
	defer lock.Release()
	r := &dashRound{fence: lock.Alive}
	if err := gm.ensureDashTables(ctx); err != nil {
		return err
	}
	err := gm.dashMainRound(ctx, r)
	// The activity bucket summary (the excessive Guardium activity detector) is INDEPENDENT of the main summaries: it has its own cursor, is resumable and time-boxed; its error or long-running
	// backfill does not stop the dashboards from updating. It runs after the main round (while the locks are still held); its cursor does not pass the main cursor.
	if !r.lost && !r.skipTuple {
		gm.tupleCatchUpRound(ctx, r)
	}
	if err == nil && !r.lost && currentDashStatus().Ready {
		gm.dashReconcileMaybe(ctx, r)
		gm.dimsBackfillRound(ctx, r)
	}
	return err
}

// dashCheckpoint is the main summary's cursor (the last processed received_at, ms) and the processed row count; 0: not started yet. A read ERROR is reported separately: if a failed
// read were counted as "not started yet" the round would restart from the raw table's oldest row and everything would be counted twice.
func (gm *GuardiumManager) dashCheckpoint(ctx context.Context) (int64, uint64, error) {
	var wm int64
	var rows uint64
	err := gm.Repo.Conn.QueryRow(ctx, "SELECT watermark, rows FROM dash_checkpoint FINAL ORDER BY updated DESC LIMIT 1").Scan(&wm, &rows)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	return wm, rows, err
}

// dashMainRound: the incremental round of the main summaries (under dashRefresh's locks).
func (gm *GuardiumManager) dashMainRound(ctx context.Context, r *dashRound) error {
	conn := gm.Repo.Conn
	// The facts query classifies commands with joinGet() on the sentence lookup tables. On a fresh install nothing has
	// created them yet (only a restore or a report did), and ClickHouse rejects the whole query when a table is missing:
	// the dashboards would stay on "loading" forever.
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		return err
	}

	wm, rows, err := gm.dashCheckpoint(ctx)
	if err != nil {
		r.skipTuple = true
		return fmt.Errorf("özet imleci okunamadı: %w", err)
	}
	if err := gm.assuranceBackfill(ctx, wm); err != nil {
		log.Printf("[dash-rollup] could not backfill the assurance summaries: %v", err)
	}

	// If the raw table was emptied (including manual deletion) the old summaries are invalid: rebuild from scratch. If the measurement cannot be read it is NOT counted as empty (the summaries would be deleted).
	var rawParts uint64
	if err := conn.QueryRow(ctx, "SELECT sum(rows) FROM system.parts WHERE active AND database = currentDatabase() AND table = 'global_db_activity_logs'").Scan(&rawParts); err != nil {
		r.skipTuple = true
		return fmt.Errorf("ham tablo boyutu okunamadı: %w", err)
	}
	if rawParts == 0 && wm > 0 {
		log.Printf("[dash-rollup] the raw table is empty; resetting the summaries")
		dashRefreshMu.Unlock()
		err := gm.ResetDashRollup(ctx)
		dashRefreshMu.Lock()
		if err != nil {
			return err
		}
		wm, rows = 0, 0
	}

	if err := gm.xssPatternBackfill(ctx); err != nil {
		log.Printf("[dash-rollup] could not mark the repair for XSS hits (will retry in the next round): %v", err)
	}
	if err := gm.secPatternsBackfill(ctx, wm); err != nil {
		log.Printf("[dash-rollup] could not mark the repair for pattern detections (2.0.80) (will retry in the next round): %v", err)
	}
	if err := gm.loginFailedBackfill(ctx, wm); err != nil {
		log.Printf("[dash-rollup] could not mark the repair for failed login summaries (will retry in the next round): %v", err)
	}
	if err := gm.sessionDimsBackfill(ctx, wm); err != nil {
		log.Printf("[dash-rollup] could not mark the repair for the session login summary dimensions (will retry in the next round): %v", err)
	}
	if err := gm.foldedAllBackfill(ctx, wm); err != nil {
		log.Printf("[dash-rollup] could not mark the repair for the summary volume of event_count>1 rows (will retry in the next round): %v", err)
	}
	if err := gm.commandClassBackfill(ctx, wm); err != nil {
		log.Printf("[dash-rollup] %v (will retry in the next round)", err)
	}

	// If the previous round stopped in the middle of a slice (crash, SIGKILL, connection loss) the slice may have written some summaries: its days are written to repair.
	// If they cannot be written the incremental round does not start (the same slice would be rewritten and counted twice).
	if err := gm.dashInflightRecover(ctx, r, dashInflightMain, "slice_interrupted", wm); err != nil {
		return err
	}
	if wmT, err := gm.tupleWatermark(ctx); err != nil {
		r.skipTuple = true
	} else if err := gm.dashInflightRecover(ctx, r, dashInflightTuple, "tuple_slice_interrupted", wmT); err != nil {
		log.Printf("[dash-rollup] activity bucket: %v (this round was skipped)", err)
		r.skipTuple = true
	}

	// If the live <-> archive merge deleted live rows, the summaries of those days are rebuilt from the raw table (dash_repair.go); before the incremental round, up to the cursor bound at the start of this round.
	if err := gm.dashRepairQueued(ctx, r, wm); err != nil {
		if errors.Is(err, errDashLockLost) {
			return err
		}
		log.Printf("[dash-rollup] summary repair could not finish (the mark stays, will retry in the next round): %v", err)
	}

	bound := gm.dashBound(ctx)
	var minR, maxR int64
	if err := conn.QueryRow(ctx, `SELECT coalesce(min(toUnixTimestamp64Milli(received_at)), 0), coalesce(max(toUnixTimestamp64Milli(received_at)), 0)
		FROM global_db_activity_logs WHERE toUnixTimestamp64Milli(received_at) > ? AND toUnixTimestamp64Milli(received_at) <= ?`, wm, bound).Scan(&minR, &maxR); err != nil {
		return err
	}
	if maxR == 0 {
		dashStatusVal.Store(dashStatus{Ready: true, Watermark: wm, Rows: rows})
		return nil
	}
	lo := wm
	if minR-1 > lo {
		lo = minR - 1
	}
	total := maxR - lo
	stored := wm // the recorded cursor (the in-flight slice record is written with this)
	for lo < maxR {
		// If little time is left in the round or the process is stopping, no new slice is started: a slice that is interrupted asks for repair, the remaining range goes to the next round.
		if !r.canStart(ctx) {
			log.Printf("[dash-rollup] %s: the remaining range is left for the next round (cursor %d, remaining %s)", r.stopReason(ctx), stored, (time.Duration(maxR-lo) * time.Millisecond).Round(time.Second))
			dashStatusVal.Store(dashStatus{Ready: false, Watermark: stored, Lag: maxR - stored, Rows: rows})
			return nil
		}
		if !r.held(ctx) {
			return errDashLockLost
		}
		hi := lo + dashAdapt.step
		if hi > maxR {
			hi = maxR
		}
		if err := gm.dashSetInflight(ctx, dashInflightMain, stored, lo, hi); err != nil {
			return fmt.Errorf("süren dilim kaydı yazılamadı (dilime başlanmadı): %w", err)
		}
		started := time.Now()
		n, err := gm.dashSlice(chmem.WithLevel(ctx, dashAdapt.level), lo, hi)
		if err != nil {
			// A half-finished slice may have written some summaries (the statements run in order); if repeated it would be counted twice. The slice's days are rebuilt from the raw table up to the cursor
			// (lo), then the slice is processed from the start.
			uerr := gm.dashUndoSlice(ctx, r, "slice_retry", lo, hi)
			var merr *dashMarkError
			switch {
			case errors.As(uerr, &merr):
				return fmt.Errorf("dilim %d-%d: %w (yarım dilimin günleri onarıma işaretlenemedi: %v; süren dilim kaydı sonraki turun başında yeniden işaretler)", lo, hi, err, merr.err)
			case uerr != nil:
				return fmt.Errorf("dilim %d-%d: %w (yarım dilimin günleri onarıma işaretlendi, onarım sonraki turda: %v)", lo, hi, err, uerr)
			}
			if chmem.IsMemoryErr(err) && dashAdapt.shrink() {
				log.Printf("[dash-rollup] ClickHouse memory limit: slice reduced to %s, memory tier %d (the job does not fail, it continues with smaller parts)",
					time.Duration(dashAdapt.step)*time.Millisecond, dashAdapt.level)
				continue
			}
			return fmt.Errorf("dilim %d-%d: %w", lo, hi, err)
		}
		r.lastSlice = time.Since(started)
		dashAdapt.succeeded()
		rows += n
		if err := gm.dashCommitSlice(ctx, r, lo, hi, func(wctx context.Context) error {
			return conn.Exec(wctx, "INSERT INTO dash_checkpoint (k, watermark, updated, rows) VALUES (1, ?, now64(3), ?)", hi, rows)
		}, dashInflightMain, "checkpoint_failed"); err != nil {
			return err
		}
		gm.dashMarkRewrites(ctx, lo, hi, "rewrite")
		lo, stored = hi, hi
		dashStatusVal.Store(dashStatus{Ready: false, Watermark: hi, Lag: maxR - hi, Rows: rows})
		if total > 2*dashSliceMs {
			log.Printf("[dash-rollup] progress: %.0f%%", 100*float64(hi-(maxR-total))/float64(total))
		}
	}
	dashStatusVal.Store(dashStatus{Ready: true, Watermark: maxR, Rows: rows})
	dashCacheClear()
	return nil
}

// dashRoundTimeout: the longest duration of a summary round. dashSliceReserve: if less than this (or three times the last slice) is left to the end of the round, no new slice is
// started. dashMarkTimeout: the repair markers, the in-flight slice record and the cursor are written with a context INDEPENDENT of the round, for at most this long (so that the marker of a slice cut off because the round's time ran out
// or the process was stopped can also be written).
const (
	dashRoundTimeout = 30 * time.Minute
	dashMarkTimeout  = 30 * time.Second
)

var dashSliceReserve = 2 * time.Minute // tests shorten it

// dashRound is the shared state of a summary round: the check of the single-writer lock (fencing), the last slice's duration.
type dashRound struct {
	fence     func(context.Context) error // nil: no lock (a single replica or a direct call); always counted as held
	lost      bool                        // the lock was lost in this round: no more cursors, in-flight slice records or summaries are written
	skipTuple bool                        // the activity bucket does not run this round (its cursor or in-flight slice record could not be read)
	lastSlice time.Duration
}

// errDashLockLost: the single-writer lock was lost while the round was running (the PostgreSQL session dropped, Patroni changed the leader ...); another replica may have taken over.
var errDashLockLost = errors.New("tek yazıcı kilidi kaybedildi (PostgreSQL oturumu koptu ya da başka bir kopya devraldı); tur bırakıldı")

// held: whether the lock is still in this round. The check is made in the same (pinned) PostgreSQL session with a short context independent of the round; if it cannot be checked the lock
// is counted as lost (conservative: at worst the slice is repaired unnecessarily, never counted twice).
func (r *dashRound) held(ctx context.Context) bool {
	if r == nil || r.fence == nil {
		return true
	}
	if r.lost {
		return false
	}
	fctx, cancel := dashDetached(ctx, 10*time.Second)
	defer cancel()
	if err := r.fence(fctx); err != nil {
		r.lost = true
		log.Printf("[dash-rollup] the single-writer lock was lost: %v", err)
		return false
	}
	return true
}

// canStart: whether a new slice (or audit day) can be started: the process is not stopping and there is enough time left until the end of the round.
func (r *dashRound) canStart(ctx context.Context) bool {
	if ctx.Err() != nil || dashStopRequested(ctx) {
		return false
	}
	dl, ok := ctx.Deadline()
	if !ok {
		return true
	}
	need := dashSliceReserve
	if r != nil && 3*r.lastSlice > need {
		need = 3 * r.lastSlice
	}
	return time.Until(dl) > need
}

func (r *dashRound) stopReason(ctx context.Context) string {
	if dashStopRequested(ctx) {
		return "süreç duruyor"
	}
	return "tur süresi azaldı"
}

// dashDetached: a context bounded by d, independent of the round's cancellation and duration (the context values, e.g. the memory tier, are kept).
func dashDetached(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// In-flight slice record (dash_meta): before a slice starts "cursor:lo:hi" is written (cursor: the cursor recorded when the slice starts; 0 in the first slice, smaller than lo
// when a gap is skipped). If the round stops without finishing the slice (crash, SIGKILL, connection loss) the slice may have written some summaries and the cursor stays in place: at the start of the next
// round, if the recorded cursor is still the same, the slice's days are written to repair and rebuilt up to the cursor (dashInflightRecover). If the cursor advanced (the slice
// completed) or was changed in another way (reset, restore) the record is stale.
const (
	dashInflightMain  = "dash_inflight"
	dashInflightTuple = "tuple_inflight"
)

func (gm *GuardiumManager) dashSetInflight(ctx context.Context, key string, base, lo, hi int64) error {
	return gm.Repo.Conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES (?, ?)", key, fmt.Sprintf("%d:%d:%d", base, lo, hi))
}

func (gm *GuardiumManager) dashClearInflight(ctx context.Context, key string) error {
	return gm.Repo.Conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES (?, '')", key)
}

// dashInflight reads the in-flight slice record; ok=false: no record or it was cleared.
func (gm *GuardiumManager) dashInflight(ctx context.Context, key string) (base, lo, hi int64, ok bool, err error) {
	var v string
	err = gm.Repo.Conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, 0, false, err
	}
	if _, perr := fmt.Sscanf(v, "%d:%d:%d", &base, &lo, &hi); perr != nil {
		return 0, 0, 0, false, nil
	}
	return base, lo, hi, true, nil
}

// dashInflightRecover: if the in-flight slice record left from the previous round was not completed (the cursor stayed at its value when the slice started) the slice's days are written to repair
// (the repair rebuilds up to the cursor, the incremental round adds the remaining rows). The record is cleared after the marker is written.
func (gm *GuardiumManager) dashInflightRecover(ctx context.Context, r *dashRound, key, reason string, cursor int64) error {
	base, lo, hi, ok, err := gm.dashInflight(ctx, key)
	if err != nil {
		return fmt.Errorf("süren dilim kaydı okunamadı: %w", err)
	}
	if !ok || base != cursor || hi <= cursor {
		return nil
	}
	if err := gm.dashMarkSlice(ctx, r, reason, key, lo, hi); err != nil {
		return fmt.Errorf("yarıda kalan dilim %d-%d onarıma işaretlenemedi: %w", lo, hi, err)
	}
	log.Printf("[dash-rollup] the previous round stopped before finishing slice %s (%d-%d) (cursor %d): the days of the slice were queued for repair", key, lo, hi, cursor)
	return nil
}

// dashMarkError: the half slice's days COULD NOT be written to the repair queue.
type dashMarkError struct{ err error }

func (e *dashMarkError) Error() string { return "onarım işareti yazılamadı: " + e.err.Error() }
func (e *dashMarkError) Unwrap() error { return e.err }

// dashMarkSlice writes the days of the rows in the (lo, hi] slice to the repair queue; with a context independent of the round (the round's time may have expired or the process
// may be stopping). If the lock is still held the in-flight slice record (key) is cleared; if the lock was lost the record belongs to the new writer, it is not touched.
// The queue is append-only: a round that lost the lock can also safely leave a marker, the lock holder does the repair.
func (gm *GuardiumManager) dashMarkSlice(ctx context.Context, r *dashRound, reason, key string, lo, hi int64) error {
	mctx, cancel := dashDetached(ctx, dashMarkTimeout)
	defer cancel()
	if err := gm.markDashRepair(chmem.Idempotent(chmem.WithLevel(mctx, chmem.MaxLevel)), reason, dashSliceCond(lo, hi)); err != nil {
		return &dashMarkError{err}
	}
	if key != "" && r.held(ctx) {
		if err := gm.dashClearInflight(mctx, key); err != nil {
			log.Printf("[dash-rollup] could not clear the running slice record (the next round repairs the days once more): %v", err)
		}
	}
	return nil
}

// dashCommitSlice advances the cursor of a written slice (write). The lock is checked first: if the lock was lost another replica may be processing the same slice;
// the cursor is not written, the slice's days are left to repair. If the cursor cannot be written either (the slice was written but the cursor did not advance: the next round would
// rewrite the same slice) the days are written to repair. The cursor is written with a context independent of the round: even if the round's time expires right after the slice finishes the record is not lost.
func (gm *GuardiumManager) dashCommitSlice(ctx context.Context, r *dashRound, lo, hi int64, write func(context.Context) error, key, reason string) error {
	if !r.held(ctx) {
		if merr := gm.dashMarkSlice(ctx, r, "lock_lost", "", lo, hi); merr != nil {
			return fmt.Errorf("dilim %d-%d: %w (dilimin günleri onarıma işaretlenemedi: %v)", lo, hi, errDashLockLost, merr)
		}
		return fmt.Errorf("dilim %d-%d: %w; imleç yazılmadı, dilimin günleri onarıma bırakıldı", lo, hi, errDashLockLost)
	}
	wctx, cancel := dashDetached(ctx, dashMarkTimeout)
	defer cancel()
	if err := write(wctx); err != nil {
		if merr := gm.dashMarkSlice(ctx, r, reason, key, lo, hi); merr != nil {
			return fmt.Errorf("dilim %d-%d imleci yazılamadı: %w (dilimin günleri de işaretlenemedi: %v; süren dilim kaydı sonraki turun başında yeniden işaretler)", lo, hi, err, merr)
		}
		return fmt.Errorf("dilim %d-%d imleci yazılamadı (dilimin günleri onarıma yazıldı): %w", lo, hi, err)
	}
	return nil
}

// dashMinSliceMs is the smallest size of a slice shrunk because of the memory limit.
const dashMinSliceMs = int64(1000)

// dashAdaptive is the summary round's slice size and memory tier: when it hits the memory limit the slice drops to a quarter and the tier rises (chmem); after
// successive successful slices it grows again. The next round starts with the same setting (so that every round does not first wait for the big slice to fail). Used only under the summary
// round's lock.
type dashAdaptive struct {
	step  int64
	level int
	ok    int
}

var (
	dashAdapt  = dashAdaptive{step: dashSliceMs}
	tupleAdapt = dashAdaptive{step: dashSliceMs}
)

// shrink shrinks the slice and raises the tier; false if both are at the bottom.
func (a *dashAdaptive) shrink() bool {
	if a.step <= dashMinSliceMs && a.level >= chmem.MaxLevel {
		return false
	}
	a.ok = 0
	if a.level < chmem.MaxLevel {
		a.level++
	}
	a.step /= 4
	if a.step < dashMinSliceMs {
		a.step = dashMinSliceMs
	}
	return true
}

// succeeded: after four successful slices the slice doubles; when it returns to the ordinary size the tier drops by one.
func (a *dashAdaptive) succeeded() {
	if a.step >= dashSliceMs && a.level == 0 {
		return
	}
	if a.ok++; a.ok < 4 {
		return
	}
	a.ok = 0
	if a.step < dashSliceMs {
		a.step *= 2
		if a.step > dashSliceMs {
			a.step = dashSliceMs
		}
		return
	}
	a.level--
}

// dashUndoSlice writes the days of a slice left half-done to the repair queue (with a context independent of the round, dashMarkSlice) and rebuilds up to the cursor (lo) from the raw table.
// *dashMarkError: the marker COULD NOT be written (the in-flight slice record retries at the start of the next round). Another error: the marker is in the queue, the repair
// could not be done or was not done in this round (the lock was lost, the round time expired, the process is stopping); the next round repairs it (dash_repair.go). nil: the days were repaired,
// the slice can be processed from the start.
func (gm *GuardiumManager) dashUndoSlice(ctx context.Context, r *dashRound, reason string, lo, hi int64) error {
	if err := gm.dashMarkSlice(ctx, r, reason, dashInflightMain, lo, hi); err != nil {
		return err
	}
	if !r.held(ctx) {
		return errDashLockLost
	}
	if ctx.Err() != nil || dashStopRequested(ctx) {
		return fmt.Errorf("onarım sonraki turda (%s)", r.stopReason(ctx))
	}
	return gm.dashRepairQueued(chmem.WithLevel(ctx, chmem.MaxLevel), r, lo)
}

// dashSliceCond is the condition of the raw rows to be processed in the (lo, hi] received_at range. Session rows can be rewritten (the same log_id, a new version): those with a previous version
// are not counted again. The main summaries and the activity bucket summary share the same condition.
func dashSliceCond(lo, hi int64) string {
	return fmt.Sprintf(`toUnixTimestamp64Milli(received_at) > %d AND toUnixTimestamp64Milli(received_at) <= %d
		AND (request_type != 'SESSION_CONNECT' OR log_id NOT IN (SELECT log_id FROM global_db_activity_logs WHERE request_type = 'SESSION_CONNECT' AND toUnixTimestamp64Milli(received_at) <= %d))`, lo, hi, lo)
}

// Rows rewritten in place (the 2026-11-17 incident). The raw table is ReplacingMergeTree(received_at) ORDER BY (sql_timestamp, log_id): a path (completing an archive
// row backfillEnrichment, error event repair, enriching a live row with the archive, reprocessing the same file ...) rewrites the same
// event with the same id and a newer received_at. The new version appears in a later slice of the incremental round and would be added to the summaries A SECOND TIME
// (the summaries are additive, the old version's count cannot be undone): in the lab in 43 days the dashboard showed 22,791 errors, the raw distinct events were 10,999.
//
// The fix is in the consumer, the writers need not be known one by one: after each slice, the days of the keys seen with more than one version, from the (non-real-time) rows in the slice up to the cursor,
// are written to the repair queue (reason 'rewrite'); the repair rebuilds the day from the raw table with the newest version per log_id (dashRepairCond). If the old version was merged in the background and disappeared (a single row by the time the new version is seen) this check cannot see it:
// that case is caught by the regular audit's "last written days" step (dash_reconcile.go). The update of session rows (SESSION_CONNECT) is handled separately in the slice
// condition, so it is not counted here. Real-time rows (event time within an hour of the write time) do not enter the set: it keeps the slice set small in a busy
// live stream; the regular audit also catches the duplicate writes of the live path.
func dashRewriteMarkSQL(lo, hi int64, reason string) string {
	return fmt.Sprintf(`INSERT INTO dash_repair_queue (day, marked, reason)
		SELECT DISTINCT toDate(ts), now64(3), '%[3]s' FROM (
			SELECT sql_timestamp AS ts, log_id FROM global_db_activity_logs
			WHERE toUnixTimestamp64Milli(received_at) <= %[2]d AND request_type != 'SESSION_CONNECT'
			  AND (sql_timestamp, log_id) IN (
			      SELECT sql_timestamp, log_id FROM global_db_activity_logs
			      WHERE toUnixTimestamp64Milli(received_at) > %[1]d AND toUnixTimestamp64Milli(received_at) <= %[2]d
			        AND request_type != 'SESSION_CONNECT' AND sql_timestamp < received_at - INTERVAL 1 HOUR)
			GROUP BY ts, log_id HAVING count() > 1)`, lo, hi, reason)
}

// dashSessionDimsTuple: the session-open row's dimensions in the summary (dash_facts_hourly); if they differ in the two versions the summary stayed with the old version.
const dashSessionDimsTuple = "concat(toString(db_user), char(31), toString(client_ip), char(31), toString(db_name), char(31), toString(log_source), char(31), toString(verb), char(31), toString(succeeded), char(31), toString(source))"

// dashSessionRewriteMarkSQL: session-open rows are rewritten (the same log_id, a new received_at: user, client address, database filled in later -
// enrichment of Guardium session fields in restored archive days). The incremental round adds a session only with its first version (dashSliceCond); if the new version
// changed the summary dimensions (user, client ...) it writes the day to repair, and the repair rebuilds with the newest version (dashRepairCond). Rewrites whose dimensions stay the same
// (like the session end time) do not change the count or the dimensions: no marker is written.
func dashSessionRewriteMarkSQL(lo, hi int64, reason string) string {
	return fmt.Sprintf(`INSERT INTO dash_repair_queue (day, marked, reason)
		SELECT DISTINCT toDate(ts), now64(3), '%[3]s' FROM (
			SELECT any(sql_timestamp) AS ts, log_id FROM global_db_activity_logs
			WHERE request_type = 'SESSION_CONNECT' AND toUnixTimestamp64Milli(received_at) <= %[2]d
			  AND (sql_timestamp, log_id) IN (
			      SELECT sql_timestamp, log_id FROM global_db_activity_logs
			      WHERE toUnixTimestamp64Milli(received_at) > %[1]d AND toUnixTimestamp64Milli(received_at) <= %[2]d AND request_type = 'SESSION_CONNECT')
			GROUP BY log_id HAVING uniqExact(%[4]s) > 1)`, lo, hi, reason, dashSessionDimsTuple)
}

// dashMarkRewrites: writes the days of the rewritten rows in the (lo, hi] slice to the repair queue. An error does not break the slice (the summary was already written);
// the day is caught in the regular audit.
func (gm *GuardiumManager) dashMarkRewrites(ctx context.Context, lo, hi int64, reason string) {
	if err := gm.Repo.Conn.Exec(ctx, dashRepairQueueDDL); err != nil {
		log.Printf("[dash-rollup] could not check the rewritten rows (%d-%d): %v", lo, hi, err)
		return
	}
	if err := gm.Repo.Conn.Exec(chmem.Idempotent(ctx), dashRewriteMarkSQL(lo, hi, reason)); err != nil {
		log.Printf("[dash-rollup] could not check the rewritten rows (%d-%d; the regular check catches it): %v", lo, hi, err)
	}
	if err := gm.Repo.Conn.Exec(chmem.Idempotent(ctx), dashSessionRewriteMarkSQL(lo, hi, reason)); err != nil {
		log.Printf("[dash-rollup] could not check the rewritten session rows (%d-%d; the regular check catches it): %v", lo, hi, err)
	}
}

// dashSlice: adds the (lo, hi] received_at range to the summary tables; returns the number of rows processed.
func (gm *GuardiumManager) dashSlice(ctx context.Context, lo, hi int64) (uint64, error) {
	n, err := gm.dashInsertCond(ctx, dashSliceCond(lo, hi))
	if err != nil || n == 0 {
		return n, err
	}
	// The days of the login-failure exceptions whose pair was counted as "unpaired" in an earlier slice are repaired (login_failed.go).
	if err := gm.Repo.Conn.Exec(ctx, loginPairRepairSQL(dashSliceCond(lo, hi), lo)); err != nil {
		return 0, fmt.Errorf("giriş hatası eş onarımı: %w", err)
	}
	return n, nil
}

// xssPatternBackfill: the XSS pattern was narrowed (2.0.75: editor tab names such as "<Script.sql>" are not hits). The days of the hits written with the old pattern
// are written to the repair queue once; the repair rebuilds those days' summaries (hits included) from the raw table, or from the locked files if it is an archive day, with the
// new pattern (dash_repair.go). The day list is taken from the hit table: the hit's raw row may have dropped out of the hot tier.
func (gm *GuardiumManager) xssPatternBackfill(ctx context.Context) error {
	conn := gm.Repo.Conn
	var done string
	_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = 'xss_pattern_v2'").Scan(&done)
	if done == "1" {
		return nil
	}
	if err := conn.Exec(ctx, dashRepairQueueDDL); err != nil {
		return err
	}
	if err := conn.Exec(ctx, "INSERT INTO dash_repair_queue SELECT DISTINCT toDate(ts), now64(3), 'xss_pattern_v2' FROM dash_sec_hits WHERE detector = 'xss'"); err != nil {
		return err
	}
	return conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES ('xss_pattern_v2', '1')")
}

// secPatternsBackfill (2.0.80): the XSS decision moved to libinjection (the candidate pattern is broader, the decision more accurate), sqli_data/sqli_probing no longer count the
// constant UNION columns with aliases, data_tampering no longer counts temporary tables. The days written to the repair queue once: the days of these detectors' old hits
// (from the hit table: archive days included) and the hot days carrying a new XSS candidate (the new definition
// may find payloads the old pattern missed). In archive days, payloads that the old pattern never flagged are not searched for automatically (those days are not in the hit table).
func (gm *GuardiumManager) secPatternsBackfill(ctx context.Context, wm int64) error {
	const key = "sec_patterns_v3"
	conn := gm.Repo.Conn
	var done string
	_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = ?", key).Scan(&done)
	if done == "1" {
		return nil
	}
	if err := conn.Exec(ctx, dashRepairQueueDDL); err != nil {
		return err
	}
	if err := conn.Exec(ctx, "INSERT INTO dash_repair_queue SELECT DISTINCT toDate(ts), now64(3), ? FROM dash_sec_hits WHERE detector IN ('xss', 'sqli_data', 'sqli_probing', 'data_tampering')", key); err != nil {
		return err
	}
	if wm > 0 {
		quoted := make([]string, len(xssHints))
		for i, h := range xssHints {
			quoted[i] = "'" + strings.ReplaceAll(h, "'", `\'`) + "'"
		}
		where := "toUnixTimestamp64Milli(received_at) <= ? AND " + secSQLScope + " AND multiSearchAnyCaseInsensitive(sql_query, [" + strings.Join(quoted, ",") + "]) AND match(sql_query, ?)"
		if err := gm.markDashRepair(ctx, key, where, wm, xssCandidatePattern); err != nil {
			return err
		}
	}
	return conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES (?, '1')", key)
}

// loginFailedBackfill: the failed-login definition widened (v1: unpaired Guardium LOGIN_FAILED exceptions are also counted; the derived
// 'LOGIN_FAILED' request_type in the summary table). Of the last loginFailedBackfillDays days summarised by the old version, those containing such exceptions are written once to the
// repair queue; the summary round rebuilds them from the raw table (dash_repair.go: persistent, resumable, repeatable).
// If the cursor has not started yet (a new install or a reset) everything will already be summarised with the new definition.
func (gm *GuardiumManager) loginFailedBackfill(ctx context.Context, wm int64) error {
	conn := gm.Repo.Conn
	var done string
	_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = 'login_failed_v1'").Scan(&done)
	if done == "1" {
		return nil
	}
	if wm > 0 {
		where := fmt.Sprintf("sql_timestamp >= now() - INTERVAL %d DAY AND toUnixTimestamp64Milli(received_at) <= ? AND %s", loginFailedBackfillDays, loginFailedExc)
		if err := gm.markDashRepair(ctx, "login_failed_v1", where, wm); err != nil {
			return err
		}
	}
	return conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES ('login_failed_v1', '1')")
}

// foldedAllBackfill (2.0.138): an "event" is a single measure on a screen: the execution count (sum(event_count)). The summary's folded column carried only the surplus of QubeSight "Summarise" rows;
// the DB_ACCESS rows Guardium aggregated itself (event_count > 1, e.g. a restored archive) were counted as one event in lists, while the client/class/daily cards
// on the same screen worked with the execution count (execs). Now folded = event_count - 1 (every row with event_count > 1): events +
// folded = execs. The days written by the old version (hot days carrying rows with event_count > 1 that are not QubeSight summaries) are written to the repair queue once.
func (gm *GuardiumManager) foldedAllBackfill(ctx context.Context, wm int64) error {
	const key = "folded_all_v1"
	conn := gm.Repo.Conn
	var done string
	_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = ?", key).Scan(&done)
	if done == "1" {
		return nil
	}
	if wm > 0 {
		where := "event_count > 1 AND NOT (" + qsSummaryCond + ") AND toUnixTimestamp64Milli(received_at) <= ?"
		if err := gm.markDashRepair(ctx, key, where, wm); err != nil {
			return err
		}
	}
	return conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES (?, '1')", key)
}

// sessionDimsBackfill (2.0.135): writes once to the repair queue the HOT days where the session-open rows' summary dimensions (user, client address, database ...) do not match the newest version. The old version summarised the session row
// with its first version and the repair rebuilt the same old version; the user of rows enriched later (restored archive
// days) stayed empty in the summary. The comparison is between the summary and the raw table's newest version (it is found even if the old version merged and disappeared);
// it is done month by month. Old days read from the locked archive are skipped (only a part of them is in the raw table).
func (gm *GuardiumManager) sessionDimsBackfill(ctx context.Context, wm int64) error {
	conn := gm.Repo.Conn
	var done string
	_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = 'session_dims_v1'").Scan(&done)
	if done == "1" {
		return nil
	}
	if wm > 0 {
		if err := conn.Exec(ctx, dashRepairQueueDDL); err != nil {
			return err
		}
		hot := ""
		if gm.HotCutoff != nil {
			if cutoff, ok := gm.HotCutoff(ctx); ok {
				hot = fmt.Sprintf(" AND toUnixTimestamp(toDateTime(d)) + 86400 > %d", cutoff.Unix())
			}
		}
		rows, err := conn.Query(ctx, "SELECT DISTINCT toYYYYMM(sql_timestamp) AS m FROM global_db_activity_logs WHERE request_type = 'SESSION_CONNECT' ORDER BY m")
		if err != nil {
			return err
		}
		var months []uint32
		for rows.Next() {
			var m uint32
			if err := rows.Scan(&m); err != nil {
				rows.Close()
				return err
			}
			months = append(months, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, m := range months {
			q := fmt.Sprintf(`INSERT INTO dash_repair_queue (day, marked, reason)
				SELECT DISTINCT d, now64(3), 'session_dims_v1' FROM (
					SELECT d, rn, fn FROM (
						SELECT d, k, count() AS rn FROM (
							SELECT toDate(sql_timestamp) AS d, argMax(%[1]s, received_at) AS k FROM global_db_activity_logs
							WHERE request_type = 'SESSION_CONNECT' AND toYYYYMM(sql_timestamp) = %[2]d AND toUnixTimestamp64Milli(received_at) <= %[3]d
							GROUP BY sql_timestamp, log_id) GROUP BY d, k) AS a
					FULL JOIN (
						SELECT toDate(hour) AS d, %[1]s AS k, sum(events) AS fn FROM dash_facts_hourly
						WHERE request_type = 'SESSION_CONNECT' AND toYYYYMM(hour) = %[2]d GROUP BY d, k) AS b USING (d, k)
					WHERE rn != fn%[4]s) SETTINGS join_use_nulls = 0`, dashSessionDimsTuple, m, wm, hot)
			if err := conn.Exec(ctx, q); err != nil {
				return fmt.Errorf("session dimensions backfill (month %d): %w", m, err)
			}
		}
	}
	return conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES ('session_dims_v1', '1')")
}

// dashInsertCond: adds the raw rows matching the (cond) condition to the summary tables (the incremental round and repair use the same statements); returns the number of rows processed.
func (gm *GuardiumManager) dashInsertCond(ctx context.Context, cond string) (uint64, error) {
	return gm.dashInsertFrom(ctx, "", cond)
}

// dashInsertFrom: dashInsertCond, from the src source instead of the raw table ("": the raw table). The repair of archive days reads the locked files
// (dashRepairColdDay): all the "FROM global_db_activity_logs WHERE" reads in the queries are turned into the source.
func (gm *GuardiumManager) dashInsertFrom(ctx context.Context, src, cond string) (uint64, error) {
	conn := gm.Repo.Conn
	from := func(q string) string {
		if src == "" {
			return q
		}
		return strings.ReplaceAll(q, "FROM global_db_activity_logs WHERE", "FROM "+src+" WHERE")
	}

	var n uint64
	_ = conn.QueryRow(ctx, from(fmt.Sprintf("SELECT count() FROM global_db_activity_logs WHERE %s", cond))).Scan(&n)
	if n == 0 {
		return 0, nil
	}

	if err := conn.Exec(ctx, from(dashFactsSQL(cond))); err != nil {
		return 0, fmt.Errorf("facts: %w", err)
	}
	if err := conn.Exec(ctx, from(dashDimsSQL("global_db_activity_logs", cond))); err != nil {
		return 0, fmt.Errorf("dims: %w", err)
	}

	stmts := []string{
		fmt.Sprintf(`INSERT INTO dash_objects_daily SELECT toDate(sql_timestamp) AS day, substring(objects, 1, 200) AS obj, sum(event_count) AS cnt
			FROM global_db_activity_logs WHERE %s AND %s AND objects != '' GROUP BY day, obj ORDER BY cnt DESC, obj LIMIT 2000 BY day`, cond, secSQLScope),
		fmt.Sprintf(`INSERT INTO dash_errors_daily SELECT toDate(sql_timestamp) AS day, substring(error, 1, 160) AS err, count() AS cnt
			FROM global_db_activity_logs WHERE %s AND error != '' AND request_type NOT LIKE 'GUARDIUM_%%' GROUP BY day, err ORDER BY cnt DESC, err LIMIT 500 BY day`, cond),
		fmt.Sprintf(`INSERT INTO dash_slow SELECT toDate(sql_timestamp) AS day, toFloat64OrZero(response_time) AS rt, log_id, sql_timestamp
			FROM global_db_activity_logs WHERE %s AND %s AND rt >= 1 AND rt <= 2000000000 ORDER BY rt DESC, sql_timestamp DESC, log_id LIMIT 15 BY day`, cond, secSQLScope),
		// Failed login attempts (definition: login_failed.go) and Guardium alarms (severity > 0)
		fmt.Sprintf(`INSERT INTO dash_sec_hits SELECT sql_timestamp, log_id, 'failed_login', db_user, client_ip, ''
			FROM global_db_activity_logs WHERE %s AND %s`, cond, loginFailedRaw(cond)),
		fmt.Sprintf(`INSERT INTO dash_sec_hits SELECT sql_timestamp, log_id, 'alert', db_user, client_ip, rule_description
			FROM global_db_activity_logs WHERE %s AND request_type = 'POLICY_VIOLATION' AND severity NOT IN ('', '0')`, cond),
	}
	for _, s := range stmts {
		if err := conn.Exec(ctx, from(s)); err != nil {
			return 0, err
		}
	}

	// Assurance Center: the object access summary (who did which operation on which object) and the asset hourly activity.
	for _, st := range assuranceRollupSQL(cond) {
		if err := conn.Exec(ctx, from(st)); err != nil {
			return 0, fmt.Errorf("assurance rollup: %w", err)
		}
	}
	// The XSS decision (analytics_xss.go): candidate texts in the slice that have no decision are given to libinjection; the xss condition looks at the decision table.
	if err := confirmXSS(ctx, conn, from(xssCandidatesRawSQL(cond)), xssCandidatePattern); err != nil {
		return 0, fmt.Errorf("xss kararı: %w", err)
	}
	// Pattern detections: the regex once per row; only the hit ids are stored.
	qb := &secQB{}
	var flagCols, flagNames []string
	for _, d := range securityDetectors {
		if d.Basis != "pattern" {
			continue
		}
		flagCols = append(flagCols, fmt.Sprintf("(%s) AS f_%s", d.pred(qb, ""), d.Key))
		flagNames = append(flagNames, fmt.Sprintf("if(f_%s, '%s', '')", d.Key, d.Key))
	}
	// Hits marked as false positives (detection + SQL pattern [+ user]) are not written to the hit table, they are written to the exception's side table (they return
	// when the mark is undone); the summary repair and rebuild go through the same path.
	base := fmt.Sprintf(`SELECT sql_timestamp, log_id, cat, db_user, client_ip, qh
		FROM (SELECT log_id, db_user, sql_timestamp, client_ip, normalizedQueryHash(sql_query) AS qh, %s FROM global_db_activity_logs WHERE %s AND %s AND (%s))
		ARRAY JOIN arrayFilter(x -> x != '', [%s]) AS cat`,
		strings.Join(flagCols, ", "), cond, secSQLScope, secPrefilter(), strings.Join(flagNames, ", "))
	feedback := gm.loadDetectorFeedback(ctx)
	exCond, exArgs := detectorExclusion(feedback, "cat", "db_user", "qh")
	hits := `INSERT INTO dash_sec_hits (ts, log_id, detector, db_user, client_ip, rule) SELECT sql_timestamp, log_id, cat, db_user, client_ip, '' FROM (` + base + `)`
	if exCond != "" {
		hits += " WHERE " + exCond
		idExpr, idArgs := detectorFeedbackID(feedback, "cat", "db_user", "qh")
		side := `INSERT INTO qs_sec_hits_suppressed (fb_id, ts, log_id, detector, db_user, client_ip, rule, qh)
			SELECT fbid, sql_timestamp, log_id, cat, db_user, client_ip, '', qh FROM (SELECT *, ` + idExpr + ` AS fbid FROM (` + base + `)) WHERE fbid != 0`
		if err := conn.Exec(feedbackQueryCtx(ctx), from(side), append(append([]any{}, idArgs...), qb.args...)...); err != nil {
			return 0, fmt.Errorf("hits (yanlış pozitif): %w", err)
		}
	}
	if err := conn.Exec(feedbackQueryCtx(ctx), from(hits), append(append([]any{}, qb.args...), exArgs...)...); err != nil {
		return 0, fmt.Errorf("hits: %w", err)
	}
	return n, nil
}

// dashFactsSQL: the INSERT that adds the hourly summary (dash_facts_hourly) of the raw rows matching the (cond) condition. Unpaired Guardium login-failure exceptions
// are written with the derived 'LOGIN_FAILED' type (login_failed.go).
func dashFactsSQL(cond string) string {
	return fmt.Sprintf(`INSERT INTO dash_facts_hourly (hour, request_type, cls, db_user, client_ip, db_name, source, log_source, verb, succeeded, rule, policy, severity,
		events, execs, rt_n, rt_sum, rt_max, b1, b2, b3, b4, b5, b6, rt_q, sess, folded)
		SELECT toStartOfHour(sql_timestamp) AS hour, rtype, cls, db_user, client_ip, db_name, source, log_source, verb, succeeded,
		       if(rtype = 'POLICY_VIOLATION', rule_description, '') AS rule, if(rtype = 'POLICY_VIOLATION', policy_name, '') AS policy,
		       if(rtype = 'POLICY_VIOLATION', severity, '') AS severity,
		       count() AS events, sum(event_count) AS execs,
		       countIf(ok) AS rt_n, sumIf(rtv, ok) AS rt_sum, maxIf(rtv, ok) AS rt_max,
		       countIf(ok AND rtv < 10) AS b1, countIf(ok AND rtv >= 10 AND rtv < 100) AS b2, countIf(ok AND rtv >= 100 AND rtv < 1000) AS b3,
		       countIf(ok AND rtv >= 1000 AND rtv < 10000) AS b4, countIf(ok AND rtv >= 10000 AND rtv < 60000) AS b5, countIf(ok AND rtv >= 60000) AS b6,
		       quantilesTDigestStateIf(0.5, 0.95, 0.99)(rtv, ok) AS rt_q, uniqCombined64State(session_id) AS sess,
		       sumIf(toUInt64(event_count) - 1, event_count > 1) AS folded
		FROM (SELECT sql_timestamp, %s AS rtype, db_user, client_ip, db_name, source, log_source, verb, succeeded, rule_description, policy_name, severity,
		             event_count, session_id, toFloat64OrZero(response_time) AS rtv, (rtv >= 1 AND rtv <= 2000000000) AS ok,
		             if(request_type IN ('DB_SQL','DB_ACCESS'), %s, '') AS cls
		      FROM global_db_activity_logs WHERE %s)
		GROUP BY hour, rtype, cls, db_user, client_ip, db_name, source, log_source, verb, succeeded, rule, policy, severity`, dashFactsRequestType(cond), commandClassExpr(), cond)
}

// assuranceBackfill: fills the object access and asset summaries for historical data (in received_at slices).
// These summaries are derived data; they are rebuilt from scratch once when the operation class and asset id expressions change (v2: the command's first word if the verb is not recognised,
// a local address is not an identity). Until the build finishes the assurance dashboards may show partial data.
func (gm *GuardiumManager) assuranceBackfill(ctx context.Context, wm int64) error {
	conn := gm.Repo.Conn
	var done string
	_ = conn.QueryRow(ctx, "SELECT v FROM dash_meta FINAL WHERE k = 'assurance_tables_v2'").Scan(&done)
	if done == "1" {
		return nil
	}
	for _, tbl := range []string{"dash_object_access", "dash_asset_hourly"} {
		if err := conn.Exec(ctx, "TRUNCATE TABLE "+tbl); err != nil {
			return err
		}
	}
	if wm > 0 {
		var minR int64
		if err := conn.QueryRow(ctx, `SELECT coalesce(min(toUnixTimestamp64Milli(received_at)), 0) FROM global_db_activity_logs WHERE toUnixTimestamp64Milli(received_at) <= ?`, wm).Scan(&minR); err != nil {
			return err
		}
		lo := minR - 1
		for minR > 0 && lo < wm {
			hi := lo + dashSliceMs
			if hi > wm {
				hi = wm
			}
			cond := fmt.Sprintf("toUnixTimestamp64Milli(received_at) > %d AND toUnixTimestamp64Milli(received_at) <= %d", lo, hi)
			for _, st := range assuranceRollupSQL(cond) {
				if err := conn.Exec(ctx, st); err != nil {
					return err
				}
			}
			lo = hi
			log.Printf("[dash-rollup] assurance summaries backfill: %.0f%%", 100*float64(lo-minR)/float64(wm-minR+1))
		}
	}
	return conn.Exec(ctx, "INSERT INTO dash_meta (k, v) VALUES ('assurance_tables_v2', '1')")
}

// tupleCatchUpBudget: the longest time allotted to the activity bucket summary in one round (the backfill is divided across rounds).
const tupleCatchUpBudget = 2 * time.Minute

// tupleWatermark is the last received_at the activity bucket summary processed (ms); 0: not started yet (no cursor row). A read ERROR is reported separately: if a failed read were counted as "not started yet"
// the next successful query would empty the table and fill it from scratch.
func (gm *GuardiumManager) tupleWatermark(ctx context.Context) (int64, error) {
	var wm int64
	err := gm.Repo.Conn.QueryRow(ctx, "SELECT watermark FROM dash_tuple_wm FINAL ORDER BY updated DESC LIMIT 1").Scan(&wm)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return wm, err
}

// tupleCatchUpRound: feeds the activity bucket hourly summary (dash_tuple_hourly) from the raw table, with its own cursor (dash_tuple_wm), in received_at slices. Resumable:
// the cursor is written after each slice; if the process or the connection is cut it continues from where it stopped. On the first run (no cursor) the table is emptied and it starts from the raw table's oldest row;
// if the time box fills up the remaining slices are left to later rounds. Errors are only logged (they do not affect the main summaries).
// It runs inside the summary round (r: the single-writer lock check and the round's duration; nil: no lock).
//
// The cursor does NOT pass the main summary's cursor (dash_checkpoint): the worker writes rows in batches (every 30 s) and received_at is the decode time; the "now - 20 s" bound
// may pass the time of rows that have not entered the table yet, and those rows would never enter the summary (lab, 2.0.3: 159 of 2,425 events in 4 minutes). The main cursor advances to the newest row
// that exists in the table; the bucket summary, which runs after it in the same round, goes up to there at most.
func (gm *GuardiumManager) tupleCatchUpRound(ctx context.Context, r *dashRound) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[dash-rollup] activity bucket summary unexpected error: %v", rec)
		}
	}()
	conn := gm.Repo.Conn
	deadline := time.Now().Add(tupleCatchUpBudget)
	wm, werr := gm.tupleWatermark(ctx)
	if werr != nil {
		log.Printf("[dash-rollup] could not read the activity bucket cursor (round skipped, table not emptied): %v", werr)
		return
	}
	mainWM, _, merr := gm.dashCheckpoint(ctx)
	if merr != nil {
		log.Printf("[dash-rollup] activity bucket: could not read the main summary cursor (round skipped): %v", merr)
		return
	}
	if mainWM == 0 {
		return // the main summary has not started yet: the bucket summary waits for it
	}
	if !r.held(ctx) {
		return
	}
	if wm == 0 {
		var minR int64
		if err := conn.QueryRow(ctx, `SELECT coalesce(min(toUnixTimestamp64Milli(received_at)), 0) FROM global_db_activity_logs`).Scan(&minR); err != nil {
			log.Printf("[dash-rollup] could not start the activity bucket summary: %v", err)
			return
		}
		if minR == 0 {
			return // the raw table is still empty
		}
		// It may have partial content from an earlier version: it is rebuilt from scratch (so that the same slice is not added twice).
		if err := conn.Exec(ctx, "TRUNCATE TABLE dash_tuple_hourly"); err != nil {
			log.Printf("[dash-rollup] could not clear the activity bucket summary: %v", err)
			return
		}
		wm = minR - 1
		if err := conn.Exec(ctx, "INSERT INTO dash_tuple_wm (k, watermark, updated) VALUES (1, ?, now64(3))", wm); err != nil {
			log.Printf("[dash-rollup] could not write the activity bucket cursor: %v", err)
			return
		}
		log.Printf("[dash-rollup] activity bucket summary backfill started")
	}
	bound := gm.dashBound(ctx)
	if mainWM < bound {
		bound = mainWM
	}
	start := wm
	for wm < bound && time.Now().Before(deadline) && r.canStart(ctx) {
		if !r.held(ctx) {
			return
		}
		hi := wm + tupleAdapt.step
		if hi > bound {
			hi = bound
		}
		if err := gm.dashSetInflight(ctx, dashInflightTuple, wm, wm, hi); err != nil {
			log.Printf("[dash-rollup] activity bucket: could not write the running slice record (the slice was not started): %v", err)
			return
		}
		started := time.Now()
		if err := conn.Exec(chmem.WithLevel(ctx, tupleAdapt.level), tupleRollupSQL(dashSliceCond(wm, hi))); err != nil {
			// A half-finished insert may have written some rows: the days are marked for repair (the repair rebuilds the activity bucket up to its own cursor).
			// The marker is written with a context independent of the round; if it cannot be written the in-flight slice record retries at the start of the next round.
			if merr := gm.dashMarkSlice(ctx, r, "tuple_slice_retry", dashInflightTuple, wm, hi); merr != nil {
				log.Printf("[dash-rollup] activity bucket: could not mark the days of the half slice (the running slice record retries in the next round): %v", merr)
			}
			if chmem.IsMemoryErr(err) && tupleAdapt.shrink() {
				log.Printf("[dash-rollup] activity bucket: ClickHouse memory limit, slice reduced to %s (tier %d)", time.Duration(tupleAdapt.step)*time.Millisecond, tupleAdapt.level)
				return // the marked days are repaired first (at the start of the next round), then it continues with the small slice
			}
			log.Printf("[dash-rollup] activity bucket summary slice failed (%d-%d): %v", wm, hi, err)
			return
		}
		if d := time.Since(started); r != nil && d > r.lastSlice {
			r.lastSlice = d
		}
		tupleAdapt.succeeded()
		lo := wm
		if err := gm.dashCommitSlice(ctx, r, lo, hi, func(wctx context.Context) error {
			return conn.Exec(wctx, "INSERT INTO dash_tuple_wm (k, watermark, updated) VALUES (1, ?, now64(3))", hi)
		}, dashInflightTuple, "tuple_checkpoint_failed"); err != nil {
			log.Printf("[dash-rollup] activity bucket: %v", err)
			return
		}
		gm.dashMarkRewrites(ctx, lo, hi, "tuple_rewrite")
		wm = hi
	}
	if bound-start > 2*dashSliceMs {
		log.Printf("[dash-rollup] activity bucket summary: %.0f%% (%d min left)", 100*float64(wm-start)/float64(bound-start), (bound-wm)/60000)
	}
}

// chNowMs returns the ClickHouse server's clock (ms). Since the received_at stamps are written with the ClickHouse/worker
// clock, the cursor bounds must also be computed with the same clock; if the application server's clock
// differs (clock skew) new rows could be permanently skipped.
func (gm *GuardiumManager) chNowMs(ctx context.Context) int64 {
	var ms int64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT toUnixTimestamp64Milli(now64(3))").Scan(&ms); err != nil || ms == 0 {
		return time.Now().UnixMilli()
	}
	return ms
}
