// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"strings"
	"testing"
)

func TestGatewayStateBehindBelowTheFloor(t *testing.T) {
	for ref, want := range map[string]struct{ known, behind bool }{
		"docker.io/qubesight/gateway:2.0.118":                 {true, true}, // the lab: every install updated only by patches since 2.0.118
		"qubesight/gateway:2.0.140":                           {true, true}, // 2.0.140 shipped no gateway of its own: this tag would still have no /_qs/ready
		"qubesight/gateway:2.0.141":                           {true, false},
		"qubesight/gateway:2.0.150":                           {true, false},
		"qubesight/gateway:2.0.141-rc1":                       {true, false},
		"qubesight/gateway:prev-446e8817fb9b":                 {false, false}, // unreadable tag: unknown, never behind
		"qubesight/gateway@sha256:" + strings.Repeat("a", 64): {false, false},
	} {
		st := GatewayState(ref)
		if st.Known != want.known || st.Behind != want.behind || st.ID != SvcGateway || !st.Present {
			t.Errorf("%s: known=%v behind=%v, want %+v", ref, st.Known, st.Behind, want)
		}
	}
	if st := GatewayState(""); st.Known || st.Behind {
		t.Errorf("no image reference: %+v", st)
	}
}

// The overview shows an old gateway as behind and not runnable, it appears in the standing notice with its own wording (nothing to press on the screen), and
// the scorecard item lists it; a current gateway does not show.
func TestOldGatewayIsBehindButNeverRunnable(t *testing.T) {
	ov := BuildOverview("single", []State{GatewayState("qubesight/gateway:2.0.118")})
	if len(ov.Rows) != 1 || ov.Rows[0].ID != SvcGateway || !ov.Rows[0].Behind || ov.Rows[0].Runnable || ov.Rows[0].State != "manual" {
		t.Fatalf("row: %+v", ov.Rows)
	}
	if len(ov.Order) != 0 || len(ov.Confirm) != 0 {
		t.Fatalf("a manual row must never enter the run order: %v %v", ov.Order, ov.Confirm)
	}
	if ov.Rows[0].ManualTR == "" || ov.Rows[0].ManualEN == "" || !strings.Contains(ov.Rows[0].ManualEN, "signed patch") {
		t.Errorf("the row must say what to do, in both languages: %q / %q", ov.Rows[0].ManualTR, ov.Rows[0].ManualEN)
	}
	n := ov.Notice
	if !n.Active || n.Actionable || len(n.Names) != 1 || n.Names[0] != SvcGateway {
		t.Fatalf("notice: %+v", n)
	}
	if !strings.Contains(n.EN, "Front door (gateway) (2.0.118)") || !strings.Contains(n.EN, "signed patch") || strings.Contains(n.EN, "not receiving security updates") {
		t.Errorf("notice EN: %s", n.EN)
	}
	if !strings.Contains(n.TR, "Ön kapı (gateway) (2.0.118)") || !strings.Contains(n.TR, "imzalı yama") {
		t.Errorf("notice TR: %s", n.TR)
	}
	cur := BuildOverview("cluster", []State{GatewayState("qubesight/gateway:2.0.141")})
	if cur.Notice.Active || len(cur.Behind) != 0 {
		t.Fatalf("a current gateway must not show: %+v", cur.Notice)
	}
	// together with a runnable service the usual wording (and the screen button) stays
	mixed := BuildOverview("single", []State{GatewayState("qubesight/gateway:2.0.118"), {ID: SvcAssistant, Present: true, Known: true, Running: "wrapper 1", Behind: true}})
	if !mixed.Notice.Actionable || !strings.Contains(mixed.Notice.EN, "Update infrastructure") || !strings.Contains(mixed.Notice.EN, "Front door (gateway)") {
		t.Errorf("mixed: %+v", mixed.Notice)
	}
}
