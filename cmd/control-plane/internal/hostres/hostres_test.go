// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package hostres

import (
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.05 }

// If the server's /proc (AM8) is mounted memory is read from it; the container's cgroup limit is ignored.
func TestReadMemoryPrefersHostProc(t *testing.T) {
	m, err := ReadMemory(os.DirFS("testdata/container-limited"), os.DirFS("testdata/host-proc"))
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != SourceHost || m.Limited {
		t.Fatalf("source = %q limited = %v, want host", m.Source, m.Limited)
	}
	if m.Total != 16303428*1024 || m.Available != 1630342*1024 || !near(m.UsedPercent, 90.0) {
		t.Fatalf("memory = %+v, want 16303428 kB total, 90.0%% used", m)
	}
}

// If there is no server /proc the container view: the cgroup limit if there is one (inactive_file does not count as used), source container.
func TestReadMemoryContainerLimit(t *testing.T) {
	m, err := ReadMemory(os.DirFS("testdata/container-limited"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != SourceContainer || !m.Limited || m.Total != 1<<30 || !near(m.UsedPercent, 80.0) {
		t.Fatalf("memory = %+v, want container limit 1 GiB at 80%%", m)
	}
}

// An unlimited container: the container's own /proc/meminfo, again source container (it does not count as the server's measurement).
func TestReadMemoryContainerUnlimited(t *testing.T) {
	m, err := ReadMemory(os.DirFS("testdata/container-unlimited"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != SourceContainer || m.Limited || m.Total != 8388608*1024 || !near(m.UsedPercent, 25.0) {
		t.Fatalf("memory = %+v, want container view 8 GiB at 25%%", m)
	}
}

// A corrupt server meminfo (total 0) is ignored and it falls back to the container view; if nothing can be read, an error.
func TestReadMemoryBrokenHostProcFallsBack(t *testing.T) {
	m, err := ReadMemory(os.DirFS("testdata/container-unlimited"), os.DirFS("testdata/broken-proc"))
	if err != nil || m.Source != SourceContainer {
		t.Fatalf("got %+v, %v; want container fallback", m, err)
	}
	if _, err := ReadMemory(fstest.MapFS{}, nil); err == nil {
		t.Fatal("empty file system: want an error")
	}
}

func TestReadCPUCountersSources(t *testing.T) {
	s, src, lim, cores, err := readCPUCounters(os.DirFS("testdata/container-limited"), os.DirFS("testdata/host-proc"))
	if err != nil || src != SourceHost || lim || cores != 4 {
		t.Fatalf("host: src=%q lim=%v cores=%v err=%v", src, lim, cores, err)
	}
	// total = user..steal (guest excluded) = 1000+0+500+8000+300+0+100+100 = 10000; busy = total - idle - iowait = 1700
	if s.total != 10000 || s.busy != 1700 {
		t.Fatalf("host counters = %+v, want total 10000 busy 1700", s)
	}
	s, src, lim, cores, err = readCPUCounters(os.DirFS("testdata/container-limited"), nil)
	if err != nil || src != SourceContainer || !lim || cores != 1.5 || s.busy != 90000000 {
		t.Fatalf("limited: %+v src=%q lim=%v cores=%v err=%v", s, src, lim, cores, err)
	}
	_, src, lim, cores, err = readCPUCounters(os.DirFS("testdata/container-unlimited"), nil)
	if err != nil || src != SourceContainer || lim || cores != 2 {
		t.Fatalf("unlimited: src=%q lim=%v cores=%v err=%v", src, lim, cores, err)
	}
}

// The processor percentage is from the difference between two samples: no value at the first sample; the 1-minute and 15-minute averages are separate windows.
func TestCollectorCPUAverages(t *testing.T) {
	proc := fstest.MapFS{"meminfo": {Data: []byte("MemTotal: 1000 kB\nMemAvailable: 500 kB\n")}}
	setStat := func(busy, idle int) {
		proc["stat"] = &fstest.MapFile{Data: []byte(strings.Join([]string{
			"cpu  " + itoa(busy) + " 0 0 " + itoa(idle) + " 0 0 0 0 0 0", "cpu0 0 0 0 0 0 0 0 0 0 0", "cpu1 0 0 0 0 0 0 0 0 0 0"}, "\n"))}
	}
	c := &Collector{FS: fstest.MapFS{}, Proc: proc}
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	setStat(0, 0)
	if s := c.Sample(t0); s.CPU != nil || !s.HostProc || s.Memory == nil || s.Memory.Source != SourceHost {
		t.Fatalf("first sample: cpu=%v hostproc=%v mem=%+v", s.CPU, s.HostProc, s.Memory)
	}
	// 100% busy for 14 minutes, 0% in the last minute.
	busy, idle := 0, 0
	for i := 1; i <= 14; i++ {
		busy += 6000
		setStat(busy, idle)
		c.Sample(t0.Add(time.Duration(i) * time.Minute))
	}
	idle += 6000
	setStat(busy, idle)
	s := c.Sample(t0.Add(15 * time.Minute))
	if s.CPU == nil || s.CPU.Source != SourceHost {
		t.Fatalf("cpu = %+v", s.CPU)
	}
	if !near(s.CPU.BusyPercent, 0) || s.CPU.WindowSec != 60 {
		t.Fatalf("last minute = %.1f%% over %ds, want 0%% over 60s", s.CPU.BusyPercent, s.CPU.WindowSec)
	}
	if !near(s.CPU.Avg15, 100*14.0/15) || s.CPU.Avg15Sec != 900 {
		t.Fatalf("15 min = %.2f%% over %ds, want 93.33%% over 900s", s.CPU.Avg15, s.CPU.Avg15Sec)
	}
	if !CPUHigh(s.CPU, 90) || CPUHigh(s.CPU, 95) {
		t.Fatalf("CPUHigh(90/95) wrong for avg %.2f", s.CPU.Avg15)
	}
}

// cgroup quota: usage_usec / (duration x quota). At 1.5 cores 45 s of usage in 60 s = 50%.
func TestCollectorCPUQuota(t *testing.T) {
	root := fstest.MapFS{"sys/fs/cgroup/cpu.max": {Data: []byte("150000 100000\n")}}
	set := func(u int) {
		root["sys/fs/cgroup/cpu.stat"] = &fstest.MapFile{Data: []byte("usage_usec " + itoa(u) + "\n")}
	}
	c := &Collector{FS: root}
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	set(0)
	c.Sample(t0)
	set(45_000_000)
	s := c.Sample(t0.Add(time.Minute))
	if s.CPU == nil || s.CPU.Source != SourceContainer || !s.CPU.Limited || !near(s.CPU.BusyPercent, 50) {
		t.Fatalf("cpu = %+v, want container quota at 50%%", s.CPU)
	}
	if s.HostProc {
		t.Fatal("no memory/host proc: HostProc must be false")
	}
	// CPUHigh gives no false alarm before the quota-limited 15 minutes are complete.
	if CPUHigh(s.CPU, 10) {
		t.Fatal("CPUHigh must wait for a 14-minute window")
	}
}

type fakeStat struct {
	mounted map[string]bool
	st      map[string]FSStat
}

func (f fakeStat) Statfs(p string) (FSStat, error) {
	s, ok := f.st[p]
	if !ok {
		return FSStat{}, errors.New("no such path")
	}
	return s, nil
}
func (f fakeStat) Mounted(p string) bool { return f.mounted[p] }

// Path disks: two names on the same file system are a single disk (one disk does not produce two alarms); an unmounted path is in the problem list.
func TestCollectorDisks(t *testing.T) {
	st := fakeStat{
		mounted: map[string]bool{"/hostfs/data": true, "/hostfs/backup": true, "/hostfs/logs": true},
		st: map[string]FSStat{
			"/hostfs/data":   {Total: 1000, Free: 150, Files: 100, FilesFree: 5, Dev: 7},
			"/hostfs/backup": {Total: 1000, Free: 150, Files: 100, FilesFree: 5, Dev: 7},
			"/hostfs/logs":   {Total: 0, Free: 0, Dev: 9},
		},
	}
	c := &Collector{FS: fstest.MapFS{}, Stat: st, Paths: ParsePaths("data=/srv/qs/clickhouse, backup, logs, missing, bad/name, proc"), Configured: true}
	s := c.Sample(time.Now())
	if len(s.Disks) != 1 {
		t.Fatalf("disks = %+v, want one (data+backup share a file system)", s.Disks)
	}
	d := s.Disks[0]
	if d.Name != "data" || d.Label != "/srv/qs/clickhouse" || !d.Has("backup") || !near(d.UsedPercent, 85) || !near(d.InodePct, 95) || d.Source != SourceHost {
		t.Fatalf("disk = %+v", d)
	}
	if strings.Join(s.PathProblems, ",") != "logs,missing" {
		t.Fatalf("problems = %v, want logs,missing (bad/name and proc are not valid names)", s.PathProblems)
	}
	if dd, ok := s.DataDisk(); !ok || dd.Name != "data" {
		t.Fatal("DataDisk not found")
	}
	// Inode 95% >= critical 90%: critical even if the disk is 85% full.
	if lv := DiskLevel(d, 80, 90); lv != LevelCritical {
		t.Fatalf("level = %q, want critical (inodes)", lv)
	}
}

func TestDiskLevelThresholds(t *testing.T) {
	for _, c := range []struct {
		used float64
		want string
	}{{79.9, LevelNone}, {80, LevelWarn}, {89.9, LevelWarn}, {90, LevelCritical}, {100, LevelCritical}} {
		if got := DiskLevel(Disk{UsedPercent: c.used}, 80, 90); got != c.want {
			t.Errorf("used %.1f: %q, want %q", c.used, got, c.want)
		}
	}
}

func TestMemHighFor(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	series := func(n int, v float64) []MemSample {
		var out []MemSample
		for i := 0; i < n; i++ {
			out = append(out, MemSample{At: now.Add(-time.Duration(i) * time.Minute), UsedPercent: v})
		}
		return out
	}
	if !MemHighFor(series(10, 92), 90, 10, now) {
		t.Fatal("10 samples over 9 minutes at 92%: want high")
	}
	if MemHighFor(series(5, 95), 90, 10, now) {
		t.Fatal("only 4 minutes of history: not yet")
	}
	s := series(10, 95)
	s[3].UsedPercent = 89
	if MemHighFor(s, 90, 10, now) {
		t.Fatal("one sample below the threshold breaks the run")
	}
	// A low measurement outside the window does not break the condition.
	s = append(series(10, 95), MemSample{At: now.Add(-20 * time.Minute), UsedPercent: 10})
	if !MemHighFor(s, 90, 10, now) {
		t.Fatal("a low sample outside the window must not count")
	}
}

func TestRowsAndCHDisk(t *testing.T) {
	at := time.Date(2026, 12, 5, 12, 0, 0, 500, time.UTC)
	s := Snapshot{At: at, Available: true, Memory: &Memory{Total: 10, UsedPercent: 50}, CPU: &CPU{BusyPercent: 12}}
	rows := Rows("node-1", s, nil)
	if len(rows) != 1 || rows[0].DiskName != "" || rows[0].MemUsedPct != 50 || rows[0].CPUPct != 12 || rows[0].Node != "node-1" || rows[0].TS.Nanosecond() != 0 {
		t.Fatalf("no-disk rows = %+v", rows)
	}
	ch := CHDisk([]string{"default", "cold_local"}, 1000, 400)
	if ch.Name != CHDataDiskName || ch.Source != SourceClickHouse || !near(ch.UsedPercent, 60) {
		t.Fatalf("ch disk = %+v", ch)
	}
	if other := CHDisk([]string{"cold"}, 10, 5); other.Name != "clickhouse:cold" {
		t.Fatalf("non-default disk name = %q", other.Name)
	}
	s.Disks = []Disk{{Name: "data", Total: 100, Free: 30}}
	rows = Rows("n", s, []Disk{ch})
	if len(rows) != 2 || rows[0].DiskName != "data" || rows[1].DiskName != "clickhouse" || rows[1].DiskFree != 400 {
		t.Fatalf("rows = %+v", rows)
	}
	if Rows("n", Snapshot{}, nil) != nil {
		t.Fatal("unavailable snapshot must not produce rows")
	}
}

// Outside Linux the collector says "cannot be measured" and produces no rows (it compiles and runs on macOS).
func TestUnavailableCollector(t *testing.T) {
	c := unavailableCollector()
	s := c.Sample(time.Now())
	if s.Available || s.Reason == "" || s.Disks == nil {
		t.Fatalf("snapshot = %+v", s)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
