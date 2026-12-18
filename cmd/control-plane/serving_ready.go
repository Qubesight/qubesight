// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// servingReadiness answers "can this node serve the UI and API right now?" for the cluster's virtual-IP health check
// (docs/plans/VIP_HEALTH_TRACKING.md). It covers exactly what a user request needs from this node: the PostgreSQL metadata
// store (sessions, configuration) and ClickHouse (every report and search). It deliberately does NOT include the worker
// (/readyz does): a worker restart during a patch (grace period up to 100 s) must not move the virtual IP.
//
// It is a separate, cheap view of readiness, selected with /readyz?scope=serving. Liveness (/healthz) is unchanged, so a slow
// ClickHouse can never get the container restarted. The result is cached for a short time, so probes from the keepalived
// scripts of two nodes (every few seconds each) cost at most one pair of pings per ttl.
type servingReadiness struct {
	metaPing func(context.Context) error // nil: metadata is not configured, which is "not ready"
	chPing   func(context.Context) error // nil: ClickHouse is not configured, which is "not ready"
	fallback func() bool                 // PostgreSQL is configured but the process runs on the in-memory fallback: not ready
	ttl      time.Duration
	timeout  time.Duration

	mu     sync.Mutex
	at     time.Time
	cached servingResult
	now    func() time.Time // test hook
}

type servingResult struct {
	Ready      bool
	Metadata   bool
	ClickHouse bool
}

func newServingReadiness(metaPing, chPing func(context.Context) error, fallback func() bool) *servingReadiness {
	return &servingReadiness{metaPing: metaPing, chPing: chPing, fallback: fallback, ttl: 2 * time.Second, timeout: 1200 * time.Millisecond, now: time.Now}
}

// check returns the cached result when it is younger than ttl, otherwise re-evaluates both dependencies in parallel under one
// hard timeout (a frozen ClickHouse or PostgreSQL costs timeout once per ttl, never per request).
func (s *servingReadiness) check(parent context.Context) servingResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.at.IsZero() && s.now().Sub(s.at) < s.ttl {
		return s.cached
	}
	// The evaluation does not depend on the caller's context (a probe that gives up must not poison the cache for the next one).
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), s.timeout)
	defer cancel()
	var res servingResult
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		res.Metadata = s.metaPing != nil && (s.fallback == nil || !s.fallback()) && s.metaPing(ctx) == nil
	}()
	go func() {
		defer wg.Done()
		res.ClickHouse = s.chPing != nil && s.chPing(ctx) == nil
	}()
	wg.Wait()
	res.Ready = res.Metadata && res.ClickHouse
	s.cached, s.at = res, s.now()
	return res
}

// handler writes the public answer: a status code and a fixed JSON word, nothing else (no version, no dependency names).
func (s *servingReadiness) handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if s.check(r.Context()).Ready {
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "not_ready"})
}
