// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

// openAICompat are the providers that speak the OpenAI Chat Completions format: OpenAI, Azure OpenAI, Azure AI Foundry (model inference),
// Mistral, OpenAI-compatible servers (vLLM, LM Studio, LiteLLM...) and Ollama (/v1).
type openAICompat struct {
	cfg    Config
	hc     *http.Client
	base   string // .../v1 or the Azure deployment/Foundry base
	query  string // Azure api-version
	bearer bool   // Authorization: Bearer
	azure  bool   // api-key header
	// reasoningAware: for thinking models such as o1/o3/o4/gpt-5, max_completion_tokens is used and temperature is not sent.
	reasoningAware bool
	// token: Azure Entra ID / managed identity token (nil: API key).
	token tokenSource
}

var reasoningModelRE = regexp.MustCompile(`(?i)(^|[/:._-])(o[1-9]|gpt-5)`)

func (p *openAICompat) url(path string) string {
	u := p.base + path
	if p.query != "" {
		u += "?" + p.query
	}
	return u
}

func (p *openAICompat) auth(ctx context.Context, req *http.Request) error {
	switch {
	case p.token != nil:
		tok, err := p.token.get(ctx)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	case p.cfg.APIKey == "":
	case p.azure:
		req.Header.Set("api-key", p.cfg.APIKey)
	case p.bearer:
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	applyHeaders(req, p.cfg)
	for k, v := range requestHeadersOf(ctx) {
		req.Header.Set(k, v)
	}
	return nil
}

// oaiOpts are the body options of an attempt; if the server rejects a parameter the next attempt drops it.
type oaiOpts struct {
	completionTokens bool // max_tokens yerine max_completion_tokens
	noTemperature    bool
	schemaInPrompt   bool // the schema is in the system prompt instead of response_format
}

func (p *openAICompat) Chat(ctx context.Context, r Request) (Response, error) {
	o := oaiOpts{}
	reasoning := p.reasoningAware && reasoningModelRE.MatchString(p.cfg.Model)
	if reasoning {
		o.completionTokens, o.noTemperature = true, true
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		resp, err := p.chatOnce(ctx, r, o, reasoning)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		he, ok := err.(*HTTPError)
		if !ok || (he.Status != 400 && he.Status != 422) {
			return Response{}, err
		}
		b := strings.ToLower(he.Body)
		switch {
		case !o.completionTokens && strings.Contains(b, "max_tokens") && strings.Contains(b, "max_completion_tokens"):
			o.completionTokens = true
		case !o.noTemperature && strings.Contains(b, "temperature"):
			o.noTemperature = true
		case !o.schemaInPrompt && len(r.JSONSchema) > 0 && (strings.Contains(b, "response_format") || strings.Contains(b, "json_schema") || strings.Contains(b, "structured")):
			o.schemaInPrompt = true
		default:
			return Response{}, err
		}
	}
	return Response{}, lastErr
}

func (p *openAICompat) chatOnce(ctx context.Context, r Request, o oaiOpts, reasoning bool) (Response, error) {
	system := r.System
	if len(r.JSONSchema) > 0 && o.schemaInPrompt {
		system += schemaInstruction(r.JSONSchema)
	}
	msgs := make([]map[string]string, 0, len(r.Messages)+1)
	if system != "" {
		msgs = append(msgs, map[string]string{"role": "system", "content": system})
	}
	for _, m := range r.Messages {
		msgs = append(msgs, map[string]string{"role": m.Role, "content": m.Content})
	}
	body := map[string]any{"messages": msgs}
	// On Azure OpenAI the model is in the deployment's address; on the others it is in the body.
	if !(p.cfg.Kind == AzureOpenAI) && p.cfg.Model != "" {
		body["model"] = p.cfg.Model
	}
	if r.MaxTokens > 0 {
		if o.completionTokens {
			n := r.MaxTokens
			if reasoning {
				n += 4096 // thinking allowance: the visible answer comes after the thinking tokens
			}
			body["max_completion_tokens"] = n
		} else {
			body["max_tokens"] = r.MaxTokens
		}
	}
	if !o.noTemperature {
		body["temperature"] = r.Temperature
	}
	if r.Seed != nil {
		body["seed"] = *r.Seed
	}
	if r.RepeatPenalty > 1 && p.cfg.Kind == Custom { // llama.cpp-compatible servers only: OpenAI and Azure would refuse the field
		body["repeat_penalty"] = r.RepeatPenalty
	}
	if len(r.JSONSchema) > 0 && !o.schemaInPrompt {
		name := or(r.SchemaName, "result")
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": name, "schema": r.JSONSchema}}
	}
	if r.OnText != nil && len(r.JSONSchema) == 0 {
		return p.chatStream(ctx, r, body)
	}
	raw, err := p.do(ctx, http.MethodPost, p.url("/chat/completions"), body)
	if err != nil {
		return Response{}, err
	}
	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content json.RawMessage `json:"content"`
				Refusal string          `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
		Timings *Timings `json:"timings"` // llama.cpp server only
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Response{}, fmt.Errorf("yanıt çözülemedi: %v", err)
	}
	if len(out.Choices) == 0 {
		return Response{}, fmt.Errorf("yanıtta seçenek yok: %s", trunc(string(raw), 200))
	}
	ch := out.Choices[0]
	text := contentText(ch.Message.Content)
	if text == "" {
		switch {
		case ch.Message.Refusal != "":
			return Response{}, fmt.Errorf("model yanıtlamayı reddetti: %s", trunc(ch.Message.Refusal, 200))
		case ch.FinishReason == "length":
			return Response{}, fmt.Errorf("%w: cevap jeton sınırına takıldı (boş)", ErrEmptyAnswer)
		}
		return Response{}, fmt.Errorf("%w (finish_reason=%s)", ErrEmptyAnswer, ch.FinishReason)
	}
	if len(r.JSONSchema) > 0 {
		text = ExtractJSON(text)
	}
	return Response{Text: text, Model: or(out.Model, p.cfg.Model), InputTokens: out.Usage.PromptTokens, OutputTokens: out.Usage.CompletionTokens,
		Truncated: ch.FinishReason == "length", Timings: out.Timings}, nil
}

// contentText: the content can be a string or [{type:text,text:...}] parts (some compatible servers).
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, pt := range parts {
			if pt.Type == "" || pt.Type == "text" || pt.Type == "output_text" {
				b.WriteString(pt.Text)
			}
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

// nonChatRE: models in the list that are not chat models (embedding, audio, image, moderation) are not shown.
var nonChatRE = regexp.MustCompile(`(?i)(embed|tts|whisper|dall-e|moderation|transcribe|audio|realtime|image|ocr|babbage|davinci)`)

func (p *openAICompat) Models(ctx context.Context) ([]string, error) {
	if p.cfg.Kind == AzureOpenAI || p.cfg.Kind == AzureFoundry {
		return nil, ErrListUnsupported
	}
	raw, err := p.do(ctx, http.MethodGet, p.url("/models"), nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("model listesi çözülemedi: %v", err)
	}
	ids := make([]string, 0, len(out.Data))
	for _, d := range out.Data {
		if d.ID != "" && !nonChatRE.MatchString(d.ID) {
			ids = append(ids, d.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

func (p *openAICompat) do(ctx context.Context, method, u string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := p.auth(ctx, req); err != nil {
		return nil, err
	}
	return doHTTP(p.hc, req)
}

// doHTTP sends the request; turns anything other than 2xx into an HTTPError. At most 4 MiB of the body is read.
func doHTTP(hc *http.Client, req *http.Request) ([]byte, error) {
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &HTTPError{Status: resp.StatusCode, Body: errorBody(raw)}
	}
	return raw, nil
}

// errorBody: extracts the message field from providers' error bodies ({"error":{"message":...}}, {"message":...}); if absent the raw body (truncated).
func errorBody(raw []byte) string {
	var e struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if len(e.Error) > 0 {
			var inner struct {
				Message string `json:"message"`
				Code    any    `json:"code"`
			}
			if json.Unmarshal(e.Error, &inner) == nil && inner.Message != "" {
				return trunc(inner.Message, 400)
			}
			var s string
			if json.Unmarshal(e.Error, &s) == nil && s != "" {
				return trunc(s, 400)
			}
		}
		if e.Message != "" {
			return trunc(e.Message, 400)
		}
	}
	return trunc(string(raw), 400)
}

// tokenSource gives the bearer token of Azure Entra ID / managed identity sign-in (the Enterprise build implements it; nil: API key).
type tokenSource interface {
	get(ctx context.Context) (string, error)
}

// chatStream is chatOnce with "stream": true: the answer arrives as server-sent events; every text piece goes to r.OnText. OnText returning false stops reading (the text so far is the answer).
// A read error after some text (the caller's time budget ran out, the connection dropped) is returned as the error: the caller kept what OnText got.
func (p *openAICompat) chatStream(ctx context.Context, r Request, body map[string]any) (Response, error) {
	body["stream"] = true
	body["stream_options"] = map[string]any{"include_usage": true}
	b, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url("/chat/completions"), bytes.NewReader(b))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if err := p.auth(ctx, req); err != nil {
		return Response{}, err
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return Response{}, &HTTPError{Status: resp.StatusCode, Body: errorBody(raw)}
	}
	var text strings.Builder
	out := Response{Model: p.cfg.Model}
	finish := ""
	br := bufio.NewReaderSize(resp.Body, 64<<10)
read:
	for {
		line, rerr := br.ReadString('\n')
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, QueueMarker) {
			if n, ok := ParseQueueNote(line); ok {
				if n.Stopped { // the peer's administrator stopped the request: the answer so far is not an answer
					return Response{}, &StoppedError{By: n.By}
				}
				if r.OnQueue != nil {
					r.OnQueue(n)
				}
			}
		}
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				break read
			}
			var ch struct {
				Model   string `json:"model"`
				Choices []struct {
					FinishReason string `json:"finish_reason"`
					Delta        struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
				Usage struct {
					PromptTokens     int `json:"prompt_tokens"`
					CompletionTokens int `json:"completion_tokens"`
				} `json:"usage"`
				Timings *Timings `json:"timings"`
			}
			if json.Unmarshal([]byte(data), &ch) == nil {
				if ch.Model != "" {
					out.Model = ch.Model
				}
				if ch.Usage.PromptTokens > 0 || ch.Usage.CompletionTokens > 0 {
					out.InputTokens, out.OutputTokens = ch.Usage.PromptTokens, ch.Usage.CompletionTokens
				}
				if ch.Timings != nil {
					out.Timings = ch.Timings
				}
				for _, c := range ch.Choices {
					if c.FinishReason != "" {
						finish = c.FinishReason
					}
					if c.Delta.Content != "" {
						text.WriteString(c.Delta.Content)
						if !r.OnText(c.Delta.Content) {
							break read
						}
					}
				}
			}
		}
		if rerr != nil {
			if rerr != io.EOF {
				return Response{}, rerr
			}
			break
		}
	}
	out.Text = strings.TrimSpace(text.String())
	if out.Text == "" {
		return Response{}, fmt.Errorf("%w (finish_reason=%s)", ErrEmptyAnswer, finish)
	}
	out.Truncated = finish == "length"
	return out, nil
}
