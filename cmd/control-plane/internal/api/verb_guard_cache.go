// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"
)

// The stored-verb guard (verbFactsSafe) reads every restore row of the activity table (millions of rows) to prove that the facts table and the report
// agree on the verb. Its answer depends only on the rows it reads, so it is remembered until those rows change and shared between concurrent callers.
//
// What "the rows changed" means here (all three are read without touching the 7 M row scan):
//   - tableStateEpoch: every product path that writes or deletes bulk data (restore, rehydrate, flag back-fill, partition drop, ingest policy delete...) bumps it
//     through InvalidateReportExecCache. The epoch is compared on EVERY call, so a product change invalidates at once.
//   - the parts and mutation fingerprint of the table, read from system.parts / system.mutations (milliseconds): any new or merged part and any mutation in a
//     partition older than the current month, and any mutation at all. Restore rows carry old event times, so they land in old partitions; this catches a write
//     that did not go through a product path (a restore still running whose epoch bump comes at its end, a manual INSERT).
//   - a maximum age (verbGuardMaxAge) as the safety net for anything neither of the two sees (rows written into the current month partition by a path that
//     does not bump the epoch).
//
// Only a successful probe is remembered: a read error answers "not safe" for that call (the raw read is the report's own definition) and is retried.
const verbGuardMaxAge = 3 * time.Minute

// verbGuardProbeComment is the log_comment of the probe statement (system.query_log shows how many probes ran).
const verbGuardProbeComment = "qs_verb_guard_probe"

type verbGuardEntry struct {
	safe  bool
	epoch int64
	fp    string
	at    time.Time
}

type verbGuardFlight struct {
	done chan struct{}
	safe bool
	ok   bool
}

type verbGuardCache struct {
	mu      sync.Mutex
	entries map[string]verbGuardEntry
	flights map[string]*verbGuardFlight
	// fpFlight shares the (cheap) fingerprint statement between concurrent callers.
	fpFlight *verbGuardFPFlight
}

type verbGuardFPFlight struct {
	done chan struct{}
	fp   string
	ok   bool
}

func verbGuardKey(effCond string, effArgs []any, storedCond string, storedArgs []any) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%v\x00%s\x00%v", effCond, effArgs, storedCond, storedArgs)))
	return hex.EncodeToString(h[:])
}

// verbGuardFingerprint: parts and mutation state of the activity table. Parts of the current month partition are left out (live ingest changes them every
// second); any mutation counts. Shared between concurrent callers.
func (gm *GuardiumManager) verbGuardFingerprint(ctx context.Context) (string, bool) {
	c := &gm.verbGuard
	c.mu.Lock()
	if f := c.fpFlight; f != nil {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.fp, f.ok
		case <-ctx.Done():
			return "", false
		}
	}
	f := &verbGuardFPFlight{done: make(chan struct{})}
	c.fpFlight = f
	c.mu.Unlock()

	var parts, rows, maxMod, muts, mutsOpen, mutsMax uint64
	var maxBlock int64
	err := gm.Repo.Conn.QueryRow(ctx, `SELECT
		(SELECT count() FROM system.parts WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND active AND partition < toString(toYYYYMM(now()))),
		(SELECT sum(rows) FROM system.parts WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND active AND partition < toString(toYYYYMM(now()))),
		(SELECT toUInt64(max(modification_time)) FROM system.parts WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND active AND partition < toString(toYYYYMM(now()))),
		(SELECT max(max_block_number) FROM system.parts WHERE database = currentDatabase() AND table = 'global_db_activity_logs' AND active AND partition < toString(toYYYYMM(now()))),
		(SELECT count() FROM system.mutations WHERE database = currentDatabase() AND table = 'global_db_activity_logs'),
		(SELECT countIf(is_done = 0) FROM system.mutations WHERE database = currentDatabase() AND table = 'global_db_activity_logs'),
		(SELECT toUInt64(max(create_time)) FROM system.mutations WHERE database = currentDatabase() AND table = 'global_db_activity_logs')
		SETTINGS max_execution_time = 10`).Scan(&parts, &rows, &maxMod, &maxBlock, &muts, &mutsOpen, &mutsMax)
	if err == nil {
		f.fp, f.ok = fmt.Sprintf("%d/%d/%d/%d/%d/%d/%d", parts, rows, maxMod, maxBlock, muts, mutsOpen, mutsMax), true
	}
	c.mu.Lock()
	c.fpFlight = nil
	c.mu.Unlock()
	close(f.done)
	return f.fp, f.ok
}

// verbFactsSafeCached answers like probe() but runs it at most once per unchanged table state and once for concurrent callers with the same predicate.
func (gm *GuardiumManager) verbFactsSafeCached(ctx context.Context, effCond string, effArgs []any, storedCond string, storedArgs []any, probe func(context.Context) (bool, error)) bool {
	c := &gm.verbGuard
	key := verbGuardKey(effCond, effArgs, storedCond, storedArgs)
	epoch := tableStateEpoch.Load()
	fp, fpOK := gm.verbGuardFingerprint(ctx)
	if !fpOK {
		// The table state is unreadable: do not trust or fill the cache; the probe itself decides (and a failure answers "not safe").
		safe, err := probe(ctx)
		return err == nil && safe
	}
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && e.epoch == epoch && e.fp == fp && time.Since(e.at) < verbGuardMaxAge {
		c.mu.Unlock()
		return e.safe
	}
	fkey := fmt.Sprintf("%s|%d|%s", key, epoch, fp)
	if f, ok := c.flights[fkey]; ok {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.ok && f.safe
		case <-ctx.Done():
			return false
		}
	}
	f := &verbGuardFlight{done: make(chan struct{})}
	if c.flights == nil {
		c.flights = map[string]*verbGuardFlight{}
	}
	c.flights[fkey] = f
	c.mu.Unlock()

	safe, err := probe(ctx)
	f.safe, f.ok = safe, err == nil
	c.mu.Lock()
	delete(c.flights, fkey)
	if err == nil {
		if c.entries == nil || len(c.entries) > 256 {
			c.entries = map[string]verbGuardEntry{}
		}
		// Stored under the epoch and fingerprint read BEFORE the probe: a change during the probe makes the entry stale on the next call.
		c.entries[key] = verbGuardEntry{safe: safe, epoch: epoch, fp: fp, at: time.Now()}
	}
	c.mu.Unlock()
	close(f.done)
	return f.ok && f.safe
}
