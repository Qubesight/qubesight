// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Ask AI on the local model, the direct question path and the loop guards (2.0.141). No database, no model server: the question pipeline and the model are fakes.

func eventTypes(events []chatEvent) string {
	var k []string
	for _, e := range events {
		t := e.Type
		if e.Type == "status" {
			t += ":" + fmt.Sprint(e.Data.(map[string]any)["phase"])
		}
		k = append(k, t)
	}
	return strings.Join(k, ",")
}

func askAnswer(answer Loc, total uint64) askResult {
	return askResult{Query: "q", Answer: answer, Total: total, Intent: "count", PlanCheck: &AskPlanCheck{Path: "model"},
		Report: &AskReport{Name: "Kullanıcı Aktivitesi", NameEN: "User Activity", Params: []GuardiumReportParamItem{{Key: "DB_USER", Value: "ATA"}},
			From: time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}}
}

// The pipeline gets the NEW message as it is, whatever its length; the previous question (and its plan, when that turn was answered by the pipeline) travels as context.
func TestDirectQuestionIsTheNewMessageAndTheFollowUpIsContext(t *testing.T) {
	u := func(s string) chatMessage { return chatMessage{Role: "user", Content: s} }
	a := func(s string) chatMessage { return chatMessage{Role: "assistant", Content: s} }
	if q := directQuestion([]chatMessage{u("How many events in the last hour?")}); q != "How many events in the last hour?" {
		t.Fatalf("a single question goes alone: %q", q)
	}
	hist := []chatMessage{u("How many events in the last hour?"), a("There were 3 events."), u("and yesterday?")}
	if q := directQuestion(hist); q != "and yesterday?" {
		t.Fatalf("a follow-up is the new message only, never \"previous — new\": %q", q)
	}
	long := "Which users ran DROP TABLE on the production servers during the last week of November?"
	if q := directQuestion(append(hist, a("x"), u(long))); q != long {
		t.Fatalf("a long question is the new message too: %q", q)
	}
	if q := directQuestion([]chatMessage{u(strings.Repeat("b", 400)), u(strings.Repeat("a", 600))}); len([]rune(q)) != 500 {
		t.Fatalf("the pipeline takes at most 500 characters, got %d", len([]rune(q)))
	}
	if directQuestion(nil) != "" {
		t.Fatal("no question, no text")
	}

	if fu := directFollowUp(hist[:1], nil); fu != nil {
		t.Fatalf("the first question has no follow-up context: %+v", fu)
	}
	fu := directFollowUp(hist, nil)
	if fu == nil || fu.Question != "How many events in the last hour?" || fu.Plan != nil {
		t.Fatalf("without a session the previous question is the context: %+v", fu)
	}
	// With a session the previous plan comes from the saved answer of that turn.
	plan := assistantPlan{Users: []string{"ata"}, From: "2026-12-16", To: "2026-12-16", Answer: "count"}
	meta, _ := json.Marshal(sessionAssistantMeta{Answer: &chatAnswer{Text: "3 events", DirectPlan: &plan}})
	stored := []assistantStoredMessage{{Role: "user", Content: "How many events in the last hour?"}, {Role: "assistant", Content: "There were 3 events.", Meta: meta}}
	fu = directFollowUp(hist, stored)
	if fu == nil || fu.Plan == nil || fu.Plan.Users[0] != "ata" || fu.Plan.From != "2026-12-16" {
		t.Fatalf("the saved answer's plan is the previous plan: %+v", fu)
	}
	// Lab build 19: a turn answered another way (plain definition, action hint, error) between two data questions does NOT clear the plan: the follow-up builds on the last DATA turn.
	plain, _ := json.Marshal(sessionAssistantMeta{Answer: &chatAnswer{Text: "A privileged user is …"}})
	stored = append(stored, assistantStoredMessage{Role: "user", Content: "What is a privileged user?"}, assistantStoredMessage{Role: "assistant", Content: "A privileged user is …", Meta: plain})
	hist2 := append(hist, a("x"), u("What is a privileged user?"), a("A privileged user is …"), u("and yesterday?"))
	fu = directFollowUp(hist2, stored)
	if fu == nil || fu.Question != "How many events in the last hour?" || fu.Plan == nil || fu.Plan.Users[0] != "ata" {
		t.Fatalf("the plain turn must not clear the last data plan: %+v", fu)
	}
	// An action hint and an error turn in between do not either.
	stored = append(stored, assistantStoredMessage{Role: "user", Content: "How do I create a report?"}, assistantStoredMessage{Role: "assistant", Content: "Creating a report is done …", Meta: plain},
		assistantStoredMessage{Role: "user", Content: "failed logins"}, assistantStoredMessage{Role: "assistant", Content: ""})
	hist3 := append(hist2, a("y"), u("How do I create a report?"), a("Creating a report is done …"), u("failed logins"), a(""), u("and last week?"))
	if fu = directFollowUp(hist3, stored); fu == nil || fu.Plan == nil || fu.Question != "How many events in the last hour?" {
		t.Fatalf("hint and error turns keep the plan: %+v", fu)
	}
	// A newer data turn replaces the older plan.
	plan2 := assistantPlan{Users: []string{"bob"}, From: "2026-12-10", To: "2026-12-10", Answer: "count"}
	meta2, _ := json.Marshal(sessionAssistantMeta{Answer: &chatAnswer{Text: "5 events", DirectPlan: &plan2}})
	stored = append(stored, assistantStoredMessage{Role: "user", Content: "What did bob do on 10 December?"}, assistantStoredMessage{Role: "assistant", Content: "5 events", Meta: meta2})
	hist4 := append(hist3, a("z"), u("What did bob do on 10 December?"), a("5 events"), u("and the day after?"))
	if fu = directFollowUp(hist4, stored); fu == nil || fu.Plan == nil || fu.Plan.Users[0] != "bob" || fu.Question != "What did bob do on 10 December?" {
		t.Fatalf("the newest data turn is the context: %+v", fu)
	}
	// Without any stored plan (no session): the previous question, no plan, as before.
	if fu = directFollowUp(hist2, nil); fu == nil || fu.Question != "What is a privileged user?" || fu.Plan != nil {
		t.Fatalf("no session: %+v", fu)
	}
	// A stored plan whose question is not in this conversation's history is not used.
	if fu = directFollowUp([]chatMessage{u("something else"), a("x"), u("and yesterday?")}, stored); fu == nil || fu.Plan != nil || fu.Question != "something else" {
		t.Fatalf("stale session: %+v", fu)
	}
}

