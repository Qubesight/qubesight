// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// fakeLlama imitates llama-server: /health and /v1/chat/completions (delay/hanging is checked).
type fakeLlama struct {
	srv       *httptest.Server
	delay     time.Duration // 0: wait until the release channel closes
	release   chan struct{}
	upCancel  atomic.Int32 // the client closed the request (upstream cancellation)
	inflight  atomic.Int32
	healthOK  atomic.Bool
	healthHit atomic.Int32
	chatHits  atomic.Int32 // chat requests that reached the server (R11-1: none after "rule-based now")
}

func newFakeLlama(t *testing.T, delay time.Duration) *fakeLlama {
	f := &fakeLlama{delay: delay, release: make(chan struct{})}
	f.healthOK.Store(true)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			f.healthHit.Add(1)
			if f.healthOK.Load() {
				w.WriteHeader(200)
				return
			}
			w.WriteHeader(503)
		case "/v1/chat/completions":
			_, _ = io.Copy(io.Discard, r.Body) // net/http does not notice the client closing unless the body is read
			f.chatHits.Add(1)
			f.inflight.Add(1)
			defer f.inflight.Add(-1)
			var wait <-chan time.Time
			if f.delay > 0 {
				wait = time.After(f.delay)
			}
			select {
			case <-wait:
			case <-f.release:
			case <-r.Context().Done():
				f.upCancel.Add(1)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"role":"assistant","content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newLocalSvc(f *fakeLlama) *AssistantService {
	s := NewAssistantService(nil)
	s.envURL = f.srv.URL
	s.watchEvery = 20 * time.Millisecond
	s.watchFails = 3
	return s
}

func chatReq() llm.Request {
	return llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}}
}

// Long inference (a 12-minute slow answer, scaled): no time limit fires; moreover even if the parent context has a short deadline,
// the local inference continues in the job context (not cancelled) - here a context without a deadline; the client has no total limit.
func TestLocalInferLongNoDeadline(t *testing.T) {
	f := newFakeLlama(t, 900*time.Millisecond) // 12 dk yerine
	s := newLocalSvc(f)
	if s.client.Timeout != 0 {
		t.Fatalf("istemci süre sınırı %v", s.client.Timeout)
	}
	jc := newJobCtl()
	ctx := withJobCtl(context.Background(), jc)
	start := time.Now()
	resp, use, err := s.completeWith(ctx, chatReq(), nil, true)
	if err != nil || use.Source != "local" || resp.Text == "" {
		t.Fatalf("beklenen başarı: %v %+v", err, use)
	}
	if time.Since(start) < 800*time.Millisecond {
		t.Fatal("yanıt gecikmeden döndü; sahte sunucu beklenmedi")
	}
	if f.healthHit.Load() == 0 {
		t.Fatal("sağlık gözcüsü çalışmadı")
	}
	if sn := jc.snapshot(); sn.Phase != "running" && sn.Phase != "waking" {
		t.Fatalf("aşama %q", sn.Phase)
	}
}

func TestLocalInferCancelClosesUpstream(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { _, _, err := s.completeWith(ctx, chatReq(), nil, true); errc <- err }()
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	cancel()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("iptal hata dönmeli")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("iptal sonrası dönmedi")
	}
	waitCond(t, func() bool { return f.upCancel.Load() == 1 })
	// slot released: the next inference starts immediately
	close(f.release)
	if _, _, err := s.completeWith(context.Background(), chatReq(), nil, true); err != nil {
		t.Fatal(err)
	}
}

