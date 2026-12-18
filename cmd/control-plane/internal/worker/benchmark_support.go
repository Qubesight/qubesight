// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ---- isolated schema: DDL rewrite and verification ----

// benchRewriteDDL rewrites the CREATE statement of a table/view in the production database for the isolated benchmark database: qualified references
// to the copied tables (default.table, `default`.`table`) are converted to benchDB. In the end NO qualified reference to the production database must remain; if one does an error is returned
// (otherwise a materialized view's target would write to the real summary table and pollute real data).
func benchRewriteDDL(ddl, prodDB, benchDB string, tables []string) (string, error) {
	out := ddl
	for _, t := range tables {
		for _, pair := range [][2]string{
			{"`" + prodDB + "`.`" + t + "`", benchDB + "." + t},
			{"`" + prodDB + "`." + t, benchDB + "." + t},
			{prodDB + ".`" + t + "`", benchDB + "." + t},
			{prodDB + "." + t, benchDB + "." + t},
		} {
			out = strings.ReplaceAll(out, pair[0], pair[1])
		}
	}
	// In a cluster the production tables must be replicated (tied to the replicas by the path in Keeper). If the temporary copy were opened with the same path it would
	// interfere with production's replication: the engine is converted to the equivalent local engine (the measurement measures this server's write).
	out = benchLocalEngine(out)
	if err := benchAssertIsolated(out, prodDB); err != nil {
		return "", err
	}
	return out, nil
}

// benchReplicatedEngine: Replicated*MergeTree('<keeper path>', '<replica>'[, engine arguments]).
var benchReplicatedEngine = regexp.MustCompile(`\bReplicated([A-Za-z]*MergeTree)\(\s*'(?:[^'\\]|\\.)*'\s*,\s*'(?:[^'\\]|\\.)*'\s*(?:,\s*)?`)

// benchLocalEngine converts replicated MergeTree engines to their local equivalent: ReplicatedReplacingMergeTree('/path', '{replica}', ver) ->
// ReplacingMergeTree(ver). The Keeper path and replica name are dropped; the engine's own arguments are preserved.
func benchLocalEngine(ddl string) string {
	return benchReplicatedEngine.ReplaceAllString(ddl, "${1}(")
}

// benchAssertIsolated checks whether a qualified reference to the production database remains in the statement.
func benchAssertIsolated(ddl, prodDB string) error {
	// There can be no replicated table in the temporary database (it would bind to the production path in Keeper).
	if regexp.MustCompile(`\bReplicated[A-Za-z]*MergeTree\s*\(`).MatchString(ddl) {
		return fmt.Errorf("çoğaltmalı motor yerel motora çevrilemedi")
	}
	re := regexp.MustCompile("(?:^|[^A-Za-z0-9_`])`?" + regexp.QuoteMeta(prodDB) + "`?\\s*\\.\\s*[`A-Za-z_]")
	if loc := re.FindStringIndex(ddl); loc != nil {
		end := loc[1] + 40
		if end > len(ddl) {
			end = len(ddl)
		}
		return fmt.Errorf("üretim veritabanına başvuru yalıtılamadı: %q", ddl[loc[0]:end])
	}
	return nil
}

var benchMVTarget = regexp.MustCompile("(?i)\\bTO\\s+(?:`?([A-Za-z0-9_]+)`?\\s*\\.\\s*)?`?([A-Za-z0-9_]+)`?")

// benchMVTargetTable returns the TO <database>.<target> target table of a materialized view; empty if none.
func benchMVTargetTable(ddl string) string {
	// "CREATE MATERIALIZED VIEW db.name TO db.target (...)": the first TO after the header.
	idx := strings.Index(strings.ToUpper(ddl), " TO ")
	if idx < 0 {
		return ""
	}
	if m := benchMVTarget.FindStringSubmatch(ddl[idx:]); m != nil {
		return m[2]
	}
	return ""
}

// ---- ileti havuzu ----

