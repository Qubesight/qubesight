// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// 2.0.140 small9 B: "repaired" must mean the number would otherwise have been different. A model that expresses the operation another valid way
// (class, upper case, bare command in sql_contains) or writes the range with the day boundary as a clock time is on the model path. The canonical
// "last N units" range is decided in one place (questionRelativeRange) and is also what the model prompt states.

// repairsOf runs the pipeline of askInner on a model plan and returns the repairs it would report.
func repairsOf(t *testing.T, modelJSON, q string) []AskPlanRepair {
	t.Helper()
	final, model, problems := checkedPlan(t, modelJSON, q)
	if len(problems) > 0 {
		t.Fatalf("%q: unexpected problems %+v", q, problems)
	}
	return planRepairs(model, final)
}

func TestPlanPathModelWhenTheOperationIsExpressedAnotherValidWay(t *testing.T) {
	canonFrom, canonTo, _ := questionRelativeRange("son 1 yil", planCheckNow)
	rng := `"from":"` + canonFrom + `","to":"` + canonTo + `"`
	cases := []struct{ q, js string }{
		{"son 1 yılda kaç GRANT yapılmış?", `{"operations":["grant"],` + rng + `,"answer":"count"}`},
		{"son 1 yılda kaç GRANT yapılmış?", `{"operations":["GRANT"],` + rng + `,"answer":"count"}`},
		{"son 1 yılda kaç GRANT yapılmış?", `{"sql_contains":["GRANT"],` + rng + `,"answer":"count"}`},
		{"son 1 yılda kaç GRANT yapılmış?", `{"sql_contains":["GRANT SELECT ON"],` + rng + `,"answer":"count"}`},
		{"How many GRANT statements in the last year?", `{"sql_contains":["GRANT"],` + rng + `,"answer":"count"}`},
		{"son 1 yılda kaç INSERT yapılmış?", `{"sql_contains":["INSERT"],` + rng + `,"answer":"count"}`},
		{"son 1 yılda kaç INSERT yapılmış?", `{"operations":["INSERT"],` + rng + `,"answer":"count"}`},
	}
	for _, c := range cases {
		if r := repairsOf(t, c.js, c.q); len(r) != 0 {
			t.Errorf("%q with %s: reported %+v, want none (path model)", c.q, c.js, r)
		}
	}
}

func TestPlanPathStillRepairedWhenTheOperationIsReallyMissingOrDifferent(t *testing.T) {
	canonFrom, canonTo, _ := questionRelativeRange("son 1 yil", planCheckNow)
	rng := `"from":"` + canonFrom + `","to":"` + canonTo + `"`
	for _, c := range []struct{ q, js, want string }{
		{"son 1 yılda kaç GRANT yapılmış?", `{` + rng + `,"answer":"count"}`, "operation"},                                  // omitted
		{"son 1 yılda kaç GRANT yapılmış?", `{"operations":["revoke"],` + rng + `,"answer":"count"}`, "operation"},          // wrong verb
		{"son 1 yılda kaç GRANT yapılmış?", `{"operations":["dcl"],` + rng + `,"answer":"count"}`, "operation"},             // class counts REVOKE and DENY too
		{"How many GRANT statements in the last year?", `{"operations":["dcl"],` + rng + `,"answer":"count"}`, "operation"}, // same, EN
		{"son 1 yılda kaç INSERT yapılmış?", `{"operations":["dml"],` + rng + `,"answer":"count"}`, "operation"},            // wider class than named
		{"son 1 yılda kaç SELECT yapılmış?", `{"sql_contains":["SELECT FROM"],` + rng + `,"answer":"count"}`, "operation"},  // not a verb-only phrase of the same verb
	} {
		r := repairsOf(t, c.js, c.q)
		found := false
		for _, x := range r {
			found = found || x.Kind == c.want
		}
		// the phrase case is the same verb: it must NOT count as a repair
		if strings.Contains(c.js, "SELECT FROM") {
			if found {
				t.Errorf("%q with %s: a phrase that starts with the named verb must not be an operation repair: %+v", c.q, c.js, r)
			}
			continue
		}
		if !found {
			t.Errorf("%q with %s: no %s repair reported: %+v", c.q, c.js, c.want, r)
		}
	}
}

func TestPlanPathTimeRangeDecidedInOnePlace(t *testing.T) {
	canonFrom, canonTo, _ := questionRelativeRange("son 1 yil", planCheckNow)
	if canonFrom != "2025-12-11" || canonTo != "2026-12-10" {
		// planCheckNow is 2026-12-10: 365 days ending today, both days included
		t.Fatalf("canonical last-year range %s..%s", canonFrom, canonTo)
	}
	q := "son 1 yılda kaç GRANT yapılmış?"
	// a plan that already equals it: model path; the same days written with clock times: model path
	for _, js := range []string{
		`{"operations":["grant"],"from":"` + canonFrom + `","to":"` + canonTo + `","answer":"count"}`,
		`{"operations":["grant"],"from":"` + canonFrom + ` 00:00","to":"` + canonTo + ` 23:59","answer":"count"}`,
		`{"operations":["grant"],"from":"` + canonFrom + ` 00:00:00","to":"` + canonTo + ` 23:59:59","answer":"count"}`,
	} {
		if r := repairsOf(t, js, q); len(r) != 0 {
			t.Errorf("%s: reported %+v", js, r)
		}
	}
	// the model's "same date a year ago" is 366 days: a different range, so a real time repair to the canonical one (the report preset 1y is 365 days)
	r := repairsOf(t, `{"operations":["grant"],"from":"2025-12-10","to":"`+canonTo+`","answer":"count"}`, q)
	if len(r) != 1 || r[0].Kind != "time" || r[0].Action != "replaced" || !strings.HasSuffix(r[0].Value, "-> "+canonFrom+".."+canonTo) {
		t.Errorf("366-day range: %+v", r)
	}
	// the model prompt states the same canonical range (so a model that follows it is on the model path)
	req := planRequest(q, planCheckNow)
	if !strings.Contains(req.System, `"son 1 yıl" / "last year" = `+canonFrom+` to `+canonTo) {
		t.Errorf("the system prompt does not state the canonical last-year range:\n%s", req.System)
	}
	// the English phrasing is read by the same function
	if f, to, ok := questionRelativeRange(askFold("in the last year"), planCheckNow); !ok || f != canonFrom || to != canonTo {
		t.Errorf("EN last year: %s..%s %v", f, to, ok)
	}
}

