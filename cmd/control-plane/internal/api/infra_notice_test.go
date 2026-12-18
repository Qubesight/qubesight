// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
)

func TestInfraBehindItemOnlyWhileSomethingIsBehind(t *testing.T) {
	a := &Assurance{}
	rows := []infraupg.Row{{ID: infraupg.SvcVector, TitleTR: "Vector", TitleEN: "Vector", Present: true, Behind: true, Auto: infraupg.AutoYes, Runnable: true, Running: "0.38.0", Target: "0.64.0"}}
	n := infraupg.BehindNotice(rows)
	if !n.Active {
		t.Fatal("a service that is behind must raise the notice")
	}
	sc := a.buildScorecard(scoreInputs{infra: &n}, map[string]string{})
	it := scoreItem(sc, "infra_current")
	if it.Status != "warn" || it.Group != "continuity" || !strings.Contains(it.Answer.EN, "Update infrastructure") || len(it.Gaps) != 1 || it.Links[0].Path != "/system?tab=patch" {
		t.Fatalf("item: %+v", it)
	}
	assertEnglishClean(t, Scorecard{Items: []ScoreItem{it}})
	if got := scoreItem(a.buildScorecard(scoreInputs{}, map[string]string{}), "infra_current"); got.ID != "" {
		t.Fatal("nothing behind: no item")
	}
}
