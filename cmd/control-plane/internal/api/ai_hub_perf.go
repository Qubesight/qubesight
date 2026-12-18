// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Orchestration overview and Decisions speed (2.0.139 lab D6). On the lab GET /api/v1/ai/overview took 0.9-2.2 s on every call, /agents/decisions once
// 5.4 s. Causes (code reading + local measurement, docs/testing/2.0.139/impact-lab-int.md):
//   - The assistant state (AssistantService.status) was read BEFORE the counters, in sequence: HTTP calls /v1/models and /props to the local model server
//     (4 s limit each), in a cluster the node states and endpoint selection (if the local assistant does not answer, peers are probed with a 2.5 s limit, an error
//     resets the endpoint selection on every request). The overview uses only the "is the large model enabled, is there a local model" information.
//   - The masking suggestions counter (MaskingService.Suggestions) CONNECTS to every data source database to probe capabilities; a failed
//     connection is not cached, so an unreachable source makes every call wait until the connection timeout.
//   - The same counters (masking, sensitive data, ticket, SMTP, change proposals) ran TWICE, for the old job list and the new "Awaiting decision"; the Decisions endpoint
//     read the sources in sequence and without a per-source time limit.
// Solution: counters that touch an external system / are heavy are read with an in-process "refresh when stale" cache (hubSWR): a fresh value returns immediately, an expired
// value returns immediately and is refreshed in the background, if there is no value at all it waits a short time (hubSWRFirstWait), if it does not arrive the source is absent from that response
// (the design rule "if a counter cannot be read only that source drops"). The assistant info is a light read (hubStatus); duplicate
// counters within a build run once; the Decisions sources are read in parallel and with a time limit. Pause/resume empties the overview cache immediately.

const (
	hubSWRTTL       = 30 * time.Second
	hubSWRFirstWait = 350 * time.Millisecond
	hubSWRRefresh   = 20 * time.Second // the background refresh's own time limit
)

// hubSWR is the in-process "refresh when stale" cache of a single counter.
type hubSWR[T any] struct {
	mu      sync.Mutex
	val     T
	err     error
	at      time.Time
	ok      bool
	have    bool          // a value was read at least once: val is the "last known value" even if invalidated
	running chan struct{} // if not nil, a refresh is running; closes when done
	ttl     time.Duration
	wait    time.Duration
	now     func() time.Time
	gen     uint64 // reset increases on every call: a refresh that started before the reset cannot write its result
}

func newHubSWR[T any]() *hubSWR[T] {
	return &hubSWR[T]{ttl: hubSWRTTL, wait: hubSWRFirstWait, now: time.Now}
}

// errStaleValue: the value get returned is the LAST KNOWN value (invalidated, the refresh did not finish within the time limit or failed).
// The value is still used; the caller marks it "stale". The result is never silently "no value" or zero (2.0.139: Decision Center item:null).
var errStaleValue = errors.New("hub counter: last known value")

func isStaleValue(err error) bool { return errors.Is(err, errStaleValue) }

// get: fresh value -> immediately; stale value -> immediately (refreshed in the background); no value -> waits for the refresh at most wait (and ctx).
func (c *hubSWR[T]) get(ctx context.Context, f func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	if c.ok && c.now().Sub(c.at) < c.ttl {
		v, err := c.val, c.err
		c.mu.Unlock()
		return v, err
	}
	done := c.running
	if done == nil {
		done = make(chan struct{})
		c.running = done
		go c.refresh(f, done, c.gen)
	}
	if c.ok { // stale but present: return without waiting
		v, err := c.val, c.err
		c.mu.Unlock()
		return v, err
	}
	c.mu.Unlock()
	t := time.NewTimer(c.wait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok {
		return c.val, c.err
	}
	if c.have { // invalidated and the new value did not arrive in time: the last known value, with the stale marker
		return c.val, errStaleValue
	}
	var zero T
	return zero, context.DeadlineExceeded
}

// peek: gives the cached value (fresh or stale) without waiting; if there is none or it is stale, refreshes in the background.
func (c *hubSWR[T]) peek(f func(context.Context) (T, error)) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !(c.ok && c.now().Sub(c.at) < c.ttl) && c.running == nil {
		done := make(chan struct{})
		c.running = done
		go c.refresh(f, done, c.gen)
	}
	return c.val, c.ok
}

