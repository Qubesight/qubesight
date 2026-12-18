// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package humantime

import (
	"testing"
	"time"
)

func TestShapes(t *testing.T) {
	at := time.Date(2026, 12, 5, 14, 5, 9, 0, time.UTC)
	cases := []struct{ got, want string }{
		{DateTime(at, "en"), "5 Dec 2026 14:05"},
		{DateTime(at, "tr"), "5 Ara 2026 14:05"},
		{DateTimeSec(at, "en"), "5 Dec 2026 14:05:09"},
		{Date(at, "TR"), "5 Ara 2026"},
		{Day("20261204", "en"), "4 Dec 2026"},
		{Day("2026-02-01", "tr"), "1 Şub 2026"},
		{Day("—", "en"), "—"},
		{Day("", "en"), ""},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	for _, c := range []struct{ in, lang, want string }{
		{"2026-12-05 14:05:09.123", "en", "5 Dec 2026 14:05:09"},
		{"2026-12-05 14:05:09", "tr", "5 Ara 2026 14:05:09"},
		{"2026-12-05T11:05:09+03:00", "en", "5 Dec 2026 08:05:09"},
		{"2026-12-05", "en", "5 Dec 2026"},
		{"n/a", "en", "n/a"},
	} {
		if got := Stamp(c.in, c.lang); got != c.want {
			t.Errorf("Stamp(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if tr, en := Both(Date, at); tr != "5 Ara 2026" || en != "5 Dec 2026" {
		t.Errorf("Both: %q %q", tr, en)
	}
}
