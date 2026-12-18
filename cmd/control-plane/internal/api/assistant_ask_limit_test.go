// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

// Question limit: one question per person, askMaxConcurrent in total; a released place is reused.
func TestAssistantAskConcurrencyLimit(t *testing.T) {
	s := &AssistantService{}
	rel1, err := s.acquireAsk("ali")
	if err != nil {
		t.Fatal("ilk soru reddedilmemeli")
	}
	if _, err := s.acquireAsk("ali"); err == nil {
		t.Fatal("aynı kişinin ikinci sorusu reddedilmeli")
	}
	var rels []func()
	for i := 1; i < askMaxConcurrent; i++ {
		r, err := s.acquireAsk("u" + string(rune('a'+i)))
		if err != nil {
			t.Fatalf("%d. kişi reddedilmemeli", i)
		}
		rels = append(rels, r)
	}
	if _, err := s.acquireAsk("fazla"); err == nil {
		t.Fatal("genel sınır dolunca reddedilmeli")
	}
	rel1()
	if r, err := s.acquireAsk("ali"); err != nil {
		t.Fatal("bırakılan yer yeniden kullanılabilmeli")
	} else {
		r()
	}
	for _, r := range rels {
		r()
	}
}

// On the local model the same person's second/third request is not rejected, it waits in the person's own queue (position shown); a clear rejection once the limit is exceeded.
func TestAcquireAskCtxQueuesSameUserOnLocalModel(t *testing.T) {
	s := &AssistantService{}
	rel1, busy := s.acquireAsk("ali")
	if busy != nil {
		t.Fatal("ilk soru reddedilmemeli")
	}
	type res struct {
		n   int
		rel func()
		ok  bool
	}
	out := make(chan res, askUserWaitMax)
	ctls := make([]*jobCtl, askUserWaitMax)
	for i := 0; i < askUserWaitMax; i++ {
		jc := newJobCtl()
		ctls[i] = jc
		ctx := withJobCtl(context.Background(), jc)
		go func(n int) {
			r, b := s.acquireAskCtx(ctx, "ali")
			out <- res{n, r, b == nil}
		}(i)
		for s.askWaiters("ali") != i+1 { // so that the queue entry order is exact
			time.Sleep(5 * time.Millisecond)
		}
	}
	// fourth: clear rejection
	if _, b := s.acquireAskCtx(withJobCtl(context.Background(), newJobCtl()), "ali"); b == nil {
		t.Fatal("sıra dolunca açık ret beklenir")
	}
	time.Sleep(450 * time.Millisecond)
	for i, jc := range ctls {
		if got := jc.snapshot(); got.Phase != "queued" || got.Position != i+1 {
			t.Fatalf("istek %d: aşama %q sıra %d, beklenen queued/%d", i, got.Phase, got.Position, i+1)
		}
	}
	// another person is not affected
	if r, b := s.acquireAsk("veli"); b != nil {
		t.Fatal("başka kişi reddedilmemeli")
	} else {
		r()
	}
	rel1()
	for i := 0; i < askUserWaitMax; i++ {
		select {
		case r := <-out:
			if !r.ok || r.n != i {
				t.Fatalf("sıra bozuldu: %d. verilen istek %d (ok=%v)", i, r.n, r.ok)
			}
			r.rel()
		case <-time.After(5 * time.Second):
			t.Fatalf("%d. bekleyen sırası gelmedi", i)
		}
	}
	if s.askWaiters("ali") != 0 {
		t.Fatal("bekleme sırası boşalmalı")
	}
}

// When there is no job (a direct request) the old behaviour: the second request is rejected immediately.
func TestAcquireAskCtxWithoutJobRejectsSameUser(t *testing.T) {
	s := &AssistantService{}
	rel, _ := s.acquireAsk("ali")
	defer rel()
	if _, b := s.acquireAskCtx(context.Background(), "ali"); b == nil {
		t.Fatal("iş yokken ikinci istek reddedilmeli")
	}
}

// R11-1: a question that waits in the person's own queue and gets "Show the rule-based result now" proceeds at once (it used to fail with "the rule-based result was requested").
func TestAcquireAskCtxRuleNowWhileWaitingProceeds(t *testing.T) {
	s := &AssistantService{}
	rel1, busy := s.acquireAsk("ali")
	if busy != nil {
		t.Fatal("first question must not be refused")
	}
	defer rel1()
	jc := newJobCtl()
	type res struct {
		rel  func()
		busy *Loc
	}
	out := make(chan res, 1)
	go func() {
		r, b := s.acquireAskCtx(withJobCtl(context.Background(), jc), "ali")
		out <- res{r, b}
	}()
	for s.askWaiters("ali") != 1 {
		time.Sleep(5 * time.Millisecond)
	}
	jc.ruleNow()
	select {
	case r := <-out:
		if r.busy != nil || r.rel == nil {
			t.Fatalf("the rule-based request must go on, got busy=%v", r.busy)
		}
		r.rel()
	case <-time.After(2 * time.Second):
		t.Fatal("the waiting question did not proceed after the click")
	}
	if s.askWaiters("ali") != 0 {
		t.Fatal("the wait place must be freed")
	}
}
