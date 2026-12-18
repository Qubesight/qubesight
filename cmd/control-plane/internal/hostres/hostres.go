// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package hostres measures the resources (memory, processor, disk) of the server QubeSight runs on (docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md
// Section C1 and AM8). Each node's processing worker measures once a minute; the values reach the control plane with the heartbeat (system_settings worker_beat:<host>, key
// "host_resources") and the ClickHouse host_metrics table.
//
// The readers are behind an interface: the /proc and cgroup v2 tree from an fs.FS (in reality "/" and the server's /proc mounted read-only, in tests the fixed trees under testdata),
// disk measurement from a Statter (statfs on Linux, "cannot be measured" on other operating systems). This way both parsing is tested with
// fixed files and the package compiles on macOS.
//
//   - Memory and processor belong to the SERVER (AM8): the server's /proc is mounted read-only into the worker as /hostfs/proc (QUBESIGHT_HOST_PROC). If present
//     /proc/meminfo MemTotal/MemAvailable and the /proc/stat differences are read (source "host"). If not (an old installation, compose not regenerated)
//     it falls back to the container's view (source "container"): if there is a cgroup v2 limit (memory.max, cpu.max) that limit (Limited), otherwise the container's
//     /proc. With the container view the memory/processor alarm is NOT EVALUATED (the worker's 1 GB limit would produce a needless alarm); the screen says so.
//   - Processor: the average of the last minute and the last 15 minutes is computed from timestamped samples of the total counters.
//   - Disk: the statfs (total, free, inode) of the directories named in QUBESIGHT_HOST_PATHS and mounted read-only into the worker as /hostfs/<name>.
//     Directories on the same file system (e.g. the data directory and the backup volume if they are on the root disk) are reported as a single disk: one disk does not produce two alarms.
//     If the variable is absent or the directory is not mounted the path disk is not reported; the control plane falls back to ClickHouse system.disks.
package hostres

