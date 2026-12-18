// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/llm"
)

// closedAddr is a TCP address nothing listens on: a dial to it is refused at once.
func closedAddr(t testing.TB) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	_ = l.Close()
	return a
}

// refusingClient dials the closed address whatever host the URL names (the local assistant's service name does not resolve on a test machine) and counts the dials.
func refusingClient(t testing.TB, dials *atomic.Int64) *http.Client {
	addr := closedAddr(t)
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}}}
}

func routeChatReq() llm.Request {
	return llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}, MaxTokens: 16}
}

func TestLocalStoppedClassifiesTheFailures(t *testing.T) {
	post := func(err error) error {
		return &url.Error{Op: "Post", URL: "http://assistant:8080/v1/chat/completions", Err: err}
	}
	var dials atomic.Int64
	_, refused := refusingClient(t, &dials).Get("http://assistant:8080/health")
	if !localStopped(refused) {
		t.Fatalf("connection refused is a stopped server: %v", refused)
	}
	for name, err := range map[string]error{
		"reset":        post(syscall.ECONNRESET),
		"no route":     post(syscall.EHOSTUNREACH),
		"net down":     post(syscall.ENETUNREACH),
		"broken pipe":  post(syscall.EPIPE),
		"closed":       post(io.EOF),
		"unexpected":   post(io.ErrUnexpectedEOF),
		"no such host": post(&net.DNSError{Err: "no such host", Name: "assistant", IsNotFound: true}),
	} {
		if !localStopped(err) {
			t.Fatalf("%s must count as a stopped server: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"nil":                nil,
		"timeout":            post(&net.DNSError{Err: "i/o timeout", IsTimeout: true}),
		"plain EOF (a body)": io.ErrUnexpectedEOF,
		"http 500":           &llm.HTTPError{Status: 500},
		"cancelled":          context.Canceled,
		"other":              post(errors.New("tls: bad certificate")),
	} {
		if localStopped(err) {
			t.Fatalf("%s must not count as a stopped server: %v", name, err)
		}
	}
}

// Single server (no peer): the user gets the two-language message with the node name, never the dial error; the dial error goes to the log.
func TestStoppedLocalModelAnswersWithAClearMessageWithoutAPeer(t *testing.T) {
	t.Setenv("QUBESIGHT_CLUSTER", "")
	t.Setenv("QUBESIGHT_NODE_NAME", "node-2")
	var dials atomic.Int64
	s := &AssistantService{client: refusingClient(t, &dials)}
	s.settings, s.loadedAt = assistantSettings{Key: "k"}, time.Now().Add(time.Hour)
	_, err := s.localLLM(context.Background()).Chat(context.Background(), routeChatReq())
	if !errors.Is(err, errAssistantUnavailable) {
		t.Fatalf("the caller's fall-back rules key on errAssistantUnavailable: %v", err)
	}
	var le *locErr
	if !errors.As(err, &le) {
		t.Fatalf("%T %v", err, err)
	}
	for _, want := range []string{"the local model stopped on node-2", "out of memory", "lower the context or raise the assistant's memory limit"} {
		if !strings.Contains(le.en, want) {
			t.Fatalf("EN lacks %q: %s", want, le.en)
		}
	}
	if !strings.Contains(le.tr, "node-2 düğümünde") || !strings.Contains(le.tr, "bellek") {
		t.Fatalf("TR: %s", le.tr)
	}
	for _, raw := range []string{"dial tcp", "connection refused", "127.0.0.1", "Post"} {
		if strings.Contains(le.en, raw) || strings.Contains(le.tr, raw) {
			t.Fatalf("the raw error leaked (%q): %s | %s", raw, le.en, le.tr)
		}
	}
	if dials.Load() != 1 {
		t.Fatalf("with no other route the request is not repeated: %d dials", dials.Load())
	}
}

// Requests to an address from the environment (or the settings) are not this rule's: they fail as before (raw error, no marking).
func TestRouteRuleLeavesConfiguredAddressesAlone(t *testing.T) {
	var dials atomic.Int64
	s := &AssistantService{client: refusingClient(t, &dials), envURL: "http://elsewhere:8080"}
	s.settings, s.loadedAt = assistantSettings{Key: "k"}, time.Now().Add(time.Hour)
	_, err := s.localLLM(context.Background()).Chat(context.Background(), routeChatReq())
	if err == nil || strings.Contains(err.Error(), "bu düğümde") || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("%v", err)
	}
	if dials.Load() != 1 {
		t.Fatalf("%d dials", dials.Load())
	}
}
