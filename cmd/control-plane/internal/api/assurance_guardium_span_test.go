// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
	"time"
)

// Active days cannot be greater than the period: the period is counted in calendar days, not by the hour difference (the "91/90" and "90/89" bug).
func TestGuardiumActiveSpanCalendarDays(t *testing.T) {
	at := func(d, h int) time.Time { return time.Date(2026, 7, 1, h, 0, 0, 0, time.UTC).AddDate(0, 0, d) }
	// 91 calendar days, one event each day; late in the day on the first day, early on the last day.
	var ts []time.Time
	for d := 0; d <= 90; d++ {
		h := 12
		if d == 0 {
			h = 23
		}
		if d == 90 {
			h = 1
		}
		ts = append(ts, at(d, h))
	}
	if a, s := activeSpan(ts); a != 91 || s != 91 {
		t.Fatalf("her gün olay: etkin %d / dönem %d (beklenen 91/91)", a, s)
	}
	// A series with gaps: active < period.
	if a, s := activeSpan([]time.Time{at(0, 22), at(0, 23), at(2, 0), at(9, 3)}); a != 3 || s != 10 {
		t.Fatalf("boşluklu: %d/%d (beklenen 3/10)", a, s)
	}
	// A single day: 1/1 (previously 1/0).
	if a, s := activeSpan([]time.Time{at(5, 4), at(5, 6)}); a != 1 || s != 1 {
		t.Fatalf("tek gün: %d/%d", a, s)
	}
	if a, s := activeSpan(nil); a != 0 || s != 0 {
		t.Fatalf("boş: %d/%d", a, s)
	}
	// Times in a non-UTC zone are counted by the UTC day.
	ist := time.FixedZone("TRT", 3*3600)
	if a, s := activeSpan([]time.Time{time.Date(2026, 7, 2, 1, 0, 0, 0, ist), time.Date(2026, 7, 1, 22, 0, 0, 0, time.UTC)}); a != 1 || s != 1 {
		t.Fatalf("saat dilimi: %d/%d (ikisi de 1 Temmuz UTC)", a, s)
	}
	if n := calendarSpan(at(3, 23), at(3, 0)); n != 1 {
		t.Fatalf("aynı gün: %d", n)
	}
	if n := calendarSpan(at(4, 0), at(3, 0)); n != 0 {
		t.Fatalf("ters sıra: %d", n)
	}
}
