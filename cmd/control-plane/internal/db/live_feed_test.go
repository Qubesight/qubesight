// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"testing"
	"time"
)

func TestIsArchiveSource(t *testing.T) {
	for src, want := range map[string]bool{
		"restore:col1.corp.example": true, "backfill:10.0.0.5": true,
		"kafka:raw-db-logs": false, "live:10.0.0.5": false, "filebeat:web1": false, "eventhub:hub": false, "kinesis:s": false, "syslog": false, "": false,
	} {
		if got := IsArchiveSource(src); got != want {
			t.Errorf("IsArchiveSource(%q) = %v, want %v", src, got, want)
		}
	}
}

func hourly(start time.Time, n int, step time.Duration) []time.Time {
	out := make([]time.Time, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, start.Add(time.Duration(i)*step))
	}
	return out
}

func TestLiveSourceExpectedMax(t *testing.T) {
	base := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	// Sparse source (fewer than 6 active hours): one day.
	if got := liveSourceExpectedMax(hourly(base, 3, time.Hour)); got != 24*60 {
		t.Fatalf("sparse = %d, want 1440", got)
	}
	// Her saat olay getiren kaynak: 3 x (60 + 60) = 360 dk.
	if got := liveSourceExpectedMax(hourly(base, 48, time.Hour)); got != 360 {
		t.Fatalf("hourly = %d, want 360", got)
	}
	// Sparse but regular (every 12 hours): the rhythm would be 3 x (720 + 60) = 2340 min; the upper limit for the warning is one day.
	if got := liveSourceExpectedMax(hourly(base, 20, 12*time.Hour)); got != 24*60 {
		t.Fatalf("capped = %d, want 1440", got)
	}
}

func TestSummarizeLiveFeed(t *testing.T) {
	now := time.Date(2026, 10, 23, 17, 0, 0, 0, time.UTC)
	busy := hourly(now.Add(-72*time.Hour), 72, time.Hour)

	// No live source at all (archive only): not defined, no warning.
	if st := summarizeLiveFeed(now, map[string]time.Time{}, nil); st.Configured || st.Silent {
		t.Fatalf("no live source: %+v", st)
	}
	// A single source older than 30 days is forgotten.
	if st := summarizeLiveFeed(now, map[string]time.Time{"kafka:raw-db-logs": now.Add(-40 * 24 * time.Hour)}, nil); st.Configured {
		t.Fatalf("forgotten source must not count: %+v", st)
	}
	// A Kafka that streams hourly has been silent for 27 hours (lab situation): silent; the last ingestion time is reported.
	last := now.Add(-27 * time.Hour)
	st := summarizeLiveFeed(now, map[string]time.Time{"kafka:raw-db-logs": last}, map[string][]time.Time{"kafka:raw-db-logs": busy})
	if !st.Configured || !st.Silent || st.LastReceived == nil || !st.LastReceived.Equal(last) || st.SilentMinutes != 27*60 {
		t.Fatalf("silent kafka: %+v", st)
	}
	// One is silent, the other is flowing: there is a live stream, no warning; the per-source status is kept.
	st = summarizeLiveFeed(now, map[string]time.Time{"kafka:raw-db-logs": last, "filebeat:web1": now.Add(-10 * time.Minute)},
		map[string][]time.Time{"kafka:raw-db-logs": busy, "filebeat:web1": busy})
	if !st.Configured || st.Silent || len(st.Sources) != 2 || st.Sources[0].Source != "filebeat:web1" || !st.Sources[1].Silent {
		t.Fatalf("one live source flowing: %+v", st)
	}
	// With an hourly rhythm a 2-hour silence is not yet beyond the expected limit (360 min).
	st = summarizeLiveFeed(now, map[string]time.Time{"kafka:raw-db-logs": now.Add(-2 * time.Hour)}, map[string][]time.Time{"kafka:raw-db-logs": busy})
	if st.Silent {
		t.Fatalf("2h within the hourly rhythm must not alarm: %+v", st)
	}
}
