// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package schedule

import (
	"fmt"
	"time"
)

// Rule describes one local-time occurrence per eligible calendar day.
// Weekdays use ISO numbers (Monday=1, Sunday=7); MonthDay=0 is month's end.
type Rule struct {
	Recurrence string
	Hour       int
	Minute     int
	Weekdays   []int
	MonthDay   int
	TimeZone   string
}

func (r Rule) Due(now time.Time, lastCheckedDate string) (bool, error) {
	zone := r.TimeZone
	if zone == "" {
		zone = "Europe/Istanbul"
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		return false, fmt.Errorf("invalid schedule time zone %q: %w", zone, err)
	}
	if r.Hour < 0 || r.Hour > 23 || r.Minute < 0 || r.Minute > 59 {
		return false, fmt.Errorf("invalid schedule time %02d:%02d", r.Hour, r.Minute)
	}
	local := now.In(location)
	if lastCheckedDate >= local.Format("2006-01-02") {
		return false, nil
	}
	if local.Hour()*60+local.Minute() < r.Hour*60+r.Minute {
		return false, nil
	}
	switch r.Recurrence {
	case "", "daily":
		return true, nil
	case "weekly":
		weekday := int(local.Weekday())
		if weekday == 0 {
			weekday = 7
		}
		for _, selected := range r.Weekdays {
			if selected == weekday {
				return true, nil
			}
		}
		return false, nil
	case "monthly":
		if r.MonthDay == 0 {
			last := time.Date(local.Year(), local.Month()+1, 0, 0, 0, 0, 0, location).Day()
			return local.Day() == last, nil
		}
		if r.MonthDay < 1 || r.MonthDay > 31 {
			return false, fmt.Errorf("invalid month day %d", r.MonthDay)
		}
		return local.Day() == r.MonthDay, nil
	default:
		return false, fmt.Errorf("invalid recurrence %q", r.Recurrence)
	}
}
