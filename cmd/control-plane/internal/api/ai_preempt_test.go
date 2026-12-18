// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// slowBgLlama: the first request containing "BG" waits until it is cancelled (at most 10 s) (slow CPU model); every later request answers in 40 ms.
type slowBgLlama struct {
	srv       *httptest.Server
	bgSeen    atomic.Int32
	bgCancel  atomic.Int32
	bgDone    atomic.Int32
	uiDone    atomic.Int32
	cancelAt  atomic.Int64 // the moment the first background request was closed by the client (UnixNano)
	firstHold chan struct{}
}

func newSlowBgLlama(t *testing.T) *slowBgLlama {
	f := &slowBgLlama{firstHold: make(chan struct{})}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(200)
			return
		}
		b, _ := io.ReadAll(r.Body)
		bg := strings.Contains(string(b), "BG-JOB")
		if bg && f.bgSeen.Add(1) == 1 {
			select {
			case <-r.Context().Done():
				f.cancelAt.Store(time.Now().UnixNano())
				f.bgCancel.Add(1)
				return
			case <-time.After(10 * time.Second):
			}
		} else {
			time.Sleep(40 * time.Millisecond)
		}
		if bg {
			f.bgDone.Add(1)
		} else {
			f.uiDone.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func reqWith(text string) llm.Request {
	return llm.Request{Messages: []llm.Message{{Role: "user", Content: text}}}
}

// A user request cuts the RUNNING background inference: the background request closes within 1 s, the user gets the answer, the background job
// re-enters the queue and completes by itself (no error is returned to the caller).
func TestLocalPreemptsRunningBackground(t *testing.T) {
	f := newSlowBgLlama(t)
	s := NewAssistantService(nil)
	s.envURL = f.srv.URL
	s.watchEvery = time.Hour

	bgErr := make(chan error, 1)
	go func() {
		_, _, err := s.completeWith(withBackground(context.Background()), reqWith("BG-JOB"), nil, true)
		bgErr <- err
	}()
	waitCond(t, func() bool { return f.bgSeen.Load() == 1 })

	start := time.Now()
	_, use, err := s.completeWith(context.Background(), reqWith("user question"), nil, true)
	uiWait := time.Since(start)
	if err != nil || use.Source != "local" {
		t.Fatalf("kullanıcı isteği: %v", err)
	}
	if uiWait > time.Second {
		t.Fatalf("kullanıcı arka plan işinin arkasında %v bekledi (sınır 1 sn)", uiWait)
	}
	if f.bgCancel.Load() != 1 {
		t.Fatal("süren arka plan isteği model sunucusunda kapatılmadı")
	}
	if c := time.Unix(0, f.cancelAt.Load()); c.Sub(start) > time.Second {
		t.Fatalf("arka plan isteği %v sonra kapandı", c.Sub(start))
	}
	select {
	case err := <-bgErr:
		if err != nil {
			t.Fatalf("arka plan işi yeniden sıraya girip bitmeliydi: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("arka plan işi yeniden çalışmadı")
	}
	if f.bgDone.Load() != 1 || f.uiDone.Load() != 1 {
		t.Fatalf("bg=%d ui=%d", f.bgDone.Load(), f.uiDone.Load())
	}
	if s.lq.preemptCount() != 1 {
		t.Fatalf("kesme sayısı %d", s.lq.preemptCount())
	}
}

// Interactive inference is not cut: with two user requests the second waits its turn, the first's context is not cancelled.
func TestLocalInteractiveNotPreempted(t *testing.T) {
	f := newFakeLlama(t, 200*time.Millisecond)
	s := newLocalSvc(f)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, _, err := s.completeWith(context.Background(), chatReq(), nil, true); errs <- err }()
	}
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if f.upCancel.Load() != 0 || s.lq.preemptCount() != 0 {
		t.Fatalf("etkileşimli çıkarım kesildi: %d %d", f.upCancel.Load(), s.lq.preemptCount())
	}
}

// A background job that takes the slot while a user request is waiting is cut as soon as it starts inference (race window).
func TestLocalQueueSetRunningPreemptsWhenUserWaits(t *testing.T) {
	q := &localQueue{}
	rel, _ := q.acquire(context.Background(), true, nil)
	waiting := make(chan struct{})
	go func() {
		r, _ := q.acquire(context.Background(), false, nil)
		close(waiting)
		r()
	}()
	waitCond(t, func() bool { return q.waiting() == 1 })
	var stopped atomic.Bool
	q.setRunning(true, func() { stopped.Store(true); go rel() })
	if !stopped.Load() {
		t.Fatal("bekleyen kullanıcı varken arka plan çıkarımı kesilmedi")
	}
	select {
	case <-waiting:
	case <-time.After(time.Second):
		t.Fatal("kullanıcı yuvayı almadı")
	}
}
