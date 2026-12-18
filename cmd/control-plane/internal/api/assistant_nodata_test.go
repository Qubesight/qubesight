// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"
)

// Empty installation (2.0.98 image E2E): on an empty table ClickHouse returns 1970-01-01 for min/max; Ask said "closest: 1970-01-01 - 1970-01-01".
// Now if the store is empty the plan carries NoData, no suggestion is added for time and the answer says "no recorded activity yet".
func TestAskEmptyStoreSaysNoDataYet(t *testing.T) {
	epoch := time.Unix(0, 0).UTC()
	v := askVocab{MinTime: epoch, MaxTime: epoch}
	normalizeVocabTimes(&v)
	if !v.MinTime.IsZero() || !v.MaxTime.IsZero() {
		t.Fatalf("1970 sıfır zaman sayılmalı: %v %v", v.MinTime, v.MaxTime)
	}
	loc := time.UTC
	for _, vv := range []askVocab{v, {MinTime: epoch, MaxTime: epoch}} { // there can also be an old un-normalised copy in the cache
		plan := resolvePlan(assistantPlan{From: "2026-11-10", To: "2026-11-12", Answer: "count"}, vv, loc)
		if !plan.NoData {
			t.Fatalf("boş depo NoData olmalı: %+v", plan)
		}
		for _, u := range plan.Unknown {
			if u.Kind == "time" {
				t.Fatalf("boş depoda zaman önerisi olmamalı: %+v", u)
			}
		}
		ans := answerText(askResult{Plan: plan, Intent: "count"}, loc)
		if !strings.Contains(ans.TR, "Henüz kayıtlı etkinlik yok") || !strings.Contains(ans.EN, "No database activity has been recorded yet") {
			t.Fatalf("cevap: %+v", ans)
		}
		if strings.Contains(ans.TR, "1970") || strings.Contains(ans.EN, "1970") {
			t.Fatalf("1970 cevapta olmamalı: %+v", ans)
		}
	}
	// Behaviour with data is the same: for a date outside the range the nearest range is suggested.
	v2 := askVocab{MinTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), MaxTime: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}
	plan := resolvePlan(assistantPlan{From: "2026-11-10", To: "2026-11-12", Answer: "count"}, v2, loc)
	if plan.NoData || len(plan.Unknown) == 0 {
		t.Fatalf("veri varken NoData olmamalı ve aralık önerilmeli: %+v", plan)
	}
}
