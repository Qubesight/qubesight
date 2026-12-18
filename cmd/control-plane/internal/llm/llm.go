// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package llm connects to large language model providers through a single interface: OpenAI, Anthropic, Azure OpenAI, Azure AI Foundry,
// Google Gemini, Mistral, AWS Bedrock, any OpenAI-compatible server and Ollama.
//
// The package is transport only: interpreting the prompt, the schema and the result is the caller's job. Secret values (API key, AWS secret key) arrive
// as plain text in Config; storing and encrypting them is the caller's job. Error messages carry at most a few hundred characters of the remote server's response
// body and never contain the request header (the key).
package llm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Kind is the provider type.
type Kind string

const (
	OpenAI       Kind = "openai"
	Anthropic    Kind = "anthropic"
	AzureOpenAI  Kind = "azure_openai"
	AzureFoundry Kind = "azure_foundry"
	Gemini       Kind = "gemini"
	Mistral      Kind = "mistral"
	Bedrock      Kind = "bedrock"
	Custom       Kind = "openai_compatible"
	Ollama       Kind = "ollama"
)

// Kinds is the on-screen order of the supported types.
var Kinds = []Kind{OpenAI, Anthropic, AzureOpenAI, AzureFoundry, Gemini, Mistral, Bedrock, Custom, Ollama}

// Valid says whether the type is supported.
func (k Kind) Valid() bool {
	for _, x := range Kinds {
		if x == k {
			return true
		}
	}
	return false
}

// Config is a provider connection.
type Config struct {
	Kind Kind
	// BaseURL: for OpenAI/Anthropic/Gemini/Mistral the public address if left empty; for Azure OpenAI the resource address
	// (https://<name>.openai.azure.com); for Azure AI Foundry the inference address (https://<name>.services.ai.azure.com/models); for Ollama the server
	// (http://host:11434); for an OpenAI-compatible server the base address including /v1. On Bedrock an optional endpoint (VPC endpoint).
	BaseURL string
	// APIKey: on Bedrock, if set it is used as a Bedrock API key (Bearer); if empty, SigV4 signing.
	APIKey string
	// Model: model ID; on Azure OpenAI the deployment name; on Bedrock the model or inference profile ID.
	Model      string
	APIVersion string // Azure
	Region     string // Bedrock
	// AWS identity (Bedrock, when APIKey is empty). If AccessKeyID is empty the environment/instance role chain is used.
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	// CACertPEM: extra root certificates for servers signed by an internal CA (OpenAI-compatible / Ollama).
	CACertPEM string
	Timeout   time.Duration
	// If HTTPClient is given (test), Timeout/CACertPEM are ignored.
	HTTPClient *http.Client

	// Headers: extra headers added to every request (checked with ValidateHeaders; written after the identity header).
	Headers map[string]string
	// WorkspaceID: Anthropic (anthropic-workspace-id). Organization / Project: OpenAI ve OpenAI uyumlu (OpenAI-Organization / OpenAI-Project).
	WorkspaceID, Organization, Project string
	// AzureAuth: Azure OpenAI / AI Foundry identity: key (API key, default) | entra (service principal) | managed_identity (IMDS).
	AzureAuth                        string
	TenantID, ClientID, ClientSecret string
	AuthorityHost                    string // Entra address (default https://login.microsoftonline.com; for sovereign clouds)
	TokenURL, IMDSURL                string // test only: in place of the token endpoints
}

// Message is a message in the chat. Role: "user" or "assistant".
type Message struct {
	Role    string
	Content string
}

