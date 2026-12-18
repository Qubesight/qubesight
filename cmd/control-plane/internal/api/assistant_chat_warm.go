// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// Ask AI on the local model: warm cache, measured speed and the "how long" estimate (2.0.141).
//
// The stable prefix of the chat prompt (instructions + organisation block + tool catalog, ~2,900 tokens) is evaluated by llama-server once and kept in its KV cache (prompt cache): the first
// question of a conversation pays for it (~5 minutes on the lab node at ~9 tokens/s), the next ones do not. When the Ask AI page is opened on the local engine and the server is idle, the
// control plane evaluates that prefix once in the background (a 1-token completion) so that the first question does not pay for it.
//
// What the cache does and does not survive (stated in the UI estimate, not pretended): llama-server keeps the evaluated prefix in the slot's KV cache (--cache-ram 1024 adds a host-memory
// copy for prompts evicted from the slot). After --sleep-idle-seconds (900 s) the server unloads the model and its context, and the KV cache with them; the cache is assumed LOST on a sleep (the
// state is "asleep": the next question is cold, the page says so). Any other local job (briefing, sensitive review, Ask's plan) evaluates a different prompt and replaces the slot content,
// so the prefix is then treated as cold as well. Both are re-warmed by reopening the page.

const (
	chatWarmTimeout = 20 * time.Minute // a CPU node needs ~5 minutes for the prefix; any real request cuts the warm-up sooner
	// Typical sizes of one tool answer, used by the estimate (tokens).
	chatEstQuestionTokens   = 150  // question + time line + chat template
	chatEstStepTokens       = 70   // one JSON step the model writes
	chatEstToolResultTokens = 1200 // one tool result sent back (cap: chatLocalToolResultMax characters)
	chatEstAnswerTokens     = 250  // a short answer
)

type chatPrefixKeyType struct{}

// withChatPrefixKey marks a local inference as a chat turn (or the warm-up) on the prompt prefix with this key.
func withChatPrefixKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, chatPrefixKeyType{}, key)
}

func chatPrefixKeyOf(ctx context.Context) string {
	k, _ := ctx.Value(chatPrefixKeyType{}).(string)
	return k
}

// chatPrefixKey identifies a prompt prefix on a model: the same key means the same evaluated tokens.
func (s *AssistantService) chatPrefixKey(ctx context.Context, prefix string) string {
	h := sha256.Sum256([]byte(s.localModelKey(ctx) + "\x00" + prefix))
	return hex.EncodeToString(h[:16])
}

// localWarmState is the per-service state of the chat prefix cache and of the speed the server was last seen to have.
type localWarmState struct {
	mu      sync.Mutex
	running bool
	hotKey  string // the prefix the slot evaluated last ("" after another kind of job)
	hotAt   time.Time
	// measured speeds (tokens per second) from the server's own timings of the last real calls
	promptTPS, genTPS float64
	speedAt           time.Time
	// directMS: the whole time (model + query) of the last answered turn on the direct question path; 0 = none yet. The estimate before the next question uses it.
	directMS int64
}

// noteDirect keeps the time of a real turn on the direct question path (the estimate's own measurement).
func (s *AssistantService) noteDirect(ms int64) {
	if s == nil || ms <= 0 {
		return
	}
	s.cw.mu.Lock()
	s.cw.directMS = ms
	s.cw.mu.Unlock()
}

// noteHot records which prompt prefix the slot holds now: set by every local inference (empty for a job that is not a chat turn).
func (s *AssistantService) noteHot(key string) {
	s.cw.mu.Lock()
	s.cw.hotKey, s.cw.hotAt = key, time.Now()
	s.cw.mu.Unlock()
}

// noteTimings keeps the speeds llama-server reports (smoothed; short prompts and short answers say little and are skipped).
func (s *AssistantService) noteTimings(t *llm.Timings) {
	if t == nil {
		return
	}
	s.cw.mu.Lock()
	defer s.cw.mu.Unlock()
	mix := func(old, v float64) float64 {
		if old <= 0 {
			return v
		}
		return 0.5*old + 0.5*v
	}
	if t.PromptN >= 50 && t.PromptPerSecond > 0 {
		s.cw.promptTPS = mix(s.cw.promptTPS, t.PromptPerSecond)
		s.cw.speedAt = time.Now()
	}
	if t.PredictedN >= 10 && t.PredictedPerSecond > 0 {
		s.cw.genTPS = mix(s.cw.genTPS, t.PredictedPerSecond)
		s.cw.speedAt = time.Now()
	}
}

