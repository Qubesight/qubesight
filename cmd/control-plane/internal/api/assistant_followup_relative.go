// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// "The day before" in a follow-up (2.0.141, lab build 16). After "How many queries yesterday?" the message "and the day before?" states a time, but not one the time parser can resolve from today: it is
// RELATIVE to the earlier question's range. It was not recognised at all, grounded nothing, went to the plain model path and came back with an invented number. The phrases below shift the earlier
// plan's range back by the unit they name; "the day before yesterday" / "evvelsi gun" is absolute and lives in questionTimeRange.

import (
	"regexp"
	"strings"
	"time"
)

// askBeforePhrases: the relative "before" phrases, by the unit they shift (folded text). One table, both languages. "previous week/month/year" stay the calendar periods of questionTimeRange.
var askBeforePhrases = []struct {
	unit string
	re   *regexp.Regexp
}{
	{"day", regexp.MustCompile(`(^|[^a-z])(the day before( that| it| this)?|day before( that| it| this)?|the previous day|previous day|bir onceki gun|ondan onceki gun|onceki gun)($|[^a-z])`)},
	{"week", regexp.MustCompile(`(^|[^a-z])(the week before( that| it| this)?|week before( that| it| this)?|bir onceki hafta|ondan onceki hafta|onceki hafta)($|[^a-z])`)},
	{"month", regexp.MustCompile(`(^|[^a-z])(the month before( that| it| this)?|month before( that| it| this)?|bir onceki ay|ondan onceki ay|onceki ay)($|[^a-z])`)},
}

// relativeBeforeRange: the earlier plan's range moved back by the unit the message names (ok=false: no such phrase, no earlier range, or the phrase is the absolute "day before yesterday").
func relativeBeforeRange(q string, prev *assistantPlan, now time.Time) (from, to string, ok bool) {
	if prev == nil || prev.From == "" {
		return "", "", false
	}
	f := askFold(q)
	if strings.Contains(f, "day before yesterday") {
		return "", "", false
	}
	unit := ""
	for _, ph := range askBeforePhrases {
		if ph.re.MatchString(f) {
			unit = ph.unit
			break
		}
	}
	if unit == "" {
		return "", "", false
	}
	return shiftRangeBack(prev.From, prev.To, unit, now.Location())
}

// shiftRangeBack moves a plan range ("2026-12-16" or "2026-12-17 11:00:00", inclusive days) back by one unit. A day range moves back by its own length (a single day: one day); a week range is the calendar week
// before the one the range starts in; a month range is the calendar month before. A range with a time of day (the last hour) moves back by 24 hours, 7 days or one month.
func shiftRangeBack(from, to, unit string, loc *time.Location) (string, string, bool) {
	const dayFmt, tsFmt = "2006-01-02", "2006-01-02 15:04:05"
	if len(from) > len(dayFmt) || len(to) > len(dayFmt) {
		f, err1 := time.ParseInLocation(tsFmt, from, loc)
		t, err2 := time.ParseInLocation(tsFmt, to, loc)
		if err1 != nil || err2 != nil {
			return "", "", false
		}
		switch unit {
		case "day":
			f, t = f.AddDate(0, 0, -1), t.AddDate(0, 0, -1)
		case "week":
			f, t = f.AddDate(0, 0, -7), t.AddDate(0, 0, -7)
		default:
			f, t = f.AddDate(0, -1, 0), t.AddDate(0, -1, 0)
		}
		return f.Format(tsFmt), t.Format(tsFmt), true
	}
	f, err1 := time.ParseInLocation(dayFmt, from, loc)
	t, err2 := time.ParseInLocation(dayFmt, to, loc)
	if err1 != nil || err2 != nil || t.Before(f) {
		return "", "", false
	}
	switch unit {
	case "day":
		n := int(t.Sub(f).Hours()/24+0.5) + 1
		return f.AddDate(0, 0, -n).Format(dayFmt), t.AddDate(0, 0, -n).Format(dayFmt), true
	case "week":
		monday := f.AddDate(0, 0, -((int(f.Weekday()) + 6) % 7))
		return monday.AddDate(0, 0, -7).Format(dayFmt), monday.AddDate(0, 0, -1).Format(dayFmt), true
	default:
		first := time.Date(f.Year(), f.Month(), 1, 0, 0, 0, 0, loc).AddDate(0, -1, 0)
		return first.Format(dayFmt), first.AddDate(0, 1, -1).Format(dayFmt), true
	}
}
