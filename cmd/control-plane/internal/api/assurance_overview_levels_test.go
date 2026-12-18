// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// The level distribution is written in the selected language in the answer text; no raw English code ("critical: 10") remains in the Turkish text.
func TestLevelSummaryLocalized(t *testing.T) {
	m := map[string]int64{"critical": 10, "high": 62, "medium": 21, "low": 0}
	if got, want := levelSummary(m, false), "kritik: 10, yüksek: 62, orta: 21"; got != want {
		t.Fatalf("TR: %q, beklenen %q", got, want)
	}
	if got, want := levelSummary(m, true), "critical: 10, high: 62, medium: 21"; got != want {
		t.Fatalf("EN: %q, beklenen %q", got, want)
	}
	if got := levelSummary(map[string]int64{}, false); got != "" {
		t.Fatalf("boş dağılım: %q", got)
	}
}
