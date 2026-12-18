// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

func TestHomeWindowHours(t *testing.T) {
	for raw, want := range map[string]int{"": 24, "24": 24, "168": 168, "9999": 8760, "-1": 8760, "x": 24, "720": 720, "8760": 8760, "9600": 8760} {
		if got := homeWindowHours(raw); got != want {
			t.Errorf("homeWindowHours(%q) = %d, want %d", raw, got, want)
		}
	}
	if got := homeHourWindow("hour", 0); got != "1 = 1" {
		t.Fatalf("all time window = %q", got)
	}
	if got := homeHourWindow("hour", 24); got != "hour > now() - toIntervalHour(24)" {
		t.Fatalf("24h window = %q", got)
	}
}

// Every pattern detection enters the posture: the high-severity ones are "critical", the others "monitored"; behaviour detections (they count hours, not events) do not.
func TestHomePatternDetectorsSplitBySeverity(t *testing.T) {
	high, other := homePatternDetectors()
	seen := map[string]bool{}
	for _, k := range high {
		seen[k] = true
		if d := secDetectorByKey(k); d == nil || d.Severity != "high" || d.Basis != "pattern" {
			t.Fatalf("%s is not a high pattern detector", k)
		}
	}
	for _, k := range other {
		if seen[k] {
			t.Fatalf("%s in both lists", k)
		}
		if d := secDetectorByKey(k); d == nil || d.Severity == "high" || d.Basis != "pattern" {
			t.Fatalf("%s is not a non-high pattern detector", k)
		}
	}
	for _, d := range securityDetectors {
		in := false
		for _, k := range append(append([]string{}, high...), other...) {
			in = in || k == d.Key
		}
		if (d.Basis == "pattern") != in {
			t.Fatalf("detector %s (basis %s) membership = %v", d.Key, d.Basis, in)
		}
	}
	if !strings.Contains(sqlStringList(high), "'schema_tampering'") || sqlStringList(nil) != "''" {
		t.Fatalf("sql list: %s", sqlStringList(high))
	}
}

func TestFinishHomePosture(t *testing.T) {
	p := homePosture{SQLEvents: 50, Critical: 0, Watched: 0, Classes: []homeClassCount{{"DDL", 2}, {"SELECT", 48}}}
	finishHomePosture(&p)
	if p.Normal != 50 || p.Status != "balanced" || p.Classes[0].Class != "SELECT" {
		t.Fatalf("balanced: %+v", p)
	}
	// Flagged events cannot exceed the SQL total; the normal share does not go negative.
	p = homePosture{SQLEvents: 5, Critical: 3, Watched: 9}
	finishHomePosture(&p)
	if p.Critical != 3 || p.Watched != 2 || p.Normal != 0 || p.Status != "critical" {
		t.Fatalf("clamped: %+v", p)
	}
	p = homePosture{SQLEvents: 0, Critical: 4}
	finishHomePosture(&p)
	if p.Critical != 0 || p.Normal != 0 || p.Status != "balanced" {
		t.Fatalf("empty window: %+v", p)
	}
	// A Guardium policy alert is not a SQL event but it moves the state to "monitored".
	p = homePosture{SQLEvents: 10, PolicyAlerts: 2}
	finishHomePosture(&p)
	if p.Normal != 10 || p.Status != "watch" {
		t.Fatalf("policy alerts: %+v", p)
	}
}

// Invariant: whatever raw counts arrive, normal + monitored + critical == SQL total, no part exceeds the total, the status comes from the corrected
// counts; if the raw flagged count exceeds the total, Clamped is set (lab windows 24h/7d/30d/1y, including the cold tier and restore).
func TestFinishHomePostureInvariant(t *testing.T) {
	cases := []homePosture{
		{SQLEvents: 132},
		{SQLEvents: 1090, Watched: 63, Critical: 76, PolicyAlerts: 18},
		{SQLEvents: 526087, Watched: 1197, Critical: 985},
		{SQLEvents: 7031166, Watched: 3230, Critical: 1114},
		{SQLEvents: 100, Watched: 1500, Critical: 20}, // excess detections from the cold tier
		{SQLEvents: 34, Watched: 0, Critical: 520},    // restored rows: the detection table is larger than the total
		{SQLEvents: 0, Watched: 7, Critical: 7},
		{SQLEvents: ^uint64(0), Watched: ^uint64(0), Critical: ^uint64(0)},
	}
	for _, c := range cases {
		p := c
		raw := c.Watched + c.Critical
		finishHomePosture(&p)
		if p.Normal+p.Watched+p.Critical != p.SQLEvents {
			t.Fatalf("toplam tutmuyor: %+v", p)
		}
		if p.Normal > p.SQLEvents || p.Watched > p.SQLEvents || p.Critical > p.SQLEvents {
			t.Fatalf("parça toplamı aştı: %+v", p)
		}
		over := c.Critical > c.SQLEvents || c.Watched > c.SQLEvents-minU64(c.Critical, c.SQLEvents)
		if over != p.Clamped {
			t.Fatalf("Clamped=%v, beklenen %v (ham %d): %+v", p.Clamped, over, raw, p)
		}
		if p.Critical > 0 && p.Status != "critical" {
			t.Fatalf("durum düzeltilmiş sayıdan çıkmalı: %+v", p)
		}
	}
}

func minU64(a, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}
