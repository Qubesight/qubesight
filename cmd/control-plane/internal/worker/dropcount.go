// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"log"
	"sync"
	"time"
)

// Hourly counter of events NOT written in the pipeline (the "not recorded" counts on the Pipeline -> Flow screen are read from here).
// Previously only the total of the built-in rules (ingest_builtin_rules.ignored_total) was persistent; the ingest policy's IGNORE rules were counted in process memory
// (reset on restart, per node), and raw-text ignore rules (Vector) were not counted at all. Now all three are added to the same table,
// by hour bucket and rule name (PostgreSQL pipeline_drop_counts, migration 062; in a cluster all nodes add to the same table).
//
// Kinds:
//   - builtin: built-in ingest rule (aws_rdsadmin...), rule = rule ID
//   - policy:  IGNORE rule of the ingest policy, rule = "<policy> #<order> <description>"
//   - raw:     raw-text ignore rule (matched in Vector, counted and dropped in the worker), rule = name of the system policy
//
// The counter is not approximate but has "at least once" semantics: if the ClickHouse write fails and the same batch is reprocessed, an event can be counted twice.

const (
	DropKindBuiltin = "builtin"
	DropKindPolicy  = "policy"
	DropKindRaw     = "raw"
)

type dropKey struct {
	Hour time.Time
	Kind string
	Rule string
}

var (
	dropMu      sync.Mutex
	dropPending = map[dropKey]int64{}
	dropLastGC  time.Time
	// dropCapture non-nil: countDrop records rule ids here instead of counting (see queue_reevaluate.go)
	dropCapture []string
)

// countDrop adds an event that is not written to the pending counter (written to PostgreSQL at the next policy refresh).
func countDrop(kind, rule string, n int64) {
	if n <= 0 {
		return
	}
	if len(rule) > 200 {
		rule = rule[:200]
	}
	k := dropKey{Hour: time.Now().UTC().Truncate(time.Hour), Kind: kind, Rule: rule}
	dropMu.Lock()
	if dropCapture != nil { // dry classification (ClassifyQueuedLine): record the id, count nothing
		dropCapture = append(dropCapture, rule)
		dropMu.Unlock()
		return
	}
	dropPending[k] += n
	dropMu.Unlock()
}

// takeDrops takes the pending counters and resets them.
func takeDrops() map[dropKey]int64 {
	dropMu.Lock()
	defer dropMu.Unlock()
	if len(dropPending) == 0 {
		return nil
	}
	out := dropPending
	dropPending = map[dropKey]int64{}
	return out
}

// restoreDrops puts counters that could not be written back for the next round.
func restoreDrops(m map[dropKey]int64) {
	dropMu.Lock()
	defer dropMu.Unlock()
	for k, n := range m {
		dropPending[k] += n
	}
}

// flushDropCounters adds the pending counters to PostgreSQL; if the table does not exist (an old install where the migration was not applied) the counters accumulate in memory and are
// retried in the next round (upper bound: 10,000 keys; if exceeded the oldest hours are dropped, event writing is not affected at all). Once a day rows older than 35 days are deleted.
func flushDropCounters(ctx context.Context, dbx *sql.DB) {
	m := takeDrops()
	if dbx == nil {
		if m != nil {
			restoreDrops(m)
			trimDrops()
		}
		return
	}
	failed := map[dropKey]int64{}
	var firstErr error
	for k, n := range m {
		if _, err := dbx.ExecContext(ctx, `INSERT INTO pipeline_drop_counts (bucket, kind, rule, n) VALUES ($1, $2, $3, $4)
			ON CONFLICT (bucket, kind, rule) DO UPDATE SET n = pipeline_drop_counts.n + EXCLUDED.n`, k.Hour, k.Kind, k.Rule, n); err != nil {
			failed[k] = n
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if len(failed) > 0 {
		restoreDrops(failed)
		trimDrops()
		log.Printf("[pipeline-drops] %d counters could not be written (will retry): %v", len(failed), firstErr)
	}
	if time.Since(dropLastGC) > 24*time.Hour {
		dropLastGC = time.Now()
		_, _ = dbx.ExecContext(ctx, `DELETE FROM pipeline_drop_counts WHERE bucket < NOW() - INTERVAL '35 days'`)
	}
}

// trimDrops limits the number of keys in memory if PostgreSQL cannot be written for a long time (the oldest hours are dropped).
func trimDrops() {
	dropMu.Lock()
	defer dropMu.Unlock()
	const max = 10000
	for len(dropPending) > max {
		var oldest dropKey
		first := true
		for k := range dropPending {
			if first || k.Hour.Before(oldest.Hour) {
				oldest, first = k, false
			}
		}
		delete(dropPending, oldest)
	}
}