// A data question runs no model round that chooses a tool: the pipeline is called once, its answer is the chat answer, with the report link and the same step events.
func TestRunDirectAnswersWithoutAToolChoiceRound(t *testing.T) {
	prov := &fakeChatLLM{}
	var events []chatEvent
	ag := localAgentFor(prov, localChatTools(), time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), &events)
	ag.compactLocal, ag.lang = true, "en"
	var tools []string
	ag.onTool = func(name string, _ []string, _ int64, err error) {
		if err == nil {
			tools = append(tools, name)
		}
	}
	calls := 0
	ask := func(ctx context.Context, q string) (askResult, error) {
		calls++
		askPhase(ctx, "running_report")
		if t, ok := ctx.Value(askTallyKey{}).(*askTally); ok {
			t.add(2900, 90, 1500)
		}
		if q != "How many events were there in the last hour?" {
			t.Fatalf("the pipeline got %q", q)
		}
		return askAnswer(L("Son 1 saatte 12 olay var.", "There were 12 events in the last hour."), 12), nil
	}
	ans, handled, err := ag.runDirect(context.Background(), []chatMessage{{Role: "user", Content: "How many events were there in the last hour?"}}, nil, ask)
	if err != nil || !handled || calls != 1 || len(prov.reqs) != 0 {
		t.Fatalf("direct turn: handled=%v err=%v pipeline calls=%d model requests=%d", handled, err, calls, len(prov.reqs))
	}
	if !strings.HasPrefix(ans.Text, "There were 12 events in the last hour.") || ans.LLM.Source != "local" {
		t.Fatalf("answer: %+v", ans)
	}
	if len(ans.Reports) != 1 || ans.Reports[0].Ref != "R1" || ans.Reports[0].Name != "Kullanıcı Aktivitesi" || len(ans.Reports[0].Params) != 1 {
		t.Fatalf("the report link of the pipeline's report: %+v", ans.Reports)
	}
	if ans.Usage.ToolCalls != 1 || ans.Usage.Steps != 1 || ans.Usage.InputTokens != 2900 || ans.Usage.OutputTokens != 90 || ans.Usage.MS < 0 {
		t.Fatalf("usage (footer): %+v", ans.Usage)
	}
	if got := eventTypes(events); got != "status:understanding,status:running_report,tool_start,tool_end,status:writing" {
		t.Fatalf("the phases of the direct path: %s", got)
	}
	end := events[3].Data.(map[string]any)
	if end["ok"] != true || end["report"] == nil || end["preview"] == nil || end["tool"] != "ask_activity" {
		t.Fatalf("tool_end: %v", end)
	}
	if len(tools) != 1 || tools[0] != "ask_activity" {
		t.Fatalf("the audit hook (assistant_chat_tool): %v", tools)
	}
	// Turkish answers use the Turkish sentence.
	ag.lang = "tr"
	ans, _, _ = ag.runDirect(context.Background(), []chatMessage{{Role: "user", Content: "How many events were there in the last hour?"}}, nil, ask)
	if !strings.HasPrefix(ans.Text, "Son 1 saatte 12 olay var.") {
		t.Fatalf("TR answer: %q", ans.Text)
	}
}

