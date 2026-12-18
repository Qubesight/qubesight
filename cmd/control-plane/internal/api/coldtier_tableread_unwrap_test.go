// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// system.mutations.command: "DELETE WHERE x" up to ClickHouse 24.x, "(DELETE WHERE x)" since 25/26 (seen on 26.8.65.19).
func TestUnwrapMutationCommand(t *testing.T) {
	for in, want := range map[string]string{
		"DELETE WHERE u = 'a'":                                  "DELETE WHERE u = 'a'",
		"(DELETE WHERE u = 'a')":                                "DELETE WHERE u = 'a'",
		"  (UPDATE u = 'q' WHERE (k = 1))  ":                    "UPDATE u = 'q' WHERE (k = 1)",
		"(MATERIALIZE COLUMN has_sql IN PARTITION ID '202609')": "MATERIALIZE COLUMN has_sql IN PARTITION ID '202609'",
		"": "",
	} {
		if got := unwrapMutationCommand(in); got != want {
			t.Errorf("unwrapMutationCommand(%q) = %q; want %q", in, got, want)
		}
	}
}
