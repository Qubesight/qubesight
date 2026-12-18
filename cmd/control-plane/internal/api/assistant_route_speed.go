// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// A starved node is not preferred (2.0.141, lab build 16): node 2 limited to 6 GiB ran a 5.15 GB model after the step-down without being killed any more, but its weights were
// evicted page cache and it generated at ~0.4 tokens/s while node 1 (12 GiB) was tens of times faster; requests that entered through node 2 still used node 2's own assistant.
//
// RULE (cluster only; the peer choice is assistantCluster.pickEndpoint, this file holds the numbers and the decision):
//
//	slow     this node's OWN measured generation speed is below routeSlowFloorTPS (1.5 tokens/s) ...
//	prefer   ... AND a healthy peer with the cluster's current model publishes a generation speed of at least routePeerFactor (3) times this node's, with a server context at least
//	         as large as this node's (the request was sized for it): requests go to that peer (the best such peer);
//	back     requests return to this node only when a FRESH measurement (one taken after the decision) shows more than routeRecoverFactor (2) x the floor = 3 tokens/s, or when
//	         no peer qualifies any more. Between the floor and twice the floor the decision stays as it is.
//	when     the decision is re-evaluated at most every routeDecisionEvery (3 minutes), and one log line is written on each change. No speed measured yet, or no
//	         qualifying peer: this node's own assistant, as before.
//
// A SECOND, STATIC RULE (D1, lab 2026-12-17: node 2 with a 6 GiB limit and a 5.15 GB model was "Very slow" from the start, yet its speed stayed at the fitness check's seed for hours and
// every question through it burned its whole 180 s budget): a node whose OWN verdict is model_slow (the model file is at least 85 % of its memory limit, or the estimate for the saved
// context does not fit the limit; staticSlowVerdict) prefers a healthy peer with the same active model that is NOT model_slow itself (decideStaticRoute), from the first question and without
// a measurement. Context rule, 3-minute re-evaluation and one log line per change are the same; it returns to this node when the verdict goes away (the limit was raised, the context
// lowered, another model) or no peer qualifies any more. The status shows uses_reason "model_slow" for it ("slow" stays the measured rule; when both hold, "model_slow" is shown).
//
// A TURN THAT FAILS IS A MEASUREMENT TOO (D1a): a local call that ends by its budget or a timeout, or whose connection fails after the request was sent, feeds noteTurnFailure:
// tokens produced / elapsed (0 tokens in 180 s = 0 tok/s, floored at routeMinTPS so that "measured zero" differs from "not measured"). Calls that end in under routeFailMinElapsed say
// nothing about speed (a refused connection is a stopped server: assistant_route_retry.go). WEIGHTS: the fitness check's number is only a seed (ownGenSpeed falls back to it while no
// real call was measured) and is replaced outright by the first real call, successful or failed (r.gen <= 0); every later real call is averaged in with weight 1/2 (as for successes), so
// one good answer after a dead one lands at half way and a second one is needed to cross the 3 tokens/s return line. A failed sample also clears the held decision, so the NEXT question
// decides at once instead of after the 3 minutes.
//
// SPEED: every real local call (this node's own assistant, through routedLocal) and every local call that llama-server timed feeds noteOwnSpeed (smoothed). A response that a PEER
// produced never counts (its timings are removed, routedLocal), so the peer's speed cannot make this node look fast. While requests go to the peer, no real call measures this node,
// so measureOwnSpeed re-measures it every routeRemeasureEvery (10 minutes) with one short background request to the LOCAL server; it only starts when nothing runs or waits in the local
// queue (user requests included, also those served for other nodes) and is a background job, so a user request cuts it. The fitness check's generation speed seeds the first decision.
const (
	routeSlowFloorTPS   = 1.5
	routePeerFactor     = 3.0
	routeRecoverFactor  = 2.0 // x routeSlowFloorTPS
	routeDecisionEvery  = 3 * time.Minute
	routeRemeasureEvery = 10 * time.Minute
	routeProbeTimeout   = 3 * time.Minute
	routeProbeTokens    = 24 // llama-server must produce at least 10 for the timing to count (noteOwnSpeed)
	// routeMinTPS: the floor of a measured speed (a call that produced nothing).
	routeMinTPS = 0.01
)

