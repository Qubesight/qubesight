// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// ---- D5: a chat turn that waits for the local model says so, is not charged for the wait, and does not wait for ever ----

// holdSlot starts a local inference (labelled like an AI job of the given kind) that holds the slot until the returned function is called.
func holdSlot(t *testing.T, s *AssistantService, kind string) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	running := make(chan struct{})
	ctx := withLocalHolder(withJobCtl(context.Background(), newJobCtl()), kind)
	go func() {
		_, _ = s.localInfer(ctx, func(ctx context.Context) (llm.Response, error) {
			close(running)
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return llm.Response{Text: "held"}, nil
		})
	}()
	<-running
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

func fastQueueEvents(t *testing.T) {
	t.Helper()
	old := chatQueueEventEvery
	chatQueueEventEvery = 10 * time.Millisecond
	t.Cleanup(func() { chatQueueEventEvery = old })
}

func TestPausableBudgetDoesNotRunWhileQueuedAndStartsWhenTheQueueIsLeft(t *testing.T) {
	jc := newJobCtl()
	ctx, cancel := withPausableTimeout(withJobCtl(context.Background(), jc), 150*time.Millisecond)
	defer cancel()
	jc.queueEnter()
	time.Sleep(350 * time.Millisecond) // more than twice the budget
	if ctx.Err() != nil {
		t.Fatalf("the budget ran while the call waited: %v", ctx.Err())
	}
	jc.queueLeave()
	select {
	case <-ctx.Done():
		t.Fatal("the budget must start again from where it was, not end at once")
	case <-time.After(60 * time.Millisecond):
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the budget must end after it has run its time")
	}
	if !budgetEnded(ctx) || !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		t.Fatalf("not reported as a budget end: %v / %v", ctx.Err(), context.Cause(ctx))
	}
	if w, _ := jc.queueStats(); w < 300*time.Millisecond {
		t.Fatalf("waited time not recorded: %v", w)
	}
	// Without a jobCtl it is an ordinary timeout; a cancel by the caller is not a budget end.
	c2, cancel2 := withPausableTimeout(context.Background(), 30*time.Millisecond)
	defer cancel2()
	<-c2.Done()
	if !budgetEnded(c2) {
		t.Fatal("plain timeout")
	}
	parent, pcancel := context.WithCancel(context.Background())
	c3, cancel3 := withPausableTimeout(parent, time.Minute)
	defer cancel3()
	pcancel()
	<-c3.Done()
	if budgetEnded(c3) {
		t.Fatal("the user leaving is not a budget end")
	}
}

// What the waiting turn is told: position, what holds the slot, how long it has waited; and that the wait is over.
func TestChatTurnInTheQueueReportsPositionAndWhatItWaitsFor(t *testing.T) {
	fastQueueEvents(t)
	for kind, want := range map[string]string{"investigate": "summary", "alert_explain": "summary", "ask": "question", "chat": "question", "": "request"} {
		f := newFakeLlama(t, 0)
		s := newLocalSvc(f)
		release := holdSlot(t, s, kind)
		jc := newJobCtl()
		jc.queueMax = time.Minute
		var mu sync.Mutex
		var evs []queueInfo
		jc.onQueue = func(q queueInfo) { mu.Lock(); evs = append(evs, q); mu.Unlock() }
		done := make(chan error, 1)
		go func() {
			_, err := s.localInfer(withLocalHolder(withJobCtl(context.Background(), jc), "chat"), func(ctx context.Context) (llm.Response, error) { return llm.Response{Text: "x"}, nil })
			done <- err
		}()
		waitCond(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(evs) >= 3 })
		mu.Lock()
		first := evs[0]
		mu.Unlock()
		if first.Position != 1 || first.WaitingFor != want || first.Max != time.Minute || first.Done {
			t.Fatalf("%q: %+v", kind, first)
		}
		release()
		if err := <-done; err != nil {
			t.Fatalf("%v", err)
		}
		mu.Lock()
		last := evs[len(evs)-1]
		mu.Unlock()
		if !last.Done {
			t.Fatalf("the last event must say the wait is over: %+v", last)
		}
		if w, tf := jc.queueStats(); w <= 0 || tf != "" {
			t.Fatalf("stats: %v %q", w, tf)
		}
	}
}

// A wait behind the model warm-up says warm-up.
func TestChatTurnBehindTheWarmupSaysWarmup(t *testing.T) {
	fastQueueEvents(t)
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	gate, running := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = s.localInfer(withWarmup(context.Background()), func(ctx context.Context) (llm.Response, error) {
			close(running)
			<-gate
			return llm.Response{}, nil
		})
	}()
	<-running
	jc := newJobCtl()
	got := make(chan string, 8)
	jc.onQueue = func(q queueInfo) {
		if !q.Done {
			select {
			case got <- q.WaitingFor:
			default:
			}
		}
	}
	go func() {
		_, _ = s.localInfer(withJobCtl(context.Background(), jc), func(context.Context) (llm.Response, error) { return llm.Response{}, nil })
	}()
	if w := <-got; w != "warmup" {
		t.Fatalf("waiting for %q", w)
	}
	close(gate)
}

