// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// ---- the peer side: a request of another node takes its place in this node's queue and says so ----

func peerPost(s *AssistantService, body string) (*httptest.ResponseRecorder, chan struct{}) {
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/peer/v1/chat/completions", bytes.NewReader([]byte(body)))
	go func() {
		defer close(done)
		s.servePeerInfer(rec, r, []byte(body), "/v1/chat/completions")
	}()
	return rec, done
}

func TestPeerStreamedRequestWaitsInTheQueueAndReportsIt(t *testing.T) {
	fastQueueEvents(t)
	f := newFakeLlama(t, 20*time.Millisecond)
	s := newLocalSvc(f)
	release := holdSlot(t, s, "investigate")
	defer release()
	rec, done := peerPost(s, `{"stream":true,"messages":[]}`)
	time.Sleep(150 * time.Millisecond)
	if f.chatHits.Load() != 0 {
		t.Fatal("the request must wait behind the running one, not reach the model")
	}
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the request did not finish")
	}
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(body, ": qs-queue wait 1 summary ") || !strings.Contains(body, ": qs-queue done") ||
		!strings.Contains(body, `"ok\":true`) || strings.Index(body, ": qs-queue done") > strings.Index(body, `"model":"m"`) {
		t.Fatalf("code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), body)
	}
	if f.chatHits.Load() != 1 {
		t.Fatalf("model hits %d", f.chatHits.Load())
	}
}

// A request that finds the slot free is forwarded as before: no queue line, the real status and content type.
func TestPeerRequestWithAFreeSlotIsForwardedAsBefore(t *testing.T) {
	f := newFakeLlama(t, 20*time.Millisecond)
	s := newLocalSvc(f)
	rec, done := peerPost(s, `{"stream":true,"messages":[]}`)
	<-done
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "qs-queue") || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

// A request that is not streamed (the pipeline's JSON plan, the tool loop) waits silently as before: its answer carries the real status.
func TestPeerNonStreamedRequestWaitsWithoutQueueLines(t *testing.T) {
	fastQueueEvents(t)
	f := newFakeLlama(t, 20*time.Millisecond)
	s := newLocalSvc(f)
	release := holdSlot(t, s, "ask")
	rec, done := peerPost(s, `{"messages":[]}`)
	time.Sleep(100 * time.Millisecond)
	release()
	<-done
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "qs-queue") || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

// ---- the calling side: the plain turn's budget does not run while the peer holds the request in its queue ----

func peerRig(node string) *plainFailover {
	return &plainFailover{start: func(context.Context) (string, bool) { return node, false }}
}