import (
	"errors"
	"io/fs"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Source names (Memory.Source, CPU.Source, Disk.Source).
const (
	// SourceHost: the server's own /proc (memory, processor) or the statfs of the server directory (disk).
	SourceHost = "host"
	// SourceContainer: the worker container's view (the server's /proc is not mounted); the memory/processor alarm is not evaluated.
	SourceContainer = "container"
	// SourceClickHouse: ClickHouse system.disks (the fallback for the data disk when the path disk cannot be measured).
	SourceClickHouse = "clickhouse"
)

// HostFSRoot is the root where the server directories are mounted into the worker (/hostfs/<name>).
const HostFSRoot = "/hostfs"

// EnvPaths is the list of server directories to measure: "data,backup" or labeled "data=/srv/qubesight-node/clickhouse,backup".
const EnvPaths = "QUBESIGHT_HOST_PATHS"

// EnvProc, sunucunun /proc'unun worker'daki yoludur (/hostfs/proc).
const EnvProc = "QUBESIGHT_HOST_PROC"

// DataDisk is the name of the data disk in QUBESIGHT_HOST_PATHS (the forecast and the ClickHouse fallback match this name).
const DataDisk = "data"

// ErrNotAvailable: cannot be measured on this operating system (non-Linux).
var ErrNotAvailable = errors.New("host resources are not available on this operating system")

// Memory is the memory measurement (bytes).
type Memory struct {
	Total       uint64  `json:"total"`
	Available   uint64  `json:"available"`
	UsedPercent float64 `json:"used_percent"`
	Source      string  `json:"source"`            // host | container
	Limited     bool    `json:"limited,omitempty"` // the container's cgroup memory limit (not the server)
}

// CPU is the processor measurement (percent; 100 = all cores or the whole quota full).
type CPU struct {
	BusyPercent float64 `json:"busy_percent"`      // son ~1 dakika
	WindowSec   int     `json:"window_sec"`        // the duration covered by BusyPercent
	Avg15       float64 `json:"avg15_percent"`     // son ~15 dakika
	Avg15Sec    int     `json:"avg15_sec"`         // the duration covered by Avg15 (may be shorter than 15 minutes: the worker has just started)
	Cores       float64 `json:"cores"`             // number of cores or the quota (e.g. 1.5)
	Source      string  `json:"source"`            // host | container
	Limited     bool    `json:"limited,omitempty"` // the container's cgroup processor quota (not the server)
}

// Disk is the measurement of a file system.
type Disk struct {
	Name        string   `json:"name"`            // the name in QUBESIGHT_HOST_PATHS (e.g. data) or "clickhouse"
	Also        []string `json:"also,omitempty"`  // other names on the same file system
	Label       string   `json:"label,omitempty"` // the path on the server (if a label was given)
	Total       uint64   `json:"total"`
	Free        uint64   `json:"free"`
	UsedPercent float64  `json:"used_percent"`
	InodePct    float64  `json:"inode_percent"`
	Source      string   `json:"source"` // host | clickhouse
}

// Used is the used bytes.
func (d Disk) Used() uint64 {
	if d.Free > d.Total {
		return 0
	}
	return d.Total - d.Free
}

// Has is whether the name is on this disk (itself or a name on the same file system).
func (d Disk) Has(name string) bool {
	if d.Name == name {
		return true
	}
	for _, a := range d.Also {
		if a == name {
			return true
		}
	}
	return false
}

// Snapshot is a whole measurement (the "host_resources" block in the heartbeat).
type Snapshot struct {
	At        time.Time `json:"at"`
	Available bool      `json:"available"`
	Reason    string    `json:"reason,omitempty"` // the reason if it cannot be measured
	Memory    *Memory   `json:"memory,omitempty"`
	CPU       *CPU      `json:"cpu,omitempty"`
	Disks     []Disk    `json:"disks"`
	// HostProc: memory and processor were read from the server's /proc (AM8). ProcConfigured: QUBESIGHT_HOST_PROC was given (if given but unreadable
	// HostProc stays false and the screen says the problem).
	HostProc       bool `json:"host_proc"`
	ProcConfigured bool `json:"proc_configured"`
	// PathsConfigured: QUBESIGHT_HOST_PATHS was given; PathProblems: names that were given but cannot be measured (not mounted or could not be read).
	PathsConfigured bool     `json:"paths_configured"`
	PathProblems    []string `json:"path_problems,omitempty"`
}

// DataDisk is the measurement of the data disk (the path disk "data"); ok=false if there is none.
func (s Snapshot) DataDisk() (Disk, bool) {
	for _, d := range s.Disks {
		if d.Has(DataDisk) {
			return d, true
		}
	}
	return Disk{}, false
}

// FSStat, statfs sonucudur.
type FSStat struct {
	Total, Free      uint64 // bytes (Free: the free space available to an unprivileged user, df's "Avail")
	Files, FilesFree uint64
	Dev              uint64 // the device ID of the file system (to merge directories on the same file system)
}

// Statter measures the disk.
type Statter interface {
	// Statfs measures the path's file system.
	Statfs(path string) (FSStat, error)
	// Mounted is whether the path is a separate mount from the container's root file system (an unmounted /hostfs/<name> would show the container's own disk).
	Mounted(path string) bool
}

// PathSpec is a server directory to be measured.
type PathSpec struct {
	Name  string // /hostfs/<Name>
	Label string // the path on the server (display only)
}

// ParsePaths parses the QUBESIGHT_HOST_PATHS value. The name can only be letters, digits, "_" and "-" (the path /hostfs/<name>); an invalid name and "proc"
// (reserved for the server's /proc) are skipped.
func ParsePaths(v string) []PathSpec {
	var out []PathSpec
	seen := map[string]bool{}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, label, _ := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		if !validName(name) || name == "proc" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, PathSpec{Name: name, Label: strings.TrimSpace(label)})
	}
	return out
}

