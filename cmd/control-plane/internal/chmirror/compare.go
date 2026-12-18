// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmirror

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// Canon renders one scanned value as a comparable string. Floats keep 9 significant digits (parallel aggregation changes the last bits of a
// Float64 sum between two runs on the same server); times keep the instant and the offset; maps are sorted; NULL (nil pointer) is "<NULL>".
func Canon(v any) string { return canon(reflect.ValueOf(v), false) }

// canonCoarse is Canon with times cut to the minute: two servers that stamp `DEFAULT now()` a few milliseconds apart are not a difference.
func canonCoarse(v any) string { return canon(reflect.ValueOf(v), true) }

var timeType = reflect.TypeOf(time.Time{})

func canon(v reflect.Value, coarse bool) string {
	if !v.IsValid() {
		return "<NULL>"
	}
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface:
		if v.IsNil() {
			return "<NULL>"
		}
		return canon(v.Elem(), coarse)
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		switch {
		case math.IsNaN(f):
			return "NaN"
		case math.IsInf(f, 1):
			return "+Inf"
		case math.IsInf(f, -1):
			return "-Inf"
		}
		return fmt.Sprintf("%.9g", f)
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			return fmt.Sprintf("%x", v.Bytes())
		}
		parts := make([]string, v.Len())
		for i := range parts {
			parts[i] = canon(v.Index(i), coarse)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case reflect.Map:
		keys := v.MapKeys()
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = canon(k, coarse) + ":" + canon(v.MapIndex(k), coarse)
		}
		sort.Strings(parts)
		return "{" + strings.Join(parts, ",") + "}"
	case reflect.Struct:
		if v.Type() == timeType {
			t := v.Interface().(time.Time)
			if coarse {
				return t.Truncate(time.Minute).Format("2006-01-02T15:04Z07:00")
			}
			return t.Format("2006-01-02T15:04:05.999999999Z07:00")
		}
		if v.CanInterface() {
			if s, ok := v.Interface().(fmt.Stringer); ok {
				return s.String()
			}
		}
		return fmt.Sprintf("%v", v.Interface())
	}
	if v.CanInterface() {
		return fmt.Sprintf("%v", v.Interface())
	}
	return fmt.Sprintf("%v", v)
}

var (
	reOrderBy = regexp.MustCompile(`(?is)\border\s+by\b`)
	reNoisy   = regexp.MustCompile(`(?is)\b(now|now64|today|yesterday|rand|rand64|randCanonical|generateUUIDv4|generateUUIDv7|uptime|version|currentDatabase|hostName|timeZone|serverTimeZone|queryID|currentUser|getMacro)\s*\(|\bsystem\.(?:query_log|processes|metrics|events|asynchronous_metrics|part_log|text_log|trace_log|errors|replication_queue|merges|mutations|parts|detached_parts|zookeeper)\b`)
	reStr     = regexp.MustCompile(`'(?:[^'\\]|\\.|'')*'`)
	reNum     = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
	reSpace   = regexp.MustCompile(`\s+`)
	reInList  = regexp.MustCompile(`\(\s*\?(?:\s*,\s*\?)+\s*\)`)
)

// Normalize turns a statement into the key under which the harness counts "distinct queries": literals and IN lists are replaced.
func Normalize(q string) string {
	q = reStr.ReplaceAllString(q, "?")
	q = reNum.ReplaceAllString(q, "?")
	q = reInList.ReplaceAllString(q, "(?)")
	return strings.TrimSpace(reSpace.ReplaceAllString(q, " "))
}

// HasOrderBy: the result order is part of the contract only when the statement orders it.
func HasOrderBy(q string) bool { return reOrderBy.MatchString(q) }

// Noisy: the statement reads the clock, randomness or live server state; a difference there is reported but classified apart.
func Noisy(q string) bool { return reNoisy.MatchString(q) }

// Result is one fully read result set.
type Result struct {
	Cols  []string
	Types []string
	Rows  [][]any // scanned values (pointers to the column's ScanType)
	Err   error
	Trunc bool // row cap reached: not compared
}

// Verdict of one comparison.
type Verdict struct {
	Kind   string // ok | order | skew | diff | colsdiff | err-same | err-text | err-only-new | err-only-old | trunc
	Detail string
}

