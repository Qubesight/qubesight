// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorcheck

import (
	"strings"
	"testing"
	"time"
)

const tmpl = "# qs-ingest-allowlist: off\n# qs-config-hash: " + Placeholder + "\nsinks:\n  qs_metrics_out:\n    type: prometheus_exporter\ntransforms:\n  qs_metrics_tag:\n    source: '.tags.qs_cfg = \"" + Placeholder + "\"'\n"

func TestStampIsDeterministicAndReadable(t *testing.T) {
	a, b := Stamp([]byte(tmpl)), Stamp([]byte(tmpl))
	if string(a) != string(b) {
		t.Fatal("aynı içerik farklı özet verdi")
	}
	if strings.Contains(string(a), Placeholder) {
		t.Fatal("yer tutucu kaldı")
	}
	h := ConfigHash(string(a))
	if len(h) != 16 || !strings.Contains(string(a), `qs_cfg = "`+h+`"`) {
		t.Fatalf("özet satırı ve etiket aynı olmalı: %q\n%s", h, a)
	}
	other := Stamp([]byte(strings.Replace(tmpl, "off", "enforce-x", 1)))
	if ConfigHash(string(other)) == h {
		t.Fatal("farklı içerik aynı özeti verdi")
	}
	if ConfigHash(tmpl) != "" {
		t.Fatal("damgalanmamış dosyada özet okunmamalı")
	}
	if string(Stamp([]byte("no placeholder"))) != "no placeholder" {
		t.Fatal("yer tutucusuz içerik değişmemeli")
	}
}

var now = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

func probe(cfg string, age time.Duration, metricsOK bool, metrics, logs string) Probe {
	return Probe{Config: cfg, ConfigRead: true, ConfigAge: age, MetricsOK: metricsOK, Metrics: metrics, Logs: logs, Now: now}
}

const lockFail = `2026-11-18T09:01:12.409077Z  INFO vector::topology::running: Reloading running topology with new configuration.
2026-11-18T09:01:14.208296Z ERROR vector::topology::builder: Configuration error. error=Sink "redpanda_out": error occurred when building buffer: failed to build individual stage 0: failed to load/create ledger: failed to lock buffer.lock; is another Vector process running and using this buffer?
2026-11-18T09:01:15.920876Z ERROR vector::internal_events::process: Reload was not successful. error_code="reload" error_type="configuration_failed" stage="processing"
`

func TestEvaluate(t *testing.T) {
	stamped := string(Stamp([]byte(tmpl)))
	h := ConfigHash(stamped)
	old := string(Stamp([]byte(strings.Replace(tmpl, "off", "old", 1))))
	oh := ConfigHash(old)
	legacy := "# qs-ingest-allowlist: off\nsinks:\n  redpanda_out:\n    type: kafka\n"
	v102 := "# qs-ingest-allowlist: off\nsinks:\n  qs_metrics_out:\n    type: prometheus_exporter\n"
	cases := []struct {
		name  string
		p     Probe
		stale bool
		lock  bool
		r     Reason
	}{
		{"loaded", probe(stamped, time.Hour, true, `qs_cfg="`+h+`"`, ""), false, false, ReasonOK},
		{"loaded with old series still exported", probe(stamped, time.Hour, true, `qs_cfg="`+oh+`"`+"\n"+`qs_cfg="`+h+`"`, ""), false, false, ReasonOK},
		{"settling after write", probe(stamped, 30*time.Second, true, `qs_cfg="`+oh+`"`, lockFail), false, false, ReasonSettling},
		{"settling after vector start", probe(stamped, time.Hour, false, "", "2026-11-18T11:59:30.0Z  INFO vector::config::watcher: Creating configuration file watcher.\n"), false, false, ReasonSettling},
		{"old hash loaded, lock failure", probe(stamped, time.Hour, true, `qs_cfg="`+oh+`"`, lockFail), true, true, ReasonHashMismatch},
		{"old hash loaded, no log", probe(stamped, time.Hour, true, `qs_cfg="`+oh+`"`, ""), true, false, ReasonHashMismatch},
		{"old template without exporter (2.0.101) running", probe(stamped, time.Hour, false, "", lockFail), true, true, ReasonMetricsDown},
		{"2.0.102 template, metrics down", probe(v102, time.Hour, false, "", ""), true, false, ReasonMetricsDown},
		{"2.0.102 template, metrics up", probe(v102, time.Hour, true, "", ""), false, false, ReasonOK},
		{"legacy template, reload failed", probe(legacy, time.Hour, false, "", lockFail), true, true, ReasonReloadFailed},
		{"legacy template, failure then success", probe(legacy, time.Hour, false, "", lockFail+"2026-11-18T09:05:00.0Z  INFO vector: Vector has reloaded. path=x\n"), false, false, ReasonUnknown},
		{"legacy template, failure then restart", probe(legacy, time.Hour, false, "", lockFail+"2026-11-18T09:05:28.83Z  INFO vector::config::watcher: Creating configuration file watcher.\n"), false, false, ReasonUnknown},
		{"legacy, non-lock failure", probe(legacy, time.Hour, false, "", "x Reloading running topology\ny ERROR Configuration error. error=bad vrl\nz Reload was not successful.\n"), true, false, ReasonReloadFailed},
		{"unreadable", Probe{Now: now}, false, false, ReasonUnknown},
	}
	for _, c := range cases {
		v := Evaluate(c.p)
		if v.Stale != c.stale || v.Lock != c.lock || v.Reason != c.r {
			t.Errorf("%s: got stale=%v lock=%v reason=%s, want stale=%v lock=%v reason=%s", c.name, v.Stale, v.Lock, v.Reason, c.stale, c.lock, c.r)
		}
	}
}

