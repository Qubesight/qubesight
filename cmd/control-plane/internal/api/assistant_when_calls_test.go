// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// Lab 2.0.140 round 9 (R9-3, second half): "ROOT kullanicisi ne zaman drop table yapmis?" took 27-40 s of "model time" in the golden gate with the built-in
// model, other questions 2.7-10 s. The lab's llama-server log shows ONE planning request for it (4.7-5.2 s) and no second call: it was the first question after
// the provider switch and waited in the local queue for the 60-70 s cache warm-up that the switch starts (the control-plane log prints the warm-up end
// right before it). These tests pin the other half of the claim: a "when" question is planned with exactly ONE model call, also when the plan is
// incomplete or wrong in a way the rules repair, and no event rows are sent to the model.
func TestWhenQuestionAsksTheModelExactlyOnce(t *testing.T) {
	qTR, qEN := "ROOT kullanıcısı ne zaman drop table yapmış?", "When did ROOT run DROP TABLE?"
	plans := map[string]string{
		"good":            `{"users":["ROOT"],"sql_contains":["DROP TABLE"],"answer":"when"}`,
		"no user":         `{"sql_contains":["DROP TABLE"],"answer":"when"}`,
		"no sql phrase":   `{"users":["ROOT"],"answer":"when"}`,
		"invented range":  `{"users":["ROOT"],"sql_contains":["DROP TABLE"],"from":"2019-01-01","to":"2019-12-31","answer":"when"}`,
		"wrong operation": `{"users":["ROOT"],"operations":["select"],"sql_contains":["DROP TABLE"],"answer":"when"}`,
	}
	for name, plan := range plans {
		w := &weakLLM{first: map[string]string{qTR: plan, qEN: plan}, second: map[string]string{}, calls: map[string]int{}}
		_, ask := newWeakAsk(t, w)
		for _, q := range []string{qTR, qEN} {
			res := ask(q)
			if w.calls[q] != 1 || len(w.correct) != 0 {
				t.Fatalf("%s / %q: %d model calls, corrections %q (want one planning call)", name, q, w.calls[q], w.correct)
			}
			if res.PlanCheck == nil || res.PlanCheck.Reasked || res.PlanCheck.Path == "rejected" {
				t.Fatalf("%s / %q: plan check %+v (a repairable plan must not be re-asked)", name, q, res.PlanCheck)
			}
			if res.Intent != "when" {
				t.Fatalf("%s / %q: intent %q", name, q, res.Intent)
			}
		}
	}
}
