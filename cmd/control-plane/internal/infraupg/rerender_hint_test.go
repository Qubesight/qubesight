// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"strings"
	"testing"
)

// F3 (2.0.141 AWS cluster run): after the patch the preview refused four services with "other pending changes" until the operator ran "Re-render node files", and for
// about a minute after it "not fit". The refusals must say what to do and where the action is, in both languages.

const (
	rerenderPathEN = "Platform → System and cluster → Cluster → \"Re-render node files\""
	rerenderPathTR = "Platform → Sistem ve Küme → Küme → \"Düğüm dosyalarını yeniden üret\""
)

func TestOtherDiffRefusalNamesTheReRenderAndItsScreen(t *testing.T) {
	texts := map[string]Text{
		"suite":      ClusterBlockText(SvcMinIO, "other_diff", "node-2|docker-compose.yml"),
		"clickhouse": BlockText(Block{Code: CHBlockOtherDiff, Node: "node-2", Detail: "docker-compose.yml"}, false),
	}
	for name, tx := range texts {
		if !strings.Contains(tx.EN, rerenderPathEN) || !strings.Contains(tx.TR, rerenderPathTR) {
			t.Errorf("%s: the refusal must name the action with its screen path: %+v", name, tx)
		}
		if !strings.Contains(tx.EN, "wait about a minute") || !strings.Contains(tx.TR, "bir dakika bekleyip") {
			t.Errorf("%s: the refusal must say to wait for the nodes to settle: %+v", name, tx)
		}
		if !strings.Contains(tx.EN, "docker-compose.yml") {
			t.Errorf("%s: the difference must be shown: %+v", name, tx)
		}
	}
}

// "Not fit" in the first minute after a re-render is the node's services starting again, not a defect: the text says wait first, repair after.
func TestNotFitRefusalSaysWaitBeforeRepair(t *testing.T) {
	tx := VectorBlockText("node-2", "not_fit", "")
	if !strings.Contains(tx.EN, "wait and review again") || !strings.Contains(tx.TR, "bekleyip yeniden inceleyin") ||
		!strings.Contains(tx.EN, "Re-render node files") || !strings.Contains(tx.TR, "Düğüm dosyalarını yeniden üret") {
		t.Fatalf("not_fit must explain the settle window: %+v", tx)
	}
}
