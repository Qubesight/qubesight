// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Real token counts for the local model (2.0.141). The context gate used to estimate every prompt at characters / 3. That is deliberately pessimistic: on the lab
// node the first prompt of Ask AI was 5,982 tokens (llama-server's own count) while the estimate said ~8,300, so the gate asked for a 16k context where 8k
// might do. The running llama-server tokenizes exactly what it will evaluate (POST /tokenize), so the gate asks it.
//
// Rules that keep the gate safe:
//   - the count of the STABLE prefix of the prompt (instructions + organisation block + tool catalog) is cached per (model generation, endpoint, hash of the text),
//     the variable rest (time line, evidence, messages, tool results) is counted on each request;
//   - a sleeping server is NOT woken for a count (a tokenize request would load the model); an unreachable or old server is not asked again for a short while.
//     In both cases the part that could not be counted falls back to characters / chatCharsPerToken, so the answer is never lower than the old estimate by
//     accident and the status says "estimated" instead of "counted";
//   - the chat template adds role tokens that /tokenize of the raw text does not show: a fixed allowance per request and per message is added;
//   - the room for one tool result stays an estimate (it is not known before it exists and JSON tokenises densely).
const (
	// chatTemplateBase / chatTemplatePerMessage: tokens the chat template adds around the text (role markers, the generation prompt). A generous allowance
	// for ChatML-like and Gemma-like templates.
	chatTemplateBase       = 32
	chatTemplatePerMessage = 12
	tokenizeTimeout        = 4 * time.Second
	tokenizeRetryAfter     = 30 * time.Second // after a failed count the server is not asked again for this long
	tokenCacheMax          = 48
)

// localTokenState is the per-service cache of counted texts and the "do not ask again" mark.
type localTokenState struct {
	mu      sync.Mutex
	counts  map[string]int
	skipTil time.Time
	// hook replaces the /tokenize call (tests): count, ok.
	hook func(ctx context.Context, text string) (int, bool)
}

// localModelKey identifies the model the cached counts belong to: the endpoint, the model label and the generation file of the models volume (it changes
// whenever the active model changes).
func (s *AssistantService) localModelKey(ctx context.Context) string {
	key := s.endpoint(ctx).Base + "|" + s.modelLabel()
	if s.localDir() {
		if b, err := os.ReadFile(filepath.Join(s.dir, assistantGenFile)); err == nil {
			if len(b) > 64 {
				b = b[:64]
			}
			key += "|" + strings.TrimSpace(string(b))
		}
	}
	return key
}

func tokenCacheKey(modelKey, text string) string {
	h := sha256.Sum256([]byte(text))
	return modelKey + "|" + hex.EncodeToString(h[:])
}

// tokenizeServer asks the running llama-server how many tokens text is. ok=false: not counted (sleeping, unreachable, refused, old server).
func (s *AssistantService) tokenizeServer(ctx context.Context, text string) (int, bool) {
	if s.tk.hook != nil {
		return s.tk.hook(ctx, text)
	}
	if text == "" {
		return 0, true
	}
	s.tk.mu.Lock()
	skip := time.Now().Before(s.tk.skipTil)
	s.tk.mu.Unlock()
	if skip {
		return 0, false
	}
	fail := func() (int, bool) {
		if ctx.Err() == nil {
			s.tk.mu.Lock()
			s.tk.skipTil = time.Now().Add(tokenizeRetryAfter)
			s.tk.mu.Unlock()
		}
		return 0, false
	}
	if s.endpoint(ctx).Client == nil { // a service without a configured endpoint (tests, a bare value): nothing to ask
		return 0, false
	}
	// A tokenize request wakes a sleeping server (it loads the model): never for a status screen. An unknown state (an old server, a remote address) is tried.
	if asleep, known := s.sleeping(ctx); known && asleep {
		return 0, false
	}
	cctx, cancel := context.WithTimeout(ctx, tokenizeTimeout)
	defer cancel()
	resp, err := s.request(cctx, http.MethodPost, "/tokenize", map[string]any{"content": text, "add_special": false})
	if err != nil {
		return fail()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail()
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fail()
	}
	var out struct {
		Tokens []json.RawMessage `json:"tokens"`
	}
	if json.Unmarshal(b, &out) != nil || out.Tokens == nil {
		return fail()
	}
	return len(out.Tokens), true
}

// stableTokens is the token count of a stable text (cached per model and text); measured=false means it is the characters / 3 estimate.
func (s *AssistantService) stableTokens(ctx context.Context, text string) (n int, measured bool) {
	if s == nil {
		return chatEstimateTokens(text), false
	}
	key := tokenCacheKey(s.localModelKey(ctx), text)
	s.tk.mu.Lock()
	if v, ok := s.tk.counts[key]; ok {
		s.tk.mu.Unlock()
		return v, true
	}
	s.tk.mu.Unlock()
	n, ok := s.tokenizeServer(ctx, text)
	if !ok {
		return chatEstimateTokens(text), false
	}
	s.tk.mu.Lock()
	if s.tk.counts == nil || len(s.tk.counts) >= tokenCacheMax {
		s.tk.counts = map[string]int{}
	}
	s.tk.counts[key] = n
	s.tk.mu.Unlock()
	return n, true
}

// liveTokens counts a text that changes on every request (not cached).
func (s *AssistantService) liveTokens(ctx context.Context, text string) (int, bool) {
	if s == nil {
		return chatEstimateTokens(text), false
	}
	n, ok := s.tokenizeServer(ctx, text)
	if !ok {
		return chatEstimateTokens(text), false
	}
	return n, true
}

// promptTokens counts the prompt of a request: the stable prefix (cached) plus the rest (system tail and messages, counted live), plus the chat-template
// allowance. When the system text does not start with prefix, the whole system text is counted live. measured is true only if every part was counted by the
// server; if any part could not be counted the result is the old pure characters / 3 estimate of the whole request (measured=false).
func (s *AssistantService) promptTokens(ctx context.Context, prefix string, req llm.Request) (n int, measured bool) {
	measured = true
	rest := req.System
	if prefix != "" && strings.HasPrefix(req.System, prefix) {
		pn, ok := s.stableTokens(ctx, prefix)
		n += pn
		measured = measured && ok
		rest = req.System[len(prefix):]
	}
	var b strings.Builder
	b.WriteString(rest)
	for _, m := range req.Messages {
		b.WriteString("\n")
		b.WriteString(m.Content)
	}
	if b.Len() > 0 {
		rn, ok := s.liveTokens(ctx, b.String())
		n += rn
		measured = measured && ok
	}
	if !measured {
		return chatRequestTokens(req), false // the old pure estimate, exactly as before
	}
	return n + chatTemplateBase + chatTemplatePerMessage*len(req.Messages), true
}
