// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
	"time"
)

const (
	scorecardTTL     = 45 * time.Second
	scorecardWarmFor = 10 * time.Minute // if the UI asked for the summary within this time it is kept warm in the background
)

var scoreCache struct {
	mu      sync.Mutex
	at      time.Time
	card    Scorecard
	lastReq time.Time
	flight  chan struct{} // if not empty a computation is in progress
}

// CachedScorecard caches the summary card for 45 s (keeps the UI fast with remote database latency). Requests arriving at the same time
// share a single computation; the computation completes even if the client connection drops (a half result does not enter the cache).
func (a *Assurance) CachedScorecard(ctx context.Context, refresh bool) Scorecard {
	return a.scorecard(ctx, refresh, true)
}

func (a *Assurance) scorecard(ctx context.Context, refresh, userRequest bool) Scorecard {
	scoreCache.mu.Lock()
	if userRequest {
		scoreCache.lastReq = time.Now()
	}
	for {
		if !refresh && time.Since(scoreCache.at) < scorecardTTL && len(scoreCache.card.Items) > 0 {
			c := scoreCache.card
			scoreCache.mu.Unlock()
			return c
		}
		if scoreCache.flight == nil {
			break // we do the computation
		}
		wait := scoreCache.flight
		scoreCache.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			scoreCache.mu.Lock()
			c := scoreCache.card
			scoreCache.mu.Unlock()
			return c
		}
		scoreCache.mu.Lock()
		refresh = false // the result of the computation in progress is fresh enough
	}
	flight := make(chan struct{})
	scoreCache.flight = flight
	scoreCache.mu.Unlock()

	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	c := a.Scorecard(cctx)
	cancel()

	scoreCache.mu.Lock()
	scoreCache.card, scoreCache.at = c, time.Now()
	scoreCache.flight = nil
	close(flight)
	scoreCache.mu.Unlock()
	return c
}

// startScorecardWarmer keeps the summary card warm in the background: once shortly after startup, then if the UI asked for
// the summary recently it refreshes before the cache expires. If nobody is looking it puts no needless load on the remote databases.
func (a *Assurance) startScorecardWarmer(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
		t := time.NewTicker(scorecardTTL - 10*time.Second)
		defer t.Stop()
		first := true
		for {
			scoreCache.mu.Lock()
			wanted := first || time.Since(scoreCache.lastReq) < scorecardWarmFor
			scoreCache.mu.Unlock()
			if wanted && !restoreHold(ctx, a.pg(), "scorecard warm-up") {
				a.scorecard(ctx, true, false)
			}
			first = false
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}