// Request is a single chat call.
type Request struct {
	System   string
	Messages []Message
	// If JSONSchema is set the response must be a single JSON object that conforms to this schema. If the provider can enforce the schema it is enforced (OpenAI
	// json_schema, Anthropic/Bedrock forced tool, Gemini responseJsonSchema); if it cannot, the schema is added to the system prompt.
	JSONSchema json.RawMessage
	SchemaName string
	// MaxTokens: upper limit for the visible answer. For thinking (reasoning) models the adapter adds a thinking allowance.
	MaxTokens   int
	Temperature float64
	// Seed: if set it goes into the OpenAI-compatible body as "seed" (llama.cpp and OpenAI support it; other adapters ignore it).
	// It is given only on local calls where a reproducible result is wanted (sensitive data assistant analysis, 2.0.105).
	Seed *int
	// AcceptToolCalls: if the model calls a tool with another name instead of the schema tool (new Claude models with tool choice "auto" can call
	// the tool names in the system prompt directly) the adapter does not return an error, it gives the calls in Response.ToolCalls. Only a caller that can turn these
	// calls into its own tool loop (the assistant chat) turns it on.
	AcceptToolCalls bool
	// OnText: if set, an OpenAI-compatible adapter streams the answer and calls OnText with every piece of text as it arrives; returning false stops the stream (the text so far is the answer). An adapter
	// that cannot stream ignores it and answers as usual. Only the built-in local model's plain answer sets it (it shows what was written when the time budget runs out and cuts a degenerate repeat).
	OnText func(delta string) bool `json:"-"`
	// RepeatPenalty (> 1): sent as "repeat_penalty" to a llama.cpp-compatible server (Kind Custom) only; every other adapter ignores it. Only the local plain answer sets it.
	RepeatPenalty float64 `json:"-"`
	// OnQueue (2.0.141, lab build 19): if set, a streamed request hears from the server when the request waits in a queue before it runs: a peer node's assistant that holds the request behind another
	// one sends the server-sent comment lines ": qs-queue wait <position> <waiting_for> <waited_s>" while it waits and ": qs-queue done" when the model takes it (QueueMarker). The caller stops its own time
	// budget for the wait. A server that does not send them (an older node, llama-server itself) never calls it.
	OnQueue func(QueueNote) `json:"-"`
}

// QueueMarker is the start of the comment line a peer's assistant sends while a streamed request waits in its queue (see Request.OnQueue).
const QueueMarker = ": qs-queue"

// QueueNote is one queue report of the server: Waiting=false means the wait is over.
type QueueNote struct {
	Waiting    bool
	Position   int
	WaitingFor string // summary | question | background | warmup | waking | request
	WaitedS    int
	// Stopped (2.0.141): the peer's administrator stopped the request (": qs-queue stopped <by>", by percent-escaped); By is the administrator's user name.
	Stopped bool
	By      string
}

// StoppedError is returned by a streamed request that the server side's administrator stopped (the QueueNote above).
type StoppedError struct{ By string }

func (e *StoppedError) Error() string {
	return "the request was stopped by an administrator (" + e.By + ")"
}

// ParseQueueNote reads a line of the form ": qs-queue wait <position> <waiting_for> <waited_s>" or ": qs-queue done".
func ParseQueueNote(line string) (QueueNote, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), QueueMarker)
	if !ok {
		return QueueNote{}, false
	}
	f := strings.Fields(rest)
	if len(f) == 1 && f[0] == "done" {
		return QueueNote{}, true
	}
	if len(f) == 2 && f[0] == "stopped" {
		by, err := url.PathUnescape(f[1])
		if err != nil {
			by = f[1]
		}
		return QueueNote{Stopped: true, By: by}, true
	}
	if len(f) != 4 || f[0] != "wait" {
		return QueueNote{}, false
	}
	pos, e1 := strconv.Atoi(f[1])
	w, e2 := strconv.Atoi(f[3])
	if e1 != nil || e2 != nil {
		return QueueNote{}, false
	}
	return QueueNote{Waiting: true, Position: pos, WaitingFor: f[2], WaitedS: w}, true
}

// ToolCall is a tool the model called other than the schema tool (name and JSON input).
type ToolCall struct {
	Name  string
	Input json.RawMessage
}

// Response is the model's answer. If JSONSchema was requested, Text is only the JSON object.
type Response struct {
	Text         string
	Model        string
	InputTokens  int
	OutputTokens int
	// Truncated: the model stopped at the token limit (finish_reason "length"); the text, a JSON answer in particular, may be cut.
	Truncated bool
	// ToolCalls: only when Request.AcceptToolCalls is on; the model's tool calls other than the schema tool (Text may be empty).
	ToolCalls []ToolCall
	// Timings: what a llama.cpp server reports about the call (prompt evaluation and generation speed); nil for every other provider.
	Timings *Timings
}

