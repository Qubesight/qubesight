// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/llm"
)

// schemaViolation is a small JSON-schema checker for the keywords the local step schema uses (type, enum, required, properties, additionalProperties:false,
// minLength, items, oneOf). It plays the part of the server's grammar: what it rejects, the server could not have generated.
func schemaViolation(schema map[string]any, v any, path string) string {
	if alts, ok := schema["oneOf"].([]any); ok {
		for _, a := range alts {
			if schemaViolation(a.(map[string]any), v, path) == "" {
				return ""
			}
		}
		return path + ": matches no alternative"
	}
	if enum, ok := schema["enum"].([]any); ok {
		for _, e := range enum {
			if fmt.Sprint(e) == fmt.Sprint(v) {
				return ""
			}
		}
		return fmt.Sprintf("%s: %v not in the enum", path, v)
	}
	if types, ok := schema["type"].([]any); ok { // a nullable property: "type":[T,"null"]
		for _, ty := range types {
			if ty == "null" {
				if v == nil {
					return ""
				}
				continue
			}
			one := map[string]any{}
			for k, x := range schema {
				one[k] = x
			}
			one["type"] = ty
			if schemaViolation(one, v, path) == "" {
				return ""
			}
		}
		return fmt.Sprintf("%s: %v matches none of the types", path, v)
	}
	switch schema["type"] {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return path + ": not an object"
		}
		props, _ := schema["properties"].(map[string]any)
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				if _, has := m[r.(string)]; !has {
					return path + ": missing required " + r.(string)
				}
			}
		}
		for k, x := range m {
			sub, known := props[k].(map[string]any)
			if !known {
				if ap, ok := schema["additionalProperties"].(bool); ok && !ap {
					return path + ": unexpected " + k
				}
				continue
			}
			if msg := schemaViolation(sub, x, path+"."+k); msg != "" {
				return msg
			}
		}
	case "string":
		s, ok := v.(string)
		if !ok {
			return path + ": not a string"
		}
		if n, ok := schema["minLength"].(float64); ok && float64(utf8.RuneCountInString(s)) < n {
			return path + ": too short"
		}
	case "integer", "number":
		if _, ok := v.(float64); !ok {
			return path + ": not a number"
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return path + ": not a boolean"
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return path + ": not an array"
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for i, x := range arr {
				if msg := schemaViolation(items, x, fmt.Sprintf("%s[%d]", path, i)); msg != "" {
					return msg
				}
			}
		}
	}
	return ""
}

func stepViolation(t *testing.T, schema json.RawMessage, text string) string {
	t.Helper()
	var s map[string]any
	if err := json.Unmarshal(schema, &s); err != nil {
		t.Fatalf("the step schema is not valid JSON: %v", err)
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return "not JSON: " + err.Error()
	}
	return schemaViolation(s, v, "$")
}

