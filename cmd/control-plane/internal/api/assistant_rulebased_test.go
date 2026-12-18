// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Lab round 11, R11-1: "Show the rule-based result now" answered "how many DELETE in the last year" with a one-year LIST (20-40 s on the lab) because
// the rule-based plan always said "list". The rule-based plan now keeps the answer shape the question names, through the same guards as a model plan.

type goldenItem struct {
	Question string `json:"question"`
	Expect   struct {
		Intent  string   `json:"intent"`
		Filters []string `json:"filters"`
	} `json:"expect"`
}

func loadGolden(t *testing.T) []goldenItem {
	t.Helper()
	file := "../../../../scripts/release/assistant-golden.lab.json"
	if f := os.Getenv("QS_GOLDEN_FILE"); f != "" {
		file = f
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Skip("no golden file: ", err)
	}
	var items []goldenItem
	if err := json.Unmarshal(b, &items); err != nil || len(items) < 20 {
		t.Fatalf("golden file: %v (%d)", err, len(items))
	}
	return items
}

// Offline, 23 golden questions (TR + EN): the rule-based plan has the golden answer shape. Old code: "list" for every count question.
func TestRuleBasedPlanKeepsTheIntentOfTheGoldenQuestions(t *testing.T) {
	counts := 0
	for _, it := range loadGolden(t) {
		p, err := askRuleBasedPlan(it.Question, planCheckNow)
		if err != nil {
			t.Fatalf("%q: %v", it.Question, err)
		}
		if p.Answer != it.Expect.Intent {
			t.Errorf("%q: rule-based answer shape %q, golden %q", it.Question, p.Answer, it.Expect.Intent)
		}
		if it.Expect.Intent == "count" {
			counts++
		}
		// the same filters the weak-planner replay expects: the rule plan goes through the same guards and the same check
		final := cloneAssistantPlan(p)
		questionHosts(&final, it.Question, planCheckVocab)
		if probs := reconcilePlan(&final, it.Question, planCheckVocab, planCheckNow); len(probs) != 0 {
			t.Errorf("%q: the rule-based plan is inconsistent with the question: %+v", it.Question, probs)
		}
		plan := resolvePlan(final, planCheckVocab, time.UTC)
		got := map[string]bool{"time": true}
		for _, f := range plan.Filters {
			got[f.Kind] = true
		}
		var have []string
		for k := range got {
			have = append(have, k)
		}
		want := slices.Clone(it.Expect.Filters)
		slices.Sort(have)
		slices.Sort(want)
		if !slices.Equal(have, want) {
			t.Errorf("%q: filter kinds %v, golden %v", it.Question, have, want)
		}
	}
	if counts < 8 {
		t.Fatalf("only %d count questions in the golden file", counts)
	}
}

func TestRuleBasedPlanReadsTheShapeInBothLanguagesAndLeavesTheRestAlone(t *testing.T) {
	for q, want := range map[string]string{
		"son 1 yılda kaç DELETE yapılmış?":             "count",
		"kaç tane başarısız giriş oldu":                "count",
		"How many DELETE statements in the last year?": "count",
		"what is the number of failed queries in 2026": "count",
		"ROOT kaç sorgu çalıştırdı":                    "count",
		"ahmet ne zaman drop database yapmış?":         "when",
		"When did ROOT run TRUNCATE TABLE?":            "when",
		"en son kim GRANT çalıştırdı?":                 "last",
		"en çok aktivite oluşturan kullanıcı kim?":     "top",
		"faikadmin 2024'te ne yapmış?":                 "list",
		"maas tablosunu okuyan kullanıcılar":           "list",
		"xp_cmdshell çalıştıran oldu mu?":              "list",
		"hello there":                                  "list",
		"kaçıncı sırada":                               "list", // "kacinci" is not "kac"
		"2026 yılında kaçta bağlandı":                  "list", // "kacta" = at what time, not a count
	} {
		p, err := askRuleBasedPlan(q, planCheckNow)
		if err != nil || p.Answer != want {
			t.Errorf("%q: %q (%v), want %q", q, p.Answer, err, want)
		}
	}
}

// ---- real ClickHouse: the rule-based answer equals the report ----

type ruleEnv struct {
	s    *AssistantService
	llm  *weakLLM
	ctx  context.Context
	rows func(rep *AskReport) []map[string]any
}

