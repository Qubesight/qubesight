// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"regexp"
	"testing"
)

func TestClientKeyPlaceholdersAndLocalSessions(t *testing.T) {
	for _, v := range []string{"", " ", "Unknown", "unknown", " UNKNOWN ", "(none)", "None", "N/A", "n/a", "?", "(yok)", "Bilinmeyen", "(bilinmeyen)", "null"} {
		if !IsUnknownClient(v) || CanonClient(v) != UnknownClient {
			t.Fatalf("%q yer tutucu sayılmalı", v)
		}
	}
	// Truly local sessions and addresses are NOT placeholders: they stay as they are.
	for _, v := range []string{"local machine", "localhost", "127.0.0.1", "[local]", "::1", "192.0.2.134", "SQLNODE01"} {
		if IsUnknownClient(v) || CanonClient(v) != v {
			t.Fatalf("%q olduğu gibi kalmalı", v)
		}
	}
}

// The view-in-report filter and the count define the same set: the regular expression is exactly the set of IsUnknownClient.
func TestUnknownClientRegexMatchesExactlyTheTokenSet(t *testing.T) {
	re := regexp.MustCompile(UnknownClientRegex())
	for _, v := range []string{"", "  ", "Unknown", "UNKNOWN", " (None) ", "N/A", "?", "(yok)", "Bilinmeyen", "(bilinmeyen)", "null", "na"} {
		if !re.MatchString(v) || !IsUnknownClient(v) {
			t.Fatalf("%q: regex=%v func=%v", v, re.MatchString(v), IsUnknownClient(v))
		}
	}
	for _, v := range []string{"local machine", "localhost", "127.0.0.1", "unknown-host", "10.0.0.1", "nonexistent"} {
		if re.MatchString(v) || IsUnknownClient(v) {
			t.Fatalf("%q eşleşmemeli", v)
		}
	}
}