// queuedPeerProv behaves like the stream of a peer's assistant: it reports a wait of `wait`, then (when run > 0) writes an answer after `run`, or (hold) runs until its context ends.
func queuedPeerProv(wait, run time.Duration, hold bool) *streamLLM {
	return &streamLLM{do: func(ctx context.Context, r llm.Request) (llm.Response, error) {
		r.OnQueue(llm.QueueNote{Waiting: true, Position: 1, WaitingFor: "summary", WaitedS: 0})
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
		r.OnQueue(llm.QueueNote{})
		if hold {
			<-ctx.Done()
			return llm.Response{}, ctx.Err()
		}
		select {
		case <-time.After(run):
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
		r.OnText("The answer.")
		return llm.Response{Text: "The answer.", OutputTokens: 3}, nil
	}}
}

// Lab build 19: the question waited 180 s behind a summary on the peer and was charged for it. Here the budget is 400 ms and the peer queue holds the request for 900 ms: the answer arrives.
func TestPlainPeerQueueWaitIsNotChargedToTheRunBudget(t *testing.T) {
	shortPlainTimes(t, 400*time.Millisecond, 5*time.Second, time.Second)
	prov := queuedPeerProv(900*time.Millisecond, 100*time.Millisecond, false)
	ag := plainAgent("en", prov)
	ag.failover = peerRig("node-1")
	var events []chatEvent
	ag.emit = func(e chatEvent) { events = append(events, e) }
	jc := newJobCtl()
	jc.queueMax = 10 * time.Second
	var queued, thinking int
	jc.onQueue = func(q queueInfo) {
		if q.Done {
			thinking++
		} else {
			queued++
		}
	}
	ans, err := ag.runPlain(withJobCtl(context.Background(), jc), prov, plainQ, chatAnswer{})
	if err != nil || ans.Text != "The answer." || ag.plainOutcome != "" {
		t.Fatalf("err=%v text=%q outcome=%q", err, ans.Text, ag.plainOutcome)
	}
	if w, to := jc.queueStats(); w < 800*time.Millisecond || to != "" || queued == 0 || thinking != 1 {
		t.Fatalf("waited %v timeout %q queued=%d done=%d", w, to, queued, thinking)
	}
}

// The wait in the peer's queue has its own bound: the turn ends with the queue text (never "too slow"), the outcome is queue_timeout, the stats say what it waited for, no failover.
func TestPlainPeerQueueWaitIsBounded(t *testing.T) {
	shortPlainTimes(t, 400*time.Millisecond, 5*time.Second, time.Second)
	prov := &streamLLM{do: func(ctx context.Context, r llm.Request) (llm.Response, error) {
		r.OnQueue(llm.QueueNote{Waiting: true, Position: 1, WaitingFor: "summary"})
		<-ctx.Done()
		return llm.Response{}, ctx.Err()
	}}
	other := answerProv("from another node")
	for _, lang := range []string{"en", "tr"} {
		ag := plainAgent(lang, prov)
		ag.failover = &plainFailover{start: func(context.Context) (string, bool) { return "node-1", false },
			peer: func(context.Context, string) (llm.Provider, string, bool) { return other, "node-3", true }}
		jc := newJobCtl()
		jc.queueMax = 200 * time.Millisecond
		started := time.Now()
		_, err := ag.runPlain(withJobCtl(context.Background(), jc), prov, plainQ, chatAnswer{})
		l := locOfErr(err)
		if err == nil || time.Since(started) > 3*time.Second || ag.plainOutcome != "queue_timeout" || len(other.reqs) != 0 {
			t.Fatalf("%s: err=%v outcome=%q after %v", lang, err, ag.plainOutcome, time.Since(started))
		}
		if !strings.Contains(l.EN, "waited") || !strings.Contains(l.EN, "never started") || !strings.Contains(l.EN, "AI summary") || strings.Contains(l.EN, "too slow") ||
			!strings.Contains(l.TR, "hiç başlayamadı") || !strings.Contains(l.TR, "özeti") {
			t.Fatalf("text: %q / %q", l.EN, l.TR)
		}
		// Build 20: the text names the node whose model was busy (the peer the turn was routed to: node-1).
		if !strings.Contains(l.EN, "node-1") || !strings.Contains(l.TR, "node-1") {
			t.Fatalf("the text must name the node: %q / %q", l.EN, l.TR)
		}
		if w, to := jc.queueStats(); to != "summary" || w < 150*time.Millisecond {
			t.Fatalf("stats %v %q", w, to)
		}
	}
}

// The model on the peer takes its turn and then does not finish in its own budget: the text says it was routed to that node, how long the model had and how long the question waited before.
func TestPlainPeerBudgetTextNamesTheNodeAndTheQueueTime(t *testing.T) {
	shortPlainTimes(t, time.Second, 5*time.Second, time.Second)
	for _, lang := range []string{"en", "tr"} {
		prov := queuedPeerProv(300*time.Millisecond, 0, true)
		ag := plainAgent(lang, prov)
		ag.failover = peerRig("node-1")
		jc := newJobCtl()
		jc.queueMax = 10 * time.Second
		ans, err := ag.runPlain(withJobCtl(context.Background(), jc), prov, plainQ, chatAnswer{})
		if err != nil || ag.plainOutcome != "budget" || strings.Contains(ans.Text, "this server") || strings.Contains(ans.Text, "bu sunucuda") || !strings.Contains(ans.Text, "node-1") {
			t.Fatalf("%s: err=%v outcome=%q text=%q", lang, err, ag.plainOutcome, ans.Text)
		}
		if lang == "en" && (!strings.Contains(ans.Text, "routed to node-1") || !strings.Contains(ans.Text, "within 1 s")) {
			t.Fatalf("%q", ans.Text)
		}
		if lang == "tr" && (!strings.Contains(ans.Text, "node-1 düğümüne yönlendirildi") || !strings.Contains(ans.Text, "1 sn içinde")) {
			t.Fatalf("%q", ans.Text)
		}
	}
}

func TestPlainTooSlowOnTexts(t *testing.T) {
	for _, c := range []struct {
		lang, node string
		local      bool
		waited     time.Duration
		want       []string
		not        []string
	}{
		{"en", "", false, 0, []string{"too slow on this server"}, nil},
		{"en", "node-2", true, 0, []string{"on node-2 did not finish this answer within 180 s"}, []string{"this server", "waited"}},
		{"en", "node-1", false, 95 * time.Second, []string{"routed to node-1", "within 180 s", "waited 95 s in the queue behind another request"}, []string{"this server"}},
		{"tr", "node-2", true, 0, []string{"node-2 düğümündeki yerel model", "180 sn içinde bitiremedi"}, []string{"bu sunucuda", "kuyrukta"}},
		{"tr", "node-1", false, 95 * time.Second, []string{"node-1 düğümüne yönlendirildi", "95 sn kuyrukta bekledi"}, []string{"bu sunucuda"}},
	} {
		got := plainTooSlowOn(c.lang, c.node, c.local, 180*time.Second, c.waited)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%+v lacks %q: %s", c, w, got)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%+v has %q: %s", c, w, got)
			}
		}
	}
}
