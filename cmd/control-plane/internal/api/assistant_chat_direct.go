// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Ask AI on the built-in local model: the direct question path (2.0.141).
//
// A 4-9 B model on a CPU cannot drive the chat's tool loop (lab, 9 B Q4: it filled every property of the chosen tool with example values and alternated two tools for 30 minutes without an answer),
// but the product's older local path answers the same questions in about two minutes: POST /api/v1/analysis/ask turns the question into a query plan (one small model call, tuned for small
// models), builds the query and the answer sentence from templates (the model writes no answer text) and prepares the matching report. So on the local engine a chat turn does not start with a
// model round that chooses a tool: it calls that pipeline directly with the user's question and shows its result as the answer (same footer, audit record, session save, report link). Only a
// question the pipeline cannot take (errAskNoFilter: nothing in it to filter on) gets a short plain answer without tools (assistant_chat_plain.go); the tool loop with its guards
// (assistant_chat_guards.go) stays for the Investigate chat.
//
// A follow-up ("and yesterday?") reaches the pipeline as the NEW message, with the previous question and the plan it ran with in the context (assistant_plan_followup.go): the plan call gets them in
// a fixed block and writes the whole question it understood. The previous plan is kept with the session (the saved answer carries it, chatAnswer.DirectPlan). A question the pipeline cannot take
// (errAskNoFilter) is answered by a short plain request without tools (assistant_chat_plain.go); the Investigate chat has the subject as evidence, which the pipeline cannot take: it keeps the loop.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/llm"
)

const (
	// chatDirectReaskTokens: room for the pipeline's one corrective re-ask (the first plan and the named omission are added to its prompt).
	chatDirectReaskTokens = 300
	// chatDirectEventsShown: sample events written into the answer text (the report link opens all of them).
	chatDirectEventsShown = 5
	chatDirectGroupsShown = 10
	chatDirectAskLimit    = 20 // sample events the pipeline reads for the answer
)

// directAskFn is the question pipeline as the chat calls it for the signed-in user.
type directAskFn func(ctx context.Context, question string) (askResult, error)

// chatDirectAskHook replaces the pipeline in tests.
var chatDirectAskHook directAskFn

// errDirectUnavailable: the signed-in user may not call the question pipeline (role or capability): the loop (whose catalog has no such tool for this role) answers instead.
var errDirectUnavailable = errors.New("the question pipeline is not available to this user")

// chatDirectAsk is the question pipeline for user u: the same gates as POST /api/v1/analysis/ask (role decision, the reports capability, the per-person and general question limit) and the same
// call. A user who may not call it gets errDirectUnavailable (the turn then runs the loop).
func (a *Assurance) chatDirectAsk(u *auth.User, reg *capabilities.Registry) directAskFn {
	return func(ctx context.Context, question string) (askResult, error) {
		if chatDirectAskHook != nil {
			return chatDirectAskHook(ctx, question)
		}
		s := a.Assistant
		if s == nil || s.a == nil || (reg != nil && !reg.IsEnabled(capabilities.CapReports)) {
			return askResult{}, errDirectUnavailable
		}
		sod := auth.SoDPolicy{}
		if a.Identity != nil && a.Identity.store != nil {
			sod = a.Identity.store.SoD()
		}
		if d := auth.Decide(u.Role, u.Permissions, "POST", "/api/v1/analysis/ask", sod); !d.Allowed {
			return askResult{}, errDirectUnavailable
		}
		release, busy := s.acquireAskCtx(ctx, u.Username)
		if busy != nil {
			return askResult{}, errL(busy.TR, busy.EN)
		}
		defer release()
		return s.ask(ctx, question, map[string]bool{}, chatDirectAskLimit)
	}
}

// directQuestion is the text the pipeline gets for this turn: the new user message (the last user message of history), at most 500 characters (the pipeline's limit). Whether it is a follow-up
// is not decided here by its length: the plan call decides with the previous question in front of it (directFollowUp, assistant_plan_followup.go).
func directQuestion(history []chatMessage) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			if q := strings.TrimSpace(history[i].Content); q != "" {
				return directClip(q, 500)
			}
		}
	}
	return ""
}

