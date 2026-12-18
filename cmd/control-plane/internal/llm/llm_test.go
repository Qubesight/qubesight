// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package llm

import (
	"context"
	"encoding/json"

	"io"
	"net/http"
	"net/http/httptest"

	"strings"
	"sync"
	"testing"
)

var testSchema = json.RawMessage(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`)

type captured struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies []map[string]any
}

func (c *captured) add(r *http.Request) map[string]any {
	b, _ := io.ReadAll(r.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	c.mu.Lock()
	c.reqs = append(c.reqs, r)
	c.bodies = append(c.bodies, m)
	c.mu.Unlock()
	return m
}

func server(t *testing.T, h func(c *captured, w http.ResponseWriter, r *http.Request)) (*httptest.Server, *captured) {
	t.Helper()
	c := &captured{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h(c, w, r) }))
	t.Cleanup(s.Close)
	return s, c
}

func req() Request {
	return Request{System: "sys", Messages: []Message{{Role: "user", Content: "q"}}, JSONSchema: testSchema, SchemaName: "plan", MaxTokens: 100}
}

func TestOllamaAndModelsFilter(t *testing.T) {
	s, _ := server(t, func(c *captured, w http.ResponseWriter, r *http.Request) {
		c.add(r)
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(404)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"qwen3:8b"},{"id":"nomic-embed-text"},{"id":"gemma3:4b"}]}`)
	})
	p, err := New(Config{Kind: Ollama, BaseURL: s.URL})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := p.Models(context.Background())
	if err != nil || strings.Join(ids, ",") != "gemma3:4b,qwen3:8b" {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
}

func TestConfigValidation(t *testing.T) {
	cases := []Config{
		{Kind: "nope"},
		{Kind: OpenAI},
		{Kind: AzureOpenAI, BaseURL: "https://x.openai.azure.com", APIKey: "k"},
		{Kind: Bedrock, Model: "m"},
		{Kind: Custom},
		{Kind: Custom, BaseURL: "https://x", CACertPEM: "not a pem"},
	}
	for _, c := range cases {
		if p, err := New(c); err == nil || p != nil {
			t.Errorf("%+v: want error, got %v", c, err)
		}
	}
}

func TestExtractJSON(t *testing.T) {
	cases := map[string]string{
		"```json\n{\"a\":1}\n```":              `{"a":1}`,
		`Here: {"a":"}"} trailing`:             `{"a":"}"}`,
		`{"a":{"b":[1,2]},"c":"x\"y"} more {}`: `{"a":{"b":[1,2]},"c":"x\"y"}`,
		`no json`:                              `no json`,
	}
	for in, want := range cases {
		if got := ExtractJSON(in); got != want {
			t.Errorf("ExtractJSON(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateHeaders(t *testing.T) {
	out, warn, err := ValidateHeaders(map[string]string{"x-custom": "1", "authorization": "Bearer x"})
	if err != nil || out["X-Custom"] != "1" || len(warn) != 1 || warn[0] != "Authorization" {
		t.Fatalf("out=%v warn=%v err=%v", out, warn, err)
	}
	for _, bad := range []map[string]string{{"Host": "x"}, {"Content-Length": "1"}, {"Transfer-Encoding": "chunked"}, {"Proxy-Authorization": "x"},
		{"X-A": "a\r\nInjected: 1"}, {"bad header": "x"}, {"Connection": "close"}} {
		if _, _, err := ValidateHeaders(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if _, err := New(Config{Kind: OpenAI, APIKey: "k", Model: "m", WorkspaceID: "bad id!"}); err == nil {
		t.Fatal("bad scope id accepted")
	}
}

// Seed goes into the body only when given (local llama.cpp reproducibility, 2.0.105); if not given it is not sent.
func TestOpenAICompatibleSeedOnlyWhenSet(t *testing.T) {
	s, c := server(t, func(c *captured, w http.ResponseWriter, r *http.Request) {
		c.add(r)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"answer\":\"x\"}"}}]}`)
	})
	p, err := New(Config{Kind: Custom, BaseURL: s.URL + "/v1", Model: "gemma"})
	if err != nil {
		t.Fatal(err)
	}
	r := req()
	if _, err := p.Chat(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	seed := 7
	r.Seed, r.Temperature = &seed, 0
	if _, err := p.Chat(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.bodies[0]["seed"]; ok {
		t.Fatalf("seed sent without being set: %v", c.bodies[0])
	}
	if c.bodies[1]["seed"] != float64(7) || c.bodies[1]["temperature"] != float64(0) {
		t.Fatalf("seeded body = %v", c.bodies[1])
	}
}

// Recorded response shapes (claude-sonnet-5-5, tool choice "auto", lab 2026-11-23): the model may call a tool from the prompt directly instead of the schema tool,
// may call it together with text, or may return text only.
func anthropicAuto(t *testing.T, content string) (*captured, Provider) {
	t.Helper()
	s, c := server(t, func(c *captured, w http.ResponseWriter, r *http.Request) {
		m := c.add(r)
		if tc, ok := m["tool_choice"].(map[string]any); ok && tc["type"] == "tool" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"tool_choice: type \"tool\" and \"any\" are not supported for this model."}}`)
			return
		}
		_, _ = io.WriteString(w, `{"model":"claude-sonnet-5-5","stop_reason":"tool_use","content":`+content+`,"usage":{"input_tokens":9,"output_tokens":4}}`)
	})
	p, _ := New(Config{Kind: Anthropic, BaseURL: s.URL, APIKey: "ant-key", Model: "claude-sonnet-5-5"})
	return c, p
}

// llama-server's own timings reach the response (prompt evaluation and generation speed); other servers have none.
func TestOpenAICompatReadsLlamaTimings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2},` +
			`"timings":{"prompt_n":2900,"prompt_per_second":9.3,"predicted_n":60,"predicted_per_second":2.5}}`))
	}))
	defer srv.Close()
	p, err := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.Chat(context.Background(), Request{Messages: []Message{{Role: "user", Content: "x"}}})
	if err != nil || resp.Timings == nil || resp.Timings.PromptN != 2900 || resp.Timings.PromptPerSecond != 9.3 || resp.Timings.PredictedPerSecond != 2.5 {
		t.Fatalf("timings = %+v, err %v", resp.Timings, err)
	}
}
