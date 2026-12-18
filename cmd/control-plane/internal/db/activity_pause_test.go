// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"testing"
	"time"
)

func TestAggregationBackfillFilterUsesEpochMillis(t *testing.T) {
	since := time.Date(2026, 10, 13, 1, 0, 0, 0, time.FixedZone("EEST", 3*3600))
	got := aggregationBackfillFilter(since)
	want := "received_at >= fromUnixTimestamp64Milli(1791842400000)"
	if got != want {
		t.Fatalf("filter = %q, want %q", got, want)
	}
}

func TestPauseWithoutRepoIsNoop(t *testing.T) {
	var r *ClickHouseRepo
	p := r.PauseActivityAggregation(nil)
	if err := p.Resume(nil); err != nil {
		t.Fatal(err)
	}
}

func TestAggregationHourFilterPrunesByPrimaryKey(t *testing.T) {
	since := time.UnixMilli(1791842400000)
	got := aggregationHourFilter(since, 1791842400)
	want := "received_at >= fromUnixTimestamp64Milli(1791842400000) AND sql_timestamp >= fromUnixTimestamp64Milli(1791842400000) AND sql_timestamp < fromUnixTimestamp64Milli(1791846000000)"
	if got != want {
		t.Fatalf("filter = %q\nwant %q", got, want)
	}
}
