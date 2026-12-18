// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package reportdelivery is the pure logic of scheduled report delivery: when it will run (the calendar), which time range it
// will cover (the window) and the PDF output. The database and e-mail work is in the api package; this package only computes and produces, so that
// the boundaries (end of month, daylight saving time, start of week) can be tested without a database.
package reportdelivery

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Schedule is the delivery's calendar. Hour and minute are the wall clock in the delivery's time zone.
//   - daily: every day
//   - weekly: on the days in Weekdays (ISO: Monday=1 ... Sunday=7)
//   - monthly: the MonthDay-th day of the month; 0 is the last day of the month. If the month does not have that day (31 February) the last day of that month is used.
type Schedule struct {
	Kind     string `json:"kind"`
	Weekdays []int  `json:"weekdays,omitempty"`
	MonthDay int    `json:"month_day,omitempty"`
	Hour     int    `json:"hour"`
	Minute   int    `json:"minute"`
}

// Validate checks the calendar and makes the day list sorted and free of duplicates.
func (s *Schedule) Validate() error {
	if s.Hour < 0 || s.Hour > 23 || s.Minute < 0 || s.Minute > 59 {
		return fmt.Errorf("saat geçersiz: %02d:%02d", s.Hour, s.Minute)
	}
	switch s.Kind {
	case "daily":
		s.Weekdays, s.MonthDay = nil, 0
	case "weekly":
		seen := map[int]bool{}
		var days []int
		for _, d := range s.Weekdays {
			if d < 1 || d > 7 {
				return fmt.Errorf("haftanın günü 1 (Pazartesi) ile 7 (Pazar) arasında olmalı: %d", d)
			}
			if !seen[d] {
				seen[d] = true
				days = append(days, d)
			}
		}
		if len(days) == 0 {
			return errors.New("haftalık gönderim için en az bir gün seçin")
		}
		sort.Ints(days)
		s.Weekdays, s.MonthDay = days, 0
	case "monthly":
		if s.MonthDay < 0 || s.MonthDay > 31 {
			return fmt.Errorf("ayın günü 1–31 ya da 0 (ayın son günü) olmalı: %d", s.MonthDay)
		}
		s.Weekdays = nil
	default:
		return fmt.Errorf("takvim türü daily, weekly ya da monthly olmalı: %q", s.Kind)
	}
	return nil
}

func isoWeekday(t time.Time) int {
	if d := int(t.Weekday()); d != 0 {
		return d
	}
	return 7
}

func lastDayOfMonth(y int, m time.Month, loc *time.Location) int {
	return time.Date(y, m+1, 0, 12, 0, 0, 0, loc).Day()
}

// matchesDay is whether the given local day is in the calendar.
func (s Schedule) matchesDay(day time.Time, loc *time.Location) bool {
	switch s.Kind {
	case "daily":
		return true
	case "weekly":
		wd := isoWeekday(day)
		for _, d := range s.Weekdays {
			if d == wd {
				return true
			}
		}
		return false
	case "monthly":
		last := lastDayOfMonth(day.Year(), day.Month(), loc)
		want := s.MonthDay
		if want == 0 || want > last {
			want = last
		}
		return day.Day() == want
	}
	return false
}

// Next is the first delivery moment STRICTLY after the moment after (wall clock in loc). On a daylight saving time switch an hour that does not exist (02:30) shifts forward by Go's
// time.Date rule; an hour lived twice on the way back is counted once. If the calendar is invalid it returns the zero time.
func (s Schedule) Next(after time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	cp := s
	if cp.Validate() != nil {
		return time.Time{}
	}
	local := after.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	// On a monthly calendar the worst case is ~31 days; the two-year limit is a safeguard against an infinite loop.
	for i := 0; i < 800; i++ {
		d := day.AddDate(0, 0, i)
		if !cp.matchesDay(d, loc) {
			continue
		}
		at := time.Date(d.Year(), d.Month(), d.Day(), cp.Hour, cp.Minute, 0, 0, loc)
		if at.After(after) {
			return at
		}
	}
	return time.Time{}
}

// Upcoming is the n delivery moments after after (for preview).
func (s Schedule) Upcoming(after time.Time, loc *time.Location, n int) []time.Time {
	var out []time.Time
	t := after
	for len(out) < n {
		nx := s.Next(t, loc)
		if nx.IsZero() {
			break
		}
		out = append(out, nx)
		t = nx
	}
	return out
}

// Window kinds: the time range the report covers, computed relative to the delivery moment.
const (
	WindowLast24h       = "last_24h"       // the 24 hours before the delivery
	WindowLast7d        = "last_7d"        // the 7 days before the delivery
	WindowLast30d       = "last_30d"       // the 30 days before the delivery
	WindowPreviousDay   = "previous_day"   // yesterday 00:00 - today 00:00
	WindowPreviousWeek  = "previous_week"  // last week's Monday 00:00 - this week's Monday 00:00
	WindowPreviousMonth = "previous_month" // the 1st of last month 00:00 - the 1st of this month 00:00
)

// ValidWindow is whether the window kind is known.
func ValidWindow(kind string) bool {
	switch kind {
	case WindowLast24h, WindowLast7d, WindowLast30d, WindowPreviousDay, WindowPreviousWeek, WindowPreviousMonth:
		return true
	}
	return false
}

// Window is the [from, to) range covered by the delivery running at the moment runAt. Calendar days are computed according to loc.
func Window(kind string, runAt time.Time, loc *time.Location) (from, to time.Time, err error) {
	if loc == nil {
		loc = time.UTC
	}
	local := runAt.In(loc)
	midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
	switch kind {
	case WindowLast24h:
		return runAt.Add(-24 * time.Hour), runAt, nil
	case WindowLast7d:
		return runAt.AddDate(0, 0, -7), runAt, nil
	case WindowLast30d:
		return runAt.AddDate(0, 0, -30), runAt, nil
	case WindowPreviousDay:
		return midnight.AddDate(0, 0, -1), midnight, nil
	case WindowPreviousWeek:
		monday := midnight.AddDate(0, 0, -(isoWeekday(local) - 1))
		return monday.AddDate(0, 0, -7), monday, nil
	case WindowPreviousMonth:
		first := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, loc)
		return first.AddDate(0, -1, 0), first, nil
	}
	return time.Time{}, time.Time{}, fmt.Errorf("bilinmeyen zaman aralığı: %q", kind)
}
