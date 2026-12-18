// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
)

func TestNumberTextHelpers(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{decTR(0.1, 1), "0,1"},
		{decEN(0.1, 1), "0.1"},
		{decTR(1234567.25, 2), "1.234.567,25"},
		{decEN(1234567.25, 2), "1,234,567.25"},
		{decTR(-1234.5, 1), "-1.234,5"},
		{fmtThousands(548400), "548.400"},
		{fmtThousands(-548400), "-548.400"},
		{fmtThousandsEN(548400), "548,400"},
		{fmtThousands(999), "999"},
		{enCount(548400, "row", "rows"), "548,400 rows"},
		{enCount(1, "row", "rows"), "1 row"},
	} {
		if c.got != c.want {
			t.Errorf("got %q want %q", c.got, c.want)
		}
	}
}

// Stored Turkish cold-tier notes carry grouped numbers; their English reading regroups them, and joined notes are translated part by part.
func TestColdTextGroupedNumbersEN(t *testing.T) {
	for tr, want := range map[string]string{
		"1.234.567 satır yalnız kilitli depoda":                                "1,234,567 rows only in the locked store",
		"5 satır yalnız kilitli depoda":                                        "5 rows only in the locked store",
		"günlük dosyalarda 12.000 satır okundu, kayıtta 11.999":                "12,000 rows read from the daily files, the record says 11,999",
		"2.500 satır kayıtlı geri alındı; 1.000 satır yalnız kilitli depoda":   "2,500 rows withdrawn with a record; 1,000 rows only in the locked store",
		"3.000 satır arşive alınmadı, kilitli karantinada: yönetici kararı #7": "3,000 rows were not taken into the archive, they are in the locked quarantine: administrator decision #7",
	} {
		if got := coldTextEN(tr); got != want {
			t.Errorf("%q: got %q want %q", tr, got, want)
		}
	}
	if got := nTR(1234567) + " satır yalnız kilitli depoda"; coldTextEN(got) != "1,234,567 rows only in the locked store" {
		t.Errorf("producer text %q not translated", got)
	}
}
