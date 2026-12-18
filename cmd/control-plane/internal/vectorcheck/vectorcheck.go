// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package vectorcheck detects whether Vector has really loaded the configuration on disk and, if it has not, decides whether it can be safely
// restarted (2.0.103).
//
// The problem (2.0.101 -> 2.0.102 lab installation): when the two control-planes were swapped side by side, their templates went back and forth and the disk buffer of Vector's Kafka output
// stayed locked on reload ("failed to lock buffer.lock"); Vector rejected the new configuration and carried on with the old one, and since the file showed the new
// template nobody noticed. This lock is released only by restarting Vector.
//
// The method:
//   - The control plane stamps every configuration it writes with a digest of its content (Stamp): "# qs-config-hash: <digest>" in the first lines, and in the metrics
//     transform (qs_metrics_tag) a qs_cfg="<digest>" label on every metric. If Vector loaded a configuration that digest appears at the metrics endpoint;
//     if it could not, it does not appear because the old transform is running. Digest of the loaded configuration = digest on disk: the one exact equality check.
//   - For a configuration with no digest (an old version or hand-edited) Vector's log is read: if the last reload attempt ended with
//     "Reload was not successful" Vector is not running with the configuration on disk.
//   - A restart is recommended only on a lock error or when the configuration passes the "vector validate --no-environment" check:
//     a Vector restarted with an invalid configuration never comes up (right now at least it is ingesting logs with the old configuration).
//
// The decision lives in pure functions (Evaluate, Tracker); the side that runs the container commands is the update service (its own node, the Docker socket)
// and, for nodes in a cluster that have no update service, the control plane (SSH).
package vectorcheck

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
)

// Placeholder is the text put in place of the digest in the template; Stamp replaces it with the content's digest. The ready configuration in the repository (first install)
// carries the placeholder as is: it does not count as a digest (ConfigHash returns empty).
const Placeholder = "__QS_CFG_HASH__"

// ConfigPath is the configuration file in the Vector container; MetricsURL is the metrics endpoint from inside the container (open only on the container network).
const (
	ConfigPath = "/etc/vector/vector.yaml"
	MetricsURL = "http://127.0.0.1:9598/metrics"
)

var (
	hashLineRe = regexp.MustCompile(`(?m)^# qs-config-hash: ([0-9a-f]{16})\s*$`)
	cfgTagRe   = regexp.MustCompile(`qs_cfg="([0-9a-f]{16})"`)
)

// Stamp replaces the placeholder with the first 16 digits of the SHA-256 digest of the content (in its placeholder form). The same content gives the same digest:
// a rewrite that changes nothing does not require a reload.
func Stamp(cfg []byte) []byte {
	if !strings.Contains(string(cfg), Placeholder) {
		return cfg
	}
	sum := sha256.Sum256(cfg)
	return []byte(strings.ReplaceAll(string(cfg), Placeholder, hex.EncodeToString(sum[:])[:16]))
}

// ConfigHash reads the digest line in the configuration ("" = no digest: an old template, a hand-edited or an unstamped file).
func ConfigHash(cfg string) string {
	if m := hashLineRe.FindStringSubmatch(cfg); m != nil {
		return m[1]
	}
	return ""
}

// LoadedHashes returns the qs_cfg labels in the metrics endpoint text. The metrics exporter may keep the series with the old label for a while (the flush interval);
// the digest of the loaded configuration is always among them.
func LoadedHashes(metrics string) map[string]bool {
	out := map[string]bool{}
	for _, m := range cfgTagRe.FindAllStringSubmatch(metrics, -1) {
		out[m[1]] = true
	}
	return out
}

// CurrentHash returns the qs_cfg value with the newest timestamp in the metrics text ("" = no timestamp). The metrics exporter keeps the labeled series of the configuration before a
// reload for the flush interval (60 s); right after a rejected reload an old "loaded" digest can appear too (lab, 2026-11-18: a->b loaded, b->a rejected, a's series was still there). The one loaded now is
// the series with the newest timestamp, since Vector republishes its internal metrics every 15 s.
func CurrentHash(metrics string) string {
	best, bestTS := "", int64(-1)
	for _, l := range strings.Split(metrics, "\n") {
		m := cfgTagRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		ts := atoi(f[len(f)-1])
		if ts < 1_000_000_000 { // seconds or milliseconds; a value field (a small number) is not counted as a timestamp
			continue
		}
		if ts > bestTS {
			best, bestTS = m[1], ts
		}
	}
	return best
}

// loaded says whether the requested digest is currently loaded in Vector: the newest series if there are timestamps, otherwise any series.
func loaded(metrics, want string) bool {
	if cur := CurrentHash(metrics); cur != "" {
		return cur == want
	}
	return LoadedHashes(metrics)[want]
}

