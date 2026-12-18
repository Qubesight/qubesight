// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Worker heartbeat (2.0.101, AWS cluster test finding B5): a node's processing worker could get stuck in "Created" state (when the restart of the applications after joining
// was left half done) and the cluster state did not show it: since the other node's worker consumed all the partitions ingest was not interrupted and the problem was noticed only ~2 hours later in the pre-check of a patch. Every processing worker now
// writes a heartbeat to PostgreSQL every 30 s; the cluster state and the "Platform component unreachable" alarm show as a problem a full node whose heartbeat was seen once but has not been refreshed for
// 3 minutes. A node whose heartbeat has never been seen (an old-version worker, during a mixed-version update) is not counted, so that it does not produce a false alarm.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/hostres"
)

const (
	settingWorkerBeatPrefix = "worker_beat:"
	workerBeatEvery         = 30 * time.Second
	// workerBeatStale: a last heartbeat older than this is counted as "the worker is not running" (a restart can take ~100 s: stop_grace_period).
	workerBeatStale = 3 * time.Minute
	// workerBeatKeep: records older than this (old containers) are deleted.
	workerBeatKeep = 24 * time.Hour
)

var workerBeatKeyPattern = strings.ReplaceAll(settingWorkerBeatPrefix, "_", `\_`) + "%"

// workerBeat is the heartbeat of a processing worker process. The key is the container (host) name: a re-created container opens a new record.
type workerBeat struct {
	Node    string    `json:"node"` // QUBESIGHT_NODE_NAME (may be empty in the containers of the first installation)
	Host    string    `json:"host"` // container id
	At      time.Time `json:"at"`
	Version string    `json:"version,omitempty"`
	// HostResources: the server's memory/CPU/disk measurement (2.0.139, C1; AM12: this name because the "host" key is used with another meaning).
	// An old worker does not write it (nil).
	HostResources *hostres.Snapshot `json:"host_resources,omitempty"`
	// CHFacts: what this node's own ClickHouse says about its memory ceiling and (when the worker cannot measure the data disk) its disks.
	// One alert round serves the whole cluster and a control plane can only ask its own ClickHouse, so every node publishes its facts here
	// and whichever node evaluates reads them for all nodes (2.0.140, R10-1). Nil from an older worker.
	CHFacts *workerCHFacts `json:"ch_facts,omitempty"`
}

// StartWorkerBeat writes the processing worker's heartbeat (until ctx ends). A write error does not affect ingest, it only goes to the log.
// The heartbeat also carries the server resource measurement (measured once a minute) and if ch is given the measurement is written to ClickHouse host_metrics.
func StartWorkerBeat(ctx context.Context, db *sql.DB, ch driver.Conn) {
	if db == nil {
		return
	}
	host, _ := os.Hostname()
	b := workerBeat{Node: strings.TrimSpace(os.Getenv("QUBESIGHT_NODE_NAME")), Host: host, Version: runningVersion()}
	hs := newHostSampler(ch, b.Node, os.Getenv(hostres.EnvPaths), os.Getenv(hostres.EnvProc))
	beat := func() {
		b.At = time.Now().UTC()
		b.HostResources = hs.tick(ctx, b.At)
		b.CHFacts = hs.chFacts(ctx, b.At, b.HostResources)
		raw, _ := json.Marshal(b)
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if _, err := db.ExecContext(wctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingWorkerBeatPrefix+host, string(raw)); err != nil && ctx.Err() == nil {
			log.Printf("[worker] could not write the heartbeat: %v", err)
			return
		}
		_, _ = db.ExecContext(wctx, `DELETE FROM system_settings WHERE key LIKE $1 AND updated_at < NOW() - make_interval(secs => $2)`,
			workerBeatKeyPattern, workerBeatKeep.Seconds())
	}
	go func() {
		beat()
		t := time.NewTicker(workerBeatEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				beat()
			}
		}
	}()
}

// readWorkerBeats are the recorded heartbeats.
func readWorkerBeats(ctx context.Context, db *sql.DB) ([]workerBeat, error) {
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT value FROM system_settings WHERE key LIKE $1`, workerBeatKeyPattern)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []workerBeat
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var b workerBeat
		if json.Unmarshal(raw, &b) == nil && !b.At.IsZero() {
			out = append(out, b)
		}
	}
	return out, rows.Err()
}

// staleWorker: a full node whose heartbeat was seen once but is not refreshed.
type staleWorker struct {
	Node string
	Last time.Time
}

func staleWorkerProblem(s staleWorker, now time.Time) Loc {
	ago := now.Sub(s.Last).Round(time.Minute)
	return L(fmt.Sprintf("%s: worker çalışmıyor (son sinyal %s önce); bu düğüm log işlemiyor — Sistem ve Küme → Servis günlükleri ya da düğümde 'compose up -d worker'", s.Node, humanDur(ago, "tr")),
		fmt.Sprintf("%s: worker is not running (last signal %s ago); this node is not processing logs — System and Cluster → Service logs, or 'compose up -d worker' on the node", s.Node, humanDur(ago, "en")))
}

// humanDur is a short duration in minutes/hours.
func humanDur(d time.Duration, lang string) string {
	m := int(d.Minutes())
	if m < 60 {
		if lang == "tr" {
			return fmt.Sprintf("%d dk", m)
		}
		return fmt.Sprintf("%d min", m)
	}
	if lang == "tr" {
		return fmt.Sprintf("%d sa %d dk", m/60, m%60)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}
