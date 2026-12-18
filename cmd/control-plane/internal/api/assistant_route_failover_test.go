// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// ---- D1b: the static rule as pure functions ----

func TestStaticSlowVerdict(t *testing.T) {
	no, yes := false, true
	est := []ContextEstimate{{Tokens: 4096, Fits: &no}, {Tokens: 8192, Fits: &yes}}
	for _, c := range []struct {
		name      string
		modelSlow bool
		asked     int
		est       []ContextEstimate
		want      bool
	}{
		{"the file alone is too big for the limit", true, 4096, nil, true},
		{"the saved context does not fit", false, 4096, est, true},
		{"the saved context fits", false, 8192, est, false},
		{"no estimate for the saved size: unknown, not slow", false, 16384, est, false},
		{"nothing known", false, 0, nil, false},
	} {
		if got := staticSlowVerdict(c.modelSlow, c.asked, c.est); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestDecideStaticRoute(t *testing.T) {
	ok := []peerSpeed{{Node: "node-1", Gen: 14, Context: 16384}}
	for _, c := range []struct {
		name     string
		own      bool
		ctx      int
		peers    []peerSpeed
		wantSlow bool
		wantPeer string
	}{
		{"own verdict gone: local", false, 16384, ok, false, ""},
		{"own verdict, healthy peer: peer, from the first question (no speed needed)", true, 16384, []peerSpeed{{Node: "node-1", Context: 16384}}, true, "node-1"},
		{"the peer is model_slow itself: no refuge", true, 16384, []peerSpeed{{Node: "node-1", Gen: 14, Context: 16384, Static: true}}, false, ""},
		{"peer context too small: local", true, 16384, []peerSpeed{{Node: "node-1", Gen: 14, Context: 8192}}, false, ""},
		{"peer context unknown: benefit of the doubt", true, 16384, []peerSpeed{{Node: "node-1"}}, true, "node-1"},
		{"no peer: local", true, 16384, nil, false, ""},
		{"best of two by speed", true, 16384, []peerSpeed{{Node: "a", Gen: 5}, {Node: "b", Gen: 14}}, true, "b"},
		{"tie: by name", true, 16384, []peerSpeed{{Node: "b", Gen: 5}, {Node: "a", Gen: 5}}, true, "a"},
		{"the model_slow peer is skipped, the other one taken", true, 16384, []peerSpeed{{Node: "a", Gen: 30, Static: true}, {Node: "b", Gen: 2}}, true, "b"},
	} {
		slow, peer := decideStaticRoute(c.own, c.ctx, c.peers)
		if slow != c.wantSlow || peer != c.wantPeer {
			t.Errorf("%s: got (%v, %q) want (%v, %q)", c.name, slow, peer, c.wantSlow, c.wantPeer)
		}
	}
}

// ---- D1a: a turn that ends without an answer is a measurement ----

// The lab: the seed (6.27 tok/s from the fitness check) says "fast" while every real turn dies. The first real turn replaces the seed; 0 tokens in 180 s is 0 tok/s (the floor), later
// samples are averaged with weight 1/2; calls shorter than routeFailMinElapsed say nothing.
func TestFailedTurnIsAMeasurementAndReplacesTheSeed(t *testing.T) {
	s := &AssistantService{}
	clock := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	s.rs.now = func() time.Time { return clock }
	ctx := context.Background()
	// Under the minimum: nothing is recorded.
	s.noteTurnFailure(0, 5*time.Second)
	if g, _ := s.ownGenSpeed(ctx); g != 0 {
		t.Fatalf("a call of 5 s says nothing: %v", g)
	}
	// The seed is what ownGenSpeed falls back to while nothing real was measured: gen stays 0 here, so a failure replaces it outright.
	s.noteTurnFailure(0, 180*time.Second)
	if g, _ := s.ownGenSpeed(ctx); g != routeMinTPS {
		t.Fatalf("0 tokens in 180 s: %v", g)
	}
	// 40 tokens in 20 s = 2 tok/s, averaged with the 0.01: 1.005.
	s.noteTurnFailure(40, 20*time.Second)
	if g, _ := s.ownGenSpeed(ctx); g < 1.0 || g > 1.01 {
		t.Fatalf("averaged: %v", g)
	}
	// A good answer afterwards: half way.
	s.noteOwnSpeed(&llm.Timings{PredictedN: 50, PredictedPerSecond: 8}, false)
	if g, _ := s.ownGenSpeed(ctx); g < 4.4 || g > 4.6 {
		t.Fatalf("half way after one good answer: %v", g)
	}
	// A failed sample clears the held decision, so the next question decides at once.
	s.rs.decidedAt = clock
	s.noteTurnFailure(0, 60*time.Second)
	if !s.rs.decidedAt.IsZero() {
		t.Fatal("the held decision must be cleared by a failed turn")
	}
}

// The seed from the fitness check is only a fallback: with a seed of 6.27 a single dead turn turns the speed to the floor, not to an average with the seed.
func TestFirstFailedTurnReplacesTheFitnessSeed(t *testing.T) {
	s := testModelService(t, testModelName)
	m, _ := s.model()
	s.mc.cur, s.mc.loadedAt = &ModelCheck{Verdict: modelVerdictWeak, GenTokensPerSecond: 6.27, ModelName: m.Name, ModelSHA256: m.SHA256}, time.Now()
	ctx := context.Background()
	if g, _ := s.ownGenSpeed(ctx); g != 6.27 {
		t.Fatalf("the seed is used while nothing real was measured: %v", g)
	}
	s.noteTurnFailure(0, 180*time.Second)
	if g, _ := s.ownGenSpeed(ctx); g != routeMinTPS {
		t.Fatalf("the first real turn replaces the seed: %v", g)
	}
}

// routedLocal measures a call that ended by its deadline (0 tokens), but not a user cancel and not a refusal by the server.
func TestRoutedLocalMeasuresABudgetEndNotACancel(t *testing.T) {
	old := routeFailMinElapsed
	routeFailMinElapsed = 20 * time.Millisecond
	defer func() { routeFailMinElapsed = old }()
	hold := func(ctx context.Context, _ llm.Request) (llm.Response, error) {
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}
	run := func(do func(context.Context, llm.Request) (llm.Response, error), mkctx func() (context.Context, context.CancelFunc)) *AssistantService {
		s := &AssistantService{}
		ctx, cancel := mkctx()
		defer cancel()
		_, _ = routedLocal{Provider: &streamLLM{do: do}, s: s, ep: assistantEndpoint{Via: "local"}}.Chat(ctx, llm.Request{OnText: func(string) bool { return true }})
		return s
	}
	timeout := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 60*time.Millisecond)
	}
	if s := run(hold, timeout); s.rs.gen != routeMinTPS {
		t.Fatalf("a deadline with 0 tokens is 0 tok/s: %v", s.rs.gen)
	}
	// Some tokens before the deadline: tokens / elapsed.
	if s := run(func(ctx context.Context, r llm.Request) (llm.Response, error) {
		for i := 0; i < 5; i++ {
			r.OnText("x")
		}
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}, timeout); s.rs.gen <= routeMinTPS {
		t.Fatalf("5 pieces count: %v", s.rs.gen)
	}
	// The user left: nothing.
	if s := run(hold, func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() { time.Sleep(40 * time.Millisecond); cancel() }()
		return ctx, cancel
	}); s.rs.gen != 0 {
		t.Fatalf("a cancel is not a measurement: %v", s.rs.gen)
	}
	// The server refused the request: says nothing about speed.
	if s := run(func(context.Context, llm.Request) (llm.Response, error) {
		time.Sleep(40 * time.Millisecond)
		return llm.Response{}, &llm.HTTPError{Status: 500}
	}, timeout); s.rs.gen != 0 {
		t.Fatalf("a refusal is not a measurement: %v", s.rs.gen)
	}
	// A peer's call is never this node's measurement.
	s := &AssistantService{}
	ctx, cancel := timeout()
	defer cancel()
	_, _ = routedLocal{Provider: &streamLLM{do: hold}, s: s, ep: assistantEndpoint{Via: "peer", Node: "node-1"}}.Chat(ctx, llm.Request{OnText: func(string) bool { return true }})
	if s.rs.gen != 0 {
		t.Fatalf("a peer's call: %v", s.rs.gen)
	}
}