// A good planner: for each golden question the model writes the canonical plan (in the several valid forms); every one is on the model path.
func TestGoodPlannerReplayStaysOnTheModelPath(t *testing.T) {
	file := "../../../../scripts/release/assistant-golden.lab.json"
	b, err := os.ReadFile(file)
	if err != nil {
		t.Skip("no golden file: ", err)
	}
	var items []struct {
		Question string `json:"question"`
	}
	if err := json.Unmarshal(b, &items); err != nil || len(items) < 20 {
		t.Fatalf("golden file: %v (%d)", err, len(items))
	}
	for _, it := range items {
		// the canonical plan: what the guards and the check make of an empty plan (the answer shape comes from the question)
		canon, _, problems := checkedPlan(t, `{"answer":"list"}`, it.Question)
		if len(problems) > 0 {
			t.Errorf("%q: canonical plan has problems %+v", it.Question, problems)
			continue
		}
		variants := map[string]assistantPlan{"canonical": cloneAssistantPlan(canon)}
		up := cloneAssistantPlan(canon)
		for i := range up.Operations {
			up.Operations[i] = strings.ToUpper(up.Operations[i])
		}
		variants["upper-case operations"] = up
		cmd := cloneAssistantPlan(canon)
		var keep []string
		for _, o := range cmd.Operations {
			if o != "dml" && o != "ddl" && o != "dcl" {
				cmd.SQLContains = append(cmd.SQLContains, strings.ToUpper(o))
				continue
			}
			keep = append(keep, o)
		}
		cmd.Operations = keep
		variants["bare commands in sql_contains"] = cmd
		clock := cloneAssistantPlan(canon)
		if len(clock.From) == 10 && len(clock.To) == 10 {
			clock.From, clock.To = clock.From+" 00:00", clock.To+" 23:59"
		}
		variants["day boundaries as clock times"] = clock
		for name, mp := range variants {
			js, _ := json.Marshal(mp)
			final, model, probs := checkedPlan(t, string(js), it.Question)
			if len(probs) != 0 {
				t.Errorf("%q / %s: problems %+v", it.Question, name, probs)
				continue
			}
			if r := planRepairs(model, final); len(r) != 0 {
				t.Errorf("%q / %s: path would be repaired: %+v (model %s)", it.Question, name, r, js)
			}
		}
	}
}

// End to end (the lead's observation of 11 Dec): "son 1 yilda kac GRANT yapilmis?" answered with the class or the bare command and the model's own range
// is on the model path; the 366-day range is reported as a real time repair. Old code reported "operation added: grant" for the first two.
func TestAskGrantQuestionPlanPaths(t *testing.T) {
	loc, _ := time.LoadLocation(defaultDisplayTimeZone)
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	cf, ct, _ := questionRelativeRange("son 1 yil", now)
	prev := startOfDayIn(now).AddDate(-1, 0, 0).Format("2006-01-02") // the model's "same date a year ago": one day more
	q := "son 1 yılda kaç GRANT yapılmış?"
	w := &weakLLM{first: map[string]string{q: ""}, second: map[string]string{}, calls: map[string]int{}}
	_, ask := newWeakAsk(t, w)
	for name, c := range map[string]struct {
		js   string
		path string
	}{
		"class":    {`{"operations":["dcl"],"from":"` + cf + `","to":"` + ct + `","answer":"count"}`, "repaired"}, // dcl would count REVOKE and DENY too
		"command":  {`{"sql_contains":["GRANT"],"from":"` + cf + `","to":"` + ct + `","answer":"count"}`, "model"},
		"exact":    {`{"operations":["grant"],"from":"` + cf + `","to":"` + ct + `","answer":"count"}`, "model"},
		"366 days": {`{"operations":["grant"],"from":"` + prev + `","to":"` + ct + `","answer":"count"}`, "repaired"},
	} {
		w.mu.Lock()
		w.first[q] = c.js
		w.mu.Unlock()
		res := ask(q)
		if res.PlanCheck == nil || res.PlanCheck.Path != c.path {
			t.Errorf("%s: plan_check %+v, want path %s", name, res.PlanCheck, c.path)
		}
		if name == "366 days" && !hasRepair(res.PlanCheck, "time", "replaced") {
			t.Errorf("%s: no time repair: %+v", name, res.PlanCheck)
		}
		if name == "class" && !hasRepair(res.PlanCheck, "operation", "replaced") {
			t.Errorf("%s: no operation repair: %+v", name, res.PlanCheck)
		}
		if c.path == "model" && res.PlanCheck != nil && len(res.PlanCheck.Repairs) != 0 {
			t.Errorf("%s: repairs %+v", name, res.PlanCheck.Repairs)
		}
	}
}