func newRuleEnv(t *testing.T) *ruleEnv {
	t.Helper()
	if os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR") == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR not set")
	}
	capabilities.SetLicenseCheck(func() bool { return true })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, "")
	ctx := context.Background()
	if err := gm.ReportCatalog.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: gm}
	an := NewAnalysisService(a)
	if err := an.ensureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	var evs []testEvent
	add := func(n int, user, verb, sql, db string, ago time.Duration, ok string) {
		for i := 0; i < n; i++ {
			evs = append(evs, testEvent{user: user, verb: verb, sql: sql + " /*" + string(rune('a'+i)) + "*/", db: db, tsAgo: ago + time.Duration(i)*time.Hour, receivedNow: true, succeeded: ok})
		}
	}
	add(5, "ROOT", "INSERT", "INSERT INTO t VALUES (1)", "hr", 2*day, "TRUE")
	add(3, "BOB", "INSERT", "INSERT INTO u VALUES (1)", "crm", 40*day, "TRUE")
	add(4, "BOB", "UPDATE", "UPDATE t SET a = 1", "crm", 3*day, "TRUE")
	add(6, "ROOT", "SELECT", "SELECT * FROM t", "hr", 4*day, "TRUE")
	add(2, "BOB", "SELECT", "SELECT * FROM nope", "crm", 5*day, "FALSE")
	add(7, "ROOT", "DELETE", "DELETE FROM t WHERE a = 1", "hr", 6*day, "TRUE")
	add(2, "BOB", "DELETE", "DELETE FROM u WHERE a = 1", "crm", 200*day, "TRUE")
	add(3, "BOB", "EXECUTE", "EXECUTE sp_x", "crm", 7*day, "TRUE")
	insertEvents(t, conn, evs)
	if err := an.ensureBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	w := &weakLLM{first: map[string]string{}, second: map[string]string{}, calls: map[string]int{}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", w.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	env := &ruleEnv{s: NewAssistantService(a), llm: w, ctx: ctx}
	env.rows = func(rep *AskReport) []map[string]any {
		params := map[string]any{}
		for _, p := range rep.Params {
			params[p.Key] = p.Value
		}
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": rep.Name, "fetch_size": 5000,
			"from_date": rep.From.UTC().Format(time.RFC3339), "to_date": rep.To.UTC().Format(time.RFC3339), "parameters": params})
		rw := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(rw, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var out struct {
			Data []map[string]any `json:"data"`
		}
		if rw.Code != 200 || json.Unmarshal(rw.Body.Bytes(), &out) != nil {
			t.Fatalf("report %q: %d %s", rep.Name, rw.Code, rw.Body)
		}
		return out.Data
	}
	return env
}

// askRuleRequested asks the way the "rule-based result now" click does: the job's control is flagged before the model is called, so no model call is made.
func (e *ruleEnv) askRuleRequested(t *testing.T, q string, limit int) askResult {
	t.Helper()
	jc := newJobCtl()
	jc.ruleNow()
	res, err := e.s.ask(withJobCtl(e.ctx, jc), q, map[string]bool{}, limit)
	if err != nil {
		t.Fatalf("%q: %v", q, err)
	}
	return res
}

// The golden count questions (TR + EN) through the rule-based button path: count intent, the fast path (no oldest-event read), the number of the
// report, the filters stated, the model never called. Old code: intent list, the oldest event read, a list answer.
func TestRuleBasedButtonAnswersTheGoldenCountQuestionsLikeTheReport(t *testing.T) {
	env := newRuleEnv(t)
	n := 0
	for _, it := range loadGolden(t) {
		if it.Expect.Intent != "count" {
			continue
		}
		n++
		res := env.askRuleRequested(t, it.Question, 2) // limit 2: the event list is shorter than the total, so a list answer would read the oldest event
		if !res.RuleBased || !res.RuleRequested || res.Intent != "count" || res.PlanCheck == nil || res.PlanCheck.Path != "rule" {
			t.Errorf("%q: rule_based=%v requested=%v intent=%q plan_check=%+v", it.Question, res.RuleBased, res.RuleRequested, res.Intent, res.PlanCheck)
		}
		if res.Total > 2 && res.First != nil {
			t.Errorf("%q: the oldest event was read for a count question (the list path)", it.Question)
		}
		if res.Report == nil {
			t.Errorf("%q: no report offered", it.Question)
			continue
		}
		if got := uint64(len(env.rows(res.Report))); got != res.Total {
			t.Errorf("%q: answer %d, report %d", it.Question, res.Total, got)
		}
		if !strings.HasPrefix(res.Answer.TR, "Toplam ") || !strings.Contains(res.Answer.TR, "Uygulanan süzgeçler") || !strings.Contains(res.Answer.EN, "Filters applied") {
			t.Errorf("%q: answer text %+v", it.Question, res.Answer)
		}
	}
	if n < 8 {
		t.Fatalf("%d count questions", n)
	}
	if len(env.llm.calls) != 0 {
		t.Fatalf("the model was called: %v", env.llm.calls)
	}
	// seeded numbers, so "equal to the report" is also "equal to the truth"
	for q, want := range map[string]uint64{
		"son 1 yılda kaç INSERT yapılmış?":             8,
		"son 1 yılda kaç DELETE yapılmış?":             9,
		"How many UPDATE statements in the last year?": 4,
		"son 1 yılda kaç EXECUTE yapılmış?":            3,
		"son 1 yılda kaç SELECT yapılmış?":             8,
	} {
		if res := env.askRuleRequested(t, q, 2); res.Total != want {
			t.Errorf("%q: total %d, want %d", q, res.Total, want)
		}
	}
}

// A question whose shape cannot be read keeps today's list behaviour (and reads the oldest event).
func TestRuleBasedButtonKeepsAListForAQuestionWithoutAShape(t *testing.T) {
	env := newRuleEnv(t)
	res := env.askRuleRequested(t, "ROOT kullanıcısı son 1 yılda DELETE yapmış", 2)
	if res.Intent != "list" || res.Total != 7 || res.First == nil {
		t.Fatalf("intent %q total %d first %v", res.Intent, res.Total, res.First)
	}
}