// Probe is the observation collected about a node's Vector.
type Probe struct {
	Config     string        // content of /etc/vector/vector.yaml
	ConfigAge  time.Duration // time elapsed since the file was last written
	MetricsOK  bool          // the metrics endpoint answered with 200
	Metrics    string        // the metrics endpoint text
	Logs       string        // the last lines of Vector's log
	Now        time.Time
	ConfigRead bool // dosya okunabildi
}

// Reason is the reason for the decision (for the record and event text).
type Reason string

const (
	ReasonOK           Reason = "ok"
	ReasonSettling     Reason = "settling"      // the file was just written or Vector just started: waiting
	ReasonUnknown      Reason = "unknown"       // no digest, no error in the log: cannot decide (not touched)
	ReasonHashMismatch Reason = "hash_mismatch" // the metrics endpoint answers but the digest on disk is not loaded
	ReasonMetricsDown  Reason = "metrics_down"  // the configuration defines a metrics endpoint but the endpoint does not answer
	ReasonReloadFailed Reason = "reload_failed" // the last reload failed in the log
)

// Verdict, Evaluate'in sonucudur.
type Verdict struct {
	Stale bool   // Vector is not running with the configuration on disk
	Lock  bool   // the last load error was the disk buffer lock (only a restart releases it; no validation needed)
	Want  string // the digest on disk
	Reason
}

// Settle is the time to wait before deciding after the file is written or Vector starts (a reload takes a few seconds; the metrics
// endpoint is delayed a few seconds at startup).
const Settle = 90 * time.Second

// Evaluate derives the decision from the observation.
func Evaluate(p Probe) Verdict {
	if !p.ConfigRead {
		return Verdict{Reason: ReasonUnknown}
	}
	want := ConfigHash(p.Config)
	v := Verdict{Want: want}
	if p.ConfigAge < Settle {
		v.Reason = ReasonSettling
		return v
	}
	lg := lastReload(p.Logs)
	if !lg.start.IsZero() && !p.Now.IsZero() && p.Now.Sub(lg.start) < Settle {
		v.Reason = ReasonSettling
		return v
	}
	switch {
	case want != "":
		if p.MetricsOK && loaded(p.Metrics, want) {
			v.Reason = ReasonOK
			return v
		}
		v.Stale = true
		if p.MetricsOK {
			v.Reason = ReasonHashMismatch
		} else {
			v.Reason = ReasonMetricsDown
		}
	case strings.Contains(p.Config, "qs_metrics_out:") && !p.MetricsOK:
		v.Stale, v.Reason = true, ReasonMetricsDown
	case lg.failed:
		v.Stale, v.Reason = true, ReasonReloadFailed
	default:
		v.Reason = ReasonUnknown
		if want == "" && strings.Contains(p.Config, "qs_metrics_out:") {
			v.Reason = ReasonOK // 2.0.102 template: the metrics endpoint answers, no error in the log
		}
		return v
	}
	v.Lock = lg.failed && lg.lock
	return v
}

type reloadState struct {
	failed bool      // the last load event failed
	lock   bool      // that failure was the disk buffer lock
	start  time.Time // Vector's last startup (the watcher was set up)
}

// lastReload extracts the result of the last reload in the log. A startup ("Creating configuration file watcher") and a successful load
// ("Vector has reloaded") erase the earlier error.
func lastReload(logs string) reloadState {
	var st reloadState
	sc := bufio.NewScanner(strings.NewReader(logs))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	pendingLock := false
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.Contains(l, "Creating configuration file watcher"):
			st = reloadState{start: logTime(l)}
			pendingLock = false
		case strings.Contains(l, "Vector has reloaded"), strings.Contains(l, "New configuration loaded successfully"):
			st.failed, st.lock, pendingLock = false, false, false
		case strings.Contains(l, "Reloading running topology"):
			pendingLock = false
		case strings.Contains(l, "failed to lock buffer.lock"):
			pendingLock = true
		case strings.Contains(l, "Reload was not successful"), strings.Contains(l, "Failed to reload"):
			st.failed, st.lock = true, pendingLock
		}
	}
	return st
}

// logTime reads the RFC3339 time at the start of a Vector log line (zero if none).
func logTime(l string) time.Time {
	f := strings.Fields(l)
	if len(f) == 0 {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, f[0])
	if err != nil {
		return time.Time{}
	}
	return t
}

