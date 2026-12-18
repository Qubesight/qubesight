// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package hostres

import (
	"bufio"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

// ReadMemory reads memory (AM8): the server's /proc (proc, root /hostfs/proc) if it can be read, its meminfo (source host); otherwise the container's
// view (source container): if there is a cgroup v2 limit (memory.max) the limit and usage (Limited), otherwise the container's /proc/meminfo.
func ReadMemory(root, proc fs.FS) (Memory, error) {
	if proc != nil {
		if m, err := readMeminfo(proc, "meminfo"); err == nil {
			m.Source = SourceHost
			return m, nil
		}
	}
	if root == nil {
		return Memory{}, fmt.Errorf("no file system to read memory from")
	}
	if m, ok := readCgroupMemory(root); ok {
		return m, nil
	}
	m, err := readMeminfo(root, "proc/meminfo")
	if err != nil {
		return Memory{}, err
	}
	m.Source = SourceContainer
	return m, nil
}

// readMeminfo reads the total and available memory from a file in meminfo format.
func readMeminfo(fsys fs.FS, p string) (Memory, error) {
	kv, err := readKV(fsys, p)
	if err != nil {
		return Memory{}, err
	}
	total, avail := kv["MemTotal"]*1024, kv["MemAvailable"]*1024
	if total == 0 || avail > total {
		return Memory{}, fmt.Errorf("meminfo: inconsistent values")
	}
	return Memory{Total: total, Available: avail, UsedPercent: pct(total-avail, total)}, nil
}

// readCgroupMemory reads the cgroup v2 memory limit and usage; ok=false if there is no limit.
func readCgroupMemory(root fs.FS) (Memory, bool) {
	raw, err := fs.ReadFile(root, "sys/fs/cgroup/memory.max")
	if err != nil {
		return Memory{}, false
	}
	v := strings.TrimSpace(string(raw))
	if v == "" || v == "max" {
		return Memory{}, false
	}
	limit, err := strconv.ParseUint(v, 10, 64)
	if err != nil || limit == 0 || limit >= 1<<60 {
		return Memory{}, false
	}
	cur, err := readUint(root, "sys/fs/cgroup/memory.current")
	if err != nil {
		return Memory{}, false
	}
	// The reclaimable part of the page cache (inactive_file) does not count as used (the same as docker stats).
	if st, err := readKV(root, "sys/fs/cgroup/memory.stat"); err == nil {
		if inact := st["inactive_file"]; inact <= cur {
			cur -= inact
		}
	}
	avail := uint64(0)
	if cur < limit {
		avail = limit - cur
	}
	return Memory{Total: limit, Available: avail, UsedPercent: pct(limit-avail, limit), Source: SourceContainer, Limited: true}, true
}

// readCPUCounters reads the total processor counters (AM8): the server's /proc/stat (source host); otherwise the container's view (source container):
// cgroup cpu.stat usage_usec if there is a cpu.max quota (limited), otherwise the container's /proc/stat.
func readCPUCounters(root, proc fs.FS) (s cpuSample, src string, limited bool, cores float64, err error) {
	if proc != nil {
		if s, cores, err := readProcStat(proc, "stat"); err == nil {
			return s, SourceHost, false, cores, nil
		}
	}
	if root == nil {
		return cpuSample{}, "", false, 0, fmt.Errorf("no file system to read cpu counters from")
	}
	if raw, err := fs.ReadFile(root, "sys/fs/cgroup/cpu.max"); err == nil {
		f := strings.Fields(string(raw))
		if len(f) == 2 && f[0] != "max" {
			quota, e1 := strconv.ParseFloat(f[0], 64)
			period, e2 := strconv.ParseFloat(f[1], 64)
			if e1 == nil && e2 == nil && quota > 0 && period > 0 {
				if st, err := readKV(root, "sys/fs/cgroup/cpu.stat"); err == nil {
					return cpuSample{busy: float64(st["usage_usec"])}, SourceContainer, true, quota / period, nil
				}
			}
		}
	}
	s, cores, err = readProcStat(root, "proc/stat")
	if err != nil {
		return cpuSample{}, "", false, 0, err
	}
	return s, SourceContainer, false, cores, nil
}

// readProcStat reads the total and busy jiffies from the "cpu" line of /proc/stat and the number of cores from the "cpuN" lines.
func readProcStat(fsys fs.FS, p string) (cpuSample, float64, error) {
	f, err := fsys.Open(p)
	if err != nil {
		return cpuSample{}, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var s cpuSample
	cores, found := 0.0, false
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		switch {
		case fields[0] == "cpu":
			var total, idle float64
			for i, v := range fields[1:] {
				if i == 8 { // guest and guest_nice are already counted inside user/nice
					break
				}
				n, _ := strconv.ParseFloat(v, 64)
				total += n
				if i == 3 || i == 4 { // idle, iowait
					idle += n
				}
			}
			s.total, s.busy, found = total, total-idle, true
		case strings.HasPrefix(fields[0], "cpu"):
			cores++
		}
	}
	if !found {
		return cpuSample{}, 0, fmt.Errorf("%s: no cpu line", p)
	}
	return s, cores, nil
}

func readUint(fsys fs.FS, p string) (uint64, error) {
	raw, err := fs.ReadFile(fsys, p)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
}

// readKV reads "key value [unit]" lines (meminfo, memory.stat, cpu.stat).
func readKV(fsys fs.FS, p string) (map[string]uint64, error) {
	raw, err := fs.ReadFile(fsys, p)
	if err != nil {
		return nil, err
	}
	out := map[string]uint64{}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(strings.Replace(line, ":", " ", 1))
		if len(f) < 2 {
			continue
		}
		if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
			out[f[0]] = n
		}
	}
	return out, nil
}
