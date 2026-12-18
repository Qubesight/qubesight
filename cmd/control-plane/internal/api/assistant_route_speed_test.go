// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// The rule as a table: floor 1.5, peer at least 3x, peer context at least ours, back above 2 x floor on a FRESH measurement.
func TestDecideSlowRoute(t *testing.T) {
	fast := []peerSpeed{{Node: "node-1", Gen: 14, Context: 16384}}
	for _, c := range []struct {
		name     string
		prev     bool
		own      float64
		fresh    bool
		ctx      int
		peers    []peerSpeed
		wantSlow bool
		wantPeer string
	}{
		{"unknown own speed: local", false, 0, false, 16384, fast, false, ""},
		{"fast enough: local", false, 5, false, 16384, fast, false, ""},
		{"just under the floor, peer 3x: peer", false, 1.4, false, 16384, []peerSpeed{{Node: "node-1", Gen: 4.2, Context: 16384}}, true, "node-1"},
		{"lab case 0.38 tok/s vs 14: peer", false, 0.38, false, 16384, fast, true, "node-1"},
		{"slow but the peer is not 3x faster: local", false, 1.0, false, 16384, []peerSpeed{{Node: "node-1", Gen: 2.9, Context: 16384}}, false, ""},
		{"slow, no peer: local as today", false, 0.4, false, 16384, nil, false, ""},
		{"peer context too small: local", false, 0.4, false, 16384, []peerSpeed{{Node: "node-1", Gen: 14, Context: 8192}}, false, ""},
		{"peer context unknown: benefit of the doubt", false, 0.4, false, 16384, []peerSpeed{{Node: "node-1", Gen: 14}}, true, "node-1"},
		{"best of two peers", false, 0.4, false, 16384, []peerSpeed{{Node: "a", Gen: 5, Context: 16384}, {Node: "b", Gen: 14, Context: 16384}}, true, "b"},
		{"already slow, the old measurement says the same: stays", true, 0.4, false, 16384, fast, true, "node-1"},
		{"already slow, fresh 2.0 (above the floor, below 2x): stays", true, 2.0, true, 16384, []peerSpeed{{Node: "node-1", Gen: 14, Context: 16384}}, true, "node-1"},
		{"already slow, fresh 3.2 (above 2x floor): back to local", true, 3.2, true, 16384, fast, false, ""},
		{"already slow, 3.2 but NOT fresh (the seed): stays", true, 3.2, false, 16384, fast, true, "node-1"},
		{"already slow, no qualifying peer any more: local", true, 0.4, true, 16384, nil, false, ""},
	} {
		slow, peer := decideSlowRoute(c.prev, c.own, c.fresh, c.ctx, c.peers)
		if slow != c.wantSlow || peer != c.wantPeer {
			t.Errorf("%s: got (%v, %q) want (%v, %q)", c.name, slow, peer, c.wantSlow, c.wantPeer)
		}
	}
}

// The decision is re-evaluated at most every 3 minutes, logs once per change, and is kept in between whatever the numbers do.
func TestRouteDecisionIsHeldForThreeMinutes(t *testing.T) {
	s := &AssistantService{}
	clock := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	s.rs.now = func() time.Time { return clock }
	var asked int
	peers := func() []peerSpeed { asked++; return []peerSpeed{{Node: "node-1", Gen: 14, Context: 4096}} }
	s.noteOwnSpeed(&llm.Timings{PredictedN: 50, PredictedPerSecond: 0.4}, true)
	if slow, p := s.routeDecision(context.Background(), peers); !slow || p != "node-1" || asked != 1 {
		t.Fatalf("%v %q %d", slow, p, asked)
	}
	// 2 minutes later the node is fast (a probe) - not looked at yet.
	clock = clock.Add(2 * time.Minute)
	s.noteOwnSpeed(&llm.Timings{PredictedN: 50, PredictedPerSecond: 9}, true)
	if slow, _ := s.routeDecision(context.Background(), peers); !slow || asked != 1 {
		t.Fatalf("held: %v %d", slow, asked)
	}
	clock = clock.Add(2 * time.Minute) // 4 minutes: re-evaluated, the measurement is fresh and above 3 tok/s
	if slow, _ := s.routeDecision(context.Background(), peers); slow || asked != 2 {
		t.Fatalf("back: %v %d", slow, asked)
	}
}

