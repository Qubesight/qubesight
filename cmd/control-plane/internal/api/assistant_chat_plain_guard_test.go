// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// streamLLM is a provider whose Chat is a closure (it can stream through req.OnText, block until the context ends, or answer at once).
type streamLLM struct {
	do   func(ctx context.Context, req llm.Request) (llm.Response, error)
	reqs []llm.Request
}

func (s *streamLLM) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	s.reqs = append(s.reqs, r)
	return s.do(ctx, r)
}
func (s *streamLLM) Models(context.Context) ([]string, error) { return nil, llm.ErrListUnsupported }

func plainAgent(lang string, prov llm.Provider) *chatAgent {
	var events []chatEvent
	ag := testAgent(prov, nil, &events)
	ag.lang, ag.local = lang, true
	return ag
}

var lab16History = []chatMessage{
	{Role: "user", Content: "How many queries yesterday?"},
	{Role: "assistant", Content: "44,644 events.\n\nFilters applied — range: 16 Dec 2026."},
	{Role: "user", Content: "and the day before?"},
}

// 1c: the plain request never sees a computed data answer, and its system text forbids stating facts about the data.
func TestPlainRequestHidesEarlierDataAnswersAndForbidsInventedFacts(t *testing.T) {
	req := chatPlainRequest("en", lab16History)
	for _, m := range req.Messages {
		if strings.Contains(m.Content, "44,644") || strings.Contains(m.Content, "Filters applied") {
			t.Fatalf("the plain request carries a data answer: %+v", req.Messages)
		}
	}
	if len(req.Messages) != 3 || req.Messages[1].Role != "assistant" || req.Messages[1].Content != chatPlainDataPlaceholder || req.Messages[2].Content != "and the day before?" {
		t.Fatalf("messages: %+v", req.Messages)
	}
	if !strings.Contains(req.System, `Never state counts, user names, dates or lines such as "Filters applied"`) || !strings.Contains(req.System, "needs a data question") {
		t.Fatalf("system text lacks the hard line: %s", req.System)
	}
	if req.RepeatPenalty != chatPlainRepeatPenalty || req.MaxTokens != 300 || req.OnText != nil {
		t.Fatalf("sampling: %+v", req)
	}
	// A Turkish answer with the pipeline's TR marker is hidden too; a plain explanation without a number is kept.
	tr := chatPlainRequest("tr", []chatMessage{{Role: "user", Content: "bir soru"}, {Role: "assistant", Content: "Sonuç var. Uygulanan süzgeçler — aralık: dün."}, {Role: "user", Content: "peki?"}})
	if tr.Messages[1].Content != chatPlainDataPlaceholder {
		t.Fatalf("TR marker history: %+v", tr.Messages)
	}
	prose := chatPlainRequest("tr", []chatMessage{{Role: "user", Content: "Ayrıcalıklı kullanıcı nedir?"}, {Role: "assistant", Content: "Ayrıcalıklı kullanıcı ek yetkisi olan kullanıcıdır."}, {Role: "user", Content: "ya SYSDBA?"}})
	if prose.Messages[1].Content != "Ayrıcalıklı kullanıcı ek yetkisi olan kullanıcıdır." {
		t.Fatalf("a plain explanation without a number stays: %+v", prose.Messages)
	}
}

