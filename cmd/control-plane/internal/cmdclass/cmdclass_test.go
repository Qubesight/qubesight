// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package cmdclass

import "testing"

// Every rule has a pre-filter word (otherwise the report's command_class filter would not let through the rows that fall into that rule as candidates) and every word
// falls into its own rule's class (an earlier rule does not shadow it; if it does, the order is wrong).
func TestRulesAreReachableAndPrefilterable(t *testing.T) {
	for i, r := range Rules {
		if len(r.PrefilterTokens()) == 0 {
			t.Errorf("kural %d (%s): ön süzgeç sözcüğü yok", i, r.Class)
		}
		for _, w := range r.Words {
			if got := OpClass(w); got != r.Class {
				t.Errorf("%q → %s, kural %s (önceki bir kural gölgeliyor)", w, got, r.Class)
			}
		}
	}
}

func TestOpClassBoundariesAndBareCalls(t *testing.T) {
	for text, want := range map[string]string{
		"STARTUP": "ADMIN", "START TRANSACTION": "TCL", "START SLAVE": "ADMIN", "LOCKINFO": "ADMIN", "LOCK TABLES t WRITE": "TCL",
		"SETTINGS": "", "ALTER EVENT SESSION x": "DDL", "ALTER SESSION SET x=1": "SESSION", "SET PASSWORD = 'x'": "DCL",
		"BEGIN": "TCL", "BEGIN TRY": "PROC", "END": "TCL", "END IF": "PROC", "sp_who": "EXEC", "[db].[sys].sp_x": "EXEC",
		"ADMIN.$CMD.FIND({'ISMASTER':1})": "SESSION", "  select 1": "SELECT", "": "", "q": "",
	} {
		if got := OpClass(text); got != want {
			t.Errorf("OpClass(%q) = %q, beklenen %q", text, got, want)
		}
	}
	for text, want := range map[string]string{"q": "EXEC", " sp_who2 ; ": "EXEC", "q r": "", "COMMIT": "TCL", "x.y": ""} {
		if got := SQLOpClass(text); got != want {
			t.Errorf("SQLOpClass(%q) = %q, beklenen %q", text, got, want)
		}
	}
	if OverrideClass("select bucket") != "SESSION" || OverrideClass("select 1") != "" {
		t.Errorf("öncelikli öbek")
	}
}
