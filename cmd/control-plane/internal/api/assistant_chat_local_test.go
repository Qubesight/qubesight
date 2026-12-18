// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Ask AI on the built-in local model (2.0.141). No database, no local server: a fake provider stands in for the local queue.

func localChatTools() []chatTool {
	return []chatTool{{Name: "ask_activity", Description: "d1", Schema: json.RawMessage(`{"type":"object"}`), Run: func(_ context.Context, args map[string]any) (any, error) {
		return map[string]any{"total": 42, "sql_text": "SELECT * FROM t WHERE tckn='10000000146' AND mail='ali@example.com'"}, nil
	}}}
}

func localAgentFor(prov llm.Provider, tools []chatTool, now time.Time, events *[]chatEvent) *chatAgent {
	ag := testAgent(&chatCatalogProvider{Provider: prov, catalog: chatToolCatalog(tools)}, tools, events)
	ag.now, ag.local, ag.provName, ag.provKind, ag.model = now, true, chatLocalProviderName, "", testModelName
	ag.policy = dataOpen
	return ag
}

// A local turn is labelled local, names the model from the manifest and sends tool results unmasked (nothing leaves the server); the external turn of the
// same scenario masks them.
func TestLocalChatTurnIsLabelledLocalAndNotMasked(t *testing.T) {
	scenario := func(local bool) (chatAnswer, []llm.Request) {
		prov := &fakeChatLLM{replies: []string{
			step("call_tools", [][2]string{{"ask_activity", `{"question":"ahmet?"}`}}, ""),
			step("answer", nil, "Ahmet 42 sorgu çalıştırdı."),
		}}
		tools := localChatTools()
		var events []chatEvent
		var ag *chatAgent
		if local {
			ag = localAgentFor(prov, tools, time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), &events)
		} else {
			ag = testAgent(&chatCatalogProvider{Provider: prov, catalog: chatToolCatalog(tools)}, tools, &events)
			ag.policy = dataSmart
		}
		ans, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "ahmet ne yaptı?"}})
		if err != nil {
			t.Fatal(err)
		}
		return ans, prov.reqs
	}
	ans, reqs := scenario(true)
	if ans.LLM.Source != "local" || ans.LLM.Model != testModelName || ans.LLM.Provider != "" {
		t.Fatalf("local answer label: %+v", ans.LLM)
	}
	if len(reqs) != 2 || !strings.Contains(reqs[1].Messages[2].Content, "10000000146") || !strings.Contains(reqs[1].Messages[2].Content, "ali@example.com") {
		t.Fatalf("local tool result must reach the model unmasked: %v", reqs[1].Messages)
	}
	ans, reqs = scenario(false)
	if ans.LLM.Source != "external" || strings.Contains(reqs[1].Messages[2].Content, "10000000146") {
		t.Fatalf("external tool result must stay masked (%s): %s", ans.LLM.Source, reqs[1].Messages[2].Content)
	}
}

// The stable part of the local system prompt (instructions + tool catalog) is identical for two turns a minute apart, so llama-server's prompt cache can
// reuse it; the current time and the Investigate evidence come after the catalog. The external request keeps its order (golden test).
func TestLocalSystemPromptPutsVolatilePartsAfterCatalog(t *testing.T) {
	system := func(now time.Time, evidence string) string {
		prov := &fakeChatLLM{replies: []string{step("answer", nil, "tamam")}}
		var events []chatEvent
		ag := localAgentFor(prov, localChatTools(), now, &events)
		ag.evidence = evidence
		if _, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}}); err != nil {
			t.Fatal(err)
		}
		return prov.reqs[0].System
	}
	a := system(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), "")
	b := system(time.Date(2026, 12, 16, 10, 1, 0, 0, time.UTC), "")
	catalog := chatToolCatalog(localChatTools())
	i := strings.Index(a, catalog)
	if i < 0 {
		t.Fatalf("catalog missing from the system prompt")
	}
	stable := a[:i+len(catalog)]
	if !strings.HasPrefix(b, stable) {
		t.Fatalf("the prefix up to the end of the catalog must not change with the time")
	}
	tail := a[i+len(catalog):]
	if !strings.Contains(tail, "Current time: 2026-12-16T10:00:00") || strings.Contains(stable, "2026-12-16") || strings.Contains(a, chatTailMarker) {
		t.Fatalf("time must be after the catalog only (tail=%q)", tail)
	}
	if strings.Contains(stable, "<untrusted") || !strings.Contains(stable, chatTimeInTail) {
		t.Fatalf("stable part must point at the last line for the time")
	}
	// Investigate evidence is volatile too: it follows the catalog, before the time.
	c := system(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), "E1 focal event: LOGIN_FAILED")
	if !strings.HasPrefix(c, stable) || strings.Index(c, "E1 focal event") < i+len(catalog) || strings.LastIndex(c, "Current time:") < strings.Index(c, "E1 focal event") {
		t.Fatalf("evidence must sit between the catalog and the time")
	}
}