// The wait is bounded: the turn ends with the clear text in both languages, never starts, leaves the queue and says in the stats what it waited for.
func TestChatTurnQueueWaitIsBoundedWithAClearText(t *testing.T) {
	fastQueueEvents(t)
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	release := holdSlot(t, s, "investigate")
	defer release()
	jc := newJobCtl()
	jc.queueMax = 120 * time.Millisecond
	ran := false
	started := time.Now()
	_, err := s.localInfer(withJobCtl(context.Background(), jc), func(context.Context) (llm.Response, error) { ran = true; return llm.Response{}, nil })
	var le *locErr
	if !errors.As(err, &le) || ran || time.Since(started) > 3*time.Second {
		t.Fatalf("err=%v ran=%v after %v", err, ran, time.Since(started))
	}
	if !strings.Contains(le.en, "waited") || !strings.Contains(le.en, "never started") || !strings.Contains(le.en, "AI summary") ||
		!strings.Contains(le.tr, "hiç başlayamadı") || !strings.Contains(le.tr, "özeti") || !errors.Is(err, errAssistantUnavailable) {
		t.Fatalf("text: %q / %q", le.en, le.tr)
	}
	if s.lq.waiting() != 0 {
		t.Fatal("the turn must have left the queue")
	}
	if w, tf := jc.queueStats(); tf != "summary" || w < 100*time.Millisecond {
		t.Fatalf("stats: %v %q", w, tf)
	}
	if f.chatHits.Load() != 0 {
		t.Fatal("nothing may reach the model")
	}
}

