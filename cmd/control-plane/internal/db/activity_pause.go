// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// During a large restore the aggregate views (mv_activity_*_v2) produce uniqCombined64 states
// for every insert block; on a day with 6.4M rows this meant ~370 s and a CPU/memory load that slowed the restore.
// Building the same states in a single pass (set-based) when the restore ends
// ~10 s and the result is the same: since the states are a union of uniqCombined64 the operation is idempotent.
// The pause is best effort: without DDL privilege or if the views are missing the old behavior continues.

const (
	mvActivityEvents  = "mv_activity_events_v2"
	mvActivityDims    = "mv_activity_dims_v2"
	aggPauseMarkerTbl = "activity_aggregation_pause"
)

// AggregationPause carries the paused views and the moment of the pause.
type AggregationPause struct {
	repo     *ClickHouseRepo
	since    time.Time
	detached []string
}

// aggregationBackfillFilter selects ALL rows written after the moment of the pause (restore and live)
// by received_at; it uses epoch ms so as not to be affected by time zone differences.
func aggregationBackfillFilter(since time.Time) string {
	return fmt.Sprintf("received_at >= fromUnixTimestamp64Milli(%d)", since.UnixMilli())
}

// PauseActivityAggregation stops the views. Even if it fails the caller continues its work.
func (r *ClickHouseRepo) PauseActivityAggregation(ctx context.Context) *AggregationPause {
	p := &AggregationPause{repo: r}
	if r == nil || r.Conn == nil {
		return p
	}
	rows, err := r.Conn.Query(ctx, "SELECT name FROM system.tables WHERE database = currentDatabase() AND name IN (?, ?)", mvActivityEvents, mvActivityDims)
	if err != nil {
		return p
	}
	var present []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			present = append(present, name)
		}
	}
	rows.Close()
	if len(present) == 0 {
		return p
	}
	// Marker for crash recovery: if absent we do not stop the views. The marker is specific to the node (not replicated in a cluster either: chcluster.LocalOnly).
	r.dropReplicatedPauseMarker(ctx)
	if err := r.Conn.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+aggPauseMarkerTbl+" (marker String, paused_at DateTime64(3)) ENGINE = ReplacingMergeTree ORDER BY marker"); err != nil {
		log.Printf("[aggregation-pause] could not create the marker table; the views will not be paused: %v", err)
		return p
	}
	since := time.Now().UTC().Add(-time.Minute) // clock difference margin
	// If the marker left from a previous pause (e.g. a new restore started after a crashed restore) carries an earlier moment, that one is kept:
	// the marker is a single row and the last written stays; writing the later moment would drop the states of the rows in between without recovering them.
	var prevMs int64
	if err := r.Conn.QueryRow(ctx, "SELECT toUnixTimestamp64Milli(min(paused_at)) FROM "+aggPauseMarkerTbl).Scan(&prevMs); err == nil && prevMs > 0 {
		if prev := time.UnixMilli(prevMs).UTC(); prev.Before(since) {
			since = prev
		}
	}
	if err := r.Conn.Exec(ctx, "INSERT INTO "+aggPauseMarkerTbl+" VALUES ('pause', fromUnixTimestamp64Milli(?))", since.UnixMilli()); err != nil {
		log.Printf("[aggregation-pause] could not write the marker; the views will not be paused: %v", err)
		return p
	}
	p.since = since
	for _, name := range present {
		if err := r.Conn.Exec(ctx, "DETACH TABLE "+name); err != nil {
			log.Printf("[aggregation-pause] could not pause %s (permission?): %v", name, err)
			// No partial stop: reattach the ones that were opened and return to the old behavior.
			_ = p.reattach(ctx)
			_ = r.Conn.Exec(ctx, "TRUNCATE TABLE "+aggPauseMarkerTbl)
			p.detached = nil
			return p
		}
		p.detached = append(p.detached, name)
	}
	log.Printf("[aggregation-pause] the aggregate views were paused for the duration of the restore: %s", strings.Join(p.detached, ", "))
	return p
}

