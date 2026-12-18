// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sse(w http.ResponseWriter, lines ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, l := range lines {
		fmt.Fprintf(w, "data: %s\n\n", l)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// A request with OnText is streamed: the body asks for it, every piece reaches OnText, the sampling parameter goes out for the llama.cpp-compatible kind only.
func TestStreamingChatReadsPiecesAndSendsRepeatPenaltyToCustomOnly(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &captured{}
		body = c.add(r)
		sse(w, `{"model":"m","choices":[{"delta":{"content":"Hel"}}]}`, `{"choices":[{"delta":{"content":"lo."},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":2},"timings":{"predicted_n":2}}`, `[DONE]`)
	}))
	defer srv.Close()
	p, err := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	resp, err := p.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}, MaxTokens: 300, RepeatPenalty: 1.1,
		OnText: func(d string) bool { got = append(got, d); return true }})
	if err != nil || resp.Text != "Hello." || strings.Join(got, "|") != "Hel|lo." || resp.InputTokens != 11 || resp.OutputTokens != 2 || resp.Timings == nil || resp.Truncated {
		t.Fatalf("resp=%+v err=%v pieces=%v", resp, err, got)
	}
	if body["stream"] != true || body["repeat_penalty"] != 1.1 || body["max_tokens"] != float64(300) {
		t.Fatalf("body: %v", body)
	}
	// OpenAI proper never gets the llama.cpp-only field (this build may not have the OpenAI adapter at all).
	if p2, err := New(Config{Kind: OpenAI, APIKey: "k", BaseURL: srv.URL + "/v1", Model: "gpt"}); err == nil {
		body = nil
		_, _ = p2.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}, RepeatPenalty: 1.1})
		if body != nil && body["repeat_penalty"] != nil {
			t.Fatalf("repeat_penalty must not go to OpenAI: %v", body)
		}
	}
}

// OnText returning false stops the stream; the text so far is the answer. A request without OnText is not streamed.
func TestStreamingChatStopsWhenOnTextSaysSo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"one. "}}]}`, `{"choices":[{"delta":{"content":"two. "}}]}`, `{"choices":[{"delta":{"content":"three."}}]}`, `[DONE]`)
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "m"})
	n := 0
	resp, err := p.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}, OnText: func(string) bool { n++; return n < 2 }})
	if err != nil || resp.Text != "one. two." {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

// The caller's deadline ends a stream that is still writing: the error comes back, and OnText has already seen every piece.
func TestStreamingChatDeadlineKeepsWhatWasWritten(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"half an answer"}}]}`)
		<-r.Context().Done()
	}))
	defer srv.Close()
	p, _ := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "m"})
	ctx, cancel := context.WithCancel(context.Background())
	var seen strings.Builder
	_, err := p.Chat(ctx, Request{Messages: []Message{{Role: "user", Content: "hi"}}, OnText: func(d string) bool { seen.WriteString(d); cancel(); return true }})
	if err == nil || seen.String() != "half an answer" {
		t.Fatalf("err=%v seen=%q", err, seen.String())
	}
}

// A peer's queue notes (comment lines in the stream) reach OnQueue; the pieces of text are not affected.
func TestStreamingChatReportsQueueNotes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": qs-queue wait 2 summary 7\n\n: qs-queue wait 1 summary 9\n\n: qs-queue done\n\n")
		sse(w, `{"choices":[{"delta":{"content":"Hi."},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer srv.Close()
	p, err := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	var notes []QueueNote
	resp, err := p.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}, OnText: func(string) bool { return true }, OnQueue: func(n QueueNote) { notes = append(notes, n) }})
	if err != nil || resp.Text != "Hi." || len(notes) != 3 {
		t.Fatalf("resp=%+v err=%v notes=%+v", resp, err, notes)
	}
	if !notes[0].Waiting || notes[0].Position != 2 || notes[0].WaitingFor != "summary" || notes[0].WaitedS != 7 || notes[1].Position != 1 || notes[2].Waiting {
		t.Fatalf("notes: %+v", notes)
	}
	for _, bad := range []string{": qs-queue wait x summary 1", ": qs-queue wait 1 summary", ": qs-queue later", "data: x"} {
		if _, ok := ParseQueueNote(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
}

// The turn's deadline reaches the model server's request: a server that never answers (a CPU model chewing a 15,000-token prompt) and one that stalls in the middle of a stream both end with
// the context, within the time of the context (lab build 19: a chat turn ran 778 s past its budget).
func TestChatStopsAtTheContextDeadlineForEveryRequestShape(t *testing.T) {
	stall := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body["model"] {
		case "silent": // no response head at all
			select {
			case <-stall:
			case <-r.Context().Done():
			}
		case "midstream": // one piece, then nothing
			sse(w, `{"choices":[{"delta":{"content":"Hel"}}]}`)
			select {
			case <-stall:
			case <-r.Context().Done():
			}
		}
	}))
	defer srv.Close()
	defer close(stall)
	for _, c := range []struct {
		model  string
		stream bool
	}{{"silent", false}, {"silent", true}, {"midstream", true}} {
		p, err := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: c.model})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		req := Request{Messages: []Message{{Role: "user", Content: "hi"}}}
		if c.stream {
			req.OnText = func(string) bool { return true }
		}
		started := time.Now()
		_, err = p.Chat(ctx, req)
		cancel()
		if err == nil || time.Since(started) > 2*time.Second {
			t.Errorf("%s stream=%v: err=%v after %v", c.model, c.stream, err, time.Since(started))
		}
	}
}