func TestRunDirectGroupsEventsAndTheOlderOffer(t *testing.T) {
	ag := localAgentFor(&fakeChatLLM{}, localChatTools(), time.Now(), new([]chatEvent))
	ag.lang, ag.loc = "en", time.UTC
	res := askAnswer(L("En çok işlemi ATA yaptı.", "ATA ran the most."), 100)
	res.ByGroup = []askBucket{{Key: "ATA", Count: 70}, {Key: "a|b", Count: 30}}
	txt := ag.directAnswerText(res)
	if !strings.Contains(txt, "| Value | Events |") || !strings.Contains(txt, "| ATA | 70 |") || !strings.Contains(txt, `| a\|b | 30 |`) {
		t.Fatalf("a grouped answer carries its table: %s", txt)
	}
	res = askAnswer(L("3 olay.", "3 events."), 8)
	res.Intent = "list"
	for i := 0; i < 8; i++ {
		res.Events = append(res.Events, AskEvent{Time: time.Date(2026, 12, 16, 10, i, 0, 0, time.UTC), User: "ATA", Verb: "DROP", Asset: "srv1", SQL: "DROP TABLE `t" + fmt.Sprint(i) + "`"})
	}
	txt = ag.directAnswerText(res)
	if n := strings.Count(txt, "\n- "); n != chatDirectEventsShown || !strings.Contains(txt, "ATA · DROP · srv1") || strings.Contains(txt, "`t0`") || !strings.Contains(txt, "Open the report below") {
		t.Fatalf("a list answer shows %d events and points at the report: %s", chatDirectEventsShown, txt)
	}
	// Nothing in the last year, older data exists: the pipeline's sentence plus how to ask for it (the chat has no state to carry a "yes").
	from, to := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2025, 12, 15, 23, 59, 59, 0, time.UTC)
	old := askResult{Answer: L("Son 1 yılda işlem yok. Daha eskisine bakayım mı?", "Nothing in the last year. Shall I look further back?"), OlderAvailable: true, OlderFrom: &from, OlderTo: &to, PlanCheck: &AskPlanCheck{Path: "model"}}
	if txt := ag.directAnswerText(old); !strings.Contains(txt, "Shall I look further back?") || !strings.Contains(txt, "between 2023-01-01 and 2025-12-15") {
		t.Fatalf("older offer: %s", txt)
	}
	// A refused question has no table or events, only the pipeline's own refusal.
	rej := askResult{Answer: L("Güvenilir sorgu kurulamadı.", "No reliable query."), PlanCheck: &AskPlanCheck{Path: "rejected"}, ByGroup: []askBucket{{Key: "x", Count: 1}}}
	if txt := ag.directAnswerText(rej); strings.Contains(txt, "|") {
		t.Fatalf("a refused answer states no counts: %s", txt)
	}
}