// ---- D1c: a plain turn taken over by a peer ----

func failoverRig(peer llm.Provider, move func() bool) *plainFailover {
	return &plainFailover{
		start: func(context.Context) (string, bool) { return "node-2", true },
		peer:  func(context.Context, string) (llm.Provider, string, bool) { return peer, "node-1", peer != nil },
		move:  move,
	}
}

func shortPlainTimes(t *testing.T, budget, ceiling, minPeer time.Duration) {
	t.Helper()
	ob, oc, om, op := chatPlainBudget, chatPlainTurnCeiling, chatPlainPeerMin, chatPlainMovePoll
	chatPlainBudget, chatPlainTurnCeiling, chatPlainPeerMin, chatPlainMovePoll = budget, ceiling, minPeer, 10*time.Millisecond
	t.Cleanup(func() { chatPlainBudget, chatPlainTurnCeiling, chatPlainPeerMin, chatPlainMovePoll = ob, oc, om, op })
}

var plainQ = []chatMessage{{Role: "user", Content: "Explain what a privileged user is"}}

func answerProv(text string) *streamLLM {
	return &streamLLM{do: func(_ context.Context, r llm.Request) (llm.Response, error) {
		r.OnText(text)
		return llm.Response{Text: text, OutputTokens: 5}, nil
	}}
}