// Jobs without a bound (every AI job today) keep waiting as before.
func TestJobWithoutAQueueBoundKeepsWaiting(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	release := holdSlot(t, s, "ask")
	jc := newJobCtl()
	done := make(chan error, 1)
	go func() {
		_, err := s.localInfer(withJobCtl(context.Background(), jc), func(context.Context) (llm.Response, error) { return llm.Response{}, nil })
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("must still be waiting: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The loop of a chat turn: its budget does not run in the queue. The budget is 200 ms, the turn waits 500 ms behind another request, then answers: a real answer, not "time limit reached".
// Without the pause the budget would have been spent before the first model round.
func TestChatLoopBudgetStartsWhenTheTurnLeavesTheQueue(t *testing.T) {
	fastQueueEvents(t)
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	release := holdSlot(t, s, "investigate")
	prov := &fakeChatLLM{replies: []string{step("answer", nil, "the answer")}}
	var events []chatEvent
	ag := localAgentFor(queuedFake{s: s, p: prov}, nil, time.Now(), &events)
	ag.compactLocal, ag.lang, ag.budget = true, "en", 200*time.Millisecond
	jc := newJobCtl()
	jc.queueMax = time.Minute
	ctx := withLocalHolder(withJobCtl(context.Background(), jc), "chat")
	go func() { time.Sleep(500 * time.Millisecond); release() }()
	ans, err := ag.run(ctx, []chatMessage{{Role: "user", Content: "x"}})
	if err != nil || strings.Contains(ans.Text, "time limit") || !strings.Contains(ans.Text, "the answer") {
		t.Fatalf("err=%v text=%q", err, ans.Text)
	}
	if w, _ := jc.queueStats(); w < 400*time.Millisecond {
		t.Fatalf("waited %v", w)
	}
	// The same turn with the budget that DOES run out after the queue: the honest time-limit text.
	release2 := holdSlot(t, s, "investigate")
	slow := &budgetBlockLLM{}
	ag2 := localAgentFor(queuedFake{s: s, p: slow}, nil, time.Now(), &events)
	ag2.compactLocal, ag2.lang, ag2.budget = true, "en", 150*time.Millisecond
	jc2 := newJobCtl()
	go func() { time.Sleep(300 * time.Millisecond); release2() }()
	ans2, err := ag2.run(withJobCtl(context.Background(), jc2), []chatMessage{{Role: "user", Content: "x"}})
	if err != nil || !strings.Contains(ans2.Text, "time limit") {
		t.Fatalf("err=%v text=%q", err, ans2.Text)
	}
}

// queuedFake sends the fake model's calls through the local queue as the real local provider does.
type queuedFake struct {
	s *AssistantService
	p llm.Provider
}

func (q queuedFake) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	return q.s.localInfer(ctx, func(ictx context.Context) (llm.Response, error) { return q.p.Chat(ictx, r) })
}
func (q queuedFake) Models(context.Context) ([]string, error) { return nil, nil }

// budgetBlockLLM never answers: it returns when its context ends.
type budgetBlockLLM struct{}

func (budgetBlockLLM) Chat(ctx context.Context, _ llm.Request) (llm.Response, error) {
	<-ctx.Done()
	return llm.Response{}, ctx.Err()
}
func (budgetBlockLLM) Models(context.Context) ([]string, error) { return nil, nil }

// Lab build 19 (Investigate chat): one long model round ran 778 s past the turn's budget with no answer. The loop ends the turn at the budget with the fixed time-limit text and records
// loopBudget (the audit's loop_outcome) even when the provider underneath ignores its context.
func TestChatLoopBudgetEndsTheTurnEvenWhenTheProviderIgnoresItsContext(t *testing.T) {
	old := chatCallAbandonGrace
	chatCallAbandonGrace = 100 * time.Millisecond
	defer func() { chatCallAbandonGrace = old }()
	release := make(chan struct{})
	defer close(release)
	var events []chatEvent
	ag := localAgentFor(ignoringCtxLLM{release: release}, nil, time.Now(), &events)
	ag.compactLocal, ag.lang, ag.budget = true, "en", 300*time.Millisecond
	started := time.Now()
	ans, err := ag.run(withJobCtl(context.Background(), newJobCtl()), []chatMessage{{Role: "user", Content: "x"}})
	if err != nil || !strings.Contains(ans.Text, "time limit") || !ag.loopBudget || time.Since(started) > 3*time.Second {
		t.Fatalf("err=%v text=%q loopBudget=%v after %v", err, ans.Text, ag.loopBudget, time.Since(started))
	}
	// A provider that honours its context gives the same result without being abandoned.
	ag2 := localAgentFor(&budgetBlockLLM{}, nil, time.Now(), &events)
	ag2.compactLocal, ag2.lang, ag2.budget = true, "en", 200*time.Millisecond
	ans2, err := ag2.run(withJobCtl(context.Background(), newJobCtl()), []chatMessage{{Role: "user", Content: "x"}})
	if err != nil || !strings.Contains(ans2.Text, "time limit") || !ag2.loopBudget {
		t.Fatalf("err=%v text=%q", err, ans2.Text)
	}
	// A turn that answers in time is not marked.
	ag3 := localAgentFor(&fakeChatLLM{replies: []string{step("answer", nil, "done")}}, nil, time.Now(), &events)
	ag3.compactLocal, ag3.lang, ag3.budget = true, "en", time.Minute
	if ans3, err := ag3.run(context.Background(), []chatMessage{{Role: "user", Content: "x"}}); err != nil || ag3.loopBudget || !strings.Contains(ans3.Text, "done") {
		t.Fatalf("err=%v text=%q", err, ans3.Text)
	}
}

// ignoringCtxLLM never looks at its context: it returns only when released.
type ignoringCtxLLM struct{ release chan struct{} }

func (p ignoringCtxLLM) Chat(context.Context, llm.Request) (llm.Response, error) {
	<-p.release
	return llm.Response{}, errors.New("released")
}
func (p ignoringCtxLLM) Models(context.Context) ([]string, error) { return nil, nil }

// Lab build 20: "your question waited 5 minutes in the queue for another question and never started" did not say which node. In a cluster it names the node whose model was busy, in both languages;
// on a single server the text stays as it was.
func TestQueueWaitTextNamesTheNode(t *testing.T) {
	le := errChatQueueWait(5*time.Minute, "question", "node-1", 0, false).(*locErr)
	for _, want := range []string{"node-1", "5 minutes", "another question", "never started"} {
		if !strings.Contains(le.en, want) {
			t.Errorf("en %q lacks %q", le.en, want)
		}
	}
	for _, want := range []string{"node-1", "5 dakika", "başka bir soru", "hiç başlayamadı"} {
		if !strings.Contains(le.tr, want) {
			t.Errorf("tr %q lacks %q", le.tr, want)
		}
	}
	single := errChatQueueWait(5*time.Minute, "question", "", 0, false).(*locErr)
	if strings.Contains(single.en, "node") || strings.Contains(single.tr, "düğüm") {
		t.Errorf("a single server names no node: %q / %q", single.en, single.tr)
	}
}

// "node-1" is not called "node node-1" in an English text; a name that does not start with "node" keeps the word.
func TestNodeWordEN(t *testing.T) {
	for in, want := range map[string]string{"node-1": "node-1", "Node-2": "Node-2", "nodeA": "nodeA", "lab10": "node lab10", "no": "node no", "": "node "} {
		if got := nodeWordEN(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	err := errChatQueueWait(5*time.Minute, "question", "node-1", 1, false)
	var le *locErr
	if !errors.As(err, &le) || strings.Contains(le.en, "node node-1") || !strings.Contains(le.en, "in the queue on node-1, with 1 job ahead") {
		t.Fatalf("%v", err)
	}
	var le2 *locErr
	if err := errChatQueueWait(5*time.Minute, "question", "lab10", 0, false); !errors.As(err, &le2) || !strings.Contains(le2.en, "in the queue on node lab10,") {
		t.Fatalf("%v", err)
	}
}