// syntheticTools: three tools shaped like the real ones (a required string, enums, the shared window, an array of objects).
func syntheticTools() []chatTool {
	win := `"from":{"type":"string","description":"Window start: RFC 3339 (2026-11-01T00:00:00Z) or YYYY-MM-DD; x"},"to":{"type":"string","description":"Window end"},"hours":{"type":"integer","minimum":1,"maximum":8760,"description":"Relative window. Default: last 24 hours."}`
	return []chatTool{
		{Name: "ask_activity", Description: "Answer a question about activity. Long prose that the local catalog drops. Example: x.", Schema: json.RawMessage(`{"type":"object","properties":{"question":{"type":"string","maxLength":500},"limit":{"type":"integer","minimum":1,"maximum":200,"description":"Sample events to return (default 50)."},` + win + `},"additionalProperties":false,"required":["question"]}`)},
		{Name: "security_events", Description: "The events behind one detection.", Schema: json.RawMessage(`{"type":"object","properties":{"key":{"type":"string","enum":["brute_force","sqli_probing"]},"grouped":{"type":"boolean"}},"additionalProperties":false,"required":["key"]}`)},
		{Name: "open_person_tickets", Description: "Propose tickets.", Schema: json.RawMessage(`{"type":"object","properties":{"alert_ids":{"type":"array","items":{"type":"integer"}},"accounts":{"type":"array","items":{"type":"object","properties":{"db_user":{"type":"string"},"note":{"type":"string"}}}}},"additionalProperties":false}`)},
		{Name: "list_reports", Description: "List reports.", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
	}
}

func TestLocalStepSchemaRequiresTheToolsRequiredArguments(t *testing.T) {
	schema := chatStepSchemaLocal(syntheticTools())
	step := func(calls string) string {
		return `{"action":"call_tools","calls":` + calls + `,"answer":"","reports":[],"verdict":"","confidence":""}`
	}
	ok := []string{
		step(`[{"tool":"ask_activity","arguments":{"question":"kaç olay?"}}]`),
		step(`[{"tool":"ask_activity","arguments":{"question":"x","hours":1,"from":"2026-12-01"}}]`),
		step(`[{"tool":"ask_activity","arguments":{"question":"x","hours":null,"from":null,"to":null,"limit":null}}]`), // optional arguments are nullable: "not given"
		step(`[{"tool":"open_person_tickets","arguments":{"alert_ids":null,"accounts":null}}]`),
		step(`[{"tool":"security_events","arguments":{"key":"brute_force"}}]`),
		step(`[{"tool":"list_reports","arguments":{}}]`),
		step(`[{"tool":"open_person_tickets","arguments":{}}]`),
		step(`[{"tool":"open_person_tickets","arguments":{"accounts":[{"db_user":"a"}]}}]`),
		`{"action":"answer","calls":[],"answer":"tamam","reports":[],"verdict":"","confidence":""}`,
	}
	for _, s := range ok {
		if v := stepViolation(t, schema, s); v != "" {
			t.Fatalf("a valid step was rejected (%s): %s", v, s)
		}
	}
	bad := map[string]string{
		"empty arguments (the first lab call)":  step(`[{"tool":"ask_activity","arguments":{}}]`),
		"the legacy arguments_json text":        step(`[{"tool":"ask_activity","arguments_json":"{}"}]`),
		"an empty required string":              step(`[{"tool":"ask_activity","arguments":{"question":""}}]`),
		"a missing enum argument":               step(`[{"tool":"security_events","arguments":{}}]`),
		"a value outside the enum":              step(`[{"tool":"security_events","arguments":{"key":"bogus"}}]`),
		"an unknown tool":                       step(`[{"tool":"drop_everything","arguments":{}}]`),
		"an argument the tool does not declare": step(`[{"tool":"list_reports","arguments":{"x":1}}]`),
		"a wrongly typed argument":              step(`[{"tool":"ask_activity","arguments":{"question":"x","hours":"two"}}]`),
		"a null required argument":              step(`[{"tool":"ask_activity","arguments":{"question":null}}]`),
		"a null required enum":                  step(`[{"tool":"security_events","arguments":{"key":null}}]`),
		"the arguments of another tool":         step(`[{"tool":"security_events","arguments":{"question":"x"}}]`),
		"a missing action":                      `{"calls":[],"answer":"","reports":[],"verdict":"","confidence":""}`,
	}
	for name, s := range bad {
		if v := stepViolation(t, schema, s); v == "" {
			t.Fatalf("%s must violate the schema: %s", name, s)
		}
	}
}

// schemaEnforcingLLM plays the local server: its reply is checked against the request's schema first; a reply the grammar could not have produced is an error.
type schemaEnforcingLLM struct {
	*fakeChatLLM
	t *testing.T
}

func (s *schemaEnforcingLLM) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	resp, err := s.fakeChatLLM.Chat(ctx, r)
	if err != nil {
		return resp, err
	}
	if v := stepViolation(s.t, r.JSONSchema, resp.Text); v != "" {
		return llm.Response{}, errors.New("grammar violation: " + v)
	}
	return resp, nil
}