// What the pipeline cannot take goes on to the loop, and nothing was shown as a failed step; the pipeline's own errors are shown as errors.
func TestRunDirectSignalsAndErrors(t *testing.T) {
	prov := &fakeChatLLM{}
	var events []chatEvent
	ag := localAgentFor(prov, localChatTools(), time.Now(), &events)
	q := []chatMessage{{Role: "user", Content: "What is SQL injection?"}}
	_, handled, err := ag.runDirect(context.Background(), q, nil, func(context.Context, string) (askResult, error) { return askResult{}, errAskNoFilter })
	if handled || err != nil || strings.Contains(eventTypes(events), "tool_") {
		t.Fatalf("no filter = the loop, no step shown: handled=%v err=%v events=%s", handled, err, eventTypes(events))
	}
	events = nil
	_, handled, err = ag.runDirect(context.Background(), q, nil, func(context.Context, string) (askResult, error) { return askResult{}, errDirectUnavailable })
	if handled || err != nil {
		t.Fatalf("a user who may not call the pipeline gets the loop: handled=%v err=%v", handled, err)
	}
	// Any other error is the pipeline's answer: shown, with the failed step.
	events = nil
	boom := errL("veri sözlüğü okunamadı", "the data dictionary could not be read")
	_, handled, err = ag.runDirect(context.Background(), q, nil, func(context.Context, string) (askResult, error) { return askResult{}, boom })
	if !handled || !errors.Is(err, boom) || !strings.Contains(eventTypes(events), "tool_end") {
		t.Fatalf("a pipeline error is returned and shown: handled=%v err=%v events=%s", handled, err, eventTypes(events))
	}
	if end := events[len(events)-1].Data.(map[string]any); end["ok"] != false {
		t.Fatalf("tool_end: %v", end)
	}
	// A follow-up is one pipeline call with the new message as the question and the earlier plan in the context (no second attempt, no composed text).
	var asked []string
	var gotFU *askFollowUp
	prevPlan := assistantPlan{Users: []string{"ata"}, Answer: "count"}
	hist := []chatMessage{{Role: "user", Content: "How many events in the last hour?"}, {Role: "assistant", Content: "12"}, {Role: "user", Content: "and yesterday?"}}
	events = nil
	ans, handled, _ := ag.runDirect(context.Background(), hist, &askFollowUp{Question: "How many events in the last hour?", Plan: &prevPlan}, func(ctx context.Context, q string) (askResult, error) {
		asked, gotFU = append(asked, q), askFollowUpFrom(ctx)
		res := askAnswer(L("dün 4 olay", "4 events yesterday"), 4)
		plan := assistantPlan{Users: []string{"ata"}, From: "2026-12-15", To: "2026-12-15", Answer: "count"}
		res.LLMPlan = &plan
		res.FollowUp = &AskFollowUpInfo{Kept: []string{"user"}, Changed: []string{"time"}}
		return res, nil
	})
	if !handled || len(asked) != 1 || asked[0] != "and yesterday?" || gotFU == nil || gotFU.Plan.Users[0] != "ata" {
		t.Fatalf("one call with the new message and the earlier plan: handled=%v asked=%q context=%+v", handled, asked, gotFU)
	}
	// The step shows the new message; the answer starts with what was kept and changed (Go text in the chat's language); the saved plan is the merged one.
	for _, e := range events {
		if e.Type == "tool_start" && fmt.Sprint(e.Data.(map[string]any)["args"]) != "map[question:and yesterday?]" {
			t.Fatalf("the step shows the user's own message: %v", e.Data)
		}
	}
	if !strings.HasPrefix(ans.Text, "*Follow-up to “How many events in the last hour?”; kept: user; changed: time.*") && !strings.HasPrefix(ans.Text, "*“How many events in the last hour?” sorusunun devamı; korunan: kullanıcı; değişen: zaman.*") {
		t.Fatalf("the answer names what was kept and changed: %q", ans.Text)
	}
	if ans.DirectPlan == nil || ans.DirectPlan.From != "2026-12-15" || len(ans.Reports) != 1 || ans.Reports[0].Title != "and yesterday?" {
		t.Fatalf("saved plan %+v, report links %+v", ans.DirectPlan, ans.Reports)
	}
	// A question that stands alone has no note.
	if txt := ag.directAnswerText(askAnswer(L("tamam", "ok"), 1)); strings.Contains(txt, "Follow-up") || strings.Contains(txt, "devamı") {
		t.Fatalf("no note for a standalone question: %s", txt)
	}
}

