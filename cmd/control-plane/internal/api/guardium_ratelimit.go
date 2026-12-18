// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
	"time"
)

// CollectorThrottler manages rate limiting and concurrency for a specific host
type CollectorThrottler struct {
	mu          sync.Mutex
	lastRequest time.Time
	minInterval time.Duration
	semaphore   chan struct{}
}

// GuardiumRateLimiter is a centralized proxy rate limiter that protects Guardium Tomcat servers
type GuardiumRateLimiter struct {
	mu         sync.RWMutex
	throttlers map[string]*CollectorThrottler
}

// GlobalGuardiumLimiter is the singleton rate limiter for all Guardium API traffic
var GlobalGuardiumLimiter = &GuardiumRateLimiter{
	throttlers: make(map[string]*CollectorThrottler),
}

func (rl *GuardiumRateLimiter) getThrottler(targetIP string) *CollectorThrottler {
	rl.mu.RLock()
	th, exists := rl.throttlers[targetIP]
	rl.mu.RUnlock()
	if exists {
		return th
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()
	if th, exists := rl.throttlers[targetIP]; exists {
		return th
	}

	th = &CollectorThrottler{
		minInterval: 400 * time.Millisecond, // Enforce 400ms pace between requests to prevent Tomcat overload
		semaphore:   make(chan struct{}, 1), // Max 1 concurrent report request per collector
	}
	rl.throttlers[targetIP] = th
	return th
}

// Acquire reserves a slot for sending a request to targetIP, pausing if needed to respect rate limits
func (rl *GuardiumRateLimiter) Acquire(ctx context.Context, targetIP string) (func(), error) {
	th := rl.getThrottler(targetIP)

	// 1. Acquire concurrency token
	select {
	case th.semaphore <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// 2. Enforce minimum interval between consecutive requests
	th.mu.Lock()
	elapsed := time.Since(th.lastRequest)
	if elapsed < th.minInterval {
		sleepDur := th.minInterval - elapsed
		th.mu.Unlock()
		select {
		case <-time.After(sleepDur):
		case <-ctx.Done():
			<-th.semaphore
			return nil, ctx.Err()
		}
		th.mu.Lock()
	}
	th.lastRequest = time.Now()
	th.mu.Unlock()

	// Return release function
	release := func() {
		th.mu.Lock()
		th.lastRequest = time.Now()
		th.mu.Unlock()
		<-th.semaphore
	}
	return release, nil
}
