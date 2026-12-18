// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

const staleOKBody = `{"choices":[{"message":{"content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`

// closeFirst serves a test model server whose first N requests are cut off with no response byte (a kept-alive connection the server closed), then answers normally. It counts the requests it saw.
func closeFirst(t *testing.T, n int32, partial bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var seen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen.Add(1) <= n {
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			if partial { // response bytes arrive, then the connection dies
				_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 500\r\nContent-Type: application/json\r\n\r\n{\"choices\"")
				_ = buf.Flush()
			}
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(staleOKBody))
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func staleChat(t *testing.T, srv *httptest.Server, wrap bool) (Response, error) {
	t.Helper()
	hc := srv.Client()
	if wrap {
		hc = WithStaleRetry(hc)
	}
	p, err := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "m", HTTPClient: hc})
	if err != nil {
		t.Fatal(err)
	}
	return p.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "hi"}}})
}

// The first request is closed before any response byte: the local client sends it once more on a fresh connection and the caller gets the answer.
func TestWithStaleRetryRepeatsARequestClosedBeforeAnyResponseByte(t *testing.T) {
	srv, seen := closeFirst(t, 1, false)
	resp, err := staleChat(t, srv, true)
	if err != nil {
		t.Fatalf("the retry should have answered: %v", err)
	}
	if resp.Text != "hello" || seen.Load() != 2 {
		t.Fatalf("text %q after %d requests; want hello after 2", resp.Text, seen.Load())
	}
}

// Without the wrapper the same server fails the call with the bare EOF the lab showed (the control of the test above).
func TestWithoutStaleRetryTheClosedRequestFails(t *testing.T) {
	srv, seen := closeFirst(t, 1, false)
	if _, err := staleChat(t, srv, false); err == nil || seen.Load() != 1 {
		t.Fatalf("err %v after %d requests; want an EOF error after 1", err, seen.Load())
	}
}

// Only one repeat: a server that keeps closing the connection fails the call after the second request.
func TestWithStaleRetryRepeatsOnlyOnce(t *testing.T) {
	srv, seen := closeFirst(t, 5, false)
	if _, err := staleChat(t, srv, true); err == nil || seen.Load() != 2 {
		t.Fatalf("err %v after %d requests; want an error after exactly 2", err, seen.Load())
	}
}

// Never after response bytes were received: a connection that dies in the middle of the answer is returned as it is, the request is not sent again.
func TestWithStaleRetryNeverRepeatsAfterResponseBytes(t *testing.T) {
	srv, seen := closeFirst(t, 1, true)
	if _, err := staleChat(t, srv, true); err == nil || seen.Load() != 1 {
		t.Fatalf("err %v after %d requests; want the error after 1 (no retry)", err, seen.Load())
	}
}

// A request whose context was cancelled is not repeated.
func TestWithStaleRetryDoesNotRepeatACancelledRequest(t *testing.T) {
	srv, seen := closeFirst(t, 1, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p, _ := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "m", HTTPClient: WithStaleRetry(srv.Client())})
	if _, err := p.Chat(ctx, Request{Messages: []Message{{Role: "user", Content: "hi"}}}); err == nil || seen.Load() > 1 {
		t.Fatalf("err %v after %d requests", err, seen.Load())
	}
}