// 1d: a model text that carries the pipeline's own markers is discarded for the fixed text. The markers come from the template constants.
func TestPlainAnswerImitatingThePipelineIsDiscarded(t *testing.T) {
	for _, c := range []struct{ lang, text, want string }{
		{"en", "43,945 events. Most: QS141T (29,682). Filters applied — range: 15 Dec 2026.", plainNeedsDataQuestion("en")},
		{"tr", "43.945 olay. En çok: QS141T (29.682). " + askFiltersAppliedTR + " — aralık: 15 Ara.", plainNeedsDataQuestion("tr")},
		{"en", followUpOpenEN + "How many queries yesterday?” 41,682 events.", plainNeedsDataQuestion("en")},
		{"tr", "“Dün kaç sorgu?" + followUpCloseTR + "; 41.682 olay.", plainNeedsDataQuestion("tr")},
	} {
		prov := &streamLLM{do: func(context.Context, llm.Request) (llm.Response, error) {
			return llm.Response{Text: c.text, InputTokens: 5, OutputTokens: 5}, nil
		}}
		ag := plainAgent(c.lang, prov)
		ans, err := ag.runPlain(context.Background(), prov, lab16History, chatAnswer{})
		if err != nil || ans.Text != c.want || strings.Contains(ans.Text, "41,682") || strings.Contains(ans.Text, "43") || ag.plainOutcome != "pipeline_marker" {
			t.Fatalf("%s %q: text=%q err=%v outcome=%s", c.lang, c.text, ans.Text, err, ag.plainOutcome)
		}
	}
	if !strings.Contains(askFiltersAppliedEN, "Filters applied") || !strings.Contains(strings.Join(pipelineMarkers(), "|"), askFiltersAppliedTR) {
		t.Fatal("the markers are the template constants")
	}
	// An ordinary answer passes untouched.
	prov := &streamLLM{do: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{Text: "A privileged user has more rights than an ordinary account."}, nil
	}}
	ag := plainAgent("en", prov)
	if ans, err := ag.runPlain(context.Background(), prov, []chatMessage{{Role: "user", Content: "What is a privileged user?"}}, chatAnswer{}); err != nil || ans.Text != "A privileged user has more rights than an ordinary account." || ag.plainOutcome != "" {
		t.Fatalf("plain answer: %q %v %q", ans.Text, err, ag.plainOutcome)
	}
}

func TestCutRepetitionTable(t *testing.T) {
	list := "A privileged user can do more.\n- Grant roles to other users.\n- Grant roles to other users.\n- Grant roles to other users.\n- Grant roles to other users."
	cut, rep := cutRepetition(list)
	if !rep || cut != "A privileged user can do more.\n- Grant roles to other users." {
		t.Fatalf("list: %v %q", rep, cut)
	}
	cut, rep = cutRepetition("It is an account. It can change settings for other users. It can change settings for other users. It can change settings for other users. End.")
	if !rep || cut != "It is an account. It can change settings for other users." {
		t.Fatalf("sentences: %v %q", rep, cut)
	}
	// Numbered copies are the same line; case does not matter.
	if cut, rep = cutRepetition("1. Manage users on the server\n2. manage users on the server\n3. Manage users on the server"); !rep || cut != "1. Manage users on the server" {
		t.Fatalf("numbered: %v %q", rep, cut)
	}
	// Not repeated: twice is fine, short fragments are ignored, different lines pass.
	for _, ok := range []string{"Yes. Yes. Yes. Yes.", "It can grant roles. It can grant roles.", "One thing here.\nAnother thing there.\nA third thing over there.", ""} {
		if cut, rep = cutRepetition(ok); rep || cut != ok {
			t.Fatalf("%q must stay: %v %q", ok, rep, cut)
		}
	}
}

// 3: a stream that starts repeating is stopped on the first repeat; the answer is the text before the second copy.
func TestPlainStreamIsCutAtADegenerateRepeat(t *testing.T) {
	pieces := 0
	prov := &streamLLM{do: func(ctx context.Context, req llm.Request) (llm.Response, error) {
		var all strings.Builder
		for _, p := range []string{"A privileged user has extra rights.\n", "- Grant roles to others.\n", "- Grant roles to others.\n", "- Grant roles to others.\n", "- Grant roles to others.\n", "- Grant roles to others.\n"} {
			pieces++
			all.WriteString(p)
			if !req.OnText(p) {
				break
			}
		}
		return llm.Response{Text: all.String()}, nil
	}}
	ag := plainAgent("en", prov)
	ans, err := ag.runPlain(context.Background(), prov, []chatMessage{{Role: "user", Content: "Explain what a privileged user is"}}, chatAnswer{})
	if err != nil || ans.Text != "A privileged user has extra rights.\n- Grant roles to others." || pieces != 4 || ag.plainOutcome != "repetition" {
		t.Fatalf("text=%q err=%v pieces=%d outcome=%s", ans.Text, err, pieces, ag.plainOutcome)
	}
}

