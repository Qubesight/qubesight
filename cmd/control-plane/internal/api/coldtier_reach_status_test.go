// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
)

// F9 (2.0.140 lab round 2): the status' store.reachable follows the gate; a cached "true" must not survive a confirmed outage.
func TestStoreReachableFollowsTheGate(t *testing.T) {
	info := ColdStoreInfo{Reachable: true, Endpoint: "x:9400"}
	reconcileStoreWithGate(&info, reachDecision{Up: true})
	if !info.Reachable {
		t.Fatal("gate up must keep the cached value")
	}
	reconcileStoreWithGate(&info, reachDecision{Up: false, Confirmed: true, Reason: coldtier.ReasonRefused})
	if info.Reachable || info.Error == "" {
		t.Fatalf("gate down: %+v", info)
	}
	moving := ColdStoreInfo{Reachable: true}
	reconcileStoreWithGate(&moving, reachDecision{Up: false, Confirmed: true, Reason: reachReasonMoving})
	if !moving.Reachable {
		t.Fatal("a planned move window is not an outage of the store")
	}
}

// The node's own probe row (also the first, unconfirmed failure) is the same truth: the cached "reachable" does not survive it.
func TestStoreReachableFollowsTheOwnProbeRow(t *testing.T) {
	now := time.Now()
	rows := []coldReach{{Node: "node-1", Reachable: false, Reason: coldtier.ReasonRefused, CheckedAt: now}, {Node: "node-2", Reachable: true, CheckedAt: now}}
	info := ColdStoreInfo{Reachable: true}
	reconcileStoreWithRows(&info, rows, "node-2", "")
	if !info.Reachable {
		t.Fatal("this node's row is up: nothing changes")
	}
	reconcileStoreWithRows(&info, rows, "node-1", "")
	if info.Reachable || info.Error == "" {
		t.Fatalf("own row down: %+v", info)
	}
	old := ColdStoreInfo{Reachable: true}
	reconcileStoreWithRows(&old, []coldReach{{Node: "node-1", Reachable: false, CheckedAt: now.Add(-time.Hour)}}, "node-1", "")
	if !old.Reachable {
		t.Fatal("a stale row must not decide")
	}
}