// localSpeeds are the prompt-evaluation and generation speeds the estimate uses: the last real calls, else the fitness check (its own prompt and generation speeds; the blended
// tokens_per_second stands in for generation). basis: "turns" | "check" | "" (nothing measured).
func (s *AssistantService) localSpeeds(ctx context.Context) (prompt, gen float64, basis string) {
	s.cw.mu.Lock()
	prompt, gen = s.cw.promptTPS, s.cw.genTPS
	s.cw.mu.Unlock()
	basis = "turns"
	if mc := s.modelCheck(ctx); mc != nil && !mc.Running {
		if prompt <= 0 && mc.PromptTokensPerSecond > 0 {
			prompt, basis = mc.PromptTokensPerSecond, "check"
		}
		if gen <= 0 {
			if mc.GenTokensPerSecond > 0 {
				gen = mc.GenTokensPerSecond
			} else if mc.TokensPerSecond > 0 {
				gen = mc.TokensPerSecond
			}
			if basis == "turns" && prompt <= 0 {
				basis = "check"
			}
		}
	}
	if prompt <= 0 || gen <= 0 {
		return prompt, gen, ""
	}
	return prompt, gen, basis
}

// turnBudgetInfo says where a local turn's run budget came from (audit: budget_s, budget_basis, budget_node).
type turnBudgetInfo struct {
	Budget time.Duration
	Basis  string // own | peer | peer_unknown_own | unknown
	Node   string // the node whose speeds were used (the node that serves the turn)
}

// ownPublishedSpeeds are the speeds this node publishes in its heartbeat row (assistant_cluster_ee.go clusterTick): the prompt speed of localSpeeds and the generation speed of ownGenSpeed.
// The turn budget of a node that serves a turn uses exactly these numbers, and so does the budget of a node whose turn is routed to it (peerPublishedSpeeds): the same question gets the same
// budget whichever node the user is on (lab build 20: 600 s through node 2, an answer after 826 s through node 1).
func (s *AssistantService) ownPublishedSpeeds(ctx context.Context) (prompt, gen float64) {
	prompt, _, _ = s.localSpeeds(ctx)
	gen, _ = s.ownGenSpeed(ctx)
	return prompt, gen
}

// localTurnBudgetFor is the run budget of a local turn whose stable prompt prefix is prefixTokens long: twice the estimated time of a one-tool-call answer (localTurnBudget) at the speeds of the
// node that SERVES the turn. Routed to a peer (the endpoint of this moment), those are the peer's published speeds; when the peer publishes none, the larger of the estimates that are known
// (the peer's and this node's own); only when nothing is known the floor.
func (s *AssistantService) localTurnBudgetFor(ctx context.Context, prefixTokens int) turnBudgetInfo {
	pps, gps := s.ownPublishedSpeeds(ctx)
	own := localFirstAnswerSeconds(prefixTokens, true, pps, gps)
	self := assistantSelfNode()
	if ep := s.endpoint(ctx); ep.Via == "peer" && ep.Node != "" {
		if pp, pg := s.peerPublishedSpeeds(ctx, ep.Node); pp > 0 && pg > 0 {
			return turnBudgetInfo{Budget: localTurnBudget(localFirstAnswerSeconds(prefixTokens, true, pp, pg)), Basis: "peer", Node: ep.Node}
		}
		if own > 0 {
			return turnBudgetInfo{Budget: localTurnBudget(own), Basis: "peer_unknown_own", Node: self}
		}
		return turnBudgetInfo{Budget: localTurnBudget(0), Basis: "unknown", Node: ep.Node}
	}
	if own > 0 {
		return turnBudgetInfo{Budget: localTurnBudget(own), Basis: "own", Node: self}
	}
	return turnBudgetInfo{Budget: localTurnBudget(0), Basis: "unknown", Node: self}
}