// With the compact local engine the grammar blocks the empty first call and a valid call runs the tool with its arguments.
func TestLocalCompactAgentCannotEmitACallWithoutItsRequiredArguments(t *testing.T) {
	var got map[string]any
	tools := syntheticTools()
	tools[0].Run = func(_ context.Context, args map[string]any) (any, error) {
		got = args
		return map[string]any{"total": 7}, nil
	}
	run := func(reply string) (*fakeChatLLM, error) {
		inner := &fakeChatLLM{replies: []string{reply, step("answer", nil, "Yedi.")}}
		var events []chatEvent
		ag := testAgent(&chatCatalogProvider{Provider: &schemaEnforcingLLM{fakeChatLLM: inner, t: t}, catalog: chatToolCatalogLocal(tools)}, tools, &events)
		ag.now, ag.local, ag.compactLocal, ag.model = time.Now(), true, true, testModelName
		_, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "kaç olay?"}})
		return inner, err
	}
	if _, err := run(`{"action":"call_tools","calls":[{"tool":"ask_activity","arguments_json":"{}"}],"answer":"","reports":[],"verdict":"","confidence":""}`); err == nil || !strings.Contains(err.Error(), "grammar violation") {
		t.Fatalf("the empty first call of the lab run must be impossible: %v", err)
	}
	if _, err := run(`{"action":"call_tools","calls":[{"tool":"ask_activity","arguments":{"question":"kaç olay?","hours":1}}],"answer":"","reports":[],"verdict":"","confidence":""}`); err != nil {
		t.Fatal(err)
	}
	if got["question"] != "kaç olay?" || got["hours"] != float64(1) {
		t.Fatalf("the tool must run with the arguments object: %v", got)
	}
}

// If the server rejects the strict schema the same call is repeated once with the plain schema, and the plain schema stays for the turn; any other error is returned as is.
func TestLocalSchemaFallbackRepeatsOnceWithThePlainSchema(t *testing.T) {
	tools := syntheticTools()
	plain := chatStepSchema(tools)
	var seen []json.RawMessage
	rejecting := true
	prov := &hookLLM{chat: func(_ context.Context, r llm.Request) (llm.Response, error) {
		seen = append(seen, r.JSONSchema)
		if rejecting && strings.Contains(string(r.JSONSchema), `"oneOf"`) {
			return llm.Response{}, errLf("yerel model isteği reddetti: %v", "the local model rejected the request: %v", errors.New("HTTP 400: JSON schema conversion failed: unsupported keyword"))
		}
		return llm.Response{Text: `{"action":"answer","calls":[],"answer":"x","reports":[],"verdict":"","confidence":""}`}, nil
	}}
	f := newChatLocalSchemaFallback(prov, plain)
	strict := chatStepSchemaLocal(tools)
	if _, err := f.Chat(context.Background(), llm.Request{JSONSchema: strict}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || string(seen[1]) != string(plain) {
		t.Fatalf("one retry with the plain schema expected: %d calls", len(seen))
	}
	if _, err := f.Chat(context.Background(), llm.Request{JSONSchema: strict}); err != nil || len(seen) != 3 || string(seen[2]) != string(plain) {
		t.Fatalf("the plain schema stays for the turn: %v %d", err, len(seen))
	}
	// An unrelated failure is not retried.
	other := newChatLocalSchemaFallback(&hookLLM{chat: func(context.Context, llm.Request) (llm.Response, error) {
		return llm.Response{}, errors.New("connection refused")
	}}, plain)
	if _, err := other.Chat(context.Background(), llm.Request{JSONSchema: strict}); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("other errors pass through: %v", err)
	}
}

type hookLLM struct {
	chat func(context.Context, llm.Request) (llm.Response, error)
}

func (h *hookLLM) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	return h.chat(ctx, r)
}
func (h *hookLLM) Models(context.Context) ([]string, error) { return nil, nil }

