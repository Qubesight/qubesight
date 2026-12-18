// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

func TestAppendColumnPredicateContains(t *testing.T) {
	cases := []struct {
		name     string
		val      string
		wantSQL  string
		wantArg  string
		wantNone bool
	}{
		{name: "plain substring uses literal search", val: "SQL_Server", wantSQL: "positionCaseInsensitiveUTF8(c, ?) > 0", wantArg: "SQL_Server"},
		{name: "explicit percent keeps wildcard semantics", val: "guard%cas", wantSQL: foldSQL("c") + " LIKE " + foldSQL("?"), wantArg: "%guard%cas%"},
		{name: "surrounding percents are normalised", val: "%guard%", wantSQL: foldSQL("c") + " LIKE " + foldSQL("?"), wantArg: "%guard%"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var clauses []string
			var args []interface{}
			appendColumnPredicate(&clauses, &args, "c", "contains", tc.val, nil)
			if len(clauses) != 1 || clauses[0] != tc.wantSQL {
				t.Fatalf("clauses = %v, want [%s]", clauses, tc.wantSQL)
			}
			if len(args) != 1 || args[0] != tc.wantArg {
				t.Fatalf("args = %v, want [%s]", args, tc.wantArg)
			}
		})
	}
}

func TestParseFilterValueDefaultsToContains(t *testing.T) {
	for in, want := range map[string]string{"guardium": "contains", "=x": "eq", "!=x": "neq", "group:G": "ingroup", "!group:G": "notin"} {
		if op, _ := parseFilterValue(in); op != want {
			t.Errorf("parseFilterValue(%q) op = %s, want %s", in, op, want)
		}
	}
}