func holdProv(written string) *streamLLM {
	return &streamLLM{do: func(ctx context.Context, r llm.Request) (llm.Response, error) {
		if written != "" {
			r.OnText(written)
		}
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}}
}

func TestPlainPeerBudgetValues(t *testing.T) {
	if chatPlainTurnCeiling != 300*time.Second || chatPlainPeerMin != 90*time.Second {
		t.Fatalf("ceiling %v min %v", chatPlainTurnCeiling, chatPlainPeerMin)
	}
	for _, c := range []struct{ spent, want time.Duration }{
		{180 * time.Second, 120 * time.Second}, // a full first budget: what is left of the ceiling
		{10 * time.Second, 180 * time.Second},  // an early death: a full budget
		{175 * time.Second, 125 * time.Second},
		{290 * time.Second, 90 * time.Second}, // never below the minimum
		{0, 180 * time.Second},
	} {
		if got := plainPeerBudget(c.spent); got != c.want {
			t.Errorf("spent %v: got %v want %v", c.spent, got, c.want)
		}
	}
}

// Lab: the first node used its whole budget with 0 tokens; the peer gets a budget of its own and the user sees the peer's answer.
func TestPlainBudgetWithNoTokenIsTakenOverByThePeerWithAFreshBudget(t *testing.T) {
	shortPlainTimes(t, 80*time.Millisecond, 400*time.Millisecond, 60*time.Millisecond)
	first, peer := holdProv(""), answerProv("A privileged user has extra rights.")
	ag := plainAgent("en", first)
	ag.failover = failoverRig(peer, nil)
	ans, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
	if err != nil || ans.Text != "A privileged user has extra rights." || ag.plainFailoverNode != "node-1" || ag.plainFailoverWhy != "budget" {
		t.Fatalf("%q %v node=%q why=%q", ans.Text, err, ag.plainFailoverNode, ag.plainFailoverWhy)
	}
	if len(peer.reqs) != 1 || len(first.reqs) != 1 {
		t.Fatalf("one request each: %d %d", len(first.reqs), len(peer.reqs))
	}
}

