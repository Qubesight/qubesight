// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// 2.0.140 lab round 7, F5: the local model dropped the operation of "son 1 yilda kac SELECT" / "kac EXECUTE" and the product answered with ALL SQL activity.
// These tests pin the plan check (assistant_plan_check.go): the question's own words repair the plan (or the plan is refused), in both languages, and the
// path taken is in the answer metadata. Offline tests need no service; the ask tests run the whole pipeline on ClickHouse.

var planCheckNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

var planCheckVocab = askVocab{
	Users:     []string{"ROOT", "faikadmin", `CORP\AHMET`, "POSTGRES", "BOB_DBA"},
	Databases: []string{"master", "hr", "satis"},
	Objects:   []string{"maas", "salary"},
	MinTime:   planCheckNow.AddDate(-2, 0, 0), MaxTime: planCheckNow,
}

// checkedPlan runs the pipeline the server runs after the model answered: decode, question guards, plan check.
func checkedPlan(t *testing.T, modelJSON, q string) (final, model assistantPlan, problems []planProblem) {
	t.Helper()
	model, err := decodeAssistantPlan(modelJSON)
	if err != nil {
		t.Fatal(err)
	}
	final = cloneAssistantPlan(model)
	guardAssistantPlan(&final, q, planCheckNow)
	questionHosts(&final, q, planCheckVocab)
	problems = reconcilePlan(&final, q, planCheckVocab, planCheckNow)
	return final, model, problems
}

// The F5 plans: the model answered with a plan that has no operation.
func TestPlanCheckAddsTheNamedOperation(t *testing.T) {
	cases := []struct {
		q    string
		want string
	}{
		{"son 1 yılda kaç SELECT yapılmış?", "select"},
		{"son 1 yılda kaç EXECUTE yapılmış?", "exec"},
		{"How many SELECT statements in the last year?", "select"},
		{"How many EXECUTE statements in the last year?", "exec"},
		{"geçen ay kaç seçme işlemi oldu?", "select"},
		{"kaç INSERT'ler var?", "insert"},
		{"geçen yıl yapılan silme işlemleri", "delete"},
		{"2026'da güncelleme sayısı", "update"},
		{"kaç prosedür çalıştırma yapıldı?", "exec"},
		{"how many stored procedures were run last month?", "exec"},
	}
	for _, c := range cases {
		final, model, problems := checkedPlan(t, `{"answer":"count"}`, c.q)
		if len(problems) != 0 {
			t.Errorf("%q: unexpected problems %+v", c.q, problems)
		}
		if !slices.Contains(final.Operations, c.want) {
			t.Errorf("%q: operations %v, want %q (the model's plan had none: %v)", c.q, final.Operations, c.want, model.Operations)
		}
		reps := planRepairs(model, final)
		found := false
		for _, r := range reps {
			if r.Kind == "operation" && r.Action == "added" && strings.Contains(r.Value, c.want) {
				found = true
			}
		}
		if !found || planPath(reps) != "repaired" {
			t.Errorf("%q: repairs %+v path %s", c.q, reps, planPath(reps))
		}
	}
}

// A plan that is already right is not "repaired"; generic verbs are not operations ("ran a query" is not EXEC).
func TestPlanCheckLeavesRightPlansAndGenericVerbsAlone(t *testing.T) {
	final, model, problems := checkedPlan(t, `{"operations":["select"],"from":"2025-12-11","to":"2026-12-10","answer":"count"}`, "son 1 yılda kaç SELECT yapılmış?")
	if len(problems) != 0 {
		t.Fatalf("problems %+v", problems)
	}
	if reps := planRepairs(model, final); len(reps) != 0 {
		t.Fatalf("a right plan was reported as repaired: %+v", reps)
	}
	for _, q := range []string{"en çok sorgu çalıştıran kullanıcı kim?", "bugün kaç sorgu çalıştı?", "who ran the most queries?", "en son kim GRANT çalıştırdı?"} {
		final, _, _ := checkedPlan(t, `{"answer":"list"}`, q)
		if slices.Contains(final.Operations, "exec") {
			t.Errorf("%q: a generic 'ran / çalıştır' became EXEC: %v", q, final.Operations)
		}
	}
}