func TestTracker(t *testing.T) {
	tr := NewTracker()
	stale := Verdict{Stale: true, Lock: true}
	at := now
	if d := tr.Observe("n1", stale, at); d != Wait {
		t.Fatalf("first stale observation must wait, got %v", d)
	}
	if d := tr.Observe("n1", stale, at.Add(20*time.Second)); d != Wait {
		t.Fatalf("second observation inside MinGap must wait, got %v", d)
	}
	if d := tr.Observe("n1", stale, at.Add(60*time.Second)); d != Restart {
		t.Fatalf("persistent lock failure must restart, got %v", d)
	}
	tr.Restarted("n1", at.Add(60*time.Second))
	// right after a restart: must observe twice again and respect the backoff
	at2 := at.Add(2 * time.Minute)
	tr.Observe("n1", stale, at2)
	if d := tr.Observe("n1", stale, at2.Add(time.Minute)); d != Wait {
		t.Fatalf("backoff must hold, got %v", d)
	}
	if d := tr.Observe("n1", stale, at.Add(12*time.Minute)); d != Restart {
		t.Fatalf("after backoff restart again, got %v", d)
	}
	tr.Restarted("n1", at.Add(12*time.Minute))
	tr.Observe("n1", stale, at.Add(23*time.Minute))
	if d := tr.Observe("n1", stale, at.Add(24*time.Minute)); d != Restart {
		t.Fatalf("third restart allowed, got %v", d)
	}
	tr.Restarted("n1", at.Add(24*time.Minute))
	tr.Observe("n1", stale, at.Add(40*time.Minute))
	if d := tr.Observe("n1", stale, at.Add(41*time.Minute)); d != GiveUp {
		t.Fatalf("max restarts in window must give up, got %v", d)
	}
	// a healthy observation clears the streak; other nodes are independent
	tr.Observe("n2", stale, at)
	tr.Observe("n2", Verdict{}, at.Add(time.Minute))
	if d := tr.Observe("n2", stale, at.Add(2*time.Minute)); d != Wait {
		t.Fatalf("streak must restart after a healthy observation, got %v", d)
	}
	if d := tr.Observe("n2", Verdict{Stale: true}, at.Add(3*time.Minute)); d != NeedVerify {
		t.Fatalf("stale without lock error needs config validation first, got %v", d)
	}
}

func TestParseProbe(t *testing.T) {
	out := "QSMTIME 1794992594\nQSNOW 1794995633\nQSMETRICS ok\nqs_cfg=\"0123456789abcdef\"\nQSCONFIG\n# qs-config-hash: 0123456789abcdef\nsinks: {}\n"
	p := ParseProbe(out, "logs", now)
	if !p.ConfigRead || !p.MetricsOK || p.ConfigAge != 3039*time.Second || !LoadedHashes(p.Metrics)["0123456789abcdef"] || ConfigHash(p.Config) != "0123456789abcdef" || p.Logs != "logs" {
		t.Fatalf("parse: %+v", p)
	}
	down := ParseProbe("QSMTIME -\nQSNOW 5\nQSMETRICS down\nQSCONFIG\n", "", now)
	if down.ConfigRead || down.MetricsOK {
		t.Fatalf("missing file / metrics down: %+v", down)
	}
	if Evaluate(down).Stale {
		t.Fatal("unreadable config must never trigger a restart")
	}
}

// Lab, 2026-11-18: a->b loaded, b->a refused with the buffer lock. For up to a minute the exporter still lists a's series (old timestamp)
// next to b's: only the newest series tells what Vector runs now.
func TestCurrentHashUsesTheNewestSeries(t *testing.T) {
	const a, b = "a103a103a103a103", "b101b101b101b101"
	metrics := `vector_uptime_seconds{host="x",qs_cfg="` + a + `"} 120 1794997050000
vector_uptime_seconds{host="x",qs_cfg="` + b + `"} 180 1794997158003
vector_buffer_events{buffer_type="disk",qs_cfg="` + a + `"} 0 1794997050000`
	if got := CurrentHash(metrics); got != b {
		t.Fatalf("CurrentHash = %q, want %q", got, b)
	}
	p := probe("# qs-config-hash: "+a+"\n", time.Hour, true, metrics, lockFail)
	if v := Evaluate(p); !v.Stale || !v.Lock || v.Reason != ReasonHashMismatch {
		t.Fatalf("a stale series of the wanted digest must not hide a refused reload: %+v", v)
	}
	// probe output keeps "qs_cfg=... <ts>" pairs
	out := "QSMTIME 1000\nQSNOW 5000\nQSMETRICS ok\nqs_cfg=\"" + a + "\" 1794997050000\nqs_cfg=\"" + b + "\" 1794997158003\nQSCONFIG\n# qs-config-hash: " + a + "\n"
	if v := Evaluate(ParseProbe(out, "", now)); !v.Stale {
		t.Fatalf("parsed probe: %+v", v)
	}
	// without timestamps any series counts (older exporters)
	if CurrentHash(`x{qs_cfg="`+a+`"} 1`) != "" || !loaded(`x{qs_cfg="`+a+`"} 1`, a) {
		t.Fatal("no timestamp: fall back to membership")
	}
}
