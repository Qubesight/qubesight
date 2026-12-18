// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/llm"
)

// quarterTokens is a fake tokenizer: one token per four characters.
func quarterTokens(_ context.Context, text string) (int, bool) {
	return (utf8.RuneCountInString(text) + 3) / 4, true
}

// tokenizeTestServer answers like llama-server: /props (is_sleeping), /tokenize (one token per four characters). calls counts /tokenize requests.
func tokenizeTestServer(t *testing.T, sleeping bool, tokenizeStatus int, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			writeJSON(w, http.StatusOK, map[string]any{"is_sleeping": sleeping, "default_generation_settings": map[string]any{"n_ctx": 16384}})
		case "/tokenize":
			calls.Add(1)
			if tokenizeStatus != http.StatusOK {
				http.Error(w, "no", tokenizeStatus)
				return
			}
			var in struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			n, _ := quarterTokens(r.Context(), in.Content)
			writeJSON(w, http.StatusOK, map[string]any{"tokens": make([]int, n)})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{map[string]any{"id": "m"}}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The stable prefix is counted once per model and text; the rest of the prompt is counted on each request; the chat template allowance is added.
func TestPromptTokensCachePrefixAndCountRest(t *testing.T) {
	s := testModelService(t, testModelName)
	var calls atomic.Int32
	s.tk.hook = func(ctx context.Context, text string) (int, bool) { calls.Add(1); return quarterTokens(ctx, text) }
	prefix := strings.Repeat("p", 4000) // 1000 tokens
	req := llm.Request{System: prefix + strings.Repeat("t", 40), Messages: []llm.Message{{Role: "user", Content: strings.Repeat("q", 80)}}}
	n, measured := s.promptTokens(context.Background(), prefix, req)
	want := 1000 + (40+1+80+3)/4 + chatTemplateBase + chatTemplatePerMessage // prefix + (tail + "\n" + question) + allowance
	if !measured || n != want {
		t.Fatalf("n=%d measured=%v, want %d measured", n, measured, want)
	}
	if calls.Load() != 2 {
		t.Fatalf("first request counts the prefix and the rest: %d calls", calls.Load())
	}
	// A second request with the same prefix: the prefix comes from the cache (one call: the rest only).
	calls.Store(0)
	if _, m := s.promptTokens(context.Background(), prefix, req); !m || calls.Load() != 1 {
		t.Fatalf("the stable prefix must be cached: %d calls", calls.Load())
	}
	// A different model generation does not reuse the cache.
	if err := s.bumpGeneration(); err != nil {
		t.Fatal(err)
	}
	calls.Store(0)
	s.promptTokens(context.Background(), prefix, req)
	if calls.Load() != 2 {
		t.Fatalf("a new model generation must recount the prefix: %d calls", calls.Load())
	}
	// A changed catalog (different prefix text) is a different cache entry.
	calls.Store(0)
	s.promptTokens(context.Background(), prefix+"+", llm.Request{System: prefix + "+tail"})
	if calls.Load() != 2 {
		t.Fatalf("a changed prefix must be recounted: %d calls", calls.Load())
	}
}

// When the server cannot count, the result is exactly the old characters / 3 estimate of the whole request (never lower by accident), flagged as an estimate.
func TestPromptTokensFallBackToTheEstimate(t *testing.T) {
	s := testModelService(t, testModelName)
	s.tk.hook = func(context.Context, string) (int, bool) { return 0, false }
	req := llm.Request{System: strings.Repeat("p", 3000) + "tail", Messages: []llm.Message{{Role: "user", Content: "soru"}}}
	n, measured := s.promptTokens(context.Background(), strings.Repeat("p", 3000), req)
	if measured || n != chatRequestTokens(req) {
		t.Fatalf("fallback must equal the old estimate: n=%d (%d) measured=%v", n, chatRequestTokens(req), measured)
	}
	var nilSvc *AssistantService
	if n, m := nilSvc.promptTokens(context.Background(), "", req); m || n != chatRequestTokens(req) {
		t.Fatalf("no service: %d %v", n, m)
	}
	// Half measured (prefix known, the rest not): still the safe whole-request estimate.
	s2 := testModelService(t, testModelName)
	first := true
	s2.tk.hook = func(ctx context.Context, text string) (int, bool) {
		if first {
			first = false
			return quarterTokens(ctx, text)
		}
		return 0, false
	}
	if n, m := s2.promptTokens(context.Background(), strings.Repeat("p", 3000), req); m || n != chatRequestTokens(req) {
		t.Fatalf("a partly counted prompt must fall back whole: %d %v", n, m)
	}
}

// The real HTTP path: an awake server is asked, a sleeping one is NOT woken by a count (no /tokenize request), a refusing one is not asked again for a while.
func TestTokenizeServerSleepingAndFailure(t *testing.T) {
	var calls atomic.Int32
	srv := tokenizeTestServer(t, false, http.StatusOK, &calls)
	s := testModelService(t, testModelName)
	s.envURL = srv.URL
	if n, ok := s.tokenizeServer(context.Background(), strings.Repeat("a", 400)); !ok || n != 100 {
		t.Fatalf("awake server: %d %v", n, ok)
	}

	var sleepCalls atomic.Int32
	sleepy := tokenizeTestServer(t, true, http.StatusOK, &sleepCalls)
	s2 := testModelService(t, testModelName)
	s2.envURL = sleepy.URL
	if _, ok := s2.tokenizeServer(context.Background(), "abc"); ok || sleepCalls.Load() != 0 {
		t.Fatalf("a sleeping server must not be woken for a count (calls=%d)", sleepCalls.Load())
	}

	var badCalls atomic.Int32
	bad := tokenizeTestServer(t, false, http.StatusNotFound, &badCalls) // an old server without /tokenize
	s3 := testModelService(t, testModelName)
	s3.envURL = bad.URL
	for i := 0; i < 3; i++ {
		if _, ok := s3.tokenizeServer(context.Background(), "abc"); ok {
			t.Fatal("a refusing server cannot count")
		}
	}
	if badCalls.Load() != 1 {
		t.Fatalf("after a failure the server is not asked again for a while: %d calls", badCalls.Load())
	}
	s3.tk.mu.Lock()
	s3.tk.skipTil = time.Now().Add(-time.Second)
	s3.tk.mu.Unlock()
	s3.tokenizeServer(context.Background(), "abc")
	if badCalls.Load() != 2 {
		t.Fatalf("after the pause it is asked again: %d", badCalls.Load())
	}
}

// The guard counts with the server's tokenizer: a prompt that the old estimate would refuse passes when the real count fits, and the same guard still
// refuses a prompt that really does not fit; with no count available it behaves as before.
func TestLocalGuardUsesTheRealCount(t *testing.T) {
	s := testModelService(t, testModelName)
	s.tk.hook = quarterTokens
	prefix := strings.Repeat("p", 24000) // estimate 8,000 tokens, real 6,000
	req := llm.Request{System: prefix + "tail", Messages: []llm.Message{{Role: "user", Content: "soru"}}, MaxTokens: chatAnswerTokens, JSONSchema: json.RawMessage(`{}`), AcceptToolCalls: true}
	real, _ := s.promptTokens(context.Background(), prefix, req)
	needReal := localNeedFrom(real, chatAnswerTokens, chatToolResultMax)
	needEst := localNeedTokens(req, true)
	if needReal >= needEst {
		t.Fatalf("the real count must be lower than the estimate here: %d vs %d", needReal, needEst)
	}
	run := func(ctxTokens int, count bool) error {
		g := newChatLocalGuard(&fakeChatLLM{replies: []string{step("answer", nil, "ok")}}, ctxTokens)
		if count {
			g = g.withCounter(s, prefix)
		}
		_, err := g.Chat(context.Background(), req)
		return err
	}
	if err := run(needReal, true); err != nil {
		t.Fatalf("the real need must pass: %v", err)
	}
	if err := run(needReal-1, true); err == nil {
		t.Fatal("one token short of the real need must be refused")
	} else if e, ok := err.(*errLocalContext); !ok || !e.measured || e.need != needReal {
		t.Fatalf("refusal must carry the measured numbers: %+v", err)
	}
	if err := run(needReal, false); err == nil {
		t.Fatal("without a counter the old estimate refuses this context")
	}
	m := (&errLocalContext{have: 8192, need: needReal, measured: true}).Text()
	if !strings.Contains(m.EN, "tokenizer") || strings.Contains(m.EN, "characters per token") || !strings.Contains(m.TR, "sayacıyla") {
		t.Fatalf("the measured message must say it was counted: %+v", m)
	}
}
