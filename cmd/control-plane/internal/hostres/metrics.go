// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package hostres

import "time"

// MetricsTable is the ClickHouse table of the measurement history (C1): one row per minute per node and disk, kept for 90 days. The forecast (C3) and the memory
// alarm's "for 10 minutes" condition are read from here. In a cluster the table is replicated (chcluster.WrapConn): every node sees the history of all nodes.
const MetricsTable = "host_metrics"

// MetricsTTLDays is the day the history is kept to.
const MetricsTTLDays = 90

// MetricsDDL creates the table.
const MetricsDDL = `CREATE TABLE IF NOT EXISTS host_metrics (
	ts DateTime('UTC'),
	node LowCardinality(String),
	cpu_pct Float32,
	mem_used_pct Float32,
	mem_total UInt64,
	disk_name LowCardinality(String),
	disk_total UInt64,
	disk_free UInt64,
	inode_pct Float32
) ENGINE = MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (node, disk_name, ts) TTL ts + INTERVAL 90 DAY`

// MetricRow is a row of host_metrics.
type MetricRow struct {
	TS         time.Time
	Node       string
	CPUPct     float32
	MemUsedPct float32
	MemTotal   uint64
	DiskName   string
	DiskTotal  uint64
	DiskFree   uint64
	InodePct   float32
}

// Rows converts a measurement into rows: one row per disk (processor and memory are the same on every row). Additional disks (e.g. the ClickHouse data disk when there is no path disk)
// are given with "extra". If there is no disk at all a single row with an empty disk name is written for processor and memory. A snapshot that cannot be measured produces no rows.
func Rows(node string, s Snapshot, extra []Disk) []MetricRow {
	if !s.Available {
		return nil
	}
	base := MetricRow{TS: s.At.UTC().Truncate(time.Second), Node: node}
	if s.CPU != nil {
		base.CPUPct = float32(s.CPU.BusyPercent)
	}
	if s.Memory != nil {
		base.MemUsedPct, base.MemTotal = float32(s.Memory.UsedPercent), s.Memory.Total
	}
	disks := append(append([]Disk{}, s.Disks...), extra...)
	if len(disks) == 0 {
		return []MetricRow{base}
	}
	out := make([]MetricRow, 0, len(disks))
	for _, d := range disks {
		r := base
		r.DiskName, r.DiskTotal, r.DiskFree, r.InodePct = d.Name, d.Total, d.Free, float32(d.InodePct)
		out = append(out, r)
	}
	return out
}

// CHDisk produces a single disk record from ClickHouse's local disks on the same file system (fallback, source clickhouse). The name is "clickhouse";
// for additional file systems that do not contain the "default" disk "clickhouse:<first disk>".
func CHDisk(names []string, total, free uint64) Disk {
	name := "clickhouse"
	hasDefault := false
	for _, n := range names {
		if n == "default" {
			hasDefault = true
		}
	}
	if !hasDefault && len(names) > 0 {
		name = "clickhouse:" + names[0]
	}
	d := Disk{Name: name, Label: joinNames(names), Total: total, Free: free, Source: SourceClickHouse}
	if free <= total {
		d.UsedPercent = pct(total-free, total)
	}
	return d
}

func joinNames(ns []string) string {
	out := ""
	for i, n := range ns {
		if i > 0 {
			out += ", "
		}
		out += n
	}
	return out
}

// CHDataDiskName is the name of the data disk in the ClickHouse fallback (the forecast looks at this name's history).
const CHDataDiskName = "clickhouse"
