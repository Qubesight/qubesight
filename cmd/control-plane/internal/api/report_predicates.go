// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
)

// Cheap filter compiler (2.0.139). When a report filter was written in the "~regular expression" form RE2 ran on every row; but the regular expressions of the default
// reports are all of two simple forms and the result of both is built IDENTICALLY with plain ClickHouse functions:
//
//  1. "^(A|B)$" (a plain word list; the pattern is now case-insensitive and Turkish-i-insensitive): folded column IN (A, B). In RE2 ^ and $ are the start/end of the whole text (no multi-line mode),
//     so the match is exact equality; since the options contain only letters, digits, "_", ":", "-" and space there are no escape/meta characters.
//  2. "." (non-empty): "." (in ClickHouse including "\n") is any character. "\S" is NOT TAKEN to the cheap path (see below).
//
// Every other form (e.g. (?i), classes, counters) runs with match() as it is. The equivalence test runs the old and new condition on the same fixture
// and compares the row sets (report_predicates_test.go).

var (
	exactAltRe    = regexp.MustCompile(`^(?:\(\?i\))?\^\((?:\?:)?([A-Za-z0-9_: -]+(?:\|[A-Za-z0-9_: -]+)*)\)\$$`)
	exactSingleRe = regexp.MustCompile(`^(?:\(\?i\))?\^([A-Za-z0-9_: -]+)\$$`)
)

// regexExactLiterals: the words if the pattern is "^(A|B)$" or "^A$" (duplicates dropped, order kept).
func regexExactLiterals(re string) ([]string, bool) {
	var body string
	if m := exactAltRe.FindStringSubmatch(re); m != nil {
		body = m[1]
	} else if m := exactSingleRe.FindStringSubmatch(re); m != nil {
		body = m[1]
	} else {
		return nil, false
	}
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.Split(body, "|") {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out, true
}

// regexNonEmptyKind: the "." pattern ("dot"); "" for any other form.
func regexNonEmptyKind(re string) string {
	switch re {
	case ".":
		return "dot"
	}
	return ""
}

// nonEmptyDotCond: the same as match(c, '.'). ClickHouse compiles RE2 in a mode where the dot also matches "\n" (dot_nl; the equivalence test verified
// it on a "\n" row), i.e. "." only says "there is at least one character".
func nonEmptyDotCond(c string) string { return "notEmpty(" + c + ")" }

// compileCheapRegex: the cheap equivalent of a regular expression filter; if there is none ok=false (the caller builds match()).
func compileCheapRegex(col, re string) (cond string, args []any, ok bool) {
	if words, ok := regexExactLiterals(re); ok {
		// The pattern is now case-insensitive and Turkish-i-insensitive (ciRegex): exact equality is also a folded comparison (report_fold.go).
		if len(words) == 1 {
			c, a := eqCond(col, words[0])
			return c, a, true
		}
		c, a := anyOfEqCond(col, words)
		return c, a, true
	}
	switch regexNonEmptyKind(re) {
	case "dot":
		return nonEmptyDotCond(col), nil, true
	}
	// "\S" is deliberately NOT TAKEN to the cheap path (lab measurement, 2.0.139 round 10): translate+trimBoth produces a full copy of sql_query on every row; on a wide-row
	// day (6.4 M rows, avg ~1.2 KB) 12.0 s / 1.7 GiB, while match(c, '\S') stops at the first non-whitespace character: 4.6 s. This is what raised the SQL Detayı 1-year
	// exact count from 13.9 s / 0.43 GiB to 22-27 s / 1.3 GiB. When the stored has_sql column exists the filter is has_sql = 1 (guardium_reports.go).
	return "", nil, false
}