// ---- loop guards ----

func repeatTool(runs *int) []chatTool {
	return []chatTool{{Name: "list_alerts", Run: func(context.Context, map[string]any) (any, error) {
		*runs++
		return map[string]any{"total": 4, "alerts": []any{}}, nil
	}}}
}

// A call identical to an earlier one is not run again; the model is told once and the next round is the answer round.
func TestChatLoopRepeatedCallIsNotRunAgainAndTheModelIsToldOnce(t *testing.T) {
	runs := 0
	call := step("call_tools", [][2]string{{"list_alerts", `{"severity":"high","limit":null}`}}, "")
	sameCall := step("call_tools", [][2]string{{"list_alerts", `{"limit":null,  "severity":"high"}`}}, "") // other key order and spacing: the same call
	prov := &fakeChatLLM{replies: []string{call, sameCall, step("answer", nil, "4 alerts.")}}
	var events []chatEvent
	ag := testAgent(prov, repeatTool(&runs), &events)
	ag.compactLocal = true
	ans, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}})
	if err != nil || ans.Text != "4 alerts." || runs != 1 || ans.Usage.ToolCalls != 1 {
		t.Fatalf("a repeated call must not run again: err=%v text=%q runs=%d usage=%+v", err, ans.Text, runs, ans.Usage)
	}
	if len(prov.reqs) != 3 {
		t.Fatalf("model requests = %d", len(prov.reqs))
	}
	// The result message of the repeat names the earlier result and carries the nudge; this request is the answer round.
	msgs := prov.reqs[2].Messages
	last := msgs[len(msgs)-1].Content
	if msgs[len(msgs)-1].Role != "user" || !strings.Contains(last, "repeated_call") || !strings.Contains(last, `id="C1"`) || !strings.Contains(last, "Do not call tools again") {
		t.Fatalf("the model must be told once, with the earlier result named: %s", last)
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i].Role == msgs[i-1].Role {
			t.Fatalf("roles must alternate: %d", i)
		}
	}
}

// If the model still does not answer in the answer round, the turn ends with an honest answer built from what was gathered (TR and EN), not a loop to the step limit.
func TestChatLoopSecondRepetitionEndsHonestly(t *testing.T) {
	for _, lang := range []string{"en", "tr"} {
		runs := 0
		call := step("call_tools", [][2]string{{"list_alerts", `{}`}}, "")
		prov := &fakeChatLLM{replies: []string{call, call, call, call, call, call}}
		var events []chatEvent
		ag := testAgent(prov, repeatTool(&runs), &events)
		ag.lang = lang
		ans, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}})
		if err != nil || runs != 1 || len(prov.reqs) != 3 {
			t.Fatalf("%s: the turn must end at the answer round (3 requests), not at the step limit: err=%v runs=%d requests=%d", lang, err, runs, len(prov.reqs))
		}
		if lang == "en" && (!strings.Contains(ans.Text, "I could not complete this question (the model kept repeating the same step)") || !strings.Contains(ans.Text, "list_alerts: total 4") || !strings.Contains(ans.Text, "external large model")) {
			t.Fatalf("EN honest answer: %s", ans.Text)
		}
		if lang == "tr" && (!strings.Contains(ans.Text, "Bu soruyu tamamlayamadım (model aynı adımı tekrarlayıp durdu)") || !strings.Contains(ans.Text, "list_alerts: total 4") || !strings.Contains(ans.Text, "harici bir büyük model")) {
			t.Fatalf("TR honest answer: %s", ans.Text)
		}
	}
}