// localFirstAnswerSeconds estimates a question that needs one tool call and a short answer: the first model round (the prefix too when the cache is cold), the tool step, the
// second round (step + tool result), the answer. 0 when a speed is unknown.
func localFirstAnswerSeconds(prefixTokens int, cold bool, promptTPS, genTPS float64) int {
	if promptTPS <= 0 || genTPS <= 0 {
		return 0
	}
	first := float64(chatEstQuestionTokens)
	if cold {
		first += float64(prefixTokens)
	}
	sec := first/promptTPS + float64(chatEstStepTokens)/genTPS + float64(chatEstStepTokens+chatEstToolResultTokens)/promptTPS + float64(chatEstAnswerTokens)/genTPS
	return int(math.Round(sec))
}

// ---- the warm-up ----

// chatWarmState says what the next question will meet: "warm" (the slot holds this prefix), "warming" (being evaluated now), "asleep" (the server unloaded the model: the cache is
// lost) or "cold" (anything else: not evaluated yet, or another job replaced it).
func (s *AssistantService) chatWarmState(ctx context.Context, key string) string {
	s.cw.mu.Lock()
	running, hot := s.cw.running, s.cw.hotKey == key
	s.cw.mu.Unlock()
	if running {
		return "warming"
	}
	if asleep, known := s.sleeping(ctx); known && asleep {
		return "asleep"
	}
	if hot {
		return "warm"
	}
	return "cold"
}

// warmChatPrefixAsync starts the one background warm-up if it is useful: the local engine answers, the server is idle (nothing runs or waits in the local queue), no warm-up runs, and the
// prefix is not already in the slot (a sleeping server counts as empty). Returns at once.
func (s *AssistantService) warmChatPrefixAsync(parent context.Context, key, prefix string) {
	if s == nil || prefix == "" {
		return
	}
	if st := s.chatWarmState(parent, key); st == "warm" || st == "warming" {
		return
	}
	s.cw.mu.Lock()
	if s.cw.running {
		s.cw.mu.Unlock()
		return
	}
	s.cw.running = true
	s.cw.mu.Unlock()
	go func() {
		defer func() {
			s.cw.mu.Lock()
			s.cw.running = false
			s.cw.mu.Unlock()
		}()
		s.warmChatPrefix(context.WithoutCancel(parent), key, prefix)
	}()
}

// warmChatPrefix evaluates the prefix with a 1-token completion at the lowest priority: it takes the local slot only if it is free right now (never queues behind or before another job), and
// any real request cuts it (the evaluated part stays in the cache).
func (s *AssistantService) warmChatPrefix(ctx context.Context, key, prefix string) {
	release, ok := s.lq.tryAcquireAs(true, jobKindChatWarm)
	if !ok {
		return // a job runs or waits: no warm-up now
	}
	defer release()
	wctx, cancel := context.WithCancelCause(withChatPrefixKey(withBackground(ctx), key))
	defer cancel(nil)
	t := time.AfterFunc(chatWarmTimeout, func() { cancel(context.DeadlineExceeded) })
	defer t.Stop()
	s.lq.setRunning(true, func() { cancel(errPreempted) })
	started := time.Now()
	req := llm.Request{System: prefix, Messages: []llm.Message{{Role: "user", Content: "."}}, MaxTokens: 1, Temperature: 0}
	resp, err := s.localLLM(wctx).Chat(wctx, req)
	if err == nil {
		s.noteTimings(resp.Timings) // the whole prefix is evaluated here: the best measurement of the prompt speed there is
	}
	if err != nil && !errors.Is(err, llm.ErrEmptyAnswer) { // an empty one-token answer still means the prompt was evaluated
		if !errors.Is(context.Cause(wctx), errPreempted) {
			log.Printf("[assistant] chat prefix warm-up did not finish: %v", err)
		}
		return
	}
	s.noteHot(key)
	log.Printf("[assistant] chat prefix warmed (%d ms)", time.Since(started).Milliseconds())
}

// idle reports whether the local slot is free and nobody waits for it.
func (q *localQueue) idle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.busy && len(q.wait) == 0
}

// tryAcquire takes the slot only if it is free and nobody waits; it never queues.
func (q *localQueue) tryAcquire(bg bool) (func(), bool) { return q.tryAcquireAs(bg, jobKindOther) }

// tryAcquireAs is tryAcquire for a call that is listed in the registry under the given kind (ai_local_jobs.go).
func (q *localQueue) tryAcquireAs(bg bool, kind string) (func(), bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.busy || len(q.wait) > 0 {
		return nil, false
	}
	q.busy, q.runBg, q.runStop = true, bg, nil
	job := &localJob{id: "lj_" + randHex(6), meta: localJobMeta{Kind: kind}, bg: bg, queuedAt: time.Now(), startedAt: time.Now(), stopCh: make(chan struct{})}
	q.jobEnterLocked(job)
	return func() { q.releaseJob(job) }, true
}