// The first node dies before any byte (the process was killed): the peer answers.
func TestPlainDeathBeforeTheFirstByteIsTakenOverByThePeer(t *testing.T) {
	shortPlainTimes(t, 200*time.Millisecond, time.Second, 100*time.Millisecond)
	first := &streamLLM{do: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{}, errors.New("Post \"http://x\": EOF")
	}}
	ag := plainAgent("en", first)
	ag.failover = failoverRig(answerProv("from the peer"), nil)
	ans, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
	if err != nil || ans.Text != "from the peer" || ag.plainFailoverWhy != "error" {
		t.Fatalf("%q %v why=%q", ans.Text, err, ag.plainFailoverWhy)
	}
}

// The routing decision turns to "peer" while the first attempt still waits for its first token: it is cancelled long before the budget and the peer answers.
func TestPlainWaitingTurnMovesWhenTheNodeIsJudgedSlow(t *testing.T) {
	shortPlainTimes(t, 5*time.Second, 10*time.Second, 5*time.Second)
	var slow atomic.Bool
	first := holdProv("")
	go func() { time.Sleep(60 * time.Millisecond); slow.Store(true) }()
	ag := plainAgent("en", first)
	ag.failover = failoverRig(answerProv("from the peer"), slow.Load)
	started := time.Now()
	ans, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
	if err != nil || ans.Text != "from the peer" || ag.plainFailoverWhy != "moved" || time.Since(started) > 2*time.Second {
		t.Fatalf("%q %v why=%q after %v", ans.Text, err, ag.plainFailoverWhy, time.Since(started))
	}
}

// A first attempt that already wrote something is never moved by the decision (the user is reading it).
func TestPlainTurnThatAlreadyWroteIsNotMoved(t *testing.T) {
	shortPlainTimes(t, 150*time.Millisecond, time.Second, 100*time.Millisecond)
	first := holdProv("The beginning of an answer.")
	peer := answerProv("from the peer")
	ag := plainAgent("en", first)
	ag.failover = failoverRig(peer, func() bool { return true })
	ans, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
	if err != nil || ag.plainFailoverWhy == "moved" {
		t.Fatalf("%q %v why=%q", ans.Text, err, ag.plainFailoverWhy)
	}
	// It ended by its budget, so the peer took it over then (not before).
	if ans.Text != "from the peer" || ag.plainFailoverWhy != "budget" {
		t.Fatalf("%q why=%q", ans.Text, ag.plainFailoverWhy)
	}
}

// Both nodes end by their budgets: the fixed line names the nodes that were tried; what was written is kept.
func TestPlainBothNodesTooSlowNamesBoth(t *testing.T) {
	shortPlainTimes(t, 60*time.Millisecond, 300*time.Millisecond, 60*time.Millisecond)
	for lang, want := range map[string]string{"en": "(node-2, node-1)", "tr": "(node-2, node-1)"} {
		first, peer := holdProv(""), holdProv("")
		ag := plainAgent(lang, first)
		ag.failover = failoverRig(peer, nil)
		ans, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
		if err != nil || !strings.Contains(ans.Text, want) || ag.plainOutcome != "budget" {
			t.Fatalf("%s: %q %v", lang, ans.Text, err)
		}
	}
	// The peer wrote a few words before its budget ended: they are shown with the line.
	first, peer := holdProv(""), holdProv("Partial words from the peer.")
	ag := plainAgent("en", first)
	ag.failover = failoverRig(peer, nil)
	ans, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
	if err != nil || !strings.HasPrefix(ans.Text, "Partial words from the peer.") || !strings.Contains(ans.Text, "node-2, node-1") {
		t.Fatalf("%q %v", ans.Text, err)
	}
}