func canonRows(rs [][]any, coarse bool) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		parts := make([]string, len(r))
		for j, v := range r {
			if coarse {
				parts[j] = canonCoarse(v)
			} else {
				parts[j] = Canon(v)
			}
		}
		out[i] = strings.Join(parts, "\x1f")
	}
	return out
}

// Compare compares the result of the new server with the one of the old server for statement q.
func Compare(q string, n, o *Result) Verdict {
	switch {
	case n.Err != nil && o.Err != nil:
		if ErrCode(n.Err) == ErrCode(o.Err) {
			if ErrText(n.Err) == ErrText(o.Err) {
				return Verdict{Kind: "err-same"}
			}
			return Verdict{Kind: "err-text", Detail: "new: " + clip(ErrText(n.Err), 300) + " | old: " + clip(ErrText(o.Err), 300)}
		}
		return Verdict{Kind: "err-text", Detail: fmt.Sprintf("code new=%d old=%d new: %s | old: %s", ErrCode(n.Err), ErrCode(o.Err), clip(ErrText(n.Err), 300), clip(ErrText(o.Err), 300))}
	case n.Err != nil:
		return Verdict{Kind: "err-only-new", Detail: clip(n.Err.Error(), 400)}
	case o.Err != nil:
		return Verdict{Kind: "err-only-old", Detail: clip(o.Err.Error(), 400)}
	}
	if n.Trunc || o.Trunc {
		return Verdict{Kind: "trunc"}
	}
	if strings.Join(n.Cols, ",") != strings.Join(o.Cols, ",") {
		return Verdict{Kind: "colsdiff", Detail: fmt.Sprintf("cols new=%v old=%v", n.Cols, o.Cols)}
	}
	if strings.Join(n.Types, ",") != strings.Join(o.Types, ",") {
		return Verdict{Kind: "colsdiff", Detail: fmt.Sprintf("types new=%v old=%v", n.Types, o.Types)}
	}
	a, b := canonRows(n.Rows, false), canonRows(o.Rows, false)
	if equal(a, b) {
		return Verdict{Kind: "ok"}
	}
	sa, sb := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(sa)
	sort.Strings(sb)
	if equal(sa, sb) {
		if HasOrderBy(q) {
			return Verdict{Kind: "order", Detail: firstDiff(a, b)}
		}
		return Verdict{Kind: "ok"} // no ORDER BY: the order is not part of the result
	}
	ca, cb := canonRows(n.Rows, true), canonRows(o.Rows, true)
	sort.Strings(ca)
	sort.Strings(cb)
	if equal(ca, cb) {
		return Verdict{Kind: "skew", Detail: firstDiff(sa, sb)}
	}
	return Verdict{Kind: "diff", Detail: fmt.Sprintf("rows new=%d old=%d; %s", len(a), len(b), firstDiff(sa, sb))}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// firstDiff shows the first row that is not at the same position in both sorted/unsorted lists.
func firstDiff(a, b []string) string {
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y string
		if i < len(a) {
			x = a[i]
		} else {
			x = "<none>"
		}
		if i < len(b) {
			y = b[i]
		} else {
			y = "<none>"
		}
		if x != y {
			return fmt.Sprintf("row %d: new=%s | old=%s", i, clip(strings.ReplaceAll(x, "\x1f", " | "), 400), clip(strings.ReplaceAll(y, "\x1f", " | "), 400))
		}
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

var reExcPrefix = regexp.MustCompile(`(?s)^.*?code: \d+, message: `)
var reExcVersion = regexp.MustCompile(`\s*\(version [^)]*\)`)
var reExcHost = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{12}|\d+\.\d+\.\d+\.\d+(?::\d+)?)\b`)

// ErrText is an error message without the code prefix, the server version and host/container ids.
func ErrText(err error) string {
	if err == nil {
		return ""
	}
	s := reExcPrefix.ReplaceAllString(err.Error(), "")
	s = reExcVersion.ReplaceAllString(s, "")
	s = reExcHost.ReplaceAllString(s, "<h>")
	return strings.TrimSpace(s)
}

// ErrCode is the ClickHouse exception code of err (0 when err is not a server exception).
func ErrCode(err error) int32 {
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		return ex.Code
	}
	return 0
}