// directFollowUp is the conversation context of the new question: the last DATA question of the conversation and the plan the pipeline ran with for it (the saved answer carries it: stored are the
// session's messages as the handler read them; empty without a session). Turns that were not answered by the pipeline in between (a definition or how-to answered plain, an action hint, an error)
// do NOT clear it (lab build 19: "How many DROP statements this week?" -> "What is a failed login?" -> "and last week?" was answered as a stand-alone question). Without a stored plan (no session, or
// no data turn yet) the previous user question is the context, as before. nil when the new question is the first of the conversation.
func directFollowUp(history []chatMessage, stored []assistantStoredMessage) *askFollowUp {
	var users []string
	for _, m := range history {
		if m.Role == "user" && strings.TrimSpace(m.Content) != "" {
			users = append(users, strings.TrimSpace(m.Content))
		}
	}
	if len(users) < 2 {
		return nil
	}
	fu := &askFollowUp{Question: directClip(users[len(users)-2], 500)}
	// The plan of the last turn the pipeline answered, with the question it belongs to.
	var lastQ, dataQ string
	var dataPlan *assistantPlan
	for _, m := range stored {
		c := strings.TrimSpace(m.Content)
		switch m.Role {
		case "user":
			lastQ = c
		case "assistant":
			if c == "" {
				continue // an error turn: sessionHistory drops it too
			}
			var meta struct {
				Answer *struct {
					Plan *assistantPlan `json:"direct_plan"`
				} `json:"answer"`
			}
			if json.Unmarshal(m.Meta, &meta) == nil && meta.Answer != nil && meta.Answer.Plan != nil {
				dataQ, dataPlan = lastQ, meta.Answer.Plan // a turn without a plan (plain, hint) leaves the last one in place
			}
		}
	}
	if dataPlan == nil {
		return fu
	}
	// The question of that data turn must be one of the earlier user messages of this conversation (the history the client sent), not the new one.
	for i := len(users) - 2; i >= 0; i-- {
		if directClip(dataQ, 200) == directClip(users[i], 200) {
			fu.Question, fu.Plan = directClip(users[i], 500), dataPlan
			break
		}
	}
	return fu
}

func directClip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n]))
}

// directResultMap is the pipeline's result as the map the chat's report link and step preview read (the same shape the ask_activity tool returns).
func directResultMap(res askResult) map[string]any {
	b, _ := json.Marshal(res)
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"llm_plan", "ignored", "took_ms", "llm_ms"} {
		delete(m, k)
	}
	return m
}

