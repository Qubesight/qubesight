// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"regexp"
	"testing"
)

// A top-N list cut with LIMIT must have a tie-break column after the count/time criterion: with equal criteria ClickHouse may return any of
// the equal rows, and 24.3 and 26.8 pick different ones (found by the 2.0.141 differential sweep). The dashboard lists and the rollup
// that stores "top N per day" must give the same rows on every server version.
func TestDashTopNListsHaveATieBreak(t *testing.T) {
	bare := regexp.MustCompile("ORDER BY (c|cnt|rt) DESC LIMIT")
	for _, f := range []string{"analytics_dashboards.go", "dash_rollup.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if loc := bare.FindIndex(b); loc != nil {
			t.Errorf("%s: top-N query without a tie-break column: %q", f, b[loc[0]:loc[1]])
		}
	}
}
