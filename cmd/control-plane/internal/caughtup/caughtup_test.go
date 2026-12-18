// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package caughtup

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// rd builds readings at 3 s intervals: backlog, in, out per reading.
func rd(rows ...[3]int64) []Reading {
	var out []Reading
	for i, r := range rows {
		out = append(out, Reading{At: t0.Add(time.Duration(i) * 3 * time.Second), Backlog: r[0], In: r[1], Out: r[2]})
	}
	return out
}

func TestJudge(t *testing.T) {
	p := Policy{Seconds: 5, Floor: 100, Ceiling: 1_000_000}
	cases := []struct {
		name string
		rs   []Reading
		want string
	}{
		{"no reading yet", nil, CodeCollecting},
		{"quiet system: nothing waiting, rate 0, no division by zero", rd([3]int64{0, 1000, 1000}, [3]int64{0, 1000, 1000}, [3]int64{0, 1000, 1000}), CodeOK},
		{"nothing waiting on the very first reading", rd([3]int64{0, 0, 0}), CodeOK},
		{"unknown counters and nothing waiting", rd([3]int64{0, -1, -1}), CodeOK},
		{"a backlog needs a second reading", rd([3]int64{40, 1000, 960}), CodeCollecting},
		{"two readings closer than the minimum span", []Reading{{At: t0, Backlog: 40, In: 100, Out: 60}, {At: t0.Add(time.Second), Backlog: 40, In: 110, Out: 70}}, CodeCollecting},
		{"50,000 events/s with 2 s of backlog is not refused",
			rd([3]int64{100000, 0, -0}, [3]int64{100000, 150000, 150000}, [3]int64{100000, 300000, 300000}), CodeOK},
		{"50,000 events/s, 4 s backlog (200k) is within 5 s of the rate",
			rd([3]int64{200000, 0, 0}, [3]int64{200000, 150000, 150000}, [3]int64{200000, 300000, 300000}), CodeOK},
		{"50,000 events/s, 30 s backlog is too much",
			rd([3]int64{1500000, 0, 0}, [3]int64{1500000, 150000, 150000}, [3]int64{1500000, 300000, 300000}), CodeBehind},
		{"low rate: 40 events waiting is under the floor", rd([3]int64{40, 100, 60}, [3]int64{40, 106, 66}, [3]int64{40, 112, 72}), CodeOK},
		{"low rate: 5,000 events are minutes of a 5 events/s feed (the fixed rule would have passed)",
			rd([3]int64{5000, 0, 0}, [3]int64{5000, 15, 15}, [3]int64{5000, 30, 30}), CodeBehind},
		{"sawtooth: batch commit leaves 2,500 at 200 events/s, moving",
			rd([3]int64{0, 0, 0}, [3]int64{1800, 600, 0}, [3]int64{2500, 1200, 0}, [3]int64{300, 1800, 2000}), CodeOK},
		{"stuck worker: the backlog is small and constant, nothing commits",
			rd([3]int64{60, 1000, 940}, [3]int64{60, 1000, 940}, [3]int64{60, 1000, 940}), CodeStuck},
		{"stuck worker: lag grows, nothing commits (behind the allowance)",
			rd([3]int64{600, 1000, 400}, [3]int64{1200, 1600, 400}, [3]int64{1800, 2200, 400}), CodeBehind},
		{"stuck worker below a 30 s allowance (commits stopped, backlog only what arrived since)",
			rd([3]int64{0, 100000, 100000}, [3]int64{3000, 103000, 100000}, [3]int64{6000, 106000, 100000}), "stuck30"},
		{"growing: drains slower than it fills, still under the allowance",
			rd([3]int64{2000, 0, 0}, [3]int64{8000, 12000, 6000}, [3]int64{14000, 24000, 12000}), CodeGrowing},
		{"draining: shrinking backlog under the allowance", rd([3]int64{3000, 0, 0}, [3]int64{2000, 6000, 7000}, [3]int64{900, 12000, 14100}), CodeOK},
	}
	for _, c := range cases {
		pol, want := p, c.want
		if want == "stuck30" { // a flow check allows 30 s of the rate: a worker that stopped committing is still under it for a while
			pol, want = Policy{Seconds: 30, Floor: 100, Ceiling: 1_000_000}, CodeStuck
		}
		v := Judge(c.rs, pol)
		if v.Code != want || v.Caught != (want == CodeOK) {
			t.Errorf("%s: got %+v, want %s", c.name, v, want)
		}
		if v.Caught != (v.Why() == "") {
			t.Errorf("%s: Why() must be empty exactly when caught up, got %q", c.name, v.Why())
		}
	}
}

func TestAllowedIsClampedAndNeverDividesByZero(t *testing.T) {
	p := Policy{Seconds: 2, Floor: 100, Ceiling: 200000}
	for rate, want := range map[float64]int64{0: 100, -5: 100, 10: 100, 200: 400, 50000: 100000, 1e9: 200000} {
		if got := p.Allowed(rate); got != want {
			t.Errorf("rate %v: allowed %d, want %d", rate, got, want)
		}
	}
	// a ceiling below the floor cannot produce an allowance below the floor
	if got := (Policy{Floor: 500, Ceiling: 10}).Allowed(1e6); got != 500 {
		t.Errorf("ceiling below floor: %d", got)
	}
	// identical timestamps (span 0) and a counter that went backwards give rate 0, not NaN or a panic
	v := Judge([]Reading{{At: t0, Backlog: 10, In: 50, Out: 50}, {At: t0, Backlog: 10, In: 10, Out: 10}}, Policy{})
	if v.Code != CodeCollecting || v.Rate != 0 {
		t.Errorf("zero span: %+v", v)
	}
}

func TestWindowKeepsTheNewestReadings(t *testing.T) {
	w := NewWindow(3)
	for i := 0; i < 10; i++ {
		w.Add(Reading{At: t0.Add(time.Duration(i) * 3 * time.Second), Backlog: int64(i), In: int64(i * 100), Out: int64(i * 100)})
	}
	if rs := w.Readings(); len(rs) != 3 || rs[0].Backlog != 7 || rs[2].Backlog != 9 {
		t.Fatalf("window: %+v", rs)
	}
	if v := w.Judge(Policy{}); !v.Caught {
		t.Errorf("small moving backlog: %+v", v)
	}
}
