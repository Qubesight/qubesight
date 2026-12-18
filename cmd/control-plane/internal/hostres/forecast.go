// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package hostres

import (
	"math"
	"sort"
	"time"
)

// Disk forecast (docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md C3).
//
// Daily growth = the change in the used bytes of the data disk within a day (host_metrics: the first and last measurement of the day). The median of the last 7 full days
// is taken (at least 3 days; with fewer "collecting, N / 3 days"). Negative days (retention deletion or the volume being enlarged) do not
// enter the median. days_left = (protection threshold bytes - used) / daily growth; the protection threshold is its percentage if disk protection is on, otherwise 95%.

// Forecast states.
const (
	ForecastCollecting = "collecting" // less than 3 full days have passed
	ForecastOK         = "ok"         // growth computed
	ForecastNoGrowth   = "no_growth"  // enough history but the disk is not growing (median <= 0)
)

// ForecastMinDays is the number of full days required before a forecast; ForecastWindowDays is the most days the median looks at.
const (
	ForecastMinDays    = 3
	ForecastWindowDays = 7
	// DefaultGuardPercent: the fullness the forecast targets when disk protection is off.
	DefaultGuardPercent = 95
)

// DayUsage is a day's used-bytes measurements (the first and last sample of the day).
type DayUsage struct {
	Day   time.Time `json:"day"`
	First uint64    `json:"first"`
	Last  uint64    `json:"last"`
}

// Growth is the day's growth (bytes; may be negative).
func (d DayUsage) Growth() float64 { return float64(d.Last) - float64(d.First) }

// ForecastInput, tahminin girdisidir.
type ForecastInput struct {
	// Days: full days (today excluded), oldest to newest.
	Days         []DayUsage
	Total, Used  uint64
	GuardPercent float64 // 0 ise DefaultGuardPercent
	// RetentionDays: the retention period (0 = unlimited).
	RetentionDays int
	// LogBytes: the bytes on this disk of the log tables managed by retention (0 if unknown: the calculation becomes more conservative).
	LogBytes uint64
}

// Forecast, tahmin sonucudur.
type Forecast struct {
	State         string  `json:"state"`
	DaysCollected int     `json:"days_collected"`
	DaysNeeded    int     `json:"days_needed"`
	GrowthPerDay  float64 `json:"growth_per_day"` // bytes/day (median)
	GuardPercent  float64 `json:"guard_percent"`
	GuardBytes    uint64  `json:"guard_bytes"`
	// DaysLeft: the days left to the protection threshold (nil if there is no growth; 0 if the threshold is exceeded).
	DaysLeft      *float64 `json:"days_left,omitempty"`
	RetentionDays int      `json:"retention_days"`
	// If retention is time-limited: Fits = period x growth <= the space left for logs; NeedBytes, AvailBytes, HoldsDays (the days that can be held at this rate).
	Fits       *bool  `json:"fits,omitempty"`
	NeedBytes  uint64 `json:"need_bytes,omitempty"`
	AvailBytes uint64 `json:"avail_bytes"`
	HoldsDays  int    `json:"holds_days,omitempty"`
	// SuggestRetentionDays: the retention period that will fit (when unlimited or when it does not fit; 0 = no suggestion).
	SuggestRetentionDays int `json:"suggest_retention_days,omitempty"`
}

// MedianGrowth is the median of the non-negative growths of the last ForecastWindowDays days; ok=false: there is no non-negative day at all.
func MedianGrowth(days []DayUsage) (float64, bool) {
	if len(days) > ForecastWindowDays {
		days = days[len(days)-ForecastWindowDays:]
	}
	var g []float64
	for _, d := range days {
		if v := d.Growth(); v >= 0 {
			g = append(g, v)
		}
	}
	if len(g) == 0 {
		return 0, false
	}
	sort.Float64s(g)
	n := len(g)
	if n%2 == 1 {
		return g[n/2], true
	}
	return (g[n/2-1] + g[n/2]) / 2, true
}

