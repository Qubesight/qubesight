// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"math"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/db"
)

// parseNumRange parses the operand of the "range:" filter ("a..b", "a..", "..b"). The lower end is inclusive, the upper end exclusive; at least one end is required.
func parseNumRange(s string) (lo, hi *float64, ok bool) {
	a, b, found := strings.Cut(strings.TrimSpace(s), "..")
	if !found {
		return nil, nil, false
	}
	num := func(x string) (*float64, bool) {
		x = strings.TrimSpace(x)
		if x == "" {
			return nil, true
		}
		f, err := strconv.ParseFloat(x, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, false
		}
		return &f, true
	}
	lo, okLo := num(a)
	hi, okHi := num(b)
	if !okLo || !okHi || (lo == nil && hi == nil) || (lo != nil && hi != nil && *hi <= *lo) {
		return nil, nil, false
	}
	return lo, hi, true
}

// parseDowHour parses the operand of the "local_dow_hour" filter ("day:hour"; day 1-7, 1 = Monday; hour 0-23).
func parseDowHour(s string) (dow, hour uint8, ok bool) {
	a, b, found := strings.Cut(strings.TrimSpace(s), ":")
	if !found {
		return 0, 0, false
	}
	d, err1 := strconv.Atoi(strings.TrimSpace(a))
	h, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || d < 1 || d > 7 || h < 0 || h > 23 {
		return 0, 0, false
	}
	return uint8(d), uint8(h), true
}

// reportDisplayZone is the display time zone the report filters (day x hour) use; from the same list as the dashboard, otherwise UTC (embedded in the query text).
func reportDisplayZone() string {
	if z := db.DisplayZone(); supportedDisplayTimeZones[z] {
		return z
	}
	return "UTC"
}

// chDowLocal is the SQL of the day of the week (1 = Monday .. 7 = Sunday) of a timestamp column in a time zone, for use in a WHERE clause.
// Written as toDayOfWeek(col, 0, tz) and NOT as toDayOfWeek(toTimeZone(col, tz)): in ClickHouse 26.8 (26.8.65.19) the index analysis treats the second form as monotonic
// over a part whose min-max range is short and crosses local Sunday midnight (the value wraps 7 -> 1), so `= 1`, `= 7`, `> 5`, `<= 5` ... drop every row of that part
// (24.3 returned them; found by TestPerformanceDrillReportsMatchDashboard, repro in docs/testing/2.0.141/clickhouse-26.8-dow-bug.md). tz is an SQL string literal or a bound "?".
func chDowLocal(col, tz string) string { return "toDayOfWeek(" + col + ", 0, " + tz + ")" }