// Wrong operation in the plan: the question names SELECT, the plan says DELETE.
func TestPlanCheckReplacesAContradictingOperation(t *testing.T) {
	final, model, _ := checkedPlan(t, `{"operations":["delete"],"answer":"count"}`, "son 1 yılda kaç SELECT yapılmış?")
	if !slices.Equal(final.Operations, []string{"select"}) {
		t.Fatalf("operations %v", final.Operations)
	}
	if r := planRepairs(model, final); len(r) == 0 || r[0].Action != "replaced" {
		t.Fatalf("repairs %+v", r)
	}
}

// Missing user and database filters are added from the dictionary; a wrong range is replaced by the question's own.
func TestPlanCheckAddsUserAndDatabaseAndFixesRange(t *testing.T) {
	final, model, problems := checkedPlan(t, `{"operations":["select"],"from":"2019-01-01","to":"2019-12-31","answer":"count"}`, "ROOT kullanıcısı hr veritabanında 2026'da kaç SELECT yaptı?")
	if len(problems) != 0 {
		t.Fatalf("problems %+v", problems)
	}
	if !slices.Equal(final.Users, []string{"ROOT"}) || !slices.Equal(final.Databases, []string{"hr"}) {
		t.Fatalf("users %v databases %v", final.Users, final.Databases)
	}
	if final.From != "2026-01-01" || final.To != "2026-12-31" {
		t.Fatalf("range %s..%s", final.From, final.To)
	}
	kinds := map[string]bool{}
	for _, r := range planRepairs(model, final) {
		kinds[r.Kind] = true
	}
	if !kinds["user"] || !kinds["database"] || !kinds["time"] {
		t.Fatalf("repairs %+v", planRepairs(model, final))
	}
	// English
	final, _, problems = checkedPlan(t, `{"operations":["insert"],"answer":"count"}`, "How many INSERT statements did ROOT run in database satis in 2025?")
	if len(problems) != 0 || !slices.Equal(final.Users, []string{"ROOT"}) || !slices.Equal(final.Databases, []string{"satis"}) || final.From != "2025-01-01" {
		t.Fatalf("EN: users %v dbs %v from %s problems %+v", final.Users, final.Databases, final.From, problems)
	}
}

// A table the question names is not left out.
func TestPlanCheckAddsTheNamedTable(t *testing.T) {
	final, _, _ := checkedPlan(t, `{"answer":"list"}`, "maas tablosunu okuyan kullanıcılar")
	if !slices.Equal(final.Objects, []string{"maas"}) || !slices.Contains(final.Operations, "select") {
		t.Fatalf("objects %v operations %v", final.Objects, final.Operations)
	}
	final, _, _ = checkedPlan(t, `{"answer":"list"}`, "who read the salary table last month?")
	if !slices.Equal(final.Objects, []string{"salary"}) {
		t.Fatalf("EN objects %v", final.Objects)
	}
	for _, q := range []string{"en çok erişilen tablolar hangileri?", "hangi tablolara erişmiş", "most accessed tables", "which table was dropped?", "ROOT en çok hangi tablolara erişmiş?"} {
		if f, _, _ := checkedPlan(t, `{"answer":"list"}`, q); len(f.Objects) != 0 {
			t.Errorf("%q: invented table %v", q, f.Objects)
		}
	}
}