// runDirect answers the turn through the question pipeline. handled=false (and no events) means the pipeline cannot take this question: the caller runs the loop. An error is the pipeline's own
// (shown to the user as it is, like any chat error).
func (ag *chatAgent) runDirect(ctx context.Context, history []chatMessage, fu *askFollowUp, ask directAskFn) (ans chatAnswer, handled bool, err error) {
	started := time.Now()
	question := directQuestion(history)
	if question == "" {
		return ans, false, nil
	}
	ans = chatAnswer{LLM: llmUse{Source: "local", Model: ag.model}, Reports: []chatReportLink{}}
	tally := &askTally{}
	phase := func(p string, step int) {
		ag.emit(chatEvent{Type: "status", Data: map[string]any{"phase": p, "step": step}})
	}
	ctx = context.WithValue(ctx, askTallyKey{}, tally)
	ctx = context.WithValue(ctx, askPhaseKey{}, func(p string) { phase(p, 2) })
	ctx = withAskFollowUp(ctx, fu)
	ag.followPrev = ""
	if fu != nil {
		ag.followPrev = fu.Question
	}

	phase("understanding", 1)
	callStarted := time.Now()
	res, err := ask(ctx, question)
	ms := time.Since(callStarted).Milliseconds()
	ans.Usage.Steps, ans.Usage.InputTokens, ans.Usage.OutputTokens = max(tally.Rounds, 1), tally.In, tally.Out
	if errors.Is(err, errFollowUpUnclear) && fu != nil && fu.Plan != nil {
		// A follow-up that changes nothing the parser can read: a fixed answer, no model, the earlier plan stays the plan of the conversation.
		p := cloneAssistantPlan(*fu.Plan)
		ans.DirectPlan = &p
		ans.Text = followUpUnclearText(ag.lang, fu.Question)
		ans.Usage.MS = time.Since(started).Milliseconds()
		ag.directPath = "direct_followup_unclear"
		return ans, true, nil
	}
	if errors.Is(err, errAskNoFilter) || errors.Is(err, errDirectUnavailable) {
		return ans, false, nil // not a question the pipeline takes: the loop
	}
	args := map[string]any{"question": question}
	argNames := []string{"question"}
	id := "C1"
	ag.emit(chatEvent{Type: "tool_start", Data: map[string]any{"id": id, "tool": "ask_activity", "args": chatArgsPreview(args)}})
	if ag.onTool != nil {
		ag.onTool("ask_activity", argNames, ms, err)
	}
	if err != nil {
		ag.emit(chatEvent{Type: "tool_end", Data: map[string]any{"id": id, "tool": "ask_activity", "ok": false, "ms": ms, "error": trunc(locOfErr(err).EN, 300)}})
		return ans, true, err
	}
	out := directResultMap(res)
	link := ag.reportFrom("ask_activity", args, out)
	endData := map[string]any{"id": id, "tool": "ask_activity", "ok": true, "ms": ms}
	if link != nil {
		endData["report"] = link
	}
	if p := chatResultPreview("ask_activity", out); p != nil {
		endData["preview"] = p
	}
	ag.emit(chatEvent{Type: "tool_end", Data: endData})
	if ag.record != nil {
		ag.record("tool", "ask_activity", args, trunc(string(chatJSON(out)), 2000), 0, ms)
	}
	phase("writing", 3)
	ans.Text = ag.directAnswerText(res)
	if res.LLMPlan != nil { // the next turn's follow-up block carries it
		p := cloneAssistantPlan(*res.LLMPlan)
		ans.DirectPlan = &p
	}
	ans.Reports = ag.pickReports(nil)
	ans.Usage.ToolCalls = 1
	ans.Usage.MS = time.Since(started).Milliseconds()
	return ans, true, nil
}

// directAnswerText writes the chat answer from the pipeline's result: its own answer sentence (written with templates in both languages), the top groups of a "most ..." answer or the first events
// of a list answer, the notes the pipeline attached, and, when nothing was found in the default year but older data exists, how to ask for it. No model writes any of it.
func (ag *chatAgent) directAnswerText(res askResult) string {
	en := ag.lang == "en"
	pick := func(l Loc) string {
		if en && l.EN != "" {
			return l.EN
		}
		return l.TR
	}
	var b strings.Builder
	if note := followUpNote(res.FollowUp, ag.followPrev, en); note != "" { // a follow-up: say what was kept from the earlier question and what changed
		b.WriteString("*" + note + "*\n\n")
	}
	b.WriteString(pick(res.Answer))
	refused := res.PlanCheck != nil && res.PlanCheck.Path == "rejected"
	if !refused {
		switch {
		case len(res.ByGroup) > 0:
			b.WriteString("\n\n| " + pick(L("Değer", "Value")) + " | " + pick(L("Olay", "Events")) + " |\n|---|---:|")
			for i, g := range res.ByGroup {
				if i >= chatDirectGroupsShown {
					break
				}
				fmt.Fprintf(&b, "\n| %s | %d |", mdCell(g.Key), g.Count)
			}
		case res.First != nil:
			b.WriteString("\n\n" + ag.directEventLine(*res.First, pick(L("İlk", "First"))))
		case len(res.Events) > 0 && res.Total > 0 && res.Intent != "count":
			b.WriteString("\n")
			for i, e := range res.Events {
				if i >= chatDirectEventsShown {
					break
				}
				b.WriteString("\n" + ag.directEventLine(e, ""))
			}
			if res.Total > chatDirectEventsShown {
				b.WriteString("\n\n" + pick(L("Hepsi için aşağıdaki raporu açın.", "Open the report below for all of them.")))
			}
		}
	}
	if res.Warning != nil {
		b.WriteString("\n\n" + pick(*res.Warning))
	}
	notes := 0
	for _, n := range append(append([]askNote{}, res.Unsupported...), res.Hints...) {
		if notes >= 3 {
			break
		}
		if t := pick(n.Text); t != "" {
			b.WriteString("\n\n" + t)
			notes++
		}
	}
	if res.OlderAvailable && res.OlderFrom != nil && res.OlderTo != nil {
		from, to := res.OlderFrom.Format("2006-01-02"), res.OlderTo.Format("2006-01-02")
		b.WriteString("\n\n" + pick(L(
			fmt.Sprintf("Daha eskisine bakmak için soruyu dönemle birlikte yeniden sorun (örn. “… %s – %s arasında”).", from, to),
			fmt.Sprintf("To look further back, ask the question again with the period (for example “… between %s and %s”).", from, to))))
	}
	return b.String()
}