// Compute, tahmini hesaplar.
func Compute(in ForecastInput) Forecast {
	guard := in.GuardPercent
	if guard <= 0 || guard > 100 {
		guard = DefaultGuardPercent
	}
	f := Forecast{DaysCollected: len(in.Days), DaysNeeded: ForecastMinDays, GuardPercent: guard, RetentionDays: in.RetentionDays}
	f.GuardBytes = uint64(float64(in.Total) * guard / 100)
	// The space left for logs (up to the threshold): threshold - (used - current log bytes). If the log bytes are unknown (0) only the gap left to the threshold.
	other := in.Used
	if in.LogBytes <= other {
		other -= in.LogBytes
	} else {
		other = 0
	}
	if f.GuardBytes > other {
		f.AvailBytes = f.GuardBytes - other
	}
	if len(in.Days) < ForecastMinDays {
		f.State = ForecastCollecting
		return f
	}
	g, ok := MedianGrowth(in.Days)
	if !ok || g <= 0 {
		f.State = ForecastNoGrowth
		return f
	}
	f.State = ForecastOK
	f.GrowthPerDay = g
	left := 0.0
	if f.GuardBytes > in.Used {
		left = float64(f.GuardBytes-in.Used) / g
	}
	left = math.Round(left*10) / 10
	f.DaysLeft = &left
	holds := int(float64(f.AvailBytes) / g)
	if in.RetentionDays > 0 {
		f.NeedBytes = uint64(float64(in.RetentionDays) * g)
		fits := f.NeedBytes <= f.AvailBytes
		f.Fits = &fits
		f.HoldsDays = holds
		if !fits {
			f.SuggestRetentionDays = holds
		}
	} else {
		f.SuggestRetentionDays = holds
	}
	return f
}

// Alarming is the condition of the forecast alarm: growth computed, the days left to the threshold below the limit and (if retention is time-limited) the retention does not fit. If the retention
// fits the disk reaches a steady state and the days left lose their meaning.
func (f Forecast) Alarming(days float64) bool {
	if f.State != ForecastOK || f.DaysLeft == nil {
		return false
	}
	if f.Fits != nil && *f.Fits {
		return false
	}
	return *f.DaysLeft < days
}

// ---- thresholds ----

// Disk levels.
const (
	LevelNone     = ""
	LevelWarn     = "warn"
	LevelCritical = "critical"
)

// DiskLevel is the fullness level of the disk: the larger of the fullness or the inode fullness is compared with the thresholds (if inodes run out the disk
// cannot be written to even if it looks empty).
func DiskLevel(d Disk, warn, critical float64) string {
	v := math.Max(d.UsedPercent, d.InodePct)
	switch {
	case critical > 0 && v >= critical:
		return LevelCritical
	case warn > 0 && v >= warn:
		return LevelWarn
	}
	return LevelNone
}

// MemSample is a memory measurement (host_metrics).
type MemSample struct {
	At          time.Time
	UsedPercent float64
}

// MemHighFor: in the last "minutes" minutes all measurements are above the threshold and the measurements cover this period (the first measurement at least minutes-1 minutes ago;
// measured once a minute). A measurement gap (the worker stopped) does not break the period but does not extend the coverage either.
func MemHighFor(samples []MemSample, threshold float64, minutes int, now time.Time) bool {
	if minutes < 1 || len(samples) < 2 {
		return false
	}
	from := now.Add(-time.Duration(minutes) * time.Minute)
	oldest := time.Time{}
	n := 0
	for _, s := range samples {
		if s.At.Before(from) || s.At.After(now.Add(time.Minute)) {
			continue
		}
		if s.UsedPercent < threshold {
			return false
		}
		if oldest.IsZero() || s.At.Before(oldest) {
			oldest = s.At
		}
		n++
	}
	return n >= 2 && now.Sub(oldest) >= time.Duration(minutes-1)*time.Minute
}

// CPUHigh: the 15-minute average is above the threshold and the average covers at least 14 minutes (if the worker has just started it waits).
func CPUHigh(c *CPU, threshold float64) bool {
	return c != nil && c.Avg15Sec >= 14*60 && c.Avg15 >= threshold
}