func validName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, c := range s {
		if !(c == '_' || c == '-' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

// cpuSample is a moment of the total counters.
type cpuSample struct {
	at    time.Time
	busy  float64 // /proc/stat: busy jiffies; cgroup: usage_usec
	total float64 // /proc/stat: total jiffies; cgroup: not used
}

// Collector takes the measurements and keeps the processor samples. Safe for concurrent use.
type Collector struct {
	// FS: the container's root file system ("/"), paths relative to the root ("proc/meminfo", "sys/fs/cgroup/memory.max").
	FS fs.FS
	// Proc: the server's /proc (root /hostfs/proc; paths "meminfo", "stat"); if nil the container view is used.
	Proc fs.FS
	// ProcConfigured: QUBESIGHT_HOST_PROC was given.
	ProcConfigured bool
	Stat           Statter
	Paths          []PathSpec
	Configured     bool
	// Unavailable: if not empty no measurement is made (non-Linux); the text is the reason.
	Unavailable string

	mu      sync.Mutex
	samples []cpuSample
	mode    string // the source and mode of the last sample (if it changes the samples are reset)
}

// NewCollector builds the collector for this operating system (paths: the QUBESIGHT_HOST_PATHS value, proc: the QUBESIGHT_HOST_PROC value).
func NewCollector(paths, proc string) *Collector {
	c := newPlatformCollector(strings.TrimSpace(proc))
	c.Paths = ParsePaths(paths)
	c.Configured = strings.TrimSpace(paths) != ""
	c.ProcConfigured = strings.TrimSpace(proc) != ""
	return c
}

// unavailableCollector is the collector of non-Linux operating systems.
func unavailableCollector() *Collector {
	return &Collector{Unavailable: "not available on " + runtime.GOOS}
}

// keepSamples: the time the processor samples are kept (the 15-minute average + margin).
const keepSamples = 16 * time.Minute

// Sample returns the current measurement.
func (c *Collector) Sample(now time.Time) Snapshot {
	s := Snapshot{At: now.UTC(), Disks: []Disk{}, PathsConfigured: c.Configured, ProcConfigured: c.ProcConfigured}
	if c.Unavailable != "" || c.FS == nil {
		s.Reason = c.Unavailable
		if s.Reason == "" {
			s.Reason = ErrNotAvailable.Error()
		}
		return s
	}
	s.Available = true
	if m, err := ReadMemory(c.FS, c.Proc); err == nil {
		s.Memory = &m
		s.HostProc = m.Source == SourceHost
	}
	if cpu, ok := c.sampleCPU(now); ok {
		s.CPU = &cpu
	}
	s.Disks, s.PathProblems = c.readDisks()
	return s
}

// readDisks measures the path disks; those on the same file system are merged (under the first name, the others in Also).
func (c *Collector) readDisks() ([]Disk, []string) {
	out := []Disk{}
	var problems []string
	if c.Stat == nil {
		return out, nil
	}
	byDev := map[uint64]int{}
	for _, p := range c.Paths {
		path := HostFSRoot + "/" + p.Name
		if !c.Stat.Mounted(path) {
			problems = append(problems, p.Name)
			continue
		}
		st, err := c.Stat.Statfs(path)
		if err != nil || st.Total == 0 || st.Free > st.Total {
			problems = append(problems, p.Name)
			continue
		}
		if i, ok := byDev[st.Dev]; ok {
			out[i].Also = append(out[i].Also, p.Name)
			continue
		}
		d := Disk{Name: p.Name, Label: p.Label, Total: st.Total, Free: st.Free, Source: SourceHost}
		d.UsedPercent = pct(st.Total-st.Free, st.Total)
		if st.Files > 0 && st.FilesFree <= st.Files {
			d.InodePct = pct(st.Files-st.FilesFree, st.Files)
		}
		byDev[st.Dev] = len(out)
		out = append(out, d)
	}
	return out, problems
}

// sampleCPU samples the total counters and computes the average of the last minute and the last 15 minutes. There is no value at the first sample.
func (c *Collector) sampleCPU(now time.Time) (CPU, bool) {
	cur, src, limited, cores, err := readCPUCounters(c.FS, c.Proc)
	if err != nil {
		return CPU{}, false
	}
	mode := src
	if limited {
		mode += "/limited"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if mode != c.mode {
		c.samples = nil
		c.mode = mode
	}
	cur.at = now
	c.samples = append(c.samples, cur)
	cut := 0
	for cut < len(c.samples)-1 && now.Sub(c.samples[cut].at) > keepSamples {
		cut++
	}
	c.samples = c.samples[cut:]
	if len(c.samples) < 2 {
		return CPU{}, false
	}
	busy, win := c.avgSince(now, time.Minute, cores, limited)
	avg, win15 := c.avgSince(now, 15*time.Minute, cores, limited)
	return CPU{BusyPercent: busy, WindowSec: int(win.Seconds()), Avg15: avg, Avg15Sec: int(win15.Seconds()), Cores: cores, Source: src, Limited: limited}, true
}

// avgSince is the average busyness since the sample at least "window" ago (the oldest if there is none).
func (c *Collector) avgSince(now time.Time, window time.Duration, cores float64, quota bool) (float64, time.Duration) {
	last := c.samples[len(c.samples)-1]
	from := c.samples[0]
	for i := len(c.samples) - 2; i >= 0; i-- {
		from = c.samples[i]
		if now.Sub(c.samples[i].at) >= window {
			break
		}
	}
	span := last.at.Sub(from.at)
	if span <= 0 {
		return 0, 0
	}
	var v float64
	if quota {
		// usage_usec: the total usage time of all cores; the quota is "cores" cores.
		if cores > 0 {
			v = 100 * (last.busy - from.busy) / (span.Seconds() * 1e6 * cores)
		}
	} else if dt := last.total - from.total; dt > 0 {
		v = 100 * (last.busy - from.busy) / dt
	}
	return clamp(v), span
}

func pct(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return clamp(100 * float64(part) / float64(whole))
}

func clamp(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 100:
		return 100
	}
	return v
}

// SortDisks sorts the disks by name (the data disk first).
func SortDisks(ds []Disk) {
	sort.SliceStable(ds, func(i, j int) bool {
		if ds[i].Has(DataDisk) != ds[j].Has(DataDisk) {
			return ds[i].Has(DataDisk)
		}
		return ds[i].Name < ds[j].Name
	})
}
