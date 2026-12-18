// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package caughtup is the one rule that says "this queue is caught up" for the infrastructure update (2.0.141): the Redpanda step's flow check (cluster and
// single server) and the Vector step's buffer drain use it.
//
// Under live traffic a queue is never exactly empty: the Kafka consumer commits in batches (a sawtooth of lag) and the Vector buffer metric always holds the
// events between "taken from the source" and "acknowledged by Kafka". The first versions of the steps therefore used fixed numbers (lag <= 5000,
// buffer <= 100) tuned at 200 events/s: at 50,000 events/s the same numbers are a tenth of a second (a step that waits its full ten minutes and fails
// although nothing is wrong) and at 2 events/s they are a quarter of an hour of data (a step that passes with minutes of events outstanding).
//
// The rule is relative to the measured intake rate:
//
//	allowed = clamp(rate x Seconds, Floor, Ceiling)             rate = events per second of the window (the larger of arrival and departure)
//	caught up = the backlog is nothing, or (the backlog is within `allowed`, and the queue is moving, and it is not growing)
//
// Nothing waiting is always caught up (a quiet system passes at once, no division by zero: a window without a measurable span has rate 0). A backlog needs
// two readings to measure the rate. A queue that holds events but did not move at all over the window is stuck (a worker that is not committing), and a
// backlog that grew over the window while the queue drained slower than it filled is growing: both are refused, however small the backlog is.
package caughtup

import (
	"fmt"
	"time"
)

// Reading is one look at a queue. In and Out are monotone counters (events that arrived and events that left); a negative value means "not known".
type Reading struct {
	At      time.Time
	Backlog int64 // events waiting
	In      int64 // cumulative events that arrived (Redpanda: sum of the log end offsets; Vector: events received by the buffer)
	Out     int64 // cumulative events that left (Redpanda: sum of the committed offsets; Vector: events sent by the buffer)
}

// Policy tunes the rule for one queue. The zero value of a field takes its default.
type Policy struct {
	Seconds  float64       // the backlog may be this many seconds of the measured rate (default 5)
	Floor    int64         // allowed is never less than this many events (default 100)
	Ceiling  int64         // allowed is never more than this many events, whatever the rate (default 1,000,000)
	Readings int           // readings judged together (default 3)
	MinSpan  time.Duration // the readings must span at least this long to measure a rate (default 5 s)
}

func (p Policy) withDefaults() Policy {
	if p.Seconds <= 0 {
		p.Seconds = 5
	}
	if p.Floor <= 0 {
		p.Floor = 100
	}
	if p.Ceiling <= 0 {
		p.Ceiling = 1_000_000
	}
	if p.Ceiling < p.Floor {
		p.Ceiling = p.Floor
	}
	if p.Readings < 2 {
		p.Readings = 3
	}
	if p.MinSpan <= 0 {
		p.MinSpan = 5 * time.Second
	}
	return p
}

// Verdict codes.
const (
	CodeOK         = "ok"         // caught up
	CodeCollecting = "collecting" // not enough readings yet to measure the rate: read again
	CodeBehind     = "behind"     // the backlog is more than the allowance
	CodeStuck      = "stuck"      // the queue holds events and nothing left it over the window
	CodeGrowing    = "growing"    // the backlog grew over the window and the queue drained slower than it filled
)

// Verdict is the answer of Judge.
type Verdict struct {
	Caught  bool
	Code    string
	Rate    float64 // events per second over the window (0 when it cannot be measured)
	Allowed int64   // the allowance at this rate
	Backlog int64   // the latest backlog
}

// Why is a plain-English reason for a refusal ("" when caught up).
func (v Verdict) Why() string {
	switch v.Code {
	case CodeOK:
		return ""
	case CodeCollecting:
		return fmt.Sprintf("%d events are waiting; a second reading is needed to measure the rate", v.Backlog)
	case CodeBehind:
		return fmt.Sprintf("%d events are waiting; at %.0f events/s no more than %d are allowed", v.Backlog, v.Rate, v.Allowed)
	case CodeStuck:
		return fmt.Sprintf("%d events are waiting and nothing left the queue over the observation window", v.Backlog)
	case CodeGrowing:
		return fmt.Sprintf("the backlog is growing (%d events now; the queue drains slower than it fills)", v.Backlog)
	}
	return v.Code
}

// Allowed is the allowance at a rate (events per second).
func (p Policy) Allowed(rate float64) int64 {
	p = p.withDefaults()
	if rate < 0 {
		rate = 0
	}
	a := int64(rate*p.Seconds + 0.5)
	if a < p.Floor {
		a = p.Floor
	}
	if a > p.Ceiling {
		a = p.Ceiling
	}
	return a
}

// Judge decides on the newest readings (oldest first). Readings out of time order are ignored for the rate (it stays 0).
func Judge(readings []Reading, p Policy) Verdict {
	p = p.withDefaults()
	if len(readings) == 0 {
		return Verdict{Code: CodeCollecting}
	}
	last := readings[len(readings)-1]
	v := Verdict{Backlog: last.Backlog, Allowed: p.Allowed(0)}
	if last.Backlog <= 0 {
		// nothing is waiting: caught up, whatever the rate (a quiet system, or a queue that has just drained)
		v.Caught, v.Code = true, CodeOK
		return v
	}
	if len(readings) < 2 {
		v.Code = CodeCollecting
		return v
	}
	win := readings
	if len(win) > p.Readings {
		win = win[len(win)-p.Readings:]
	}
	first := win[0]
	span := last.At.Sub(first.At)
	if span < p.MinSpan {
		v.Code = CodeCollecting
		return v
	}
	secs := span.Seconds()
	dIn, dOut := int64(-1), int64(-1)
	if first.In >= 0 && last.In >= first.In {
		dIn = last.In - first.In
	}
	if first.Out >= 0 && last.Out >= first.Out {
		dOut = last.Out - first.Out
	}
	rate := 0.0
	if secs > 0 {
		if dIn > 0 {
			rate = float64(dIn) / secs
		}
		if dOut > 0 && float64(dOut)/secs > rate {
			rate = float64(dOut) / secs
		}
	}
	v.Rate, v.Allowed = rate, p.Allowed(rate)
	if last.Backlog > v.Allowed {
		v.Code = CodeBehind
		return v
	}
	if dOut == 0 {
		v.Code = CodeStuck
		return v
	}
	tol := v.Allowed / 2
	if tol < p.Floor {
		tol = p.Floor
	}
	if last.Backlog-first.Backlog > tol && (dOut < 0 || dIn < 0 || dOut < dIn) {
		v.Code = CodeGrowing
		return v
	}
	v.Caught, v.Code = true, CodeOK
	return v
}

// Window keeps the newest readings of one queue (a small ring) so a polling loop can hand them to Judge.
type Window struct {
	max int
	rs  []Reading
}

// NewWindow keeps at most max readings (at least 3).
func NewWindow(max int) *Window {
	if max < 3 {
		max = 3
	}
	return &Window{max: max}
}

// Add appends a reading and drops the oldest beyond the limit.
func (w *Window) Add(r Reading) {
	w.rs = append(w.rs, r)
	if len(w.rs) > w.max {
		w.rs = w.rs[len(w.rs)-w.max:]
	}
}

// Readings returns the kept readings, oldest first.
func (w *Window) Readings() []Reading { return append([]Reading(nil), w.rs...) }

// Judge is Judge over the kept readings.
func (w *Window) Judge(p Policy) Verdict { return Judge(w.rs, p) }
