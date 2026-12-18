// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"log"
	"os"
	"time"
)

// In a cluster (Enterprise: ha_cluster) Guardium object/verb mappings are written to the replicated *_lookup tables, but the Join-engine
// caches that joinGet reads are per node: a mapping learned by one node would be loaded into another node's cache only at startup. Here the cache is
// refreshed incrementally with the keys that changed since the last refresh (join_any_take_last_row = 1: the new row replaces the old one).
//
// The refresh is done inside a request that uses the cache, at most once per joinRefreshInterval; an error does not break the request, it is only logged.
// joinRefreshOverlap: the window is widened backwards for the clock difference between nodes and the replication lag (re-inserting the same row
// is harmless).
var (
	joinRefreshInterval = 2 * time.Minute
	joinRefreshOverlap  = 10 * time.Minute
)

func clusterJoinRefreshEnabled() bool {
	return os.Getenv("QUBESIGHT_CLUSTER") == "1" || os.Getenv("QUBESIGHT_CH_REPLICATED") == "1"
}

// maybeRefreshObjectJoin is called WITHOUT holding objectLookupMu: the lock is taken only to read the time and "claim" the refresh and to write the finish time; while the ClickHouse
// INSERT runs the lock is free. Only one refresh runs at a time; requests that arrive during a refresh do not wait, they work with the existing cache (at most
// joinRefreshInterval + refresh time old). Previously the lock was held for the whole INSERT and every report request queued behind it.
func (gm *GuardiumManager) maybeRefreshObjectJoin(ctx context.Context) {
	if !clusterJoinRefreshEnabled() {
		return
	}
	gm.objectLookupMu.Lock()
	if gm.objectJoinRefreshing {
		// Another request is refreshing. On data with no restore rows the mapping is never read (joinGet is used only on 'restore:' rows); if there are restore rows
		// the earlier behavior is kept: the request waits for the refresh to finish (newly restored rows must not be resolved with the old cache).
		done := gm.objectJoinDone
		gm.objectLookupMu.Unlock()
		if done != nil && gm.restoreRowsPresent(ctx) {
			select {
			case <-done:
			case <-ctx.Done():
			}
		}
		return
	}
	if time.Since(gm.objectJoinRefreshedAt) < joinRefreshInterval {
		gm.objectLookupMu.Unlock()
		return
	}
	gm.objectJoinRefreshing = true
	gm.objectJoinDone = make(chan struct{})
	doneCh := gm.objectJoinDone
	since := gm.objectJoinRefreshedAt.Add(-joinRefreshOverlap)
	gm.objectLookupMu.Unlock()
	started := time.Now()
	ok := false
	defer func() {
		gm.objectLookupMu.Lock()
		gm.objectJoinRefreshing = false
		close(doneCh)
		if ok {
			gm.objectJoinRefreshedAt = started
		}
		gm.objectLookupMu.Unlock()
	}()
	err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_object_join
		SELECT device, construct_id, argMax(object_names, updated_at), argMax(object_types, updated_at), argMax(table_names, updated_at)
		FROM guardium_object_lookup WHERE updated_at >= ? GROUP BY device, construct_id`, since)
	if err != nil {
		log.Printf("[guardium-join] could not refresh the object mapping cache (will retry on the next request): %v", err)
		return
	}
	ok = true
}

// maybeRefreshSentenceJoin is called without holding sentenceLookupMu (lock rule above). The generic verb cache is recomputed for the changed construct_ids across all
// devices (that verb if there is a single one, otherwise empty), the same rule as the initial load.
func (gm *GuardiumManager) maybeRefreshSentenceJoin(ctx context.Context) {
	if !clusterJoinRefreshEnabled() {
		return
	}
	gm.sentenceLookupMu.Lock()
	if gm.sentenceJoinRefreshing {
		// Another request is refreshing. On data with no restore rows the mapping is never read (joinGet is used only on 'restore:' rows); if there are restore rows
		// the earlier behavior is kept: the request waits for the refresh to finish (newly restored rows must not be resolved with the old cache).
		done := gm.sentenceJoinDone
		gm.sentenceLookupMu.Unlock()
		if done != nil && gm.restoreRowsPresent(ctx) {
			select {
			case <-done:
			case <-ctx.Done():
			}
		}
		return
	}
	if time.Since(gm.sentenceJoinRefreshedAt) < joinRefreshInterval {
		gm.sentenceLookupMu.Unlock()
		return
	}
	gm.sentenceJoinRefreshing = true
	gm.sentenceJoinDone = make(chan struct{})
	doneCh := gm.sentenceJoinDone
	since := gm.sentenceJoinRefreshedAt.Add(-joinRefreshOverlap)
	gm.sentenceLookupMu.Unlock()
	started := time.Now()
	ok := false
	defer func() {
		gm.sentenceLookupMu.Lock()
		gm.sentenceJoinRefreshing = false
		close(doneCh)
		if ok {
			gm.sentenceJoinRefreshedAt = started
		}
		gm.sentenceLookupMu.Unlock()
	}()
	err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_sentence_join
		SELECT device, construct_id, argMax(verb, updated_at) FROM guardium_sentence_lookup
		WHERE updated_at >= ? GROUP BY device, construct_id`, since)
	if err == nil {
		err = gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_sentence_global_join
			SELECT construct_id, if(uniqExact(verb) = 1, any(verb), '') FROM guardium_sentence_lookup FINAL
			WHERE construct_id IN (SELECT construct_id FROM guardium_sentence_lookup WHERE updated_at >= ?) AND notEmpty(verb)
			GROUP BY construct_id`, since)
	}
	if err != nil {
		log.Printf("[guardium-join] could not refresh the verb mapping cache (will retry on the next request): %v", err)
		return
	}
	ok = true
}

// restoreRowsPresent: whether the table has a restore row (narrow column, stops at the first row). On error true (safe side: wait).
func (gm *GuardiumManager) restoreRowsPresent(ctx context.Context) bool {
	rows, err := gm.Repo.Conn.Query(ctx, "SELECT 1 FROM global_db_activity_logs WHERE startsWith(source, 'restore:') LIMIT 1")
	if err != nil {
		return true
	}
	defer rows.Close()
	return rows.Next()
}