// routeFailMinElapsed: a failed call shorter than this says nothing about speed (a variable so that tests can shorten it).
var routeFailMinElapsed = 20 * time.Second

type routeSpeed struct {
	mu        sync.Mutex
	gen       float64   // this node's own generation speed (tokens/s), smoothed real calls or the last probe; 0 = not measured
	genAt     time.Time // when it was last updated
	slow      bool      // the decision of the MEASURED rule: requests prefer a peer
	slowAt    time.Time // when slow was set (a measurement after it is "fresh")
	static    bool      // the decision of the STATIC rule (model_slow): requests prefer a peer
	peer      string    // the peer chosen with the decision
	decidedAt time.Time
	// fp: the model the decision was made for (staticFingerprint); another model ends the hold time of the decision.
	fp        string
	measuring bool
	// now / probe: tests.
	now func() time.Time
}

func (r *routeSpeed) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// noteOwnSpeed records the generation speed llama-server reported for a call that THIS node's own server served. replace: a probe (a fresh measurement replaces the old value).
func (s *AssistantService) noteOwnSpeed(t *llm.Timings, replace bool) {
	if t == nil || t.PredictedN < 10 || t.PredictedPerSecond <= 0 {
		return
	}
	r := &s.rs
	r.mu.Lock()
	defer r.mu.Unlock()
	if replace || r.gen <= 0 {
		r.gen = t.PredictedPerSecond
	} else {
		r.gen = 0.5*r.gen + 0.5*t.PredictedPerSecond
	}
	r.genAt = r.clock()
}

// noteTurnFailure records a local call that did not finish: tokens written (one per streamed piece) over the time since the request was sent. It counts only when the call ran at least
// routeFailMinElapsed. See the header: the first real call replaces the seed, later ones are averaged in with weight 1/2, the held decision is cleared and the endpoint is chosen again.
func (s *AssistantService) noteTurnFailure(tokens int, elapsed time.Duration) {
	if elapsed < routeFailMinElapsed {
		return
	}
	tps := max(float64(tokens)/elapsed.Seconds(), routeMinTPS)
	r := &s.rs
	r.mu.Lock()
	if r.gen <= 0 {
		r.gen = tps
	} else {
		r.gen = max(0.5*r.gen+0.5*tps, routeMinTPS)
	}
	r.genAt = r.clock()
	r.decidedAt = time.Time{}
	r.mu.Unlock()
	s.invalidateEndpoint()
	log.Printf("[assistant] a local call ended without finishing after %.0f s with %d tokens (%.2f tokens/s counted as a measurement of this node)", elapsed.Seconds(), tokens, tps)
}

// ownGenSpeed is this node's generation speed for the decision and the heartbeat: the own measurement, else the fitness check's (seed). fresh: the own measurement is newer than the
// current "slow" decision. 0: unknown.
func (s *AssistantService) ownGenSpeed(ctx context.Context) (gen float64, fresh bool) {
	r := &s.rs
	r.mu.Lock()
	gen, fresh = r.gen, r.gen > 0 && (r.slowAt.IsZero() || r.genAt.After(r.slowAt))
	r.mu.Unlock()
	if gen > 0 {
		return gen, fresh
	}
	if _, g, _ := s.localSpeeds(ctx); g > 0 {
		return g, false
	}
	return 0, false
}

// peerSpeed is what a peer's heartbeat row says, reduced to the fields the decision needs (rows that are stale, unhealthy or on another model are never passed in).
type peerSpeed struct {
	Node    string
	Gen     float64 // 0 = not published (such a peer can take the static rule's requests but never qualifies for the measured rule)
	Context int     // the peer server's context; 0 = not published
	Static  bool    // the peer's own verdict is model_slow (staticSlowVerdict): it is no refuge for the static rule
	// Converging: the peer still holds another model than the cluster's current one (it is copying or loading it after a switch: lab build 20, ~70 s after the switch back to the big model). Its speed
	// belongs to the other model, so the measured rule and the failover ignore it; the static rule uses it only when no peer on the current model qualifies (a node whose model cannot run
	// here is better served by a healthy peer that answers with the previous model for a minute than by itself).
	Converging bool
}