// The compact catalog keeps names, the required star, the types and the enums exactly, drops the long prose and writes the shared window once.
func TestLocalCatalogKeepsTheContractAndDropsTheProse(t *testing.T) {
	tools := syntheticTools()
	cat := chatToolCatalogLocal(tools)
	for _, want := range []string{
		"- ask_activity(question*: str, limit: int 1-200, window) [window default: last 24 hours]:",
		"- security_events(key*: brute_force|sqli_probing, grouped: bool):",
		"- open_person_tickets(alert_ids: [int], accounts: [{db_user,note}]):",
		"- list_reports():",
		`{"tool": name, "arguments": {…}}`,
		"window = the optional arguments from, to",
	} {
		if !strings.Contains(cat, want) {
			t.Fatalf("catalog lacks %q:\n%s", want, cat)
		}
	}
	if strings.Contains(cat, "Long prose") || strings.Contains(cat, "maxLength") || strings.Contains(cat, "additionalProperties") || strings.Count(cat, "RFC 3339") != 1 {
		t.Fatalf("prose, schema keywords and the repeated window text must be gone:\n%s", cat)
	}
	if n := strings.Count(cat, "- "); n != len(tools) {
		t.Fatalf("one line per tool: %d", n)
	}
}

// The external engine is untouched by all of this: its prompt builder, catalog and schema do not change when compactLocal is off.
func TestExternalPromptIsUnaffectedByTheCompactLocalEngine(t *testing.T) {
	tools := syntheticTools()
	ext := &chatAgent{tools: tools, lang: "en", zone: "UTC", now: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC), loc: time.UTC}
	sys, tail := ext.buildSystem()
	if tail != "" || !strings.Contains(sys, "tool rounds") || strings.Contains(sys, "Reply only with the JSON object") || !strings.Contains(sys, "Respond only with the JSON object") {
		t.Fatalf("external system prompt changed")
	}
	if !strings.Contains(string(chatStepSchema(tools)), `"arguments_json"`) || strings.Contains(string(chatStepSchema(tools)), `"oneOf"`) {
		t.Fatalf("external schema changed")
	}
	loc := &chatAgent{tools: tools, lang: "en", zone: "UTC", now: ext.now, loc: time.UTC, local: true, compactLocal: true}
	lsys, ltail := loc.buildSystem()
	if !strings.Contains(lsys, "Reply only with the JSON object") || !strings.Contains(ltail, "Current time: ") || strings.Contains(lsys, "create_alert_rule") {
		t.Fatalf("local compact prompt: stable part must not name proposing tools the role does not have, and the time goes to the tail")
	}
}

// The chat's local engine caps a tool result lower than the large model's (the gate reserves exactly this much); the external limit does not move.
func TestLocalToolResultCapIsLowerAndTheGateReservesIt(t *testing.T) {
	big := func(context.Context, map[string]any) (any, error) {
		rows := []any{}
		for i := 0; i < 400; i++ {
			rows = append(rows, map[string]any{"a": strings.Repeat("x", 280), "b": strings.Repeat("y", 280), "c": strings.Repeat("z", 280), "d": strings.Repeat("w", 280)})
		}
		return map[string]any{"rows": rows}, nil
	}
	tools := []chatTool{{Name: "t", Schema: json.RawMessage(`{"type":"object"}`), Run: big}}
	size := func(compact bool) int {
		var events []chatEvent
		ag := testAgent(&fakeChatLLM{}, tools, &events)
		ag.compactLocal = compact
		return utf8.RuneCountInString(ag.callTool(context.Background(), "C1", &tools[0], "t", "{}"))
	}
	loc, ext := size(true), size(false)
	if loc > chatLocalToolResultMax+200 || ext <= chatLocalToolResultMax+200 || loc >= ext || ext > chatToolResultMax+200 {
		t.Fatalf("local result %d (cap %d), external %d (cap %d)", loc, chatLocalToolResultMax, ext, chatToolResultMax)
	}
	req := llm.Request{System: strings.Repeat("p", 3000), MaxTokens: chatAnswerTokens, JSONSchema: json.RawMessage(`{}`), AcceptToolCalls: true}
	need := localNeedFrom(chatRequestTokens(req), chatAnswerTokens, chatLocalToolResultMax)
	run := func(have int) error {
		g := newChatLocalGuard(&fakeChatLLM{replies: []string{step("answer", nil, "ok")}}, have).withToolResultChars(chatLocalToolResultMax)
		_, err := g.Chat(context.Background(), req)
		return err
	}
	if run(need) != nil || run(need-1) == nil {
		t.Fatal("the guard must reserve exactly the local tool-result cap")
	}
}