// A user / database the question does not name cannot be repaired: it is an inconsistency (re-ask, then refuse). A typo the model fixed is fine.
func TestPlanCheckFlagsInventedNamesButAcceptsTypoFixes(t *testing.T) {
	_, _, problems := checkedPlan(t, `{"users":["zeynep"],"operations":["select"],"answer":"count"}`, "son 1 yılda kaç SELECT yapılmış?")
	if len(problems) != 1 || problems[0].Kind != "user" || !strings.Contains(problems[0].Note, "zeynep") {
		t.Fatalf("problems %+v", problems)
	}
	_, _, problems = checkedPlan(t, `{"databases":["payroll"],"operations":["select"],"answer":"count"}`, "how many SELECT statements last year?")
	if len(problems) != 1 || problems[0].Kind != "database" {
		t.Fatalf("db problems %+v", problems)
	}
	// replaced, not refused, when the question names the right user
	final, _, problems := checkedPlan(t, `{"users":["zeynep"],"answer":"count"}`, "ROOT kaç SELECT yaptı?")
	if len(problems) != 0 || !slices.Equal(final.Users, []string{"ROOT"}) {
		t.Fatalf("users %v problems %+v", final.Users, problems)
	}
	// typo fixed by the model ("faikadmn" -> faikadmin) and a suffix ("ROOT'un") stay
	for q, js := range map[string]string{
		"faikadmn kaç SELECT yaptı?": `{"users":["faikadmin"],"answer":"count"}`,
		"ROOT'un kaç SELECT'i var?":  `{"users":["ROOT"],"answer":"count"}`,
		"ahmet kaç SELECT yapmış?":   `{"users":[` + "\"CORP\\\\AHMET\"" + `],"answer":"count"}`,
	} {
		if _, _, problems := checkedPlan(t, js, q); len(problems) != 0 {
			t.Errorf("%q: %+v", q, problems)
		}
	}
}

// An explicit time statement that the guards could not turn into a range is not answered with the default window.
func TestPlanCheckFlagsAnUnreadTimeStatement(t *testing.T) {
	p := assistantPlan{Answer: "count", Operations: []string{"select"}}
	problems := reconcilePlan(&p, "son 3 yılda kaç SELECT yapılmış?", planCheckVocab, planCheckNow)
	if len(problems) != 1 || problems[0].Kind != "time" {
		t.Fatalf("problems %+v", problems)
	}
	p.From, p.To = "2023-12-11", "2026-12-10"
	if problems := reconcilePlan(&p, "son 3 yılda kaç SELECT yapılmış?", planCheckVocab, planCheckNow); len(problems) != 0 {
		t.Fatalf("with a range: %+v", problems)
	}
}

// The refusal and the applied-filter sentence are bilingual and plain.
func TestPlanCheckTextsAreBilingual(t *testing.T) {
	ans := refusedAnswer([]planProblem{{Kind: "user", TR: "plandaki kullanıcı “BOB” soruda geçmiyor", EN: "the user “BOB” in the plan is not in the question"}})
	if !strings.Contains(ans.TR, "güvenilir bir sorgu kuramadım") || !strings.Contains(ans.EN, "could not build a reliable query") ||
		!strings.Contains(ans.TR, "BOB") || !strings.Contains(ans.EN, "BOB") {
		t.Fatalf("%+v", ans)
	}
	plan := resolvePlan(assistantPlan{Operations: []string{"select"}, Users: []string{"ROOT"}, Databases: []string{"hr"}, From: "2026-01-01", To: "2026-12-31"}, planCheckVocab, time.UTC)
	ap := appliedFilters(plan, map[string]bool{})
	for _, want := range []string{"işlem: Okuma (SELECT)", "aralık:", "kullanıcı: ROOT", "veritabanı: hr"} {
		if !strings.Contains(ap.TR, want) {
			t.Errorf("TR %q missing %q", ap.TR, want)
		}
	}
	for _, want := range []string{"operation: Reads (SELECT)", "range:", "user: ROOT", "database: hr"} {
		if !strings.Contains(ap.EN, want) {
			t.Errorf("EN %q missing %q", ap.EN, want)
		}
	}
	// a filter the user removed is not claimed
	plan2 := appliedFilters(plan, map[string]bool{"user": true})
	if strings.Contains(plan2.TR, "ROOT") {
		t.Fatalf("removed filter listed: %s", plan2.TR)
	}
}

// ---- golden questions with a weak planner (offline replay) ----