// The local engine's turn is capped at three model rounds, then the same honest ending.
func TestChatLoopLocalThreeRoundCap(t *testing.T) {
	runs := 0
	n := 0
	tools := []chatTool{{Name: "list_alerts", Run: func(context.Context, map[string]any) (any, error) { runs++; return map[string]any{"total": runs}, nil }}}
	next := func() string {
		n++
		return step("call_tools", [][2]string{{"list_alerts", fmt.Sprintf(`{"n":%d}`, n)}}, "")
	}
	prov := &fakeChatLLM{replies: []string{next(), next(), next(), next(), next()}}
	var events []chatEvent
	ag := localAgentFor(prov, tools, time.Now(), &events)
	ag.maxSteps, ag.compactLocal, ag.lang = chatLocalMaxRounds, true, "en"
	ans, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}})
	if err != nil || len(prov.reqs) != chatLocalMaxRounds || runs != 2 {
		t.Fatalf("three model rounds, two of them with tools: err=%v requests=%d tool runs=%d", err, len(prov.reqs), runs)
	}
	if !strings.Contains(ans.Text, "the local model's step limit was reached") || !strings.Contains(ans.Text, "list_alerts: total 1") || !strings.Contains(ans.Text, "list_alerts: total 2") {
		t.Fatalf("honest answer of the round cap: %s", ans.Text)
	}
	// An answer in the last round is a normal answer.
	prov = &fakeChatLLM{replies: []string{next(), next(), step("answer", nil, "Here you go.")}}
	ag = localAgentFor(prov, tools, time.Now(), &events)
	ag.maxSteps, ag.compactLocal = chatLocalMaxRounds, true
	if ans, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}}); err != nil || ans.Text != "Here you go." {
		t.Fatalf("a real answer in round 3: err=%v %q", err, ans.Text)
	}
}

// slowLLM blocks until its context ends.
type slowLLM struct{ calls atomic.Int32 }

func (s *slowLLM) Chat(ctx context.Context, _ llm.Request) (llm.Response, error) {
	s.calls.Add(1)
	<-ctx.Done()
	return llm.Response{}, ctx.Err()
}
func (s *slowLLM) Models(context.Context) ([]string, error) { return nil, nil }