func TestLocalContextGateNamesTheNumbers(t *testing.T) {
	tools := localChatTools()
	var events []chatEvent
	ag := localAgentFor(&fakeChatLLM{}, tools, time.Now(), &events)
	sys, tail := ag.buildSystem()
	req := llm.Request{System: sys + chatToolCatalog(tools) + tail, Messages: chatToLLM([]chatMessage{{Role: "user", Content: "soru"}}), MaxTokens: chatAnswerTokens}
	prompt := chatRequestTokens(req)
	needFirst := prompt + chatAnswerTokens + (chatToolResultMax+chatCharsPerToken-1)/chatCharsPerToken

	e := localContextCheck(4096, req, true)
	if e == nil || e.have != 4096 || e.need != needFirst {
		t.Fatalf("4096 must be refused with need=%d: %+v", needFirst, e)
	}
	m := e.Text()
	for _, w := range []string{"4096", fmt.Sprint(needFirst)} {
		if !strings.Contains(m.TR, w) || !strings.Contains(m.EN, w) {
			t.Fatalf("both languages must name %s: %+v", w, m)
		}
	}
	if !strings.Contains(m.EN, "context") || !strings.Contains(m.TR, "bağlam") || !strings.Contains(m.EN, "characters per token") {
		t.Fatalf("wording: %+v", m)
	}
	if localContextCheck(needFirst, req, true) != nil || localContextCheck(32768, req, true) != nil {
		t.Fatalf("a context that holds the request must pass")
	}
	if localContextCheck(needFirst-1, req, true) == nil {
		t.Fatalf("one token short must be refused")
	}
	if localContextCheck(0, req, true) != nil {
		t.Fatalf("an unknown context must not refuse")
	}
	// Without the tool-result reserve (a later call) the same request needs less.
	if e := localContextCheck(needFirst-1, req, false); e != nil {
		t.Fatalf("no reserve needed once tool results are in the prompt: %+v", e)
	}
	// The minimum for one simple question: the numbers the report quotes.
	t.Logf("first-call prompt ≈ %d tokens; minimum context for one question with one tool call ≈ %d", prompt, needFirst)
}

func TestLocalGuardRefusesBeforeSendingAndPassesWhenLarge(t *testing.T) {
	tools := localChatTools()
	run := func(ctxTokens int) (*fakeChatLLM, error) {
		prov := &fakeChatLLM{replies: []string{step("answer", nil, "ok")}}
		var events []chatEvent
		ag := localAgentFor(prov, tools, time.Now(), &events)
		ag.prov = &chatCatalogProvider{Provider: newChatLocalGuard(prov, ctxTokens), catalog: chatToolCatalog(tools)}
		_, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "soru"}})
		return prov, err
	}
	prov, err := run(4096)
	var e *errLocalContext
	if !errors.As(err, &e) || len(prov.reqs) != 0 {
		t.Fatalf("a too-small context must refuse without sending: err=%v sent=%d", err, len(prov.reqs))
	}
	if got := chatErrorLoc(err, "", false); !strings.Contains(got.EN, "4096") || got.TR == got.EN {
		t.Fatalf("error text: %+v", got)
	}
	if prov, err := run(32768); err != nil || len(prov.reqs) != 1 {
		t.Fatalf("a large context must pass: err=%v sent=%d", err, len(prov.reqs))
	}
}

// The first call reserves room for ONE tool result; three big results in one step make the second call too big, and the per-call guard refuses it with the
// real numbers (instead of sending a request the server would reject).
func TestLocalGuardCatchesGrowthAfterToolResults(t *testing.T) {
	tools := []chatTool{{Name: "ask_activity", Description: "d", Schema: json.RawMessage(`{"type":"object"}`), Run: func(context.Context, map[string]any) (any, error) {
		rows := []any{}
		for i := 0; i < 50; i++ { // chatFit trims this to about 8,000 characters (10 rows of 300-character values)
			rows = append(rows, map[string]any{"a": strings.Repeat("x", 100), "b": strings.Repeat("y", 100), "c": strings.Repeat("z", 100), "d": strings.Repeat("w", 100)})
		}
		return map[string]any{"rows": rows}, nil
	}}}
	three := step("call_tools", [][2]string{{"ask_activity", `{"n":1}`}, {"ask_activity", `{"n":2}`}, {"ask_activity", `{"n":3}`}}, "")
	prov := &fakeChatLLM{replies: []string{three, step("answer", nil, "ok")}}
	var events []chatEvent
	ag := localAgentFor(prov, tools, time.Now(), &events)
	sys, tail := ag.buildSystem()
	first := chatRequestTokens(llm.Request{System: sys + chatToolCatalog(tools) + tail, Messages: chatToLLM([]chatMessage{{Role: "user", Content: "soru"}})}) +
		chatAnswerTokens + (chatToolResultMax+chatCharsPerToken-1)/chatCharsPerToken
	ag.prov = &chatCatalogProvider{Provider: newChatLocalGuard(prov, first), catalog: chatToolCatalog(tools)}
	_, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "soru"}})
	var e *errLocalContext
	if !errors.As(err, &e) || e.have != first || e.need <= first || len(prov.reqs) != 1 {
		t.Fatalf("the second call must be refused with real numbers: err=%v sent=%d", err, len(prov.reqs))
	}
}
