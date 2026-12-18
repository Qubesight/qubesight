// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package hostres

import (
	"testing"
	"time"
)

const gb = 1 << 30

func days(growths ...float64) []DayUsage {
	var out []DayUsage
	used := float64(100 * gb)
	d := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i, g := range growths {
		first := used
		used += g * gb
		out = append(out, DayUsage{Day: d.AddDate(0, 0, i), First: uint64(first), Last: uint64(used)})
	}
	return out
}

// The median is of the non-negative growths of the last 7 days; negative days (retention deletion, volume enlargement) do not enter.
func TestMedianGrowthExcludesNegativeDays(t *testing.T) {
	g, ok := MedianGrowth(days(50, 2, 3, -40, 4, -1, 5, 6))
	// son 7: 2 3 -40 4 -1 5 6 -> negatif olmayan 2 3 4 5 6 -> medyan 4
	if !ok || g != 4*gb {
		t.Fatalf("median = %.2f GB ok=%v, want 4 GB (the 50 GB day is older than 7 days)", g/gb, ok)
	}
	if _, ok := MedianGrowth(days(-1, -2, -3)); ok {
		t.Fatal("only negative days: no median")
	}
	g, _ = MedianGrowth(days(1, 3))
	if g != 2*gb {
		t.Fatalf("even count median = %.2f, want 2", g/gb)
	}
}

// Less than 3 full days have passed: "collecting, N / 3 days", no alarm.
func TestForecastCollecting(t *testing.T) {
	f := Compute(ForecastInput{Days: days(10, 10), Total: 1000 * gb, Used: 500 * gb, GuardPercent: 90})
	if f.State != ForecastCollecting || f.DaysCollected != 2 || f.DaysNeeded != 3 || f.DaysLeft != nil || f.Alarming(14) {
		t.Fatalf("forecast = %+v", f)
	}
}

// Unlimited retention: days left = (threshold - used) / growth; the suggestion is the retention period that will fit.
func TestForecastUnlimitedRetention(t *testing.T) {
	f := Compute(ForecastInput{Days: days(10, 10, 10, 10), Total: 1000 * gb, Used: 800 * gb, GuardPercent: 90, LogBytes: 600 * gb})
	if f.State != ForecastOK || f.GrowthPerDay != 10*gb || f.DaysLeft == nil || *f.DaysLeft != 10 {
		t.Fatalf("forecast = %+v (days left %v), want 10 days at 10 GB/day", f, f.DaysLeft)
	}
	// space left for logs = 900 - (800 - 600) = 700 GB -> 70 days of retention fit
	if f.AvailBytes != 700*gb || f.SuggestRetentionDays != 70 || f.Fits != nil {
		t.Fatalf("avail = %d GB suggest = %d fits = %v", f.AvailBytes/gb, f.SuggestRetentionDays, f.Fits)
	}
	if !f.Alarming(14) || f.Alarming(10) {
		t.Fatal("10 days left: alarm under 14, not under 10")
	}
}

// When disk protection is off the threshold is 95%.
func TestForecastDefaultGuard(t *testing.T) {
	f := Compute(ForecastInput{Days: days(5, 5, 5), Total: 1000 * gb, Used: 700 * gb})
	if f.GuardPercent != 95 || f.DaysLeft == nil || *f.DaysLeft != 50 {
		t.Fatalf("guard %.0f days left %v, want 95%% and 50 days", f.GuardPercent, f.DaysLeft)
	}
}

// The retention fits: steady state, no alarm even if the days left are few.
func TestForecastRetentionFits(t *testing.T) {
	f := Compute(ForecastInput{Days: days(10, 10, 10), Total: 1000 * gb, Used: 850 * gb, GuardPercent: 90, RetentionDays: 30, LogBytes: 300 * gb})
	// need 30 x 10 = 300 GB; remaining = 900 - (850 - 300) = 350 GB -> fits
	if f.Fits == nil || !*f.Fits || f.NeedBytes != 300*gb || f.AvailBytes != 350*gb || f.HoldsDays != 35 || f.SuggestRetentionDays != 0 {
		t.Fatalf("forecast = %+v", f)
	}
	if f.Alarming(14) {
		t.Fatal("retention fits: no forecast alarm even with 5 days to the guard")
	}
}

// The retention does not fit: an alarm and a suggestion of the period that will fit.
func TestForecastRetentionDoesNotFit(t *testing.T) {
	f := Compute(ForecastInput{Days: days(20, 20, 20), Total: 1000 * gb, Used: 800 * gb, GuardPercent: 90, RetentionDays: 90, LogBytes: 500 * gb})
	// need 1800 GB; remaining = 900 - 300 = 600 GB -> holds 30 days
	if f.Fits == nil || *f.Fits || f.HoldsDays != 30 || f.SuggestRetentionDays != 30 || *f.DaysLeft != 5 {
		t.Fatalf("forecast = %+v days left %v", f, f.DaysLeft)
	}
	if !f.Alarming(14) {
		t.Fatal("does not fit and 5 days left: want alarm")
	}
}

// If there is no growth (only negative days) the forecast is "not growing", no alarm; if the threshold is already exceeded the days left is 0.
func TestForecastNoGrowthAndOverGuard(t *testing.T) {
	f := Compute(ForecastInput{Days: days(-5, -5, -5), Total: 100 * gb, Used: 50 * gb, GuardPercent: 90})
	if f.State != ForecastNoGrowth || f.Alarming(14) {
		t.Fatalf("forecast = %+v", f)
	}
	f = Compute(ForecastInput{Days: days(1, 1, 1), Total: 100 * gb, Used: 95 * gb, GuardPercent: 90})
	if f.DaysLeft == nil || *f.DaysLeft != 0 || !f.Alarming(14) {
		t.Fatalf("over the guard: days left %v", f.DaysLeft)
	}
}