// TestWeakPlannerReplaysTheGoldenQuestions: for every question of the release golden file (scripts/release/assistant-golden.lab.json) the plans a weak
// model produced in the lab (round 7: no operation; the same shape as the F5 plans) and constructed variants (no filters at all, wrong range, a
// user or database that is not in the question, a wrong operation) are replayed through the guards and the plan check. A variant must come out
// as the golden plan (same filter kinds, "repaired") or as an inconsistency that is re-asked and refused; never as a plan that would count something
// else. The same file drives the lab runner (scripts/release/assistant-golden.py), which asserts plan_check on the installed product.
func TestWeakPlannerReplaysTheGoldenQuestions(t *testing.T) {
	file := "../../../../scripts/release/assistant-golden.lab.json"
	if f := os.Getenv("QS_GOLDEN_FILE"); f != "" { // scripts/release/assistant-golden.py --weak-planner
		file = f
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Skip("no golden file: ", err)
	}
	var items []struct {
		Question string `json:"question"`
		Expect   struct {
			Filters []string `json:"filters"`
		} `json:"expect"`
	}
	if err := json.Unmarshal(b, &items); err != nil || len(items) < 10 {
		t.Fatalf("golden file: %v (%d)", err, len(items))
	}
	variants := []struct {
		name string
		js   string
		// refusedWith: the variant carries a filter the question does not support; the check must flag it (kind).
		refusedWith string
	}{
		{name: "empty plan", js: `{"answer":"list"}`},
		{name: "no operation (F5 shape)", js: `{"from":"2025-12-11","to":"2026-12-10","answer":"count"}`},
		{name: "wrong range", js: `{"from":"2019-01-01","to":"2019-06-30","answer":"list"}`},
		{name: "wrong operation", js: `{"operations":["revoke"],"answer":"list"}`},
		{name: "invented user", js: `{"users":["zeynep_x"],"answer":"list"}`, refusedWith: "user"},
		{name: "invented database", js: `{"databases":["payroll_x"],"answer":"list"}`, refusedWith: "database"},
	}
	// filters the golden plan has that a plan WITHOUT them can only get from the question's own words
	for _, it := range items {
		for _, v := range variants {
			final, _, problems := checkedPlan(t, v.js, it.Question)
			if v.refusedWith != "" {
				bad := map[string]string{"user": "zeynep_x", "database": "payroll_x"}[v.refusedWith]
				switch {
				case len(problems) > 0 && problems[0].Kind == v.refusedWith:
				case slices.ContainsFunc(append(slices.Clone(final.Users), final.Databases...), func(x string) bool { return strings.EqualFold(x, bad) }):
					t.Errorf("%q / %s: the invented value stayed in the plan: %+v", it.Question, v.name, final)
				}
				continue
			}
			if len(problems) != 0 {
				t.Errorf("%q / %s: %+v", it.Question, v.name, problems)
				continue
			}
			plan := resolvePlan(final, planCheckVocab, time.UTC)
			got := map[string]bool{}
			for _, f := range plan.Filters {
				got[f.Kind] = true
			}
			got["time"] = true // the default window is added by the server when the question states none
			var want []string
			for _, k := range it.Expect.Filters {
				want = append(want, k)
			}
			var have []string
			for k := range got {
				have = append(have, k)
			}
			sort.Strings(want)
			sort.Strings(have)
			if !slices.Equal(want, have) {
				t.Errorf("%q / %s: filter kinds %v, golden %v (plan %+v)", it.Question, v.name, have, want, final)
			}
		}
	}
}

// ---- the whole pipeline on ClickHouse (model replaced by a scripted weak planner) ----

// weakLLM answers the planner request with a scripted (bad) plan per question; the corrective re-ask gets the second script (or the same plan).
type weakLLM struct {
	mu      sync.Mutex
	first   map[string]string
	second  map[string]string
	calls   map[string]int
	correct []string
}