// idle: no refresh is running and a value exists (test: to wait for the background refresh to finish).
func (c *hubSWR[T]) idle() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running == nil && c.ok
}

func (c *hubSWR[T]) refresh(f func(context.Context) (T, error), done chan struct{}, gen uint64) {
	defer close(done)
	ctx, cancel := context.WithTimeout(context.Background(), hubSWRRefresh)
	defer cancel()
	var v T
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = context.Canceled
			}
		}()
		v, err = f(ctx)
	}()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running == done {
		c.running = nil
	}
	if gen != c.gen {
		return // the counter was invalidated while this refresh was running: the old result is not written (the next read recomputes)
	}
	if err != nil && (c.ok || c.have) {
		// Error: the old value is kept, but counted as expired (the next request retries).
		return
	}
	c.val, c.err, c.at, c.ok, c.have = v, err, c.now(), true, err == nil || c.have
}

// reset empties the cache (test and explicit invalidation).
func (c *hubSWR[T]) reset() {
	c.mu.Lock()
	// The last known value (val/have) is KEPT; it is only not counted as fresh. It used to be reset: if the refresh took longer than the time limit or while waiting for a refresh that
	// started before the reset, the value returned zero/none.
	c.ok, c.at = false, time.Time{}
	c.gen++
	c.running = nil
	c.mu.Unlock()
}

type hubSensitiveCounts struct{ review, falsePositive int }

// Process-wide counter caches (numbers that do not depend on the user).
var (
	hubMaskingSWR   = newHubSWR[int]()
	hubSensitiveSWR = newHubSWR[hubSensitiveCounts]()
	hubTicketsSWR   = newHubSWR[aiHubTicketCounts]()
	hubLocalAsstSWR = newHubSWR[bool]()
)

// resetHubCaches empties all the overview caches (test).
func resetHubCaches() {
	hubMaskingSWR.reset()
	hubSensitiveSWR.reset()
	hubTicketsSWR.reset()
	hubLocalAsstSWR.reset()
	aiHubOverviewCache.invalidate()
}

// invalidateDecisionCounters drops all the counter caches of the Decision Center and the overview. It is called when a decision/operation is written successfully
// (requestHook: every successful change request under /api/v1) and when the application-account reconciliation changes an item; so the number
// is the server's truth on the next read. Cache times: overview 10 s, heavy counters 30 s (refresh when stale); both are emptied on write.
func invalidateDecisionCounters() { resetHubCaches() }

// once1/once2: a counter running once within a build (the old job list and "Awaiting decision" share the same result).
func once1[T any](f func(context.Context) (T, error)) func(context.Context) (T, error) {
	if f == nil {
		return nil
	}
	var o sync.Once
	var v T
	var err error
	return func(ctx context.Context) (T, error) {
		o.Do(func() { v, err = f(ctx) })
		return v, err
	}
}

func once2(f func(context.Context) (int, int, error)) func(context.Context) (int, int, error) {
	if f == nil {
		return nil
	}
	var o sync.Once
	var a, b int
	var err error
	return func(ctx context.Context) (int, int, error) {
		o.Do(func() { a, b, err = f(ctx) })
		return a, b, err
	}
}

// hubStatus is the overview's assistant info: the large model's state (a 15 s cached provider read) and the existence of the local model.
// For the local model's existence, INSTEAD OF the full status (/v1/models, /props, cluster nodes) the model file on this node is looked at first;
// if absent, access to the local server is read from the "refresh when stale" cache (an HTTP call does not hold up the request).
func (s *AssistantService) hubStatus(ctx context.Context) AIHubAssistant {
	llmSt := s.llmStatus(ctx)
	out := AIHubAssistant{Provider: llmSt.Provider, Kind: llmSt.Kind, ExternalActive: llmSt.Active, LastOKAt: llmSt.LastOKAt, CoolingDown: llmSt.CoolingDown}
	if s.dir != "" {
		if s.modelPresent() {
			out.LocalAvailable = true
			return out
		}
	}
	probe := func(c context.Context) (bool, error) { return s.status(c).Reachable, nil }
	if out.ExternalActive {
		// While a large model is enabled, the local model's state is only information: it is never waited for (if not in the cache it is counted as "none", and read in the background).
		out.LocalAvailable, _ = hubLocalAsstSWR.peek(probe)
		return out
	}
	out.LocalAvailable, _ = hubLocalAsstSWR.get(ctx, probe)
	return out
}
