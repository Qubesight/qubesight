// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

func TestEnCount(t *testing.T) {
	if got := enCount(1, "warning", "warnings"); got != "1 warning" {
		t.Fatal(got)
	}
	if got := enCount(int64(0), "warning", "warnings"); got != "0 warnings" {
		t.Fatal(got)
	}
	if got := enCount(uint64(3), "client has updates", "clients have updates"); got != "3 clients have updates" {
		t.Fatal(got)
	}
}

// A single affected server reads "1 server", not "1 servers", in the scorecard gaps.
func TestScanGapsSingularEnglish(t *testing.T) {
	it := ScoreItem{Status: "pass"}
	addScanBasis(&it, &ScanSummary{Targets: ScanTargetCounts{Total: 2, NeedsCredentials: 1, Failed: 1}})
	var en []string
	for _, g := range it.Gaps {
		en = append(en, g.EN)
	}
	all := strings.Join(en, "\n")
	if !strings.Contains(all, "for 1 server") || !strings.Contains(all, "on 1 server") || strings.Contains(all, "1 servers") {
		t.Fatalf("singular forms: %s", all)
	}
}
