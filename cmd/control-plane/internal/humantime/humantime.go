// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package humantime writes dates and times for people in the one house shape the UI also uses: "5 Dec 2026 14:05" (EN) and
// "5 Ara 2026 14:05" (TR). Server texts that people read (alert texts, mails, PDFs, API messages) use it instead of machine layouts
// such as 2006-01-02 or 20060102; machine fields (JSON timestamps, file names, SQL, keys) keep their machine layouts.
package humantime

import (
	"fmt"
	"strings"
	"time"
)

var (
	monthsEN = [12]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}
	monthsTR = [12]string{"Oca", "Şub", "Mar", "Nis", "May", "Haz", "Tem", "Ağu", "Eyl", "Eki", "Kas", "Ara"}
)

func months(lang string) [12]string {
	if strings.EqualFold(strings.TrimSpace(lang), "en") {
		return monthsEN
	}
	return monthsTR
}

// Date is "5 Dec 2026" / "5 Ara 2026" (the day of t in t's own location).
func Date(t time.Time, lang string) string {
	return fmt.Sprintf("%d %s %d", t.Day(), months(lang)[t.Month()-1], t.Year())
}

// DateTime is "5 Dec 2026 14:05" / "5 Ara 2026 14:05" (t's own location).
func DateTime(t time.Time, lang string) string {
	return fmt.Sprintf("%s %02d:%02d", Date(t, lang), t.Hour(), t.Minute())
}

// DateTimeSec is "5 Dec 2026 14:05:09" / "5 Ara 2026 14:05:09" (event lists, where seconds matter).
func DateTimeSec(t time.Time, lang string) string {
	return fmt.Sprintf("%s:%02d", DateTime(t, lang), t.Second())
}

// Day writes a calendar day given as "2026-12-04" or "20261204" as "4 Dec 2026" / "4 Ara 2026"; other text is returned unchanged.
func Day(day, lang string) string {
	s := strings.TrimSpace(day)
	for _, layout := range []string{"2006-01-02", "20060102"} {
		if len(s) == len(layout) {
			if d, err := time.Parse(layout, s); err == nil {
				return Date(d, lang)
			}
		}
	}
	return day
}

// Both returns the TR and EN form of f (one of the functions above) for a bilingual text pair.
func Both(f func(time.Time, string) string, t time.Time) (tr, en string) {
	return f(t, "tr"), f(t, "en")
}

// Stamp writes a machine time text in the house shape: "2006-01-02 15:04:05" (optionally with a fraction, as ClickHouse
// toString writes it) and RFC 3339 become DateTimeSec, a calendar day becomes Day; other text is returned unchanged.
// RFC 3339 times are written in UTC.
func Stamp(s, lang string) string {
	v := strings.TrimSpace(s)
	if t, err := time.Parse("2006-01-02 15:04:05.999999999", v); err == nil {
		return DateTimeSec(t, lang)
	}
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return DateTimeSec(t.UTC(), lang)
	}
	return Day(s, lang)
}
