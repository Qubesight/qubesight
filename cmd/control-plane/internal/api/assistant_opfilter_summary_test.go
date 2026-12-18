// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Questions with an operation filter such as "how many truncate" must be answered from the analysis summary (2.0.99). The pattern condition uses only the verb and sql_query
// columns; the restore columns (meta_resolved, source, construct_id) do not exist in the pattern summary. Previously when the effective verb expression
// was reduced to plain "verb" (tests; string comparison) the restore columns entered the pattern condition, the query failed and it fell back to a raw scan.
func TestAssistantOpFilterUsesTemplateSummary(t *testing.T) {
	// The condition contains no restore column, regardless of the value of the effective verb expression.
	for _, eff := range []string{"verb", legacyEffectiveVerbExpr, "if(meta_resolved = 1, verb, " + legacyEffectiveVerbExpr + ")"} {
		old := guardiumEffectiveVerbExpr
		guardiumEffectiveVerbExpr = eff
		_, _, tpl, _ := askOpConds([]string{"TRUNCATE"})
		guardiumEffectiveVerbExpr = old
		for _, col := range []string{"meta_resolved", "source", "construct_id"} {
			if strings.Contains(tpl, col) {
				t.Fatalf("kalıp koşulu restore sütunu içermemeli (%s, etkin=%.20s): %s", col, eff, tpl)
			}
		}
	}

	gm, conn := testGM(t)
	ctx := context.Background()
	an := NewAnalysisService(&Assurance{GM: gm})
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, conn, []testEvent{
		{user: "ROOT", verb: "TRUNCATE", sql: "TRUNCATE TABLE a", db: "demo", tsAgo: 48 * time.Hour, receivedAgo: time.Hour},
		{user: "ROOT", verb: "TRUNCATE", sql: "truncate table b", db: "demo", tsAgo: 30 * time.Hour, receivedAgo: time.Hour},
		{user: "ALI", verb: "DROP", sql: "DROP TABLE c", db: "demo", tsAgo: 26 * time.Hour, receivedAgo: time.Hour},
		{user: "ALI", verb: "SELECT", sql: "SELECT 1", db: "demo", tsAgo: 20 * time.Hour, receivedAgo: time.Hour},
	})
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	// The digest answers only when its total equals the dashboard facts total (digestCoversOps, lab round 6): the facts must be current.
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	pl := emptyPlan()
	pl.Operations, pl.Answer = []string{"truncate"}, "count"
	llm := &fakeLLM{plans: map[string]assistantPlan{"kaç truncate yapılmış": pl}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	res, err := s.ask(ctx, "kaç truncate yapılmış", map[string]bool{}, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Summary || res.Total != 2 {
		t.Fatalf("işlem süzgeçli soru özetten cevaplanmalı: özet=%v toplam=%d", res.Summary, res.Total)
	}
}