func TestLocalInferHealthFailureAborts(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	var down atomic.Bool
	s.watchProbe = func(context.Context, string, *http.Client, string) bool { return !down.Load() }
	errc := make(chan error, 1)
	go func() { _, _, err := s.completeWith(context.Background(), chatReq(), nil, true); errc <- err }()
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	down.Store(true)
	select {
	case err := <-errc:
		if !errors.Is(err, errAssistantUnavailable) || !errors.Is(err, errLocalDown) {
			t.Fatalf("beklenen 'yerel model çalışmıyor': %v", err)
		}
		if l := locOfErr(err); l.EN == "" || l.TR == "" {
			t.Fatal("iki dilli ileti yok")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("gözcü çıkarımı kesmedi")
	}
	waitCond(t, func() bool { return f.upCancel.Load() == 1 })
}

func TestLocalInferHealthLoading503NotCounted(t *testing.T) {
	f := newFakeLlama(t, 300*time.Millisecond)
	f.healthOK.Store(false) // 503 "model loading": the server is alive
	s := newLocalSvc(f)
	if _, _, err := s.completeWith(context.Background(), chatReq(), nil, true); err != nil {
		t.Fatalf("503 sağlık yanıtı çıkarımı kesmemeli: %v", err)
	}
}

func TestLocalInferWaitLimitHonoured(t *testing.T) {
	for _, tc := range []struct {
		min       int
		wantLimit bool
	}{{0, false}, {10, true}, {30, true}, {60, true}} {
		f := newFakeLlama(t, 400*time.Millisecond)
		s := newLocalSvc(f)
		s.waitUnit = 10 * time.Millisecond // "dakika" = 10 ms
		s.lw.min, s.lw.at = tc.min, time.Now().Add(time.Hour)
		_, _, err := s.completeWith(context.Background(), chatReq(), nil, true)
		hit := errors.Is(err, errLocalLimit)
		// 10 ms * 10 = 100 ms < 400 ms: the limit is reached; for 30/60 min as 300/600 ms: 30 -> reached (300 < 400), 60 -> 600 > 400 not reached.
		want := tc.wantLimit && tc.min*10 < 400
		if hit != want || (!want && err != nil) {
			t.Fatalf("min=%d: hit=%v want=%v err=%v", tc.min, hit, want, err)
		}
	}
}

func TestLocalInferRuleNow(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	jc := newJobCtl()
	ctx := withJobCtl(context.Background(), jc)
	errc := make(chan error, 1)
	go func() { _, _, err := s.completeWith(ctx, chatReq(), nil, true); errc <- err }()
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	jc.ruleNow()
	if err := <-errc; !errors.Is(err, errRuleNow) || !errors.Is(err, errAssistantUnavailable) {
		t.Fatalf("kural-şimdi: %v", err)
	}
	waitCond(t, func() bool { return f.upCancel.Load() == 1 })
}

func TestLocalQueueInteractiveBeforeBackgroundAndPositions(t *testing.T) {
	var q localQueue
	rel0, err := q.acquire(context.Background(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var order []string
	var wg sync.WaitGroup
	jcs := map[string]*jobCtl{"bg1": newJobCtl(), "ui1": newJobCtl(), "bg2": newJobCtl(), "ui2": newJobCtl()}
	start := func(name string, bg bool) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := q.acquire(context.Background(), bg, jcs[name])
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			rel()
		}()
		waitCond(t, func() bool { return jcs[name].snapshot().Phase == "queued" })
	}
	start("bg1", true)
	start("ui1", false)
	start("bg2", true)
	start("ui2", false)
	want := map[string]int{"ui1": 1, "ui2": 2, "bg1": 3, "bg2": 4}
	for n, p := range want {
		if got := jcs[n].snapshot().Position; got != p {
			t.Fatalf("%s sırası %d, beklenen %d", n, got, p)
		}
	}
	rel0()
	wg.Wait()
	exp := []string{"ui1", "ui2", "bg1", "bg2"}
	for i := range exp {
		if order[i] != exp[i] {
			t.Fatalf("sıra %v, beklenen %v", order, exp)
		}
	}
}

func TestLocalQueueCapAndCancelWhileWaiting(t *testing.T) {
	var q localQueue
	rel0, _ := q.acquire(context.Background(), false, nil)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < localQueueMax; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = q.acquire(ctx, true, nil) }()
	}
	waitCond(t, func() bool { return q.waiting() == localQueueMax })
	if _, err := q.acquire(context.Background(), false, nil); !errors.Is(err, errQueueFull) {
		t.Fatalf("kuyruk dolu: %v", err)
	}
	cancel()
	wg.Wait()
	if q.waiting() != 0 {
		t.Fatalf("iptal edilenler kuyruktan çıkmalı: %d", q.waiting())
	}
	rel0()
	rel, err := q.acquire(context.Background(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	rel()
}

func TestBackgroundYieldsToWaitingInteractive(t *testing.T) {
	// a running background inference is not killed; when it finishes the waiting interactive one starts BEFORE the later-arriving background one.
	var q localQueue
	relBg, _ := q.acquire(withBackground(context.Background()), true, nil)
	got := make(chan string, 2)
	go func() { r, _ := q.acquire(context.Background(), true, nil); got <- "bg-late"; r() }()
	waitCond(t, func() bool { return q.waiting() == 1 })
	go func() { r, _ := q.acquire(context.Background(), false, nil); got <- "ui"; r() }()
	waitCond(t, func() bool { return q.waiting() == 2 })
	relBg()
	if first := <-got; first != "ui" {
		t.Fatalf("ilk başlayan %s", first)
	}
}

func waitCond(t *testing.T, cond func() bool) {
	t.Helper()
	dl := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(dl) {
			t.Fatal("koşul zaman aşımına uğradı")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// R10-2: a question that waits for the prompt warm-up is "warming", not "queued"; behind an ordinary question it stays "queued".
func TestQuestionBehindWarmupIsWarming(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	warmErr := make(chan error, 1)
	go func() {
		_, _, err := s.completeWith(withWarmup(context.Background()), chatReq(), nil, true)
		warmErr <- err
	}()
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	jc := newJobCtl()
	qErr := make(chan error, 1)
	go func() {
		_, _, err := s.completeWith(withJobCtl(context.Background(), jc), chatReq(), nil, true)
		qErr <- err
	}()
	waitCond(t, func() bool { return jc.snapshot().Phase != "" })
	if sn := jc.snapshot(); sn.Phase != "warming" || sn.Position != 0 {
		t.Fatalf("behind the warm-up: %+v", sn)
	}
	close(f.release) // the warm-up ends, the question runs
	if err := <-warmErr; err != nil {
		t.Fatal(err)
	}
	if err := <-qErr; err != nil {
		t.Fatal(err)
	}
	if s.lq.isWarmup() {
		t.Fatal("warm-up flag left set")
	}
}

func TestQuestionBehindOrdinaryQuestionStaysQueued(t *testing.T) {
	f := newFakeLlama(t, 0)
	s := newLocalSvc(f)
	go func() { _, _, _ = s.completeWith(context.Background(), chatReq(), nil, true) }()
	waitCond(t, func() bool { return f.inflight.Load() == 1 })
	jc := newJobCtl()
	go func() { _, _, _ = s.completeWith(withJobCtl(context.Background(), jc), chatReq(), nil, true) }()
	waitCond(t, func() bool { return jc.snapshot().Phase != "" })
	if sn := jc.snapshot(); sn.Phase == "warming" {
		t.Fatalf("an ordinary question is not a warm-up: %+v", sn)
	}
	close(f.release)
}
