// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Window is the maintenance window in which automatic updates may be applied: on the selected days, it starts at Start in local time and lasts Minutes minutes.
// A window that crosses midnight belongs to the day it started (e.g. Sat 23:00 + 180 min = until Sun 02:00).
type Window struct {
	Days    [7]bool // time.Weekday order: 0 = Sunday
	Start   int     // minutes since midnight
	Minutes int
}

var dayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// DefaultWindow: every day at 03:00, two hours.
func DefaultWindow() Window {
	return Window{Days: [7]bool{true, true, true, true, true, true, true}, Start: 3 * 60, Minutes: 120}
}

// ParseWindow reads the "mon,tue,..." day list, the "HH:MM" start, and the duration (30-720 min).
func ParseWindow(days, start string, minutes int) (Window, error) {
	var w Window
	n := 0
	for _, d := range strings.Split(days, ",") {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" {
			continue
		}
		i := indexOf(dayNames, d)
		if i < 0 {
			return w, fmt.Errorf("bilinmeyen gün %q (sun,mon,tue,wed,thu,fri,sat)", d)
		}
		if !w.Days[i] {
			n++
		}
		w.Days[i] = true
	}
	if n == 0 {
		return w, fmt.Errorf("en az bir gün seçilmeli")
	}
	hh, mm, ok := strings.Cut(strings.TrimSpace(start), ":")
	h, err1 := strconv.Atoi(hh)
	m, err2 := strconv.Atoi(mm)
	if !ok || err1 != nil || err2 != nil || len(hh) != 2 || len(mm) != 2 || h < 0 || h > 23 || m < 0 || m > 59 {
		return w, fmt.Errorf("başlangıç saati HH:MM olmalı: %q", start)
	}
	if minutes < 30 || minutes > 720 {
		return w, fmt.Errorf("pencere süresi 30–720 dakika olmalı: %d", minutes)
	}
	w.Start, w.Minutes = h*60+m, minutes
	return w, nil
}

// DaysString writes the days in the "mon,tue,..." format (starting from Monday).
func (w Window) DaysString() string {
	var out []string
	for _, i := range []int{1, 2, 3, 4, 5, 6, 0} {
		if w.Days[i] {
			out = append(out, dayNames[i])
		}
	}
	return strings.Join(out, ",")
}

// StartString writes the start as "HH:MM".
func (w Window) StartString() string { return fmt.Sprintf("%02d:%02d", w.Start/60, w.Start%60) }

// startOn is the start instant of the window on t's calendar day (in its own time zone). time.Date normalizes across a daylight saving transition.
func (w Window) startOn(t time.Time) time.Time {
	y, mo, d := t.Date()
	return time.Date(y, mo, d, w.Start/60, w.Start%60, 0, 0, t.Location())
}

// Contains reports whether instant t is inside a window (t's time zone is taken as local time).
func (w Window) Contains(t time.Time) bool {
	// Windows that started today and yesterday (a window that crosses midnight belongs to yesterday's day).
	for _, back := range []int{0, -1} {
		day := t.AddDate(0, 0, back)
		if !w.Days[int(day.Weekday())] {
			continue
		}
		s := w.startOn(day)
		if !t.Before(s) && t.Before(s.Add(time.Duration(w.Minutes)*time.Minute)) {
			return true
		}
	}
	return false
}

// Next returns the start of the window t is in, or if there is none, the start of the first window after t.
func (w Window) Next(t time.Time) time.Time {
	for _, back := range []int{-1, 0} {
		day := t.AddDate(0, 0, back)
		if !w.Days[int(day.Weekday())] {
			continue
		}
		s := w.startOn(day)
		if !t.Before(s) && t.Before(s.Add(time.Duration(w.Minutes)*time.Minute)) {
			return s
		}
	}
	for i := 0; i <= 8; i++ {
		day := t.AddDate(0, 0, i)
		if !w.Days[int(day.Weekday())] {
			continue
		}
		if s := w.startOn(day); s.After(t) {
			return s
		}
	}
	return time.Time{}
}

// NextCheck is the next check instant: the interval is randomly shifted by +/-10% (rnd in [0,1)), so that all installations do not arrive at the same time.
func NextCheck(from time.Time, interval time.Duration, rnd float64) time.Time {
	if rnd < 0 || rnd >= 1 {
		rnd = 0.5
	}
	j := time.Duration((rnd*0.2 - 0.1) * float64(interval))
	return from.Add(interval + j)
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}