// staticSlowVerdict is a node's own static verdict (see the header): the model file alone is at least ctxSlowFilePercent of the memory limit, or the estimate for the context the node was
// asked for (the saved setting) does not fit its limit. asked 0 / no estimate for it = unknown = not slow.
func staticSlowVerdict(modelSlow bool, asked int, est []ContextEstimate) bool {
	if modelSlow {
		return true
	}
	for _, e := range est {
		if e.Tokens == asked && e.Fits != nil && !*e.Fits {
			return true
		}
	}
	return false
}

// staticFingerprint is the identity of the active model (its SHA-256 and size): the held decision is valid only for the same model. Lab build 19 showed node 2's row on "uses node-2" for about a
// minute after a model switch back to the big model, because the decision made with the small one was still held. (A raised memory limit or a changed context setting is not part of it: those are
// applied by a restart of the assistant and keep the hold time, which protects against flapping.)
func (s *AssistantService) staticFingerprint(_ context.Context) string {
	m, ok := s.model()
	return fmt.Sprintf("%v|%s|%d", ok, m.SHA256, m.Size)
}

// resetRoute ends the hold time of the routing decision and drops the chosen endpoint: the next request decides again (a model switch calls it, assistant_model.go bumpGeneration).
func (s *AssistantService) resetRoute() {
	s.rs.mu.Lock()
	s.rs.decidedAt = time.Time{}
	s.rs.mu.Unlock()
	s.invalidateEndpoint()
}

// ownStaticSlow is this node's static verdict now.
func (s *AssistantService) ownStaticSlow(ctx context.Context) bool {
	cs := s.contextStatus(ctx)
	return staticSlowVerdict(cs.ModelSlow, cs.Tokens, cs.Estimates)
}

// decideStaticRoute is the static rule as a pure function: when this node's own verdict is model_slow, the best peer that is not model_slow itself (the highest published speed, then the
// name), with a server context at least as large as ours. "" = none: requests stay on this node.
func decideStaticRoute(ownStatic bool, ownCtx int, peers []peerSpeed) (slow bool, peer string) {
	if !ownStatic {
		return false, ""
	}
	best, bestGen, bestConv := "", -1.0, true
	for _, p := range peers {
		if p.Static || (p.Context > 0 && p.Context < ownCtx) {
			continue
		}
		// A peer on the cluster's current model always wins over one that is still converging; then the highest published speed, then the name.
		switch {
		case best == "", bestConv && !p.Converging, bestConv == p.Converging && (p.Gen > bestGen || (p.Gen == bestGen && p.Node < best)):
			best, bestGen, bestConv = p.Node, p.Gen, p.Converging
		}
	}
	return best != "", best
}

// decideSlowRoute is the rule above as a pure function. prevSlow: the decision so far; own: this node's generation speed (0 = unknown); fresh: the measurement is newer than the
// decision; ownCtx: the context of this node's server (the requests are sized for it). It returns whether requests should prefer a peer and which one.
func decideSlowRoute(prevSlow bool, own float64, fresh bool, ownCtx int, peers []peerSpeed) (slow bool, peer string) {
	if own <= 0 {
		return false, ""
	}
	best := ""
	bestGen := 0.0
	for _, p := range peers {
		if p.Converging || p.Gen < routePeerFactor*own || p.Gen <= bestGen {
			continue
		}
		if p.Context > 0 && p.Context < ownCtx {
			continue
		}
		best, bestGen = p.Node, p.Gen
	}
	if best == "" {
		return false, ""
	}
	if !prevSlow {
		return own < routeSlowFloorTPS, best
	}
	if fresh && own > routeRecoverFactor*routeSlowFloorTPS {
		return false, ""
	}
	return true, best
}

