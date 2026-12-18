// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package restoremode

import (
	"context"
	"testing"
	"time"
)

func TestMaintenanceHolds(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	m := Maintenance{Active: true, Service: "clickhouse", Nodes: []string{"lab10", ""}, Until: now.Add(5 * time.Minute)}
	cases := []struct {
		node string
		at   time.Time
		want bool
	}{
		{"lab10", now, true},
		{"", now, true}, // a first-installation node without QUBESIGHT_NODE_NAME, named by the empty entry
		{"lab11", now, false},
		{"lab10", now.Add(5 * time.Minute), false}, // lease expired: a crashed action cannot hold ingest for ever
		{"lab10", now.Add(-time.Second), true},
	}
	for _, c := range cases {
		if got := m.Holds(c.node, c.at); got != c.want {
			t.Errorf("Holds(%q, %v) = %v, want %v", c.node, c.at.Sub(now), got, c.want)
		}
	}
	all := Maintenance{Active: true, Until: now.Add(time.Minute)}
	if !all.Holds("anything", now) {
		t.Error("no node list = every node")
	}
	if (Maintenance{Until: now.Add(time.Minute)}).Holds("x", now) || (Maintenance{}).Holds("", now) {
		t.Error("inactive or empty record holds nothing")
	}
}

func TestColdHoldHoldsOnlyWhileTheLeaseIsValid(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	h := ColdHold{Active: true, By: "admin", Since: now, Until: now.Add(DefaultColdHoldLease)}
	for _, c := range []struct {
		at   time.Duration
		want bool
	}{{0, true}, {14 * time.Minute, true}, {DefaultColdHoldLease, false}, {time.Hour, false}, {-time.Second, true}} {
		if got := h.Holds(now.Add(c.at)); got != c.want {
			t.Errorf("Holds(+%v) = %v, want %v", c.at, got, c.want)
		}
	}
	// a crashed job cannot hold the writers longer than the lease; an inactive or empty record holds nothing
	if (ColdHold{Until: now.Add(time.Hour)}).Holds(now) || (ColdHold{}).Holds(now) {
		t.Fatal("an inactive record holds")
	}
	if ColdHoldActive(context.Background(), nil) {
		t.Fatal("no database must not hold")
	}
}