func (p *AggregationPause) reattach(ctx context.Context) error {
	var firstErr error
	for _, name := range p.detached {
		if err := p.repo.Conn.Exec(ctx, "ATTACH TABLE "+name); err != nil && !strings.Contains(err.Error(), "already") {
			log.Printf("[aggregation-pause] could not reattach %s: %v", name, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Resume reattaches the views and builds the states for the rows written during the stop.
func (p *AggregationPause) Resume(ctx context.Context) error {
	if p == nil || len(p.detached) == 0 {
		return nil
	}
	if err := p.reattach(ctx); err != nil {
		return err
	}
	start := time.Now()
	if err := p.repo.backfillActivityAggregates(ctx, p.since); err != nil {
		return fmt.Errorf("aggregate durumları kurulamadı: %w", err)
	}
	if err := p.repo.Conn.Exec(ctx, "TRUNCATE TABLE "+aggPauseMarkerTbl); err != nil {
		log.Printf("[aggregation-pause] could not clear the marker: %v", err)
	}
	log.Printf("[aggregation-pause] the aggregate states were built in a single pass (%s)", time.Since(start).Round(time.Millisecond))
	return nil
}

// backfillActivityAggregates builds the states in hour-by-hour pieces: a single large
// INSERT...SELECT held ~2.3 GiB of memory on 6.4M rows and, while the server was under pressure, could hang for 47 min
// and fail when the connection dropped. The pieces are small, each with a timeout and
// retryable; since the operation is idempotent (union of uniqCombined64) repeating is safe.
func (r *ClickHouseRepo) backfillActivityAggregates(ctx context.Context, since time.Time) error {
	rows, err := r.Conn.Query(ctx, "SELECT DISTINCT toUInt32(toStartOfHour(sql_timestamp)) AS h FROM global_db_activity_logs WHERE "+aggregationBackfillFilter(since)+" ORDER BY h")
	if err != nil {
		return err
	}
	var hours []uint32
	for rows.Next() {
		var h uint32
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return err
		}
		hours = append(hours, h)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, h := range hours {
		var lastErr error
		for attempt := 1; attempt <= 3; attempt++ {
			chunkCtx, cancel := context.WithTimeout(chmem.Idempotent(ctx), 10*time.Minute)
			if attempt > 1 {
				chunkCtx = chmem.WithLevel(chunkCtx, chmem.MaxLevel)
			}
			lastErr = r.backfillActivityHour(chunkCtx, since, h)
			cancel()
			if lastErr == nil {
				break
			}
			log.Printf("[aggregation-pause] could not build hour %s (attempt %d/3): %v", time.Unix(int64(h), 0).UTC().Format("2006-01-02 15:04"), attempt, lastErr)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 10 * time.Second):
			}
		}
		if lastErr != nil {
			return lastErr
		}
	}
	r.InvalidateDashCache()
	return nil
}

// aggregationHourFilter prunes a one-hour window by the primary key (sql_timestamp).
func aggregationHourFilter(since time.Time, hourStartUnix uint32) string {
	return fmt.Sprintf("%s AND sql_timestamp >= fromUnixTimestamp64Milli(%d) AND sql_timestamp < fromUnixTimestamp64Milli(%d)",
		aggregationBackfillFilter(since), int64(hourStartUnix)*1000, (int64(hourStartUnix)+3600)*1000)
}

func (r *ClickHouseRepo) backfillActivityHour(ctx context.Context, since time.Time, hourStartUnix uint32) error {
	filter := aggregationHourFilter(since, hourStartUnix)
	if err := r.Conn.Exec(ctx, "INSERT INTO activity_event_states_v2 "+fmt.Sprintf(activityMainSelect, "WHERE "+filter)); err != nil {
		return err
	}
	return r.Conn.Exec(ctx, "INSERT INTO activity_dim_states_v2 "+fmt.Sprintf(activityDimSelect, "AND "+filter))
}

// RecoverActivityAggregation reattaches the views and builds the missing states if a restore process
// crashes while the views are stopped. restoreActive says whether there is a restore in progress
// (the unexpired restore lease in PostgreSQL): if there is, the marker belongs to it - the restore in progress of the old replica in a side-by-side (blue/green) switch
// or of another worker - and is not recovered; when the restore finishes it recovers itself,
// if it crashes it is recovered at the next attempt once its lease expires. If the check cannot be made it also waits. The returned value says whether the marker
// is still waiting (the caller retries after a while).
func (r *ClickHouseRepo) RecoverActivityAggregation(ctx context.Context, restoreActive func(context.Context) (bool, error)) (pending bool) {
	if r == nil || r.Conn == nil {
		return false
	}
	defer r.dropReplicatedPauseMarker(ctx)
	var exists uint64
	if err := r.Conn.QueryRow(ctx, "SELECT count() FROM system.tables WHERE database = currentDatabase() AND name = ?", aggPauseMarkerTbl).Scan(&exists); err != nil {
		return true
	}
	if exists == 0 {
		return false
	}
	var ms int64
	if err := r.Conn.QueryRow(ctx, "SELECT toUnixTimestamp64Milli(min(paused_at)) FROM "+aggPauseMarkerTbl).Scan(&ms); err != nil {
		return true
	}
	if ms == 0 {
		return false
	}
	if restoreActive != nil {
		active, err := restoreActive(ctx)
		if err != nil {
			log.Printf("[aggregation-pause] could not check for a running restore, recovery is left for later: %v", err)
			return true
		}
		if active {
			log.Printf("[aggregation-pause] the pause (%s) belongs to a running restore; it is recovered when the restore finishes", time.UnixMilli(ms).UTC().Format(time.RFC3339))
			return true
		}
	}
	p := &AggregationPause{repo: r, since: time.UnixMilli(ms).UTC(), detached: []string{mvActivityEvents, mvActivityDims}}
	log.Printf("[aggregation-pause] found a half-finished pause (%s); recovering", p.since.Format(time.RFC3339))
	if err := p.Resume(ctx); err != nil {
		log.Printf("[aggregation-pause] recovery failed: %v", err)
		return true
	}
	return false
}

// dropReplicatedPauseMarker removes (if empty) the marker table that an old version set up as replicated in cluster mode; the next pause sets it up
// locally. The marker describes THIS node's DETACHED views: with a replicated marker another node "recovered" it for its own views at startup
// and also deleted the pausing node's marker with TRUNCATE (2.0.4 #18). A non-empty marker (a pause in progress or left half done)
// is not touched: it is recovered first and removed at the next call once empty.
func (r *ClickHouseRepo) dropReplicatedPauseMarker(ctx context.Context) {
	var n, rows uint64
	var engine string
	if err := r.Conn.QueryRow(ctx, "SELECT count(), any(engine) FROM system.tables WHERE database = currentDatabase() AND name = ?", aggPauseMarkerTbl).Scan(&n, &engine); err != nil ||
		n == 0 || !strings.HasPrefix(engine, "Replicated") {
		return
	}
	if err := r.Conn.QueryRow(ctx, "SELECT count() FROM "+aggPauseMarkerTbl).Scan(&rows); err != nil || rows > 0 {
		return
	}
	if err := r.Conn.Exec(ctx, "DROP TABLE IF EXISTS "+aggPauseMarkerTbl+" SYNC"); err != nil {
		log.Printf("[aggregation-pause] could not remove the replicated marker table: %v", err)
		return
	}
	log.Printf("[aggregation-pause] the replicated marker table was removed: the marker is rebuilt as node-local")
}
