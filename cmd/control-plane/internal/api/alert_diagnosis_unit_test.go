// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
)

func TestDiagnoseNoMatchIsBilingual(t *testing.T) {
	e := &AlertEngine{}
	ctx := context.Background()
	for _, tc := range []struct {
		rule   AlertRule
		ev     SyntheticEvent
		wantEN string
	}{
		{AlertRule{Kind: "login_burst", Params: map[string]any{"threshold": 1500}}, SyntheticEvent{}, "1,500 failed logins"},
		{AlertRule{Kind: "audit_disable"}, SyntheticEvent{}, "audit-disable pattern"},
		{AlertRule{Kind: "object_op"}, SyntheticEvent{}, "no object (table) name"},
		{AlertRule{Kind: "unknown"}, SyntheticEvent{}, "did not meet"},
	} {
		d := e.diagnoseNoMatch(ctx, tc.rule, tc.ev)
		if d.TR == "" || d.EN == "" || d.TR == d.EN || !strings.Contains(d.EN, tc.wantEN) {
			t.Fatalf("%s: %+v", tc.rule.Kind, d)
		}
	}
	if d := e.diagnoseNoMatch(ctx, AlertRule{Kind: "login_burst", Params: map[string]any{"threshold": 1500}}, SyntheticEvent{}); !strings.Contains(d.TR, "1.500") {
		t.Fatalf("TR thousands separator: %q", d.TR)
	}
}

func TestSensitivityLevelLabel(t *testing.T) {
	for code, want := range map[string]Loc{"critical": {TR: "Kritik", EN: "Critical"}, "high": {TR: "Yüksek", EN: "High"}, "medium": {TR: "Orta", EN: "Medium"}, "low": {TR: "Düşük", EN: "Low"}} {
		if got := sensitivityLevelLabel(code); got != want {
			t.Fatalf("%s: %+v", code, got)
		}
	}
}