// benchPool is the benchmark's pre-generated message pool: events are not regenerated on every call (generation CPU would steal from the measured worker CPU); the pool is used cyclically
// and for each message a single fixed-width field (session_id, which enters the event signature) is replaced with a counter: so every event gets a unique signature/event ID.
type benchPool struct {
	msgs    [][]byte
	offs    []int
	next    int
	counter uint64
	scratch []byte
	avg     int
}

const benchSessionPlaceholder = "000000000"

// newBenchPool builds a pool from gen of at most maxBytes bytes (at least minMsgs, at most maxMsgs messages).
func newBenchPool(gen *BenchGenerator, maxBytes, minMsgs, maxMsgs int, now time.Time) (*benchPool, error) {
	p := &benchPool{}
	total := 0
	for len(p.msgs) < maxMsgs {
		raw, _ := gen.Event(now)
		raw.SessionId = benchSessionPlaceholder
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, err
		}
		key := []byte(`"session_id":"` + benchSessionPlaceholder + `"`)
		i := bytes.Index(b, key)
		if i < 0 {
			return nil, fmt.Errorf("benchmark ileti şablonunda session_id alanı yok")
		}
		p.msgs = append(p.msgs, b)
		p.offs = append(p.offs, i+len(`"session_id":"`))
		total += len(b)
		if len(p.msgs) >= minMsgs && total >= maxBytes {
			break
		}
	}
	p.avg = total / len(p.msgs)
	return p, nil
}

// Next returns the unique form of the next message in the pool. The returned slice is valid until the next call to Next (decoding copies the fields).
func (p *benchPool) Next() []byte {
	i := p.next
	p.next = (p.next + 1) % len(p.msgs)
	src := p.msgs[i]
	if cap(p.scratch) < len(src) {
		p.scratch = make([]byte, len(src))
	}
	buf := p.scratch[:len(src)]
	copy(buf, src)
	p.counter++
	n := p.counter % 1_000_000_000
	off := p.offs[i]
	for d := len(benchSessionPlaceholder) - 1; d >= 0; d-- {
		buf[off+d] = byte('0' + n%10)
		n /= 10
	}
	return buf
}

// ---- measurement statistics ----

type benchFlush struct {
	at      time.Time
	events  int
	latency time.Duration
}

type benchStats struct {
	TPSAvg    float64
	TPSMedian float64
	TPSPeak   float64
	Events    int64
	Seconds   float64
	P50ms     float64
	P95ms     float64
	MaxMs     float64
	Series    []float64
}

// benchSummarize computes the average/median/peak event rate and batch latencies from the batch completions in the measurement window. The rate is computed from the events processed between the
// completion of the first measured batch and the completion of the last (a half batch at the window edge does not distort the rate); the per-second series is the
// linear interpolation of the cumulative count.
func benchSummarize(flushes []benchFlush) benchStats {
	var s benchStats
	if len(flushes) == 0 {
		return s
	}
	lats := make([]float64, 0, len(flushes))
	for _, f := range flushes {
		s.Events += int64(f.events)
		lats = append(lats, float64(f.latency)/float64(time.Millisecond))
	}
	sort.Float64s(lats)
	pct := func(p float64) float64 {
		return lats[int(math.Min(float64(len(lats)-1), math.Floor(p*float64(len(lats)-1)+0.5)))]
	}
	s.P50ms, s.P95ms, s.MaxMs = pct(0.50), pct(0.95), lats[len(lats)-1]

	if len(flushes) < 3 {
		first, last := flushes[0], flushes[len(flushes)-1]
		s.Seconds = last.at.Sub(first.at.Add(-first.latency)).Seconds()
		if s.Seconds > 0 {
			s.TPSAvg = float64(s.Events) / s.Seconds
		}
		s.TPSMedian, s.TPSPeak = s.TPSAvg, s.TPSAvg
		return s
	}
	t0 := flushes[0].at
	var cum []float64 // cumulative event count after t0, at each completion
	total := 0.0
	for _, f := range flushes[1:] {
		total += float64(f.events)
		cum = append(cum, total)
	}
	s.Seconds = flushes[len(flushes)-1].at.Sub(t0).Seconds()
	if s.Seconds <= 0 {
		return s
	}
	s.TPSAvg = total / s.Seconds
	// Per-second series: sample the cumulative count curve at whole seconds.
	at := func(sec float64) float64 {
		prevT, prevC := 0.0, 0.0
		for i, f := range flushes[1:] {
			t := f.at.Sub(t0).Seconds()
			if sec <= t {
				if t == prevT {
					return cum[i]
				}
				return prevC + (cum[i]-prevC)*(sec-prevT)/(t-prevT)
			}
			prevT, prevC = t, cum[i]
		}
		return total
	}
	prev := 0.0
	for sec := 1.0; sec <= math.Floor(s.Seconds); sec++ {
		v := at(sec)
		s.Series = append(s.Series, v-prev)
		prev = v
	}
	if len(s.Series) == 0 {
		s.Series = []float64{s.TPSAvg}
	}
	sorted := append([]float64(nil), s.Series...)
	sort.Float64s(sorted)
	s.TPSMedian = sorted[len(sorted)/2]
	s.TPSPeak = sorted[len(sorted)-1]
	return s
}

