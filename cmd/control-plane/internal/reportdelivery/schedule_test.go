// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package reportdelivery

import (
	"testing"
	"time"
)

func ist(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func at(loc *time.Location, s string) time.Time {
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		panic(err)
	}
	return v
}

func TestNextWeeklySunday(t *testing.T) {
	loc := ist(t)
	s := Schedule{Kind: "weekly", Weekdays: []int{7}, Hour: 9}
	// Thursday 29 October 2026 -> the first Sunday, 1 November 09:00.
	if got, want := s.Next(at(loc, "2026-10-29 10:00"), loc), at(loc, "2026-11-01 09:00"); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// If called exactly at the delivery moment, the next week (strictly "after").
	if got, want := s.Next(at(loc, "2026-11-01 09:00"), loc), at(loc, "2026-11-08 09:00"); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// The same Sunday before the delivery time -> the same day.
	if got, want := s.Next(at(loc, "2026-11-01 08:59"), loc), at(loc, "2026-11-01 09:00"); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestNextMonthlyClampsToMonthEnd(t *testing.T) {
	loc := ist(t)
	s := Schedule{Kind: "monthly", MonthDay: 31, Hour: 6, Minute: 30}
	if got, want := s.Next(at(loc, "2027-02-01 00:00"), loc), at(loc, "2027-02-28 06:30"); !got.Equal(want) {
		t.Fatalf("31 → şubatta ayın son günü: got %v want %v", got, want)
	}
	last := Schedule{Kind: "monthly", MonthDay: 0, Hour: 23, Minute: 0}
	if got, want := last.Next(at(loc, "2028-02-10 00:00"), loc), at(loc, "2028-02-29 23:00"); !got.Equal(want) {
		t.Fatalf("artık yıl son gün: got %v want %v", got, want)
	}
}

func TestNextDailyAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	s := Schedule{Kind: "daily", Hour: 8}
	// Daylight saving time ends in Berlin on 25 October 2026: the delivery must stay at local 08:00.
	got := s.Next(at(loc, "2026-10-24 09:00"), loc)
	if got.In(loc).Hour() != 8 || got.In(loc).Day() != 25 {
		t.Fatalf("got %v", got.In(loc))
	}
}

func TestValidate(t *testing.T) {
	bad := []Schedule{
		{Kind: "weekly"},
		{Kind: "weekly", Weekdays: []int{0}},
		{Kind: "hourly"},
		{Kind: "daily", Hour: 24},
		{Kind: "monthly", MonthDay: 32},
	}
	for _, s := range bad {
		if err := s.Validate(); err == nil {
			t.Fatalf("geçmeliydi değil: %+v", s)
		}
	}
	ok := Schedule{Kind: "weekly", Weekdays: []int{7, 1, 7}, Hour: 1}
	if err := ok.Validate(); err != nil || len(ok.Weekdays) != 2 || ok.Weekdays[0] != 1 {
		t.Fatalf("%v %+v", err, ok)
	}
}

func TestWindows(t *testing.T) {
	loc := ist(t)
	run := at(loc, "2026-11-01 09:00") // Pazar
	cases := map[string][2]string{
		WindowPreviousWeek:  {"2026-10-19 00:00", "2026-10-26 00:00"},
		WindowPreviousDay:   {"2026-10-31 00:00", "2026-11-01 00:00"},
		WindowPreviousMonth: {"2026-10-01 00:00", "2026-11-01 00:00"},
		WindowLast7d:        {"2026-10-25 09:00", "2026-11-01 09:00"},
		WindowLast24h:       {"2026-10-31 09:00", "2026-11-01 09:00"},
	}
	for kind, want := range cases {
		from, to, err := Window(kind, run, loc)
		if err != nil {
			t.Fatal(err)
		}
		if !from.Equal(at(loc, want[0])) || !to.Equal(at(loc, want[1])) {
			t.Fatalf("%s: %v – %v, want %v", kind, from.In(loc), to.In(loc), want)
		}
	}
	// "Last week" running on Monday is the previous full week.
	from, to, _ := Window(WindowPreviousWeek, at(loc, "2026-11-02 07:00"), loc)
	if !from.Equal(at(loc, "2026-10-26 00:00")) || !to.Equal(at(loc, "2026-11-02 00:00")) {
		t.Fatalf("pazartesi: %v – %v", from, to)
	}
	if _, _, err := Window("forever", run, loc); err == nil {
		t.Fatal("bilinmeyen pencere reddedilmeli")
	}
}
