// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The worker side of host resource measurement (2.0.139, docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md C1): the heartbeat loop measures once a minute, puts the measurement
// in the heartbeat ("host_resources") and writes it to ClickHouse host_metrics. If the path disk "data" cannot be measured (no mount: an old installation or one
// updated by a GUI patch without regenerating compose) this node's ClickHouse data disk (local system.disks) is written to the history under the name "clickhouse":
// the forecast works on an installation without mounts too. A write error does not affect ingest; it is logged at most once an hour.

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/hostres"
	"github.com/qubesight/control-plane/internal/lifecycle"
)

// hostSampleEvery: the measurement interval (the heartbeat is 30 s; it measures on every second beat).
const hostSampleEvery = 55 * time.Second

type hostSampler struct {
	c    *hostres.Collector
	ch   driver.Conn
	node string

	mu       sync.Mutex
	last     time.Time
	facts    *workerCHFacts
	snap     *hostres.Snapshot
	tableOK  bool
	warnedAt time.Time
}

func newHostSampler(ch driver.Conn, node, paths, proc string) *hostSampler {
	return &hostSampler{c: hostres.NewCollector(paths, proc), ch: ch, node: node}
}

// tick measures again if needed and returns the latest measurement.
func (h *hostSampler) tick(ctx context.Context, now time.Time) *hostres.Snapshot {
	if h == nil || h.c == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.snap != nil && now.Sub(h.last) < hostSampleEvery {
		return h.snap
	}
	s := h.c.Sample(now)
	h.snap, h.last = &s, now
	if h.ch != nil && s.Available {
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := h.write(wctx, s)
		cancel()
		if err != nil && ctx.Err() == nil && now.Sub(h.warnedAt) > time.Hour {
			h.warnedAt = now
			log.Printf("[worker] could not write the host resource measurement to host_metrics: %v", err)
		}
	}
	return h.snap
}

// write writes the measurement to host_metrics (creates the table if absent).
func (h *hostSampler) write(ctx context.Context, s hostres.Snapshot) error {
	if !h.tableOK {
		if err := h.ch.Exec(ctx, hostres.MetricsDDL); err != nil {
			return err
		}
		h.tableOK = true
	}
	var extra []hostres.Disk
	if _, ok := s.DataDisk(); !ok {
		extra = localCHDisks(ctx, h.ch)
	}
	return insertHostMetrics(ctx, h.ch, hostres.Rows(h.node, s, extra))
}

// localCHDisks groups the attached ClickHouse's local disks by file system (the same rule as lifecycle.Pressures).
func localCHDisks(ctx context.Context, conn driver.Conn) []hostres.Disk {
	ds, err := lifecycle.LoadDisks(ctx, conn)
	if err != nil {
		return nil
	}
	ps, err := lifecycle.Pressures(ds)
	if err != nil {
		return nil
	}
	out := make([]hostres.Disk, 0, len(ps))
	for _, p := range ps {
		out = append(out, hostres.CHDisk(p.Disks, p.Total, p.Total-p.Used))
	}
	return out
}

func insertHostMetrics(ctx context.Context, conn driver.Conn, rows []hostres.MetricRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO host_metrics (ts, node, cpu_pct, mem_used_pct, mem_total, disk_name, disk_total, disk_free, inode_pct)`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := batch.Append(r.TS, r.Node, r.CPUPct, r.MemUsedPct, r.MemTotal, r.DiskName, r.DiskTotal, r.DiskFree, r.InodePct); err != nil {
			_ = batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// workerCHFacts is the per-node ClickHouse view a worker publishes in its heartbeat (see workerBeat.CHFacts). At is when it was read: a reader
// treats facts older than workerBeatStale as unknown.
type workerCHFacts struct {
	MemCap    uint64         `json:"clickhouse_memory_cap,omitempty"`
	HostTotal uint64         `json:"clickhouse_host_memory,omitempty"`
	MemLimit  uint64         `json:"clickhouse_container_limit,omitempty"`
	Disks     []hostres.Disk `json:"disks,omitempty"`
	At        time.Time      `json:"at"`
}

// chFacts reads the memory ceiling, the server's memory and (only when the worker has no measured data disk) the local ClickHouse disks, at most
// once per hostSampleEvery. A failed read returns the previous facts with their old At, so they age out instead of being replaced by a guess.
func (h *hostSampler) chFacts(ctx context.Context, now time.Time, snap *hostres.Snapshot) *workerCHFacts {
	if h == nil || h.ch == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.facts != nil && now.Sub(h.facts.At) < hostSampleEvery {
		return h.facts
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, t, l, err := localCHMemory(rctx, h.ch)
	if err != nil || c == 0 {
		return h.facts
	}
	f := &workerCHFacts{MemCap: c, HostTotal: t, MemLimit: l, At: now}
	if snap == nil || !snap.Available {
		f.Disks = localCHDisks(rctx, h.ch)
	} else if _, ok := snap.DataDisk(); !ok {
		f.Disks = localCHDisks(rctx, h.ch)
	}
	h.facts = f
	return f
}
