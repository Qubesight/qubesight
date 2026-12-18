// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
	"time"
)

// Enrichment is done only if the event is within the time range of the session whose information was obtained (with a one-day margin). 2026-11-07 lab: the 30 August 21:00
// event had been written with the client of the 4 August 07:53-07:58 session.
func TestEnrichWindowMatches(t *testing.T) {
	ev := time.Date(2024, 8, 30, 21, 0, 23, 0, time.UTC)
	for _, c := range []struct {
		start, end string
		want       bool
	}{
		{"2024-08-04 07:53:37", "2024-08-04 07:58:21", false}, // lab case
		{"2024-08-30 20:55:00", "2024-08-30 21:10:00", true},
		{"2024-08-30 23:30:00", "", true},  // time zone margin (local +03:00)
		{"2024-09-02 00:00:00", "", false}, // a session that starts after the event
		{"2024-08-20 10:00:00", "", true},  // a long session whose close is unknown
		{"", "", false},                    // start unknown
		{"bozuk", "2024-08-31 00:00:00", false},
		{"2024-08-30 20:00:00", "2024-08-31 02:00:00", true},
	} {
		if got := enrichWindowMatches(ev, c.start, c.end); got != c.want {
			t.Errorf("start=%q end=%q: %v, want %v", c.start, c.end, got, c.want)
		}
	}
}
