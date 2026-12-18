// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auditheartbeat

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func TestKeyLong(t *testing.T) {
	if Key("db1") != "audit_heartbeat/db1" {
		t.Fatal(Key("db1"))
	}
	long := strings.Repeat("a", 300)
	k := Key(long)
	if len(k) > 128 || k != Key(long) || k == Key(long+"b") {
		t.Fatalf("long key %d", len(k))
	}
}

func TestMergeKeepsMaxGapAndDropsOld(t *testing.T) {
	h := t0.Truncate(time.Hour).Unix()
	a := Record{Asset: "x", First: t0.Add(-30 * time.Hour), Last: t0.Add(-time.Minute), Gaps: map[int64]int64{h: 10, h - 3600: 50, h - 30*3600: 9999}}
	b := Record{First: t0.Add(-40 * time.Hour), Last: t0, Gaps: map[int64]int64{h: 70}}
	m := Merge(a, b, t0)
	if m.First != b.First || m.Last != b.Last || m.Gaps[h] != 70 || m.Gaps[h-3600] != 50 {
		t.Fatalf("%+v", m)
	}
	if _, ok := m.Gaps[h-30*3600]; ok {
		t.Fatal("old hour kept")
	}
}

func TestExpectedAdaptive(t *testing.T) {
	h := t0.Truncate(time.Hour).Unix()
	// regular heartbeat every 10 s: floor of 15 minutes
	reg := Record{First: t0.Add(-48 * time.Hour), Last: t0, Gaps: map[int64]int64{h: 11}}
	if e := reg.Expected(t0, Params{}); e != 15*time.Minute {
		t.Fatalf("regular %v", e)
	}
	// business hours only: a 14 h overnight gap in the window -> 84 h
	bh := Record{First: t0.Add(-72 * time.Hour), Last: t0, Gaps: map[int64]int64{h - 10*3600: 14 * 3600}}
	if e := bh.Expected(t0, Params{}); e != 84*time.Hour {
		t.Fatalf("business hours %v", e)
	}
}

func TestArmedNeedsHistory(t *testing.T) {
	r := Record{First: t0.Add(-23 * time.Hour), Last: t0}
	if r.Armed(t0, Params{}) {
		t.Fatal("armed too early (first night of a business-hours server)")
	}
	r.First = t0.Add(-25 * time.Hour)
	if !r.Armed(t0, Params{}) {
		t.Fatal("not armed after 24 h")
	}
}

func TestPipelineHandoverAndRestart(t *testing.T) {
	var p Pipeline
	p = p.Advance(t0)
	if !p.Since.Equal(t0) {
		t.Fatal("first start")
	}
	// another node takes over within 2 minutes: Since stays
	p = p.Advance(t0.Add(90 * time.Second))
	if !p.Since.Equal(t0) {
		t.Fatalf("hand-over moved Since: %v", p.Since)
	}
	// a 10 minute outage of the pipeline: timers restart
	p = p.Advance(t0.Add(12 * time.Minute))
	if !p.Since.Equal(t0.Add(12 * time.Minute)) {
		t.Fatalf("restart must restart timers: %v", p.Since)
	}
}

func TestSilenceIgnoresPipelineOutage(t *testing.T) {
	r := Record{Last: t0}
	pl := Pipeline{AliveAt: t0.Add(20 * time.Minute), Since: t0.Add(19 * time.Minute)}
	now := t0.Add(21 * time.Minute)
	d, ok := Silence(r, pl, now)
	if !ok || d != 2*time.Minute {
		t.Fatalf("silence %v %v (worker was down until minute 19)", d, ok)
	}
	// nobody consuming now: nothing may be judged
	if _, ok := Silence(r, pl, t0.Add(40*time.Minute)); ok {
		t.Fatal("stale pipeline must not judge sources")
	}
	if _, ok := Silence(r, Pipeline{}, now); ok {
		t.Fatal("no pipeline marker must not judge sources")
	}
}
