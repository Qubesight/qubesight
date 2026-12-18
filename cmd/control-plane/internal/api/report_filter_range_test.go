// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"reflect"
	"testing"
)

// The Performance dashboard's response time buckets go to the report with the "range:" filter: the definition is the same as the dashboard's summary (toFloat64OrZero, lower end inclusive,
// upper end exclusive; dash_rollup.go b1..b6).
func TestRangeFilterMatchesDashboardBuckets(t *testing.T) {
	if op, operand := parseFilterValue("range:10..100"); op != "range" || operand != "10..100" {
		t.Fatalf("parseFilterValue(range) = %s %q", op, operand)
	}
	cases := []struct {
		val      string
		wantSQL  []string
		wantArgs []interface{}
	}{
		{"1..10", []string{"toFloat64OrZero(toString(c)) >= ?", "toFloat64OrZero(toString(c)) < ?"}, []interface{}{1.0, 10.0}},
		{"60000..", []string{"toFloat64OrZero(toString(c)) >= ?"}, []interface{}{60000.0}},
		{"..5.5", []string{"toFloat64OrZero(toString(c)) < ?"}, []interface{}{5.5}},
		// An invalid range matches no row; the filter does not drop and widen the report.
		{"10", []string{"0"}, nil},
		{"..", []string{"0"}, nil},
		{"100..10", []string{"0"}, nil},
		{"x..1", []string{"0"}, nil},
		{"NaN..1", []string{"0"}, nil},
	}
	for _, tc := range cases {
		var clauses []string
		var args []interface{}
		appendColumnPredicate(&clauses, &args, "c", "range", tc.val, nil)
		if !reflect.DeepEqual(clauses, tc.wantSQL) || !reflect.DeepEqual(args, tc.wantArgs) {
			t.Errorf("range %q: clauses=%v args=%v, want %v %v", tc.val, clauses, args, tc.wantSQL, tc.wantArgs)
		}
	}
	// The range filter has no exact counterpart in the dashboard summary: the summary report counts from the raw table.
	if _, _, ok := factsExactPred("responsetime", "range", "1..10", nil); ok {
		t.Error("range filter must not be facts-exact")
	}
}

func TestParseDowHour(t *testing.T) {
	ok := map[string][2]uint8{"1:0": {1, 0}, "7:23": {7, 23}, " 3 : 14 ": {3, 14}}
	for in, want := range ok {
		d, h, good := parseDowHour(in)
		if !good || d != want[0] || h != want[1] {
			t.Errorf("parseDowHour(%q) = %d %d %v", in, d, h, good)
		}
	}
	for _, in := range []string{"0:1", "8:1", "1:24", "1:-1", "1", "a:b", ""} {
		if _, _, good := parseDowHour(in); good {
			t.Errorf("parseDowHour(%q) accepted", in)
		}
	}
	if z := reportDisplayZone(); !supportedDisplayTimeZones[z] && z != "UTC" {
		t.Errorf("reportDisplayZone() = %q", z)
	}
}
