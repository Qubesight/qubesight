// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// 2.0.139 Decision Center: GET /ai/inbox?source= sometimes returned item:null (sensitive_review 7/60, masking 4/48). Cause: when a decision is written the counter
// cache is emptied; if the new read was slow (350 ms wait) the counter was counted as "could not be read" and the row was dropped. Now the last known value
// (stale:true) or "unavailable" is returned; never without a row.
func TestInboxSourceNeverNullUnderConcurrentInvalidation(t *testing.T) {
	t.Cleanup(resetHubCaches)
	resetHubCaches()
	var calls atomic.Int64
	slow := func(ctx context.Context) (int, error) { // the refresh takes longer than the wait time (350 ms)
		calls.Add(1)
		select {
		case <-time.After(600 * time.Millisecond):
		case <-ctx.Done():
		}
		return 9, nil
	}
	d := aiHubDeps{
		enabled: func(capabilities.CapabilityID) bool { return true },
		masking: func(ctx context.Context) (int, error) { return hubMaskingSWR.get(ctx, slow) },
		sensitive: func(ctx context.Context) (int, int, error) {
			v, err := hubSensitiveSWR.get(ctx, func(c context.Context) (hubSensitiveCounts, error) {
				n, e := slow(c)
				return hubSensitiveCounts{n, 1}, e
			})
			return v.review, v.falsePositive, err
		},
		onlySource: "",
	}
	on := func(capabilities.CapabilityID) bool { return true }
	read := func(src string) *AIHubInboxItem {
		dd := d
		dd.onlySource = src
		dd.once()
		return pickInboxItem(buildAIHubInbox(context.Background(), dd, on, false, false).inbox, src)
	}
	// Warm up: so that a last known value exists.
	for _, src := range []string{InboxMasking, InboxSensitive} {
		if it := read(src); it == nil {
			t.Fatal("nil item")
		}
	}
	for dl := time.Now().Add(5 * time.Second); !(hubMaskingSWR.idle() && hubSensitiveSWR.idle()); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(dl) {
			t.Fatal("warm-up did not settle")
		}
	}

	stop := make(chan struct{})
	var inv sync.WaitGroup
	inv.Add(1)
	go func() {
		defer inv.Done()
		for {
			select {
			case <-stop:
				return
			default:
				invalidateDecisionCounters()
				time.Sleep(3 * time.Millisecond)
			}
		}
	}()
	var wg sync.WaitGroup
	var nulls, stale atomic.Int64
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			src := InboxMasking
			if g%2 == 1 {
				src = InboxSensitive
			}
			for i := 0; i < 8; i++ {
				it := read(src)
				if it == nil || it.Source != src {
					nulls.Add(1)
					continue
				}
				if it.Stale {
					stale.Add(1)
				}
				if it.State != "unavailable" && !(it.Count == 9 || it.Count == 10) {
					t.Errorf("%s: count %d, want 9 (masking) / 10 (sensitive)", src, it.Count)
				}
			}
		}(g)
	}
	wg.Wait()
	close(stop)
	inv.Wait()
	if nulls.Load() != 0 {
		t.Fatalf("%d null items", nulls.Load())
	}
	t.Logf("96 reads, stale-marked %d, refreshes %d", stale.Load(), calls.Load())
}

// If the counter could not be read at all for a known source or the source does not exist, the row is returned as "unavailable" (never nil).
func TestInboxPickNeverNilForKnownSource(t *testing.T) {
	for _, src := range inboxSources {
		it := pickInboxItem(nil, src)
		if it == nil || it.Source != src || it.State != "unavailable" || !it.Stale {
			t.Fatalf("%s: %+v", src, it)
		}
	}
	a := &Assurance{}
	if it := a.inboxItem(context.Background(), nil, "u", InboxMasking); it == nil || it.State != "unavailable" {
		t.Fatalf("empty assurance: %+v", it)
	}
}

// While a refresh is running, the invalidated cache gives the last known value with the stale marker, not zero/none.
func TestHubSWRInvalidatedKeepsLastKnown(t *testing.T) {
	c := newHubSWR[int]()
	c.wait = 20 * time.Millisecond
	if v, err := c.get(context.Background(), func(context.Context) (int, error) { return 5, nil }); err != nil || v != 5 {
		t.Fatalf("first: %d %v", v, err)
	}
	c.reset()
	release := make(chan struct{})
	v, err := c.get(context.Background(), func(context.Context) (int, error) { <-release; return 6, nil })
	if v != 5 || !isStaleValue(err) {
		t.Fatalf("after invalidate with slow refresh: %d %v, want 5 + stale", v, err)
	}
	close(release)
}
