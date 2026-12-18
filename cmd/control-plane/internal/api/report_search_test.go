// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

func TestParseReportSearchRoutesIdentifiers(t *testing.T) {
	cases := []struct {
		in   string
		kind reportSearchKind
		term string
	}{
		{"", reportSearchNone, ""},
		{"   ", reportSearchNone, ""},
		{"741384000000173481", reportSearchSession, "741384000000173481"}, // Guardium session id
		{"  741384000000173481 ", reportSearchSession, "741384000000173481"},
		{"12345", reportSearchText, "12345"}, // a short number may appear in SQL: text
		{"6AFB6EB7-0000-0000-1A49-ECD1EA50658B", reportSearchLogID, "6afb6eb7-0000-0000-1a49-ecd1ea50658b"},
		{"192.0.2.135", reportSearchIP, "192.0.2.135"},
		{"fe80::1", reportSearchIP, "fe80::1"},
		{"::1", reportSearchIP, "::1"},
		{"customer", reportSearchText, "customer"},
		{"select * from t", reportSearchText, "select * from t"},
		{"schema:table", reportSearchText, "schema:table"}, // unknown prefix: text
		{`"741384000000173481"`, reportSearchText, "741384000000173481"},
		{`"192.168.1.1"`, reportSearchText, "192.168.1.1"},
		{`""`, reportSearchNone, ""},
		{"session:55", reportSearchSession, "55"},
		{"SID: 741384000000173481", reportSearchSession, "741384000000173481"},
		{"id:ABC", reportSearchLogID, "abc"},
		{"ip:10.0.0.1", reportSearchIP, "10.0.0.1"},
		{"user:SYSTEM", reportSearchUser, "SYSTEM"},
		{"db_user:app_rw", reportSearchUser, "app_rw"},
		{"text:741384000000173481", reportSearchText, "741384000000173481"},
		{"sql: DROP TABLE", reportSearchText, "DROP TABLE"},
		{"user:", reportSearchNone, ""},
		{"1.2.3", reportSearchText, "1.2.3"}, // not an IP
		{`drop "table orders"`, reportSearchText, "drop table orders"},
		{`login failed`, reportSearchText, "login failed"},
		{`user:"ali"`, reportSearchUser, `"ali"`}, // prefix first: old behaviour
		{`x"y z`, reportSearchText, "xy z"},       // an unclosed quote character is dropped
	}
	for _, c := range cases {
		got := parseReportSearch(c.in)
		if got.Kind != c.kind || got.Term != c.term {
			t.Errorf("parseReportSearch(%q) = %+v, want kind=%q term=%q", c.in, got, c.kind, c.term)
		}
	}
}

func TestReportSearchPredicates(t *testing.T) {
	pred, args := parseReportSearch("741384000000173481").predicate(true)
	if pred != "session_id = ?" || len(args) != 1 || args[0] != "741384000000173481" {
		t.Fatalf("session: %q %v", pred, args)
	}
	pred, args = parseReportSearch("192.0.2.135").predicate(true)
	if !strings.Contains(pred, "client_ip = ?") || !strings.Contains(pred, "server_ip = ?") || len(args) != 3 {
		t.Fatalf("ip: %q %v", pred, args)
	}
	pred, args = parseReportSearch("6afb6eb7-0000-0000-1a49-ecd1ea50658b").predicate(true)
	if pred != "log_id = toUUIDOrZero(?)" || len(args) != 1 {
		t.Fatalf("log_id: %q %v", pred, args)
	}
	pred, args = parseReportSearch("user:App").predicate(true)
	if pred != "lowerUTF8(translateUTF8(toString(db_user), 'İIı', 'iii')) = lowerUTF8(translateUTF8(toString(?), 'İIı', 'iii'))" || len(args) != 1 {
		t.Fatalf("user: %q %v", pred, args)
	}
	if pred, args = parseReportSearch("").predicate(true); pred != "" || args != nil {
		t.Fatalf("empty: %q %v", pred, args)
	}

	// Text: if the mapping table is ready there is no joinGet per row, object names are filtered from the small table; one value for each ?.
	pred, args = parseReportSearch("customer").predicate(true)
	if strings.Contains(pred, "joinGet") || !strings.Contains(pred, "guardium_object_lookup") || strings.Count(pred, "?") != len(args) {
		t.Fatalf("text (lookup ready): %q %d args", pred, len(args))
	}
	for _, a := range args {
		if a != "customer" {
			t.Fatalf("text arg %v", a)
		}
	}
	// Multiple words: each word a separate term, all with AND; a quoted phrase is a single term.
	pred, args = parseReportSearch(`drop "table orders"`).predicate(true)
	if strings.Count(pred, " AND (") < 1 || strings.Count(pred, "?") != len(args) || len(args) != 12 {
		t.Fatalf("two terms: %q %d args", pred, len(args))
	}
	// If there is no mapping table the old expression (joinGet) - behaviour does not change.
	pred, args = parseReportSearch("customer").predicate(false)
	if !strings.Contains(pred, guardiumEffectiveObjectsExpr) || strings.Count(pred, "?") != len(args) || len(args) != 5 {
		t.Fatalf("text (legacy): %q %d args", pred, len(args))
	}
	// The value is not embedded in SQL (only a bound value).
	pred, _ = parseReportSearch("x' OR 1=1 --").predicate(true)
	if strings.Contains(pred, "OR 1=1") {
		t.Fatalf("search term leaked into SQL: %q", pred)
	}
}