// 3: the wall-clock budget. What was written is shown with the TR/EN line; nothing written = the fixed line alone; never an error. A cancelled turn is still an error.
func TestPlainBudgetShowsWhatWasWrittenOrTheFixedLine(t *testing.T) {
	old := chatPlainBudget
	chatPlainBudget = 60 * time.Millisecond
	defer func() { chatPlainBudget = old }()
	slowWith := func(text string) *streamLLM {
		return &streamLLM{do: func(ctx context.Context, req llm.Request) (llm.Response, error) {
			if text != "" {
				req.OnText(text)
			}
			<-ctx.Done()
			return llm.Response{}, ctx.Err()
		}}
	}
	q := []chatMessage{{Role: "user", Content: "Explain what a privileged user is"}}
	prov := slowWith("A privileged user has extra rights on the server.")
	ag := plainAgent("en", prov)
	ans, err := ag.runPlain(context.Background(), prov, q, chatAnswer{})
	if err != nil || !strings.HasPrefix(ans.Text, "A privileged user has extra rights on the server.") || !strings.Contains(ans.Text, "The local model is too slow on this server to finish this answer.") || ag.plainOutcome != "budget" {
		t.Fatalf("partial: %q %v %s", ans.Text, err, ag.plainOutcome)
	}
	prov = slowWith("")
	ag = plainAgent("tr", prov)
	ans, err = ag.runPlain(context.Background(), prov, q, chatAnswer{})
	if err != nil || ans.Text != "Yerel model bu sunucuda bu cevabı bitirmek için çok yavaş." {
		t.Fatalf("nothing written: %q %v", ans.Text, err)
	}
	// The turn itself cancelled (the user left): the error, not a budget text.
	prov = slowWith("some text")
	ag = plainAgent("en", prov)
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = ag.runPlain(cctx, prov, q, chatAnswer{}); err == nil {
		t.Fatal("a cancelled turn must stay an error")
	}
	// A budget text that repeats is cut before the budget line, and a budget text that imitates the pipeline is replaced.
	prov = slowWith("It is a user. It is a user with rights. It is a user with rights. It is a user with rights.")
	ag = plainAgent("en", prov)
	if ans, _ = ag.runPlain(context.Background(), prov, q, chatAnswer{}); strings.Count(ans.Text, "It is a user with rights.") != 1 {
		t.Fatalf("repeat in a cut answer: %q", ans.Text)
	}
}

// The budget is 180 s and the request carries the local sampling parameters; no other request is changed.
func TestPlainBudgetConstantAndOtherRequestsUnchanged(t *testing.T) {
	if chatPlainBudget != 180*time.Second {
		t.Fatalf("budget %v", chatPlainBudget)
	}
	if r := planRequest("How many events?", time.Now()); r.RepeatPenalty != 0 || r.OnText != nil {
		t.Fatalf("the plan request must not carry the plain request's parameters: %+v", r)
	}
}

// Lab build 19: "summarise the numbers above" produced "[answer: 0] - no count was provided yet". The bracketed marker of the answer slot (and the echoed history placeholder) is removed from the
// edges of a plain answer; brackets that are part of the text stay.
func TestStripPlainMetaRemovesOnlyTheAnswerSlotMarkers(t *testing.T) {
	for in, want := range map[string]string{
		"[answer: 0] — no count was provided yet":                          "no count was provided yet",
		"[Answer: 0] - No count was provided yet.":                         "No count was provided yet.",
		"[cevap: 0] Henüz bir sayı belirtilmedi.":                          "Henüz bir sayı belirtilmedi.",
		"No count was provided yet. [answer: 0]":                           "No count was provided yet.",
		"[answer] [answer: 0]\nHello":                                      "Hello",
		chatPlainDataPlaceholder + " That needs a data question.":          "That needs a data question.",
		"That needs a data question. " + chatPlainDataPlaceholder:          "That needs a data question.",
		"Use the [answer: x] column of the report.":                        "Use the [answer: x] column of the report.",
		"[1] first point, [2] second point":                                "[1] first point, [2] second point",
		"The array [0, 1] is fine.":                                        "The array [0, 1] is fine.",
		"A plain sentence.":                                                "A plain sentence.",
		"Responses [reply: later] arrive when the queue is empty, ok [x].": "Responses [reply: later] arrive when the queue is empty, ok [x].",
	} {
		if got := stripPlainMeta(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestRunPlainShowsTheAnswerWithoutTheBracketedMarker(t *testing.T) {
	prov := &streamLLM{do: func(_ context.Context, r llm.Request) (llm.Response, error) {
		r.OnText("[answer: 0] — no count was provided yet")
		return llm.Response{Text: "[answer: 0] — no count was provided yet", OutputTokens: 9}, nil
	}}
	ag := plainAgent("en", prov)
	ans, err := ag.runPlain(context.Background(), prov, plainQ, chatAnswer{})
	if err != nil || ans.Text != "no count was provided yet" {
		t.Fatalf("%q %v", ans.Text, err)
	}
}
