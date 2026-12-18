// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Lab, 2026-11-18: the alert engine ran on whichever control plane held the lock and could only probe its own Vector, so node-2's stale
// Vector opened the alarm and node-1's round closed it again every 30 s (16 alarms, 16 notifications). Each node now records its own
// state; any engine round sees every node and keeps one alarm per node open.
func TestVectorConfigMatchesArePerNodeAndStable(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 45, 0, 0, time.UTC)
	states := []vectorCfgState{
		{Node: "node-2", At: now.Add(-20 * time.Second), Stale: true, TR: "yüklemedi", EN: "did not load"},
		{Node: "node-1", At: now.Add(-10 * time.Second)},
		{Node: "node-3", At: now.Add(-10 * time.Minute), Stale: true}, // old record (node down): no decision
	}
	ms := vectorConfigMatches(states, now)
	if len(ms) != 1 || ms[0].Fingerprint != "component|vector-config@node-2" || ms[0].Summary != "yüklemedi" {
		t.Fatalf("matches: %+v", ms)
	}
	// the same answer whichever node evaluates: nothing in the result depends on the local node
	if again := vectorConfigMatches(states, now.Add(5*time.Second)); len(again) != 1 || again[0].Fingerprint != ms[0].Fingerprint {
		t.Fatalf("second round: %+v", again)
	}
	if ms := vectorConfigMatches([]vectorCfgState{{Node: "", At: now, Stale: true}}, now); len(ms) != 1 || ms[0].Fingerprint != "component|vector-config" {
		t.Fatalf("single server without a node name keeps the old fingerprint: %+v", ms)
	}
}

func TestVectorConfigStateRoundTrip(t *testing.T) {
	pg := testutil.Postgres(t)
	ctx := context.Background()
	now := time.Now().UTC()
	writeVectorCfgState(ctx, pg, vectorCfgState{Node: "node-1", At: now})
	writeVectorCfgState(ctx, pg, vectorCfgState{Node: "node-2", At: now, Stale: true, TR: "x", EN: "y"})
	writeVectorCfgState(ctx, pg, vectorCfgState{Node: "node-2", At: now.Add(time.Second), Stale: true, TR: "x2", EN: "y2"}) // upsert
	got, err := readVectorCfgStates(ctx, pg)
	if err != nil || len(got) != 2 {
		t.Fatalf("read: %v %+v", err, got)
	}
	ms := vectorConfigMatches(got, now.Add(2*time.Second))
	if len(ms) != 1 || ms[0].Fingerprint != "component|vector-config@node-2" || ms[0].Summary != "x2" {
		t.Fatalf("matches: %+v", ms)
	}
}