// directEventLine is one sample event as a Markdown bullet: time, user, operation, server and the start of the SQL text (the report has the whole text).
func (ag *chatAgent) directEventLine(e AskEvent, label string) string {
	loc := ag.loc
	if loc == nil {
		loc = time.UTC
	}
	parts := []string{e.Time.In(loc).Format("2006-01-02 15:04:05 MST")}
	for _, v := range []string{e.User, e.Verb, e.Asset} {
		if strings.TrimSpace(v) != "" {
			parts = append(parts, v)
		}
	}
	line := "- "
	if label != "" {
		line += label + ": "
	}
	line += mdCell(strings.Join(parts, " · "))
	if sql := strings.TrimSpace(e.SQL); sql != "" {
		line += " — `" + strings.ReplaceAll(strings.Join(strings.Fields(trunc(sql, 160)), " "), "`", "'") + "`"
	}
	return line
}

// mdCell makes a value safe inside a Markdown table cell or line (a pipe or a newline would break the row).
func mdCell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", "\\|")
}

// ---- context: what the direct path really sends ----

// directPlanRequest is the one model request the pipeline sends for a question (the plan call): instructions, the example pairs and the question. It is the same for a first question and a
// follow-up (the model plans the new message alone; assistant_followup_merge.go).
func (a *Assurance) directPlanRequest(ctx context.Context, question string) llm.Request {
	loc := time.UTC
	if a.Assistant != nil {
		loc = a.Assistant.displayLoc(ctx)
	}
	return planRequest(question, time.Now().In(loc))
}

// chatLocalDirectMinimum is what the gate decides for a question on the direct path: the plan request (counted by the model server's tokenizer when it answers), the plan's answer budget and
// room for the pipeline's one corrective re-ask. It is the same function the gate uses (localNeedFrom); the status announces it. The tool catalog is not in this prompt.
func (a *Assurance) chatLocalDirectMinimum(ctx context.Context, question string) (need int, measured bool) {
	req := a.directPlanRequest(ctx, question)
	n, ok := chatRequestTokens(req), false
	if a.Assistant != nil {
		n, ok = a.Assistant.promptTokens(ctx, req.System, req)
	}
	return localNeedFrom(n, req.MaxTokens, 0) + chatDirectReaskTokens, ok
}

// useDirectContext makes the plain (not Investigate) figures of a local status the direct path's: the Ask AI page announces what its questions need. The Investigate figures stay the loop's, and so
// do the figures the agent and flow pickers read (they run the tool loop).
func (a *Assurance) useDirectContext(ctx context.Context, av *chatAvailability) {
	need, measured := a.chatLocalDirectMinimum(ctx, strings.Repeat("x", chatMinQuestionChars))
	have := av.ContextTokens
	ok := have <= 0 || have >= need
	av.ContextNeeded, av.ContextOK, av.ContextMessage = need, &ok, nil
	if !ok {
		m := localContextMsg(have, need, measured)
		av.ContextMessage = &m
	}
	_, measuredInv := a.chatLocalMinimum(ctx, true)
	av.ContextMeasured = measured && measuredInv
}

// directGate refuses a question whose plan request cannot fit the server's context (nil = fits or unknown). The loop has its own gate when a turn falls back to it.
func (a *Assurance) directGate(ctx context.Context, have int, question string) *errLocalContext {
	if have <= 0 {
		return nil
	}
	req := a.directPlanRequest(ctx, question)
	n, measured := chatRequestTokens(req), false
	if a.Assistant != nil {
		n, measured = a.Assistant.promptTokens(ctx, req.System, req)
	}
	return localContextCheckN(have, n+chatDirectReaskTokens, measured, req.MaxTokens, 0)
}
