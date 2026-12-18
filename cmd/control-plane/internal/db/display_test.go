// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"strings"
	"testing"
)

func TestDisplayTimestampExprFollowsSetting(t *testing.T) {
	defer SetDisplayZone("Europe/Istanbul")
	SetDisplayZone("America/New_York")
	e := DisplayTimestampExpr()
	if !strings.Contains(e, "'America/New_York'") {
		t.Fatalf("setting zone not applied: %s", e)
	}
	// All event types are stored as a real UTC instant: a single expression, not split into branches.
	if strings.Contains(e, "if(") {
		t.Fatalf("expression must not branch on request_type: %s", e)
	}
	SetDisplayZone("")
	if DisplayZone() != "America/New_York" {
		t.Fatal("empty zone must be ignored")
	}
}
