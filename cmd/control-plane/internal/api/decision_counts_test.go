// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// 2.0.139 Decision Center counters: (1) a decision changes the count immediately (the cache is emptied on write, an in-flight old refresh cannot write), (2) a slow topic
// does not delay the others, (3) the total is the sum of the same counts in the topic rows.

func TestDecisionCounterCacheDropsOnDecision(t *testing.T) {
	resetHubCaches()
	t.Cleanup(resetHubCaches)
	var n atomic.Int64
	n.Store(15)
	read := func() int {
		v, err := hubSensitiveSWR.get(context.Background(), func(context.Context) (hubSensitiveCounts, error) {
			return hubSensitiveCounts{review: int(n.Load())}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return v.review
	}
	if read() != 15 {
		t.Fatal("ilk okuma 15 olmalı")
	}
	n.Store(11) // decision written: the real 11 on the server
	if read() != 15 {
		t.Fatal("önbellek süresi dolmadan eski değer beklenir (bu yüzden yazmada boşaltılır)")
	}
	// A successful change request (decision) drops the cache via requestHook: the next read gives the truth.
	invalidateCountersOnMutation(httptest.NewRequest(http.MethodPost, "/api/v1/assurance/sensitive/ai-review/decide", nil), 200)
	if got := read(); got != 11 {
		t.Fatalf("karardan sonra sayı hemen 11 olmalı: %d", got)
	}
	// A failed request and a read do not drop the cache.
	n.Store(7)
	invalidateCountersOnMutation(httptest.NewRequest(http.MethodPost, "/api/v1/assurance/sensitive/ai-review/decide", nil), 409)
	invalidateCountersOnMutation(httptest.NewRequest(http.MethodGet, "/api/v1/assurance/sensitive/ai-review/queue", nil), 200)
	if got := read(); got != 11 {
		t.Fatalf("başarısız/okuma isteği önbelleği düşürmemeli: %d", got)
	}
}

func TestDecisionCounterInflightRefreshCannotOverwriteAfterInvalidate(t *testing.T) {
	c := newHubSWR[int]()
	start, release := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = c.get(context.Background(), func(context.Context) (int, error) { close(start); <-release; return 15, nil })
	}()
	<-start
	c.reset() // decision: an in-flight old read must not write 15 afterwards
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for !c.idle() && time.Now().Before(deadline) {
		if _, ok := c.peek(func(context.Context) (int, error) { return 11, nil }); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	v, err := c.get(context.Background(), func(context.Context) (int, error) { return 11, nil })
	if err != nil || v != 11 {
		t.Fatalf("eski yenileme önbelleği ezmemeli: %d %v", v, err)
	}
}

func TestDecisionSlowTopicDoesNotDelayOthers(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	d := aiHubDeps{
		enabled:      func(capabilities.CapabilityID) bool { return true },
		counterLimit: 400 * time.Millisecond,
		masking: func(ctx context.Context) (int, error) {
			select {
			case <-block:
			case <-ctx.Done():
			}
			return 0, ctx.Err()
		},
		inbox: aiHubInboxDeps{
			needsMapping:  func(context.Context) (int, error) { return 3, nil },
			autoProposals: func(context.Context) (int, error) { return 5, nil },
		},
	}
	on := func(capabilities.CapabilityID) bool { return true }
	// Read per source: needs_mapping does not wait for the slow masking.
	dm := d
	dm.onlySource = InboxNeedsMapping
	t0 := time.Now()
	r := buildAIHubInbox(context.Background(), dm, on, true, true)
	if el := time.Since(t0); el > 150*time.Millisecond || len(r.inbox) != 1 || r.inbox[0].Source != InboxNeedsMapping || r.inbox[0].Count != 3 {
		t.Fatalf("needs_mapping yavaş konuyu beklememeli: %v %+v", el, r.inbox)
	}
	dm.onlySource = InboxAutoProposals
	if r := buildAIHubInbox(context.Background(), dm, on, true, true); len(r.inbox) != 1 || r.inbox[0].Count != 5 {
		t.Fatalf("otomasyon önerileri: %+v", r.inbox)
	}
	// The slow topic itself drops at the time limit (no row), it does not wait forever.
	dm.onlySource = InboxMasking
	t0 = time.Now()
	r = buildAIHubInbox(context.Background(), dm, on, true, true)
	if el := time.Since(t0); el > time.Second || len(r.inbox) != 0 {
		t.Fatalf("yavaş konu süre sınırında düşmeli: %v %+v", el, r.inbox)
	}
	// Total = the sum of the rows (single source of truth: the counts in the full response are the same as those read per source).
	full := buildAIHubInbox(context.Background(), d, on, true, true)
	sum := 0
	for _, it := range full.inbox {
		one := d
		one.onlySource = it.Source
		got := buildAIHubInbox(context.Background(), one, on, true, true)
		if len(got.inbox) != 1 || got.inbox[0].Count != it.Count {
			t.Fatalf("%s: kaynak başına %+v, tam %d", it.Source, got.inbox, it.Count)
		}
		sum += it.Count
	}
	if sum != 8 {
		t.Fatalf("toplam 8 olmalı: %d", sum)
	}
}