// Both nodes fail with errors: one error that names both nodes, in both languages.
func TestPlainBothNodesErrorNamesBoth(t *testing.T) {
	shortPlainTimes(t, 200*time.Millisecond, time.Second, 100*time.Millisecond)
	fail := func(msg string) *streamLLM {
		return &streamLLM{do: func(context.Context, llm.Request) (llm.Response, error) { return llm.Response{}, errors.New(msg) }}
	}
	first := fail("connection reset")
	ag := plainAgent("en", first)
	ag.failover = failoverRig(fail("boom"), nil)
	_, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
	var le *locErr
	if !errors.As(err, &le) || !strings.Contains(le.en, "node-2") || !strings.Contains(le.en, "node-1") || !strings.Contains(le.tr, "node-2") || !strings.Contains(le.tr, "node-1") {
		t.Fatalf("%v", err)
	}
}

// A user who left stays an error and is never sent on to a peer; no peer = the old behaviour; a request the server refused is not sent on.
func TestPlainFailoverEdges(t *testing.T) {
	shortPlainTimes(t, 60*time.Millisecond, 300*time.Millisecond, 60*time.Millisecond)
	// user cancel
	first, peer := holdProv("some text"), answerProv("from the peer")
	ag := plainAgent("en", first)
	ag.failover = failoverRig(peer, nil)
	cctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	if _, err := ag.runPlain(cctx, first, plainQ, chatAnswer{}); err == nil || len(peer.reqs) != 0 {
		t.Fatalf("a cancelled turn stays an error and the peer is not asked: %v %d", err, len(peer.reqs))
	}
	// no peer: the old text
	first = holdProv("")
	ag = plainAgent("en", first)
	ag.failover = failoverRig(nil, nil)
	ans, err := ag.runPlain(context.Background(), first, plainQ, chatAnswer{})
	if err != nil || !strings.Contains(ans.Text, "The local model on node-2 did not finish this answer within") || strings.Contains(ans.Text, "this server") || ag.plainFailoverNode != "" {
		t.Fatalf("%q %v", ans.Text, err)
	}
	// not this node's own assistant (already on a peer): no failover
	first, peer = holdProv(""), answerProv("from the peer")
	ag = plainAgent("en", first)
	ag.failover = &plainFailover{start: func(context.Context) (string, bool) { return "node-1", false }, peer: func(context.Context, string) (llm.Provider, string, bool) { return peer, "node-3", true }}
	if ans, _ = ag.runPlain(context.Background(), first, plainQ, chatAnswer{}); len(peer.reqs) != 0 || !strings.Contains(ans.Text, "too slow") {
		t.Fatalf("%q %d", ans.Text, len(peer.reqs))
	}
	// a refusal of the request itself
	refused := &streamLLM{do: func(context.Context, llm.Request) (llm.Response, error) { return llm.Response{}, errPlainEmpty }}
	peer = answerProv("from the peer")
	ag = plainAgent("en", refused)
	ag.failover = failoverRig(peer, nil)
	if _, err = ag.runPlain(context.Background(), refused, plainQ, chatAnswer{}); err == nil || len(peer.reqs) != 0 {
		t.Fatalf("%v %d", err, len(peer.reqs))
	}
}

// Lab build 22 (B4, TR run): the first attempt's wait in a queue ran out at the very tick the routing poll said "move". The turn ended as "too slow on node-2, node-1" after the peer had
// been tried. A turn whose queue wait ran out ends with the queue text and is never taken over by another node.
func TestPlainQueueWaitEndedIsNotFailedOver(t *testing.T) {
	shortPlainTimes(t, 5*time.Second, 10*time.Second, 5*time.Second)
	for _, c := range []struct {
		name string
		move func() bool
	}{
		{"no routing change", nil},
		{"the move poll fires in the same instant", func() bool { return true }},
	} {
		jc := newJobCtl()
		ctx := withJobCtl(context.Background(), jc)
		first := &streamLLM{do: func(pctx context.Context, r llm.Request) (llm.Response, error) {
			qe := errChatQueueWait(5*time.Minute, "question", "node-2", 1, false)
			jc.mu.Lock()
			jc.queueTimedOutFor, jc.queueErr = "question", qe
			jc.mu.Unlock()
			if c.move != nil {
				<-pctx.Done() // the poll cancelled the call with errPlainMoved
				return llm.Response{}, pctx.Err()
			}
			return llm.Response{}, qe
		}}
		peer := answerProv("from the peer")
		ag := plainAgent("en", first)
		ag.failover = failoverRig(peer, c.move)
		ans, err := ag.runPlain(ctx, first, plainQ, chatAnswer{})
		var le *locErr
		if !errors.As(err, &le) || !strings.Contains(le.en, "waited 5 minutes in the queue on node-2") || len(peer.reqs) != 0 || ag.plainFailoverNode != "" || ag.plainOutcome != "queue_timeout" {
			t.Fatalf("%s: %q %v peer calls=%d failover=%q outcome=%q", c.name, ans.Text, err, len(peer.reqs), ag.plainFailoverNode, ag.plainOutcome)
		}
	}
}