func (w *weakLLM) server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			http.NotFound(rw, r)
			return
		case "/v1/models":
			_, _ = rw.Write([]byte(`{"data":[{"id":"/models/gemma-3-4b-it-Q4_K_M.gguf"}]}`))
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs := body["messages"].([]any)
		last := msgs[len(msgs)-1].(map[string]any)["content"].(string)
		q, reask := last, false
		if strings.HasPrefix(last, "That plan does not match the question:") {
			q, reask = msgs[len(msgs)-3].(map[string]any)["content"].(string), true
		}
		w.mu.Lock()
		w.calls[q]++
		js, ok := w.first[q]
		if reask {
			w.correct = append(w.correct, last)
			if s2, has := w.second[q]; has {
				js = s2
			}
		}
		w.mu.Unlock()
		if !ok {
			http.Error(rw, "unexpected question "+q, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": js}}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newWeakAsk(t *testing.T, w *weakLLM) (*AssistantService, func(q string) askResult) {
	t.Helper()
	gm, conn := testGM(t)
	ctx := context.Background()
	day := 24 * time.Hour
	insertEvents(t, conn, []testEvent{
		{user: "ROOT", verb: "SELECT", sql: "SELECT 1 FROM t", db: "hr", tsAgo: 2 * day, receivedNow: true},
		{user: "ROOT", verb: "SELECT", sql: "SELECT 2 FROM t", db: "hr", tsAgo: 3 * day, receivedNow: true},
		{user: "BOB", verb: "SELECT", sql: "SELECT 3 FROM t", db: "crm", tsAgo: 3 * day, receivedNow: true},
		{user: "ROOT", verb: "EXECUTE", sql: "EXECUTE sp_x", db: "hr", tsAgo: 2 * day, receivedNow: true},
		{user: "BOB", verb: "INSERT", sql: "INSERT INTO t VALUES (1)", db: "crm", tsAgo: day, receivedNow: true},
		{user: "BOB", verb: "UPDATE", sql: "UPDATE t SET a = 1", db: "crm", tsAgo: day, receivedNow: true},
	})
	t.Setenv("QUBESIGHT_ASSISTANT_URL", w.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	s := NewAssistantService(&Assurance{GM: gm})
	return s, func(q string) askResult {
		t.Helper()
		res, err := s.ask(ctx, q, map[string]bool{}, 20)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return res
	}
}

func hasRepair(c *AskPlanCheck, kind, action string) bool {
	if c == nil {
		return false
	}
	for _, r := range c.Repairs {
		if r.Kind == kind && r.Action == action {
			return true
		}
	}
	return false
}

// Old code: the F5 plan (no operation) counted ALL 6 SQL events. New: the operation is repaired, the count is the SELECTs (3), the metadata says
// "repaired" and names the added operation, the answer says which filters it used; one model call only.
func TestAskRepairsTheF5PlanAndStatesTheFilters(t *testing.T) {
	qTR, qEN := "son 1 yılda kaç SELECT yapılmış?", "How many SELECT statements in the last year?"
	w := &weakLLM{first: map[string]string{qTR: `{"answer":"count"}`, qEN: `{"answer":"count"}`}, second: map[string]string{}, calls: map[string]int{}}
	_, ask := newWeakAsk(t, w)
	for _, q := range []string{qTR, qEN} {
		res := ask(q)
		if res.Total != 3 {
			t.Fatalf("%q: total %d, want 3 (the old code counted all SQL activity)", q, res.Total)
		}
		if res.PlanCheck == nil || res.PlanCheck.Path != "repaired" || res.PlanCheck.Reasked || !hasRepair(res.PlanCheck, "operation", "added") {
			t.Fatalf("%q: plan_check %+v", q, res.PlanCheck)
		}
		if res.Report == nil || res.Report.Name != askRepSelect {
			t.Fatalf("%q: report %+v", q, res.Report)
		}
		if !strings.Contains(res.Answer.TR, "Uygulanan süzgeçler") || !strings.Contains(res.Answer.TR, "işlem: Okuma (SELECT)") ||
			!strings.Contains(res.Answer.EN, "Filters applied") || !strings.Contains(res.Answer.EN, "operation: Reads (SELECT)") {
			t.Fatalf("%q: answer does not state the filters: %+v", q, res.Answer)
		}
		if w.calls[q] != 1 {
			t.Fatalf("%q: %d model calls, want 1", q, w.calls[q])
		}
	}
}

// A right plan takes the "model" path and is not asked twice.
func TestAskKeepsARightPlanOnTheModelPath(t *testing.T) {
	q := "ROOT kullanıcısı kaç SELECT yaptı?"
	w := &weakLLM{first: map[string]string{q: `{"users":["ROOT"],"operations":["select"],"answer":"count"}`}, second: map[string]string{}, calls: map[string]int{}}
	_, ask := newWeakAsk(t, w)
	res := ask(q)
	if res.Total != 2 || res.PlanCheck == nil || res.PlanCheck.Path != "model" || len(res.PlanCheck.Repairs) != 0 || w.calls[q] != 1 {
		t.Fatalf("total %d plan_check %+v calls %d", res.Total, res.PlanCheck, w.calls[q])
	}
	if !strings.Contains(res.Answer.TR, "kullanıcı: ROOT") || !strings.Contains(res.Answer.EN, "user: ROOT") {
		t.Fatalf("answer %+v", res.Answer)
	}
}

// An invented user: the model is asked ONCE with the omission named; its corrected plan is used (path repaired, reasked).
func TestAskReasksOnceAndUsesTheCorrectedPlan(t *testing.T) {
	q := "son 1 yılda kaç SELECT yapılmış?"
	w := &weakLLM{
		first:  map[string]string{q: `{"users":["zeynep"],"operations":["select"],"answer":"count"}`},
		second: map[string]string{q: `{"operations":["select"],"answer":"count"}`}, calls: map[string]int{}}
	_, ask := newWeakAsk(t, w)
	res := ask(q)
	if res.Total != 3 || res.PlanCheck == nil || res.PlanCheck.Path != "repaired" || !res.PlanCheck.Reasked {
		t.Fatalf("total %d plan_check %+v", res.Total, res.PlanCheck)
	}
	if w.calls[q] != 2 || len(w.correct) != 1 || !strings.Contains(w.correct[0], "zeynep") {
		t.Fatalf("calls %d corrections %q", w.calls[q], w.correct)
	}
}

// Old code: counted the invented user's events (0, "no event matches": a number for a different question). New: refused in both languages, no count,
// the matching report with the understood filters (operation) is offered, the model was asked exactly twice.
func TestAskRefusesWhenTheCorrectedPlanIsStillInconsistent(t *testing.T) {
	qTR, qEN := "son 1 yılda kaç SELECT yapılmış?", "How many SELECT statements in the last year?"
	bad := `{"users":["zeynep"],"operations":["select"],"answer":"count"}`
	w := &weakLLM{first: map[string]string{qTR: bad, qEN: bad}, second: map[string]string{}, calls: map[string]int{}}
	_, ask := newWeakAsk(t, w)
	for _, q := range []string{qTR, qEN} {
		res := ask(q)
		if res.PlanCheck == nil || res.PlanCheck.Path != "rejected" || !res.PlanCheck.Reasked || !slices.Equal(res.PlanCheck.Problems, []string{"user"}) {
			t.Fatalf("%q: plan_check %+v", q, res.PlanCheck)
		}
		if res.Total != 0 || len(res.Events) != 0 || res.OlderAvailable {
			t.Fatalf("%q: a refused question shows a result: total %d events %d", q, res.Total, len(res.Events))
		}
		if !strings.Contains(res.Answer.TR, "güvenilir bir sorgu kuramadım") || !strings.Contains(res.Answer.EN, "could not build a reliable query") || !strings.Contains(res.Answer.EN, "zeynep") {
			t.Fatalf("%q: answer %+v", q, res.Answer)
		}
		if res.Report == nil || res.Report.Name != askRepSelect {
			t.Fatalf("%q: the report of the understood filters is not offered: %+v", q, res.Report)
		}
		for _, p := range res.Report.Params {
			if strings.EqualFold(p.Value, "zeynep") {
				t.Fatalf("%q: the refused filter is in the report: %+v", q, res.Report.Params)
			}
		}
		if w.calls[q] != 2 {
			t.Fatalf("%q: %d model calls, want 2", q, w.calls[q])
		}
	}
}
