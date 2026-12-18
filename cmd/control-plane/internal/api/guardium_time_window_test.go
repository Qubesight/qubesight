// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/url"
	"testing"
	"time"
)

func TestGuardiumRequestedTimeWindow(t *testing.T) {
	start := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	query := url.Values{
		"from": {"2026-09-30T07:30:00Z"},
		"to":   {"2026-09-30T08:00:00Z"},
	}
	from, to, err := guardiumRequestedTimeWindow(query, start, end)
	if err != nil || !from.Equal(start.Add(7*time.Hour+30*time.Minute)) || !to.Equal(start.Add(8*time.Hour)) {
		t.Fatalf("explicit chart/CSV window = %s..%s, error %v", from, to, err)
	}
	if _, _, err := guardiumRequestedTimeWindow(url.Values{"from": {"2026-09-30T07:30:00Z"}}, start, end); err == nil {
		t.Fatal("one-sided window must be rejected")
	}
	if _, _, err := guardiumRequestedTimeWindow(url.Values{"from": {"2026-09-30T08:00:00Z"}, "to": {"2026-09-30T07:30:00Z"}}, start, end); err == nil {
		t.Fatal("reversed window must be rejected")
	}
}

func TestGuardiumSeriesBucketMinutes(t *testing.T) {
	start := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		span time.Duration
		want int
	}{
		{12 * time.Hour, 1}, {24 * time.Hour, 1},
		{48 * time.Hour, 4}, {30 * 24 * time.Hour, 48},
	} {
		if got := guardiumSeriesBucketMinutes(start, start.Add(test.span)); got != test.want {
			t.Errorf("span %s bucket = %d minutes, want %d", test.span, got, test.want)
		}
	}
}
