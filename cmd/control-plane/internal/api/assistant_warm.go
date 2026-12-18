// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"
)

// Prompt cache warm-up. Today's date is in the system prompt: llama-server's prompt cache is emptied every day, when the assistant or control-plane
// restarts and when the assistant goes idle and to sleep (--sleep-idle-seconds: the model is dropped from memory); the first question of the day processes the long
// prompt from the start (lab: ~25-40 s; with the cache 2-7 s). When the Ask tab opens the prompt is processed once with an empty question (if asleep the model
// is loaded meanwhile); the preparation finishes while the user writes the question. There is NO automatic (scheduled) warm-up: so that the model stays in memory only
// while it is used.

const (
	assistantWarmTimeout  = 3 * time.Minute
	assistantWarmQuestion = "bugün kaç sorgu çalıştı?"
)

// sleeping says whether llama-server is asleep (/props is_sleeping; this endpoint does not wake the model). known=false: the server does not give this information
// (an old version or a remote address that is not llama-server) or could not be reached.
func (s *AssistantService) sleeping(ctx context.Context) (sleeping, known bool) {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	resp, err := s.request(cctx, http.MethodGet, "/props", nil)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}
	var p struct {
		IsSleeping *bool `json:"is_sleeping"`
	}
	if json.NewDecoder(resp.Body).Decode(&p) != nil || p.IsSleeping == nil {
		return false, false
	}
	return *p.IsSleeping, true
}

// warmupActive: the prompt warm-up of the local model is running now (a question asked meanwhile waits for it).
func (s *AssistantService) warmupActive() bool {
	s.warmMu.Lock()
	defer s.warmMu.Unlock()
	return s.warming
}

type warmupKey struct{}

// withWarmup marks the context of the prompt warm-up call: while it holds the local model's slot, questions waiting behind it are told the model is
// warming up instead of "queued" (lab round 10, R10-2: a question 5 s after a provider switch waited 58 s behind the 68 s warm-up).
func withWarmup(ctx context.Context) context.Context {
	return context.WithValue(ctx, warmupKey{}, true)
}

func isWarmup(ctx context.Context) bool { return ctx.Value(warmupKey{}) != nil }

// warmDayNow is today's date in the display zone, the key warmPrompt records (the prompt names today's date, so a warm-up is good for one day).
func (s *AssistantService) warmDayNow(ctx context.Context) string {
	loc := time.UTC
	if s.a != nil && s.a.GM != nil {
		if zone, _ := s.a.GM.displayTimeZone(ctx); zone != "" {
			if l, err := time.LoadLocation(zone); err == nil {
				loc = l
			}
		}
	}
	return time.Now().In(loc).Format("2006-01-02")
}

// warmPrompt runs the prompt once if the prompt cache has not been warmed today or the assistant went to sleep and emptied the cache (a single warm-up at a time).
func (s *AssistantService) warmPrompt(ctx context.Context) {
	loc := time.UTC
	if s.a != nil && s.a.GM != nil {
		if zone, _ := s.a.GM.displayTimeZone(ctx); zone != "" {
			if l, err := time.LoadLocation(zone); err == nil {
				loc = l
			}
		}
	}
	now := time.Now().In(loc)
	day := now.Format("2006-01-02")
	s.warmMu.Lock()
	if s.warming {
		s.warmMu.Unlock()
		return
	}
	warmToday := s.warmDay == day
	s.warmMu.Unlock()
	if warmToday {
		if asleep, _ := s.sleeping(ctx); !asleep {
			return
		}
	}
	s.warmMu.Lock()
	if s.warming {
		s.warmMu.Unlock()
		return
	}
	s.warming = true
	s.warmMu.Unlock()
	defer func() {
		s.warmMu.Lock()
		s.warming = false
		s.warmMu.Unlock()
	}()
	wctx, cancel := context.WithTimeout(withWarmup(ctx), assistantWarmTimeout)
	defer cancel()
	started := time.Now()
	if _, _, err := s.planVia(wctx, assistantWarmQuestion, now, true); err != nil {
		if !errors.Is(err, errAssistantUnavailable) {
			log.Printf("[assistant] could not warm the prompt cache: %v", err)
		}
		return // the assistant is off or unreachable: retried when the tab is reopened
	}
	s.warmMu.Lock()
	s.warmDay = day
	s.warmMu.Unlock()
	log.Printf("[assistant] prompt cache warmed (%s, %d ms)", day, time.Since(started).Milliseconds())
}

// startWarmDelays: waits before the start-up warm-up attempts. The first one lets the start-up finish (the control plane never waits for it, the whole
// routine is one background goroutine); later ones only run when the local model server was not reachable yet (its container may start after the
// control plane). At most three attempts, then nothing more until the Ask tab or a provider switch asks for a warm-up.
var startWarmDelays = []time.Duration{15 * time.Second, 60 * time.Second, 3 * time.Minute}

// warmAtStart: the first question after a control-plane start used to pay the full cold prompt (lab round 8: 70 s, 51.8 s of it prompt processing),
// because the warm-up only ran on the Ask tab and on a provider switch. Cost: one prompt of about 1,200 tokens on the local model (about 50 s of CPU on a
// 4-core lab node, once per start; if the model was unloaded it is loaded into memory, about 2.5 GB, until its idle timeout), through the normal
// local queue, capped at assistantWarmTimeout, once per day and process (warmPrompt). It runs whenever a local model is present: it answers the
// questions when it is the active path and when an external provider is active but refuses a request (the local model is the fallback).
// An install without a local model (no model file on the node that hosts the server, or no server answering with a loaded model) never sends it.
func (s *AssistantService) warmAtStart(ctx context.Context) {
	for _, d := range startWarmDelays {
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
		if s.localModelMissing(ctx) {
			return // nothing to warm on this install
		}
		if !s.localModelServing(ctx) {
			continue // server not up yet: one more bounded attempt later
		}
		s.warmPrompt(ctx)
		s.warmMu.Lock()
		done := s.warmDay != ""
		s.warmMu.Unlock()
		if done {
			return
		}
	}
}

// localModelMissing: this node hosts the models volume (the server runs from it) and the model file is absent or incomplete. Settings with an address on
// another machine and cluster peers are judged by localModelServing instead.
func (s *AssistantService) localModelMissing(ctx context.Context) bool {
	if !s.localDir() {
		return false
	}
	if ep := s.endpoint(ctx); ep.Via == "settings" || ep.Via == "peer" {
		return false
	}
	return !s.modelPresent()
}

// localModelServing: the local model server answers /v1/models with a loaded model (the call does not wake a sleeping server).
func (s *AssistantService) localModelServing(ctx context.Context) bool {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	resp, err := s.request(cctx, http.MethodGet, "/v1/models", nil)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var m struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	return json.NewDecoder(resp.Body).Decode(&m) == nil && len(m.Data) > 0
}