func TestNoteOwnSpeedIgnoresShortAnswersAndSmooths(t *testing.T) {
	s := &AssistantService{}
	s.noteOwnSpeed(nil, false)
	s.noteOwnSpeed(&llm.Timings{PredictedN: 3, PredictedPerSecond: 50}, false)
	if g, _ := s.ownGenSpeed(context.Background()); g != 0 {
		t.Fatalf("a 3-token answer says nothing: %v", g)
	}
	s.noteOwnSpeed(&llm.Timings{PredictedN: 20, PredictedPerSecond: 4}, false)
	s.noteOwnSpeed(&llm.Timings{PredictedN: 20, PredictedPerSecond: 2}, false)
	if g, _ := s.ownGenSpeed(context.Background()); g != 3 {
		t.Fatalf("smoothed: %v", g)
	}
	s.noteOwnSpeed(&llm.Timings{PredictedN: 20, PredictedPerSecond: 0.5}, true)
	if g, _ := s.ownGenSpeed(context.Background()); g != 0.5 {
		t.Fatalf("a probe replaces: %v", g)
	}
}

// A response that a PEER produced never feeds this node's speeds.
func TestPeerTimingsAreRemoved(t *testing.T) {
	var p fakeChat
	got, err := peerTimed{&p}.Chat(context.Background(), llm.Request{})
	if err != nil || got.Timings != nil || got.Text != "x" {
		t.Fatalf("%+v %v", got, err)
	}
}

type fakeChat struct{}

func (fakeChat) Chat(context.Context, llm.Request) (llm.Response, error) {
	return llm.Response{Text: "x", Timings: &llm.Timings{PredictedN: 50, PredictedPerSecond: 40}}, nil
}
func (fakeChat) Models(context.Context) ([]string, error) { return nil, nil }

