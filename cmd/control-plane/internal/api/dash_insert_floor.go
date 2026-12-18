// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// The summary round's upper bound and in-flight writes (2.0.138).
//
// The summary round advances with the received_at cursor and takes only the rows up to the "now - dashSafetyMs" bound. received_at is not the moment the write statement started but the
// QUERY'S START moment (now64 inside INSERT ... SELECT is a single value per query) and the parts become visible one by one while the statement runs. The restore's single 65-second INSERT
// (lab 2026-12-02 14:08:20, 6.45 M rows) stamped its rows at 14:08:20; the round moved the cursor past this stamp at 14:08:42, and the 4.2 M rows that became visible later
// from the statement (received_at behind the cursor) were taken in no round. The 20 s margin protects only shorter writes.
//
// Remedy: if an INSERT into the raw table is in flight, the round bound does not go past the start of that statement (one second before it); when the statement finishes the rows are taken in a normal round.
// Writes that run very long (dashInsertFloorMaxAge) or cannot be queried do not hold the bound: the whole-day scan of the regular audit catches them (dash_reconcile.go).
// In a cluster install (if the ClickHouse cluster "qubesight" is defined) the running queries of ALL replicas are seen (clusterAllReplicas(system.processes)): a long write
// running on another node also holds the bound. If there is no cluster definition only this node is seen and the status/alarm text says so; the assurance is still the scan and the completion.

// dashSafetyMs: the delay to wait for the newest rows being written (tests shorten it).
var dashSafetyMs = int64(20 * 1000)

// dashInsertFloorMaxAge: a write that has been running longer than this does not hold the bound (so that a stuck statement does not stop the summary round forever), in seconds.
const dashInsertFloorMaxAge = 2 * 60 * 60

var dashInsertFloorWarned atomic.Bool

// coldClusterName: the ClickHouse cluster name that lists all the replicas in the cluster (config.d/qs-cluster.xml remote_servers; can be changed with QUBESIGHT_CH_CLUSTER).
func coldClusterName() string {
	if v := os.Getenv("QUBESIGHT_CH_CLUSTER"); v != "" {
		return v
	}
	return "qubesight"
}

type procSrcInfo struct {
	at    time.Time
	src   string
	scope string
}

var procSrcCache sync.Map // *GuardiumManager -> procSrcInfo (5 dk)

// processesSource is the source the running queries are read from, and the scope text. If a cluster is defined, clusterAllReplicas(<cluster>, system.processes) (scope: "N replicas");
// if not, or if it cannot be read, system.processes ("this node only").
func (gm *GuardiumManager) processesSource(ctx context.Context) (string, string) {
	if v, ok := procSrcCache.Load(gm); ok {
		if i := v.(procSrcInfo); time.Since(i.at) < 5*time.Minute {
			return i.src, i.scope
		}
	}
	src, scope := "system.processes", "this node only"
	var n uint64
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT count() FROM system.clusters WHERE cluster = ?`, coldClusterName()).Scan(&n); err == nil && n >= 1 {
		src, scope = fmt.Sprintf("clusterAllReplicas('%s', system.processes)", coldClusterName()), fmt.Sprintf("%s of cluster %s", enCount(n, "replica", "replicas"), coldClusterName())
	}
	procSrcCache.Store(gm, procSrcInfo{at: time.Now(), src: src, scope: scope})
	return src, scope
}

// dashInflightInsertFloor: the earliest start of the INSERTs in flight into the raw table (ms, ClickHouse clock); ok=false: no write in flight or it could not be read.
func (gm *GuardiumManager) dashInflightInsertFloor(ctx context.Context) (int64, bool) {
	f, ok, _ := gm.insertFloor(ctx)
	return f, ok
}

// insertFloor returns dashInflightInsertFloor and its scope (whose running queries were seen). If a replica in the cluster does not respond it continues with those that can be seen
// (skip_unavailable_shards); if the whole cluster query fails only this node is read.
func (gm *GuardiumManager) insertFloor(ctx context.Context) (int64, bool, string) {
	src, scope := gm.processesSource(ctx)
	run := func(src string) (int64, uint64, error) {
		var floor int64
		var n uint64
		q := `SELECT coalesce(toInt64(toUnixTimestamp64Milli(now64(3)) - max(elapsed) * 1000), 0), count() FROM ` + src + `
			WHERE query_kind = 'Insert' AND elapsed < ? AND match(query, '^\\s*INSERT\\s+INTO\\s+([A-Za-z0-9_]+\\.){0,1}global_db_activity_logs\\b')`
		if src != "system.processes" {
			q += " SETTINGS skip_unavailable_shards = 1, connect_timeout_with_failover_ms = 3000"
		}
		err := gm.Repo.Conn.QueryRow(ctx, q, dashInsertFloorMaxAge).Scan(&floor, &n)
		return floor, n, err
	}
	floor, n, err := run(src)
	if err != nil && src != "system.processes" {
		procSrcCache.Delete(gm)
		scope = "this node only (the cluster query failed)"
		floor, n, err = run("system.processes")
	}
	if err != nil {
		if dashInsertFloorWarned.CompareAndSwap(false, true) {
			log.Printf("[dash-rollup] could not read the running inserts (the upper bound depends only on the safety margin; the all-day scan catches it): %v", err)
		}
		return 0, false, scope
	}
	return floor, n > 0, scope
}

// dashBound: the received_at upper bound this round will process (ms).
func (gm *GuardiumManager) dashBound(ctx context.Context) int64 {
	bound := gm.chNowMs(ctx) - dashSafetyMs
	if floor, ok := gm.dashInflightInsertFloor(ctx); ok && floor-1000 < bound {
		bound = floor - 1000
	}
	return bound
}