// ---- the estimate in the status ----

// What the direct question path (assistant_chat_direct.go) costs, for the estimate: one plan call of about chatDirectPlanTokens generated tokens (the plan JSON; its cap is 300), the question and the
// chat template evaluated each time, the stable prompt (instructions + example pairs) only when the cache is cold, and a few seconds for the query itself.
const (
	chatDirectPlanTokens   = 120
	chatDirectQuerySeconds = 5
)

// localDirectSeconds estimates one question on the direct path. lastMS is the measured whole time of the last real turn (0 = none): when there is one it is the base (it already holds the
// model and the query), and the cold prefix is added when the cache is cold. 0 when a speed needed is unknown.
func localDirectSeconds(prefixTokens int, cold bool, promptTPS, genTPS float64, lastMS int64) int {
	if promptTPS <= 0 || genTPS <= 0 {
		return 0
	}
	sec := float64(chatEstQuestionTokens)/promptTPS + float64(chatDirectPlanTokens)/genTPS + chatDirectQuerySeconds
	if lastMS > 0 {
		sec = float64(lastMS) / 1000
	}
	if cold {
		sec += float64(prefixTokens) / promptTPS
	}
	return int(math.Round(sec))
}

// directWarmState says what the next question meets on the direct path: "warm" (the plan prompt was evaluated today and nothing replaced it), "warming" (being evaluated now), "asleep" (the server
// unloaded the model: its cache is lost) or "cold". A tool-loop turn replaces the slot with the chat prefix (hotKey set), which makes the plan prompt cold again.
func (s *AssistantService) directWarmState(ctx context.Context) string {
	s.warmMu.Lock()
	warming, day := s.warming, s.warmDay
	s.warmMu.Unlock()
	if warming {
		return "warming"
	}
	if asleep, known := s.sleeping(ctx); known && asleep {
		return "asleep"
	}
	s.cw.mu.Lock()
	chatInSlot := s.cw.hotKey != ""
	s.cw.mu.Unlock()
	if day != "" && day == s.warmDayNow(ctx) && !chatInSlot {
		return "warm"
	}
	return "cold"
}

// ---- the estimate in the status ----

// fillLocalEstimate adds to the status what the page says before the user types: the size of the stable prompt of the direct question path (the plan instructions and example pairs: the only
// part worth warming, so the page's warm-up is the Q&A prompt warm-up, warmPrompt), whether its cache is warm, the speeds and the estimate in seconds for one question. lang is unused: the plan
// prompt does not depend on the answer language. The tool loop's prefix is not warmed any more: a question reaches the loop only when the pipeline cannot take it.
func (a *Assurance) fillLocalEstimate(ctx context.Context, av *chatAvailability, lang string, warm bool) {
	_ = lang
	s := a.Assistant
	if s == nil {
		return
	}
	req := a.directPlanRequest(ctx, "")
	var b strings.Builder
	b.WriteString(req.System)
	for _, m := range req.Messages[:max(0, len(req.Messages)-1)] {
		b.WriteString("\n" + m.Content)
	}
	n, measured := s.stableTokens(ctx, b.String())
	av.PrefixTokens, av.PrefixMeasured = n, measured
	if warm && !(av.ContextOK != nil && !*av.ContextOK) {
		go s.warmPrompt(context.WithoutCancel(ctx))
	}
	av.Warm = s.directWarmState(ctx)
	pps, gps, basis := s.localSpeeds(ctx)
	av.PromptTokensPerSecond, av.GenTokensPerSecond, av.EstimateBasis = pps, gps, basis
	s.cw.mu.Lock()
	last := s.cw.directMS
	s.cw.mu.Unlock()
	if last > 0 && basis != "" {
		av.EstimateBasis = "turns"
	}
	av.FirstAnswerSeconds = localDirectSeconds(n, av.Warm != "warm", pps, gps, last)
}

// langOf normalises the page's language hint (anything but "en" is Turkish, as the chat does).
func langOf(v string) string {
	if strings.EqualFold(strings.TrimSpace(v), "en") {
		return "en"
	}
	return "tr"
}