// fakeLocalLlama answers /health and a chat with the given generation speed; chats counts the chat requests.
func fakeLocalLlama(t *testing.T, gen float64, chats *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/health"):
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case strings.HasSuffix(r.URL.Path, "/v1/chat/completions"):
			chats.Add(1)
			_, _ = fmt.Fprintf(w, `{"model":"x","choices":[{"message":{"content":"one, two"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":24},"timings":{"prompt_n":20,"prompt_per_second":3,"predicted_n":24,"predicted_per_second":%s}}`, json.Number(fmt.Sprint(gen)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The re-measurement: only while the decision is "slow", only when the last measurement is old, never while something holds or waits for the local slot; the result replaces the
// old value and is "fresh".
func TestMeasureOwnSpeedRunsOnlyWhenIdleSlowAndDue(t *testing.T) {
	var chats atomic.Int64
	srv := fakeLocalLlama(t, 4.5, &chats)
	s := NewAssistantService(nil)
	s.envURL = srv.URL
	clock := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	s.rs.now = func() time.Time { return clock }
	ctx := context.Background()
	wait := func(n int64) {
		for i := 0; i < 200 && chats.Load() < n; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		for i := 0; i < 200; i++ { // the goroutine has recorded the result and cleared the flag
			s.rs.mu.Lock()
			m := s.rs.measuring
			s.rs.mu.Unlock()
			if !m {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	// Not slow: nothing.
	s.measureOwnSpeed(ctx)
	time.Sleep(50 * time.Millisecond)
	if chats.Load() != 0 {
		t.Fatal("no measurement without a slow decision")
	}
	s.rs.slow, s.rs.slowAt = true, clock
	s.noteOwnSpeed(&llm.Timings{PredictedN: 50, PredictedPerSecond: 0.4}, true)
	// Last measurement just taken: not due.
	s.measureOwnSpeed(ctx)
	time.Sleep(50 * time.Millisecond)
	if chats.Load() != 0 {
		t.Fatal("not due yet")
	}
	// Due, but the local slot is held (a user request is running): nothing, and no request reaches the server.
	clock = clock.Add(11 * time.Minute)
	s.lq.mu.Lock()
	s.lq.busy = true
	s.lq.mu.Unlock()
	s.measureOwnSpeed(ctx)
	time.Sleep(50 * time.Millisecond)
	if chats.Load() != 0 {
		t.Fatal("never while a request holds the local slot")
	}
	s.lq.mu.Lock()
	s.lq.busy = false
	s.lq.mu.Unlock()
	// Requests served for other nodes count as well.
	s.lc.peerBusy.Add(1)
	s.measureOwnSpeed(ctx)
	time.Sleep(50 * time.Millisecond)
	if chats.Load() != 0 {
		t.Fatal("never while a peer's request runs here")
	}
	s.lc.peerBusy.Add(-1)
	// Idle, slow, due: one request to the local server; the result replaces the value and is fresh.
	s.measureOwnSpeed(ctx)
	wait(1)
	if chats.Load() != 1 {
		t.Fatalf("one measurement expected: %d", chats.Load())
	}
	if g, fresh := s.ownGenSpeed(ctx); g != 4.5 || !fresh {
		t.Fatalf("%v fresh=%v", g, fresh)
	}
	// Right after: not due again.
	s.measureOwnSpeed(ctx)
	time.Sleep(50 * time.Millisecond)
	if chats.Load() != 1 {
		t.Fatalf("not again: %d", chats.Load())
	}
}

// Estimate calibration (lab build 16, 2026-12-17): ONE table lists (model metadata, real file size, context) -> GiB. A new calibration is applied by changing the constants in
// assistant_context.go and the numbers here. Real byte sizes: Bilge 9B 5,531,038,912 B (KV 147,456 B per token), Gemma 4B 2,489,757,856 B (KV 139,264 B per token); the sample
// GGUF fixtures carry exactly these cache widths. estimate = file + KV + 1 GiB.
const (
	labBilgeFile = int64(5531038912)
	labGemmaFile = int64(2489757856)
	lab6GiB      = int64(6442450944) // node 2
	lab12GiB     = int64(12) << 30   // node 1
)

func labMeta(t *testing.T) (bilge, gemma ggufMeta) {
	t.Helper()
	bilge, _ = readGGUFMeta(writeGGUFFile(t, model9B(40960)))
	gemma, _ = readGGUFMeta(writeGGUFFile(t, model4B()))
	if bilge.kvBytesPerToken() != 147456 || gemma.kvBytesPerToken() != 139264 {
		t.Fatalf("fixtures no longer carry the lab's cache widths: %d %d", bilge.kvBytesPerToken(), gemma.kvBytesPerToken())
	}
	return
}

func TestContextEstimateTable(t *testing.T) {
	bilge, gemma := labMeta(t)
	for _, c := range []struct {
		name   string
		meta   *ggufMeta // nil: metadata unreadable (rough)
		file   int64
		tokens int
		gib    float64
	}{
		{"Bilge 4096", &bilge, labBilgeFile, 4096, 6.71}, {"Bilge 8192", &bilge, labBilgeFile, 8192, 7.27}, {"Bilge 16384", &bilge, labBilgeFile, 16384, 8.40}, {"Bilge 32768", &bilge, labBilgeFile, 32768, 10.65},
		{"Gemma 4096", &gemma, labGemmaFile, 4096, 3.85}, {"Gemma 8192", &gemma, labGemmaFile, 8192, 4.38}, {"Gemma 16384", &gemma, labGemmaFile, 16384, 5.44}, {"Gemma 32768", &gemma, labGemmaFile, 32768, 7.57},
		// metadata unreadable: the same flat 1 GiB, the cache assumed at file/16384 per token (Bilge: 1 GiB + file x (1 + tokens/16384))
		{"unreadable Bilge 4096", nil, labBilgeFile, 4096, 7.45}, {"unreadable Bilge 16384", nil, labBilgeFile, 16384, 11.30},
	} {
		var need int64
		if c.meta != nil {
			need, _, _ = contextNeedBytes(*c.meta, c.file, c.tokens)
		} else {
			need, _, _ = contextRoughNeedBytes(c.file, c.tokens)
		}
		if g := ctxGiB(need); g < c.gib-0.05 || g > c.gib+0.05 {
			t.Errorf("%s: %.2f GiB, table says %.2f", c.name, g, c.gib)
		}
	}
}

// The verdicts of the calibration on the two lab nodes, with the real byte sizes: what happened on the lab must be what the control says.
//
//	6 GiB node: Bilge fits at no context (starved at 8192, killed at 16384; the file alone is 85.8 % of the limit, so it is also "very slow"), Gemma fits at 4096, 8192 and 16384
//	and not at 32768 (it fell back). 12 GiB node: everything fits.
func TestContextVerdictsOnTheLabNodes(t *testing.T) {
	bilge, gemma := labMeta(t)
	fits := func(meta ggufMeta, file int64, tokens int, limit int64) bool {
		need, _, _ := contextNeedBytes(meta, file, tokens)
		return need <= limit
	}
	for _, tokens := range localContextChoices {
		if fits(bilge, labBilgeFile, tokens, lab6GiB) {
			t.Errorf("Bilge must not fit the 6 GiB node at %d", tokens)
		}
		if !fits(bilge, labBilgeFile, tokens, lab12GiB) || !fits(gemma, labGemmaFile, tokens, lab12GiB) {
			t.Errorf("everything fits the 12 GiB node (%d)", tokens)
		}
		if want := tokens != 32768; fits(gemma, labGemmaFile, tokens, lab6GiB) != want {
			t.Errorf("Gemma on the 6 GiB node at %d: fits=%v want %v", tokens, !want, want)
		}
	}
	if !modelTooBigForLimit(labBilgeFile, lab6GiB) || modelTooBigForLimit(labBilgeFile, lab12GiB) || modelTooBigForLimit(labGemmaFile, lab6GiB) {
		t.Error("the very-slow verdict: Bilge on 6 GiB (85.8 %), not on 12 GiB, and not Gemma")
	}
	// The same through the status the node publishes (limits from the state line, model files of the real sizes are too big to write: only the estimates are compared).
	s, _ := ctxService(t)
	putModel(t, s, model9B(40960))
	writeGate(t, s, "state=running mem_kb=1 cpus=1 ctx=4096 ctxwant=4096 memlimit=6442450944 wrapper=4")
	for _, e := range s.contextStatus(context.Background()).Estimates {
		if e.Fits == nil || e.OverheadBytes != ctxFlatOverhead {
			t.Errorf("%+v", e)
		}
	}
}

// The "slow" verdict: the model FILE alone at 85 % or more of the memory limit. 6 GiB = 6442450944 bytes, 85 % of it = 5476083302.4.
func TestModelTooBigForLimit(t *testing.T) {
	const six = int64(6442450944)
	for _, c := range []struct {
		name        string
		file, limit int64
		want        bool
	}{
		{"the lab: a 5.15 GiB file on 6 GiB (85.8 %)", 5529770394, six, true},
		{"just on the line", 5476083303, six, true},
		{"just under", 5476083302, six, false},
		{"4 GiB of 6", 4 << 30, six, false},
		{"limit unknown", 5 << 30, 0, false},
		{"file size unknown", 0, six, false},
	} {
		if got := modelTooBigForLimit(c.file, c.limit); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