// The wall-clock budget ends a local turn honestly (not with an error), and a user's cancel stays an error.
func TestChatLoopLocalWallClockBudget(t *testing.T) {
	runs := 0
	call := step("call_tools", [][2]string{{"list_alerts", `{"a":1}`}}, "")
	// Round 1 answers at once with a tool call; round 2 never returns: the budget ends the turn.
	two := &budgetLLM{first: call}
	var events []chatEvent
	ag := localAgentFor(two, repeatTool(&runs), time.Now(), &events)
	ag.compactLocal, ag.lang, ag.budget = true, "en", 150*time.Millisecond
	started := time.Now()
	ans, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}})
	if err != nil || time.Since(started) > 5*time.Second || !strings.Contains(ans.Text, "the time limit of a local question was reached") || !strings.Contains(ans.Text, "list_alerts: total 4") {
		t.Fatalf("budget end: err=%v took=%v text=%s", err, time.Since(started), ans.Text)
	}
	// The user cancelling is not the budget: it is an error as before.
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	ag2 := localAgentFor(&slowLLM{}, repeatTool(&runs), time.Now(), &events)
	ag2.compactLocal, ag2.budget = true, time.Minute
	if _, err := ag2.run(ctx, []chatMessage{{Role: "user", Content: "x"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled turn is an error: %v", err)
	}
	// The default budget is ten minutes; a measured speed raises it within the limits.
	if localTurnBudget(0) != 10*time.Minute || localTurnBudget(120) != 10*time.Minute || localTurnBudget(420) != 14*time.Minute || localTurnBudget(5000) != chatLocalTurnBudgetMax {
		t.Fatalf("budget: %v %v %v %v", localTurnBudget(0), localTurnBudget(120), localTurnBudget(420), localTurnBudget(5000))
	}
}

type budgetLLM struct {
	first string
	n     atomic.Int32
}

func (b *budgetLLM) Chat(ctx context.Context, _ llm.Request) (llm.Response, error) {
	if b.n.Add(1) == 1 {
		return llm.Response{Text: b.first, InputTokens: 10, OutputTokens: 5}, nil
	}
	<-ctx.Done()
	return llm.Response{}, ctx.Err()
}
func (b *budgetLLM) Models(context.Context) ([]string, error) { return nil, nil }

// Optional arguments: null means "not given" (the local step schema marks them nullable); a null is never passed to the tool, and values are never inspected.
func TestLocalNullArgumentsAreNotGiven(t *testing.T) {
	var got map[string]any
	tools := []chatTool{{Name: "security_events", Run: func(_ context.Context, a map[string]any) (any, error) {
		got = a
		return map[string]any{"total": 1}, nil
	}}}
	prov := &fakeChatLLM{replies: []string{step("call_tools", [][2]string{{"security_events", `{"key":"failed_logins","ip":null,"user":null,"limit":null,"offset":null,"grouped":null}`}}, ""), step("answer", nil, "ok")}}
	var events []chatEvent
	ag := localAgentFor(prov, tools, time.Now(), &events)
	ag.compactLocal = true
	if _, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["key"] != "failed_logins" {
		t.Fatalf("null arguments must not reach the tool: %v", got)
	}
	// An argument equal to a schema example is an ordinary value: it is passed as written.
	got = nil
	prov = &fakeChatLLM{replies: []string{step("call_tools", [][2]string{{"security_events", `{"key":"failed_logins","ip":"192.0.2.1","limit":1}`}}, ""), step("answer", nil, "ok")}}
	ag = localAgentFor(prov, tools, time.Now(), &events)
	ag.compactLocal = true
	_, _ = ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}})
	if got["ip"] != "192.0.2.1" || got["limit"] != float64(1) {
		t.Fatalf("no heuristics on values: %v", got)
	}
	if chatRepeatKey("t", `{"a":1,"b":null}`, true) != chatRepeatKey("t", `{"a":1}`, true) || chatRepeatKey("t", `{"a":1,"b":null}`, false) == chatRepeatKey("t", `{"a":1}`, false) {
		t.Fatal("on the local engine null counts as absent in the repeat key, elsewhere it does not")
	}
	// The local instructions say so, with the new round count.
	sys, _ := localAgentFor(prov, tools, time.Now(), &events).buildSystem()
	_ = sys
	ag.compactLocal, ag.lang, ag.zone = true, "en", "UTC"
	sys, _ = ag.buildSystem()
	if !strings.Contains(sys, "null unless the question states the value") || !strings.Contains(sys, fmt.Sprintf("At most %d tool rounds", chatLocalMaxRounds-1)) {
		t.Fatalf("local instructions: %s", sys)
	}
}

func TestDigestToolResult(t *testing.T) {
	if d := digestToolResult("ask_activity", `{"answer":{"tr":"3 olay","en":"3 events"},"total":3}`, true); d != "ask_activity: 3 events" {
		t.Fatal(d)
	}
	if d := digestToolResult("run_report", `{"total_count":7,"returned":7}`, true); d != "run_report: returned 7, total_count 7" {
		t.Fatal(d)
	}
	if d := digestToolResult("x", `{"error":"boom secret"}`, false); d != "x: başarısız" || strings.Contains(d, "secret") {
		t.Fatal(d)
	}
	if digestToolResult("x", `not json`, true) != "" {
		t.Fatal("unparseable results have no digest")
	}
	b, _ := json.Marshal(map[string]any{"error": "e"})
	_ = b
}