// Timings are llama-server's own measurements of one call ("timings" in the reply): PromptN tokens were evaluated (cached ones are not counted) at PromptPerSecond, PredictedN
// tokens were generated at PredictedPerSecond.
type Timings struct {
	PromptN            int     `json:"prompt_n"`
	PromptPerSecond    float64 `json:"prompt_per_second"`
	PredictedN         int     `json:"predicted_n"`
	PredictedPerSecond float64 `json:"predicted_per_second"`
}

// Provider is a provider adapter.
type Provider interface {
	Chat(ctx context.Context, req Request) (Response, error)
	// Models lists the models the account can use. A provider that does not support listing returns ErrListUnsupported.
	Models(ctx context.Context) ([]string, error)
}

var (
	// ErrListUnsupported: the provider does not give a model list (Azure deployments, Foundry); the model name is typed by hand.
	ErrListUnsupported = errors.New("model listesi bu sağlayıcıda desteklenmiyor")
	// ErrConfig: the configuration is missing or wrong.
	ErrConfig = errors.New("sağlayıcı yapılandırması eksik")
	// ErrEmptyAnswer: the provider was reached and a response came, but it contains no readable answer (empty text, unexpected block).
	ErrEmptyAnswer = errors.New("modelin cevabı okunamadı")
)

// HTTPError is the provider's non-2xx response.
type HTTPError struct {
	Status int
	Body   string // at most 400 characters
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body)
}

// Retryable: whether it is a transient error (rate limit, server error). The caller can use this when falling back to a backup model.
func (e *HTTPError) Retryable() bool { return e.Status == 429 || e.Status >= 500 }

// New builds an adapter according to the configuration.
func New(cfg Config) (Provider, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.Model = strings.TrimSpace(cfg.Model)
	if !cfg.Kind.Valid() {
		return nil, fmt.Errorf("%w: bilinmeyen sağlayıcı %q", ErrConfig, cfg.Kind)
	}
	if err := validateScopes(cfg); err != nil {
		return nil, err
	}
	if len(cfg.Headers) > 0 {
		h, _, err := ValidateHeaders(cfg.Headers)
		if err != nil {
			return nil, err
		}
		cfg.Headers = h
	}
	hc, err := httpClient(cfg)
	if err != nil {
		return nil, err
	}
	need := func(ok bool, what string) error {
		if !ok {
			return fmt.Errorf("%w: %s", ErrConfig, what)
		}
		return nil
	}
	p, err := build(cfg, hc, need)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func build(cfg Config, hc *http.Client, need func(bool, string) error) (Provider, error) {
	switch cfg.Kind {
	case Custom:
		return &openAICompat{cfg: cfg, hc: hc, base: cfg.BaseURL, bearer: true, reasoningAware: true}, need(cfg.BaseURL != "", "taban adres gerekli")
	case Ollama:
		base := or(cfg.BaseURL, "http://localhost:11434")
		if !strings.HasSuffix(base, "/v1") {
			base += "/v1"
		}
		return &openAICompat{cfg: cfg, hc: hc, base: base, bearer: true}, nil
	}
	return buildExternal(cfg, hc, need)
}

func or(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

func httpClient(cfg Config) (*http.Client, error) {
	if cfg.HTTPClient != nil {
		return cfg.HTTPClient, nil
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyFromEnvironment
	if pem := strings.TrimSpace(cfg.CACertPEM); pem != "" {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(pem)) {
			return nil, fmt.Errorf("%w: CA sertifikası PEM olarak okunamadı", ErrConfig)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Timeout: timeout, Transport: tr}, nil
}

// schemaInstruction is the sentence added to the system prompt for the path that cannot enforce the schema.
func schemaInstruction(schema json.RawMessage) string {
	return "\n\nRespond with only one JSON object (no prose, no code fences) that conforms to this JSON Schema:\n" + string(schema)
}

// ExtractJSON returns the first balanced JSON object in the text (code fences and leading/trailing text are dropped). If it finds none it returns the text trimmed.
func ExtractJSON(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(s, "```json"), "```"), "```")
	s = strings.TrimSpace(s)
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return s
	}
	depth, inStr, esc := 0, false, false
	for i := start; i < len(s); i++ {
		c := s[i]
		switch {
		case esc:
			esc = false
		case inStr && c == '\\':
			esc = true
		case c == '"':
			inStr = !inStr
		case inStr:
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth == 0 {
				return s[start : i+1]
			}
		}
	}
	return s[start:]
}

func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