// routeDecision re-evaluates the decision when it is older than routeDecisionEvery (or never made) and returns it. peers is called only then. It combines the measured rule and the static
// rule; the static one wins the peer choice when both hold.
func (s *AssistantService) routeDecision(ctx context.Context, peers func() []peerSpeed) (slow bool, peer string) {
	r := &s.rs
	now := r.clock()
	fp := s.staticFingerprint(ctx)
	r.mu.Lock()
	if !r.decidedAt.IsZero() && now.Sub(r.decidedAt) < routeDecisionEvery && r.fp == fp {
		slow, peer = r.slow || r.static, r.peer
		r.mu.Unlock()
		return
	}
	prev, prevStatic, prevPeer := r.slow, r.static, r.peer
	r.mu.Unlock()
	own, fresh := s.ownGenSpeed(ctx)
	ps := peers()
	mslow, mpeer := decideSlowRoute(prev, own, fresh, s.serverContext(), ps)
	ownStatic := s.ownStaticSlow(ctx)
	sstat, speer := decideStaticRoute(ownStatic, s.serverContext(), ps)
	peer = mpeer
	if sstat {
		peer = speer
	}
	slow = mslow || sstat
	r.mu.Lock()
	r.decidedAt, r.slow, r.static, r.peer, r.fp = now, mslow, sstat, peer, fp
	if ownStatic && !sstat {
		// This node's model does not fit and no peer can take the requests yet (the others are down, or stale): nothing to hold. The next request decides again, so the first peer that
		// answers is used at once, not after the hold time (lab build 20: a decision of "no peer" made at the model switch outlived the minute in which the peer became ready).
		r.decidedAt = time.Time{}
	}
	if mslow && !prev {
		r.slowAt = now
	}
	r.mu.Unlock()
	switch {
	case sstat && (!prevStatic || peer != prevPeer):
		log.Printf("[assistant] requests go to the assistant of node %s: this node's model does not fit its memory limit (model_slow)", peer)
	case mslow && !sstat && (!prev || peer != prevPeer):
		log.Printf("[assistant] requests go to the assistant of node %s: this node's model is too slow (%.2f tokens/s, floor %.1f)", peer, own, routeSlowFloorTPS)
	case !slow && (prev || prevStatic):
		log.Printf("[assistant] requests go to this node's assistant again (%.2f tokens/s)", own)
	}
	return
}

// slowNow: the current decision (heartbeat, status): requests prefer the peer, and which one.
func (s *AssistantService) slowNow() (bool, string) {
	s.rs.mu.Lock()
	defer s.rs.mu.Unlock()
	return s.rs.slow || s.rs.static, s.rs.peer
}

// slowReason: why requests go to a peer: "model_slow" (static rule) | "slow" (measured rule) | "".
func (s *AssistantService) slowReason() string {
	s.rs.mu.Lock()
	defer s.rs.mu.Unlock()
	switch {
	case s.rs.static:
		return "model_slow"
	case s.rs.slow:
		return "slow"
	}
	return ""
}

// measureOwnSpeed re-measures this node's generation speed with one short background request to the local server (see the SPEED paragraph above). It does nothing unless the
// decision is "slow", the last measurement is older than routeRemeasureEvery, nothing runs or waits in the local queue and none is in progress.
func (s *AssistantService) measureOwnSpeed(ctx context.Context) {
	r := &s.rs
	now := r.clock()
	r.mu.Lock()
	if !r.slow || r.measuring || (!r.genAt.IsZero() && now.Sub(r.genAt) < routeRemeasureEvery) {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	if s.runningLocalRequests() > 0 || s.localQueueBusy() {
		return
	}
	r.mu.Lock()
	if r.measuring {
		r.mu.Unlock()
		return
	}
	r.measuring = true
	r.mu.Unlock()
	go func() {
		defer func() {
			r.mu.Lock()
			r.measuring = false
			r.mu.Unlock()
		}()
		cctx, cancel := context.WithTimeout(withBackgroundJob(ctx, jobKindSpeedProbe), routeProbeTimeout)
		defer cancel()
		local := assistantEndpoint{Base: s.localBase(), Client: s.client, Via: "local", Node: assistantSelfNode()}
		resp, err := s.localInfer(cctx, func(ictx context.Context) (llm.Response, error) {
			return s.providerFor(ictx, local).Chat(ictx, llm.Request{Messages: []llm.Message{{Role: "user", Content: "Write the numbers from one to twenty as words, separated by commas."}}, MaxTokens: routeProbeTokens, Temperature: 0})
		})
		if err != nil {
			return
		}
		s.noteOwnSpeed(resp.Timings, true)
	}()
}

// localQueueBusy: something holds the local slot or waits for it.
func (s *AssistantService) localQueueBusy() bool {
	s.lq.mu.Lock()
	defer s.lq.mu.Unlock()
	return s.lq.busy || len(s.lq.wait) > 0
}