// Tracker follows consecutive decisions for the same node and chooses the restart time: two consecutive "stale" observations (at least MinGap apart),
// at least Backoff between restarts, an upper limit of MaxRestarts / Window (once the limit is exceeded the alarm stays on, no restart).
type Tracker struct {
	MinGap      time.Duration
	Backoff     time.Duration
	MaxRestarts int
	Window      time.Duration

	staleSince map[string]time.Time
	staleSeen  map[string]int
	restarts   map[string][]time.Time
}

// NewTracker returns with the default limits.
func NewTracker() *Tracker {
	return &Tracker{MinGap: 45 * time.Second, Backoff: 10 * time.Minute, MaxRestarts: 3, Window: 6 * time.Hour,
		staleSince: map[string]time.Time{}, staleSeen: map[string]int{}, restarts: map[string][]time.Time{}}
}

// Decision, Observe'un sonucudur.
type Decision int

const (
	Wait       Decision = iota // do nothing
	Restart                    // restart now
	GiveUp                     // limit exceeded: no restart, the alarm continues
	NeedVerify                 // stale and no lock error: first validate the configuration, if it passes Restart
)

// Observe records the node's decision and says what to do. When it returns Restart the caller records it with Restarted.
func (t *Tracker) Observe(node string, v Verdict, now time.Time) Decision {
	if !v.Stale {
		delete(t.staleSince, node)
		delete(t.staleSeen, node)
		return Wait
	}
	first, ok := t.staleSince[node]
	if !ok {
		t.staleSince[node] = now
		t.staleSeen[node] = 1
		return Wait
	}
	t.staleSeen[node]++
	if now.Sub(first) < t.MinGap || t.staleSeen[node] < 2 {
		return Wait
	}
	var recent []time.Time
	for _, r := range t.restarts[node] {
		if now.Sub(r) < t.Window {
			recent = append(recent, r)
		}
	}
	t.restarts[node] = recent
	if len(recent) >= t.MaxRestarts {
		return GiveUp
	}
	if len(recent) > 0 && now.Sub(recent[len(recent)-1]) < t.Backoff {
		return Wait
	}
	if !v.Lock {
		return NeedVerify
	}
	return Restart
}

// Restarted records the restart that was done (the consecutive counter is reset: the new Vector also has to be observed twice).
func (t *Tracker) Restarted(node string, now time.Time) {
	t.restarts[node] = append(t.restarts[node], now)
	delete(t.staleSince, node)
	delete(t.staleSeen, node)
}

// ProbeScript is the fixed script that runs inside the Vector container (no user input): file age, metrics endpoint and file content.
// The output format is what ParseProbe expects. The Vector image (alpine) includes busybox stat/date/wget.
const ProbeScript = `f=` + ConfigPath + `; m=$(stat -c %Y "$f" 2>/dev/null || echo -); echo "QSMTIME $m"; echo "QSNOW $(date +%s)"; ` +
	`if wget -q -O /tmp/qs-metrics -T 5 ` + MetricsURL + ` 2>/dev/null; then echo "QSMETRICS ok"; grep 'qs_cfg="' /tmp/qs-metrics | sed -n 's/.*\(qs_cfg="[0-9a-f]*"\).* \([0-9][0-9]*\)$/\1 \2/p' | sort -u | sort -k2,2n | tail -n 20; else echo "QSMETRICS down"; fi; ` +
	`rm -f /tmp/qs-metrics; echo QSCONFIG; cat "$f" 2>/dev/null`

// ParseProbe converts the output of ProbeScript and the separately fetched log text into a Probe.
func ParseProbe(out, logs string, now time.Time) Probe {
	p := Probe{Logs: logs, Now: now}
	var mtime, cnow int64 = -1, -1
	rest := out
	if i := strings.Index(out, "QSCONFIG\n"); i >= 0 {
		p.Config = out[i+len("QSCONFIG\n"):]
		p.ConfigRead = strings.TrimSpace(p.Config) != ""
		rest = out[:i]
	}
	var metrics []string
	for _, l := range strings.Split(rest, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "QSMTIME "):
			mtime = atoi(strings.TrimPrefix(l, "QSMTIME "))
		case strings.HasPrefix(l, "QSNOW "):
			cnow = atoi(strings.TrimPrefix(l, "QSNOW "))
		case l == "QSMETRICS ok":
			p.MetricsOK = true
		case strings.HasPrefix(l, "qs_cfg="):
			metrics = append(metrics, l)
		}
	}
	p.Metrics = strings.Join(metrics, "\n")
	if mtime >= 0 && cnow >= 0 {
		p.ConfigAge = time.Duration(cnow-mtime) * time.Second
	} else {
		p.ConfigRead = false
	}
	return p
}

func atoi(s string) int64 {
	var n int64
	s = strings.TrimSpace(s)
	if s == "" {
		return -1
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int64(c-'0')
	}
	return n
}
