// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package rpupgrade

import (
	"time"

	"github.com/qubesight/control-plane/internal/caughtup"
)

// FlowPolicy is the caught-up rule of the last check of the Redpanda step ("verify the event flow": the worker's consumer group after intake was reopened),
// for the cluster and the single-server runner alike (internal/caughtup).
//
// The group's lag is a sawtooth under live traffic: the worker commits in batches. Measured on the AWS cluster test: 0 .. about 2,500 events at 2 x 100 events/s, so the peak
// is about 12 seconds of the intake. The allowance is 30 seconds of the measured rate (more than twice the measured peak), never less than 100 events and never more
// than 1,000,000. The readings are taken every few seconds; the rule judges the newest four (at least 6 s apart) and refuses a group that holds events while no commit
// happened over them, and a backlog that grows faster than the worker drains it.
var FlowPolicy = caughtup.Policy{Seconds: 30, Floor: 100, Ceiling: 1_000_000, Readings: 4, MinSpan: 6 * time.Second}

// FlowReading turns a parsed "rpk group describe" into a reading of the caught-up rule: the backlog is the group's total lag, In is the sum of the log end offsets
// (events produced), Out the sum of the committed offsets (events consumed). A group without partition rows has no counters (unknown, not zero).
func FlowReading(at time.Time, g Group) caughtup.Reading {
	r := caughtup.Reading{At: at, Backlog: g.TotalLag, In: -1, Out: -1}
	if len(g.Rows) == 0 {
		return r
	}
	var in, out int64
	for _, p := range g.Rows {
		if p.LogEnd > 0 {
			in += p.LogEnd
		}
		if p.CurrentOffset > 0 { // "-" (no commit yet) is -1: nothing consumed on that partition
			out += p.CurrentOffset
		}
	}
	r.In, r.Out = in, out
	return r
}