// ---- process and host measurements ----

// benchProcessCPUSeconds is the CPU seconds this process has spent so far (user + system).
func benchProcessCPUSeconds() float64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return float64(ru.Utime.Sec) + float64(ru.Utime.Usec)/1e6 + float64(ru.Stime.Sec) + float64(ru.Stime.Usec)/1e6
}

// benchProcessRSSBytes is the process's resident memory size (Linux: /proc/self/status VmRSS; 0 elsewhere).
func benchProcessRSSBytes() int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

// benchParseCPUMax extracts the core limit from the cgroup v2 cpu.max content ("max 100000" or "200000 100000"); 0 if unlimited.
func benchParseCPUMax(s string) float64 {
	f := strings.Fields(strings.TrimSpace(s))
	if len(f) < 2 || f[0] == "max" {
		return 0
	}
	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || quota <= 0 || period <= 0 {
		return 0
	}
	return quota / period
}

// benchParseMemTotal returns MemTotal in bytes from the /proc/meminfo content; 0 if absent.
func benchParseMemTotal(meminfo string) int64 {
	for _, line := range strings.Split(meminfo, "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		if f := strings.Fields(line); len(f) >= 2 {
			if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil && kb > 0 {
				return kb * 1024
			}
		}
	}
	return 0
}

// HostMemoryBytes is the machine memory this process sees (Linux; 0 elsewhere); the control-plane uses it to show its own machine.
func HostMemoryBytes() int64 { return benchHostMemoryBytes() }

// benchHostMemoryBytes is the machine memory this process sees (Linux; 0 elsewhere).
func benchHostMemoryBytes() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	return benchParseMemTotal(string(b))
}

// benchCgroupCPULimit is the container's CPU limit (cores; cgroup v2 cpu.max, v1 cfs quota); 0 if unlimited or unreadable.
func benchCgroupCPULimit() float64 {
	if b, err := os.ReadFile("/sys/fs/cgroup/cpu.max"); err == nil {
		return benchParseCPUMax(string(b))
	}
	q, err1 := os.ReadFile("/sys/fs/cgroup/cpu/cpu.cfs_quota_us")
	p, err2 := os.ReadFile("/sys/fs/cgroup/cpu/cpu.cfs_period_us")
	if err1 == nil && err2 == nil {
		quota, e1 := strconv.ParseFloat(strings.TrimSpace(string(q)), 64)
		period, e2 := strconv.ParseFloat(strings.TrimSpace(string(p)), 64)
		if e1 == nil && e2 == nil && quota > 0 && period > 0 {
			return quota / period
		}
	}
	return 0
}

// benchCgroupMemoryLimit is the container's memory limit (cgroup v2 memory.max, v1 memory.limit_in_bytes); 0 if unlimited or unreadable.
func benchCgroupMemoryLimit() int64 {
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		if b, err := os.ReadFile(p); err == nil {
			s := strings.TrimSpace(string(b))
			if s == "" || s == "max" {
				continue
			}
			if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 && n < 1<<60 {
				return n
			}
		}
	}
	return 0
}
