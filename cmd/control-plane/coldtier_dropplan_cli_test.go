// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/api"
)

// 2.0.140 lab5, B3: the plan prints Turkish and English for every line, lists every guard, and the JSON keeps its old fields.
func TestDropPlanOutputIsBilingualAndListsEveryGuard(t *testing.T) {
	res := api.DropPlanResult{Month: "202612", Allowed: false, Reason: "bu ayın 1 günlük dosyasının uzun kilidi henüz kurulmadı", ReasonEN: "the long-term lock of 1 daily files of this month is not set yet",
		Checks: []api.DropPlanCheck{
			{ID: "block_status", Name: "Blok durumu", NameEN: "Block status", Verdict: "pass"},
			{ID: "long_lock", Name: "Uzun kilit", NameEN: "Long-term lock", Verdict: "refuse", Reason: "bu ayın 1 günlük dosyasının uzun kilidi henüz kurulmadı", ReasonEN: "the long-term lock of 1 daily files of this month is not set yet"},
			{ID: "row_count", Name: "Satır sayısı", NameEN: "Row count", Verdict: "refuse", Reason: "tabloda arşivde olmayan satır var", ReasonEN: "the table holds rows the archive does not"},
			{ID: "quarantine_rows", Name: "Karantina", NameEN: "Quarantine", Verdict: "not_evaluated", Note: "mühürlü karantina kararı olan 1 gün satır sayısından atlandı: 20261203", NoteEN: "1 days with a sealed quarantine decision were left out of the row count: 20261203"},
		}}
	out := formatDropPlan(res, 12)
	for _, want := range []string{"DÜŞÜRÜLEMEZ", "CANNOT be dropped", "[GEÇTİ / PASS] Blok durumu / Block status", "[RET / REFUSE] Uzun kilit / Long-term lock", "[RET / REFUSE] Satır sayısı / Row count",
		"[DEĞERLENDİRİLMEDİ / NOT EVALUATED]", "TR: tabloda arşivde olmayan satır var", "EN: the table holds rows the archive does not", "EN: 1 days with a sealed quarantine decision"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "[RET / REFUSE]") != 2 {
		t.Errorf("both refusals must be visible at once:\n%s", out)
	}
	j := dropPlanJSON(res, 12)
	for _, k := range []string{"month", "allowed", "reason", "reason_en", "checks", "took_ms", "dropped"} {
		if _, ok := j[k]; !ok {
			t.Errorf("JSON lacks %q", k)
		}
	}
}