// The peer that took a turn over has its own queue wait run out: that text is the end, not "too slow on every node that was tried".
func TestPlainPeerQueueWaitEndedShowsTheQueueText(t *testing.T) {
	shortPlainTimes(t, 60*time.Millisecond, 300*time.Millisecond, 60*time.Millisecond)
	jc := newJobCtl()
	ctx := withJobCtl(context.Background(), jc)
	first := holdProv("")
	peer := &streamLLM{do: func(context.Context, llm.Request) (llm.Response, error) {
		qe := errChatQueueWait(5*time.Minute, "summary", "node-1", 1, false)
		jc.mu.Lock()
		jc.queueTimedOutFor, jc.queueErr = "summary", qe
		jc.mu.Unlock()
		return llm.Response{}, qe
	}}
	ag := plainAgent("en", first)
	ag.failover = failoverRig(peer, nil)
	_, err := ag.runPlain(ctx, first, plainQ, chatAnswer{})
	var le *locErr
	if !errors.As(err, &le) || !strings.Contains(le.en, "queue on node-1") || ag.plainOutcome != "queue_timeout" {
		t.Fatalf("%v outcome=%q", err, ag.plainOutcome)
	}
}

// Lab build 23: the patch restarted the assistant under a running call; it ended with EOF after 56 s and 0 tokens and was counted as 0.01 tokens/s. With no other measurement yet the node
// sent every request to a slower peer for 10 minutes. A connection that died with nothing written, while the turn still had time, is not a measurement.
func TestRoutedLocalDoesNotMeasureAServerThatDied(t *testing.T) {
	old := routeFailMinElapsed
	routeFailMinElapsed = 20 * time.Millisecond
	defer func() { routeFailMinElapsed = old }()
	s := &AssistantService{}
	died := func(ctx context.Context, _ llm.Request) (llm.Response, error) {
		time.Sleep(40 * time.Millisecond)
		return llm.Response{}, &url.Error{Op: "Post", URL: "http://assistant:8080/v1/chat/completions", Err: io.EOF}
	}
	_, _ = routedLocal{Provider: &streamLLM{do: died}, s: s, ep: assistantEndpoint{Via: "local"}}.Chat(context.Background(), llm.Request{OnText: func(string) bool { return true }})
	if s.rs.gen != 0 {
		t.Fatalf("a died connection with 0 tokens is not a measurement: %v", s.rs.gen)
	}
	// Lab build 24: the same restart a little later cuts the answer's body ("unexpected EOF", no url.Error): not a measurement either.
	s2 := &AssistantService{}
	cut := func(ctx context.Context, _ llm.Request) (llm.Response, error) {
		time.Sleep(40 * time.Millisecond)
		return llm.Response{}, io.ErrUnexpectedEOF
	}
	_, _ = routedLocal{Provider: &streamLLM{do: cut}, s: s2, ep: assistantEndpoint{Via: "local"}}.Chat(context.Background(), llm.Request{OnText: func(string) bool { return true }})
	if s2.rs.gen != 0 {
		t.Fatalf("a cut answer body with 0 tokens is not a measurement: %v", s2.rs.gen)
	}
}
