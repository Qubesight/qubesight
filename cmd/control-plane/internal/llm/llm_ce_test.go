// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package llm

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

// The Community build talks to a local model only (OpenAI-compatible protocol with an own base address); the external providers are Enterprise.
func TestCommunityBuildRefusesExternalProviders(t *testing.T) {
	for _, k := range []Kind{OpenAI, Anthropic, AzureOpenAI, AzureFoundry, Gemini, Mistral, Bedrock} {
		_, err := New(Config{Kind: k, APIKey: "x", Model: "m", BaseURL: "https://example.invalid", Region: "eu-central-1"})
		if !errors.Is(err, ErrConfig) {
			t.Errorf("%s: want ErrConfig, got %v", k, err)
		}
	}
}

func TestCommunityBuildSpeaksToALocalOpenAICompatibleModel(t *testing.T) {
	srv, c := server(t, func(c *captured, w http.ResponseWriter, r *http.Request) {
		c.add(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"merhaba"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1}}`))
	})
	p, err := New(Config{Kind: Custom, BaseURL: srv.URL + "/v1", Model: "gemma"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.Chat(context.Background(), Request{System: "s", Messages: []Message{{Role: "user", Content: "hi"}}, MaxTokens: 16})
	if err != nil || out.Text != "merhaba" {
		t.Fatalf("local chat: %q %v", out.Text, err)
	}
	if len(c.reqs) != 1 || c.reqs[0].URL.Path != "/v1/chat/completions" {
		t.Fatalf("request: %+v", c.reqs)
	}
}
