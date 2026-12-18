// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/qubesight/control-plane/internal/llm"
)

// parseChatStep parses the model's step tolerantly. The model can deviate slightly from the schema (2.0.95 lab: "calls":"" in the answer - empty
// text instead of an array - when strict parsing failed the raw JSON was shown to the user as the answer). It is first parsed strictly; if that fails the fields are
// read one by one (calls is ignored if it is not an array, arguments can be an object or text, reports text or an array). If it is not JSON it is a plain text answer.
func parseChatStep(text string) chatStep {
	raw := llm.ExtractJSON(text)
	var st chatStep
	if err := json.Unmarshal([]byte(raw), &st); err == nil && (st.Action != "" || st.Answer != "") && !callsLackArgumentsJSON(st) {
		return st
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil || m == nil {
		return chatStep{Action: "answer", Answer: strings.TrimSpace(text)}
	}
	st = chatStep{Action: argStr(m, "action"), Answer: argStr(m, "answer"), Verdict: argStr(m, "verdict"), Confidence: argStr(m, "confidence")}
	switch r := m["reports"].(type) {
	case []any:
		for _, x := range r {
			st.Reports = append(st.Reports, fmt.Sprint(x))
		}
	case string:
		for _, x := range strings.Split(r, ",") {
			if x = strings.TrimSpace(x); x != "" {
				st.Reports = append(st.Reports, x)
			}
		}
	}
	calls, ok := m["calls"].([]any)
	if !ok {
		// claude-sonnet-5-5 (tool choice "auto", 2.0.107 lab): returned a single call object instead of the step
		// ({"tool":"ask_activity","arguments_json":{...}}) or "calls" is a single object, not an array.
		if c, isObj := m["calls"].(map[string]any); isObj {
			calls, ok = []any{c}, true
		} else if t, isTool := m["tool"].(string); isTool && t != "" {
			calls, ok = []any{m}, true
		}
	}
	if ok {
		for _, c := range calls {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			args := ""
			switch a := cm["arguments_json"].(type) {
			case string:
				args = a
			case map[string]any:
				b, _ := json.Marshal(a)
				args = string(b)
			}
			if args == "" {
				if a, ok := cm["arguments"].(map[string]any); ok {
					b, _ := json.Marshal(a)
					args = string(b)
				}
			}
			st.Calls = append(st.Calls, struct {
				Tool          string `json:"tool"`
				ArgumentsJSON string `json:"arguments_json"`
			}{Tool: argStr(cm, "tool"), ArgumentsJSON: args})
		}
	}
	if st.Action == "" {
		if len(st.Calls) > 0 {
			st.Action = "call_tools"
		} else {
			st.Action = "answer"
		}
	}
	if st.Action == "answer" && st.Answer == "" {
		st.Answer = strings.TrimSpace(text)
	}
	return st
}

// chatStepFromToolCalls converts the tools the model called directly (Anthropic tool_use blocks, tool choice "auto") into a chat step.
// Unknown tool names are skipped. If there is no known call and no step read from the text either, the step stays an answer (if the text is empty
// the loop says "The model returned no answer").
func chatStepFromToolCalls(st chatStep, calls []llm.ToolCall, known map[string]*chatTool) chatStep {
	var out chatStep
	for _, c := range calls {
		if _, ok := known[c.Name]; !ok {
			continue
		}
		args := strings.TrimSpace(string(c.Input))
		if args == "" || args == "null" {
			args = "{}"
		}
		out.Calls = append(out.Calls, struct {
			Tool          string `json:"tool"`
			ArgumentsJSON string `json:"arguments_json"`
		}{Tool: c.Name, ArgumentsJSON: args})
	}
	if len(out.Calls) == 0 {
		return st
	}
	if st.Action == "call_tools" {
		st.Calls = append(st.Calls, out.Calls...)
		return st
	}
	out.Action = "call_tools"
	return out
}

// callsLackArgumentsJSON: a call without arguments_json text. The local engine's strict schema writes {"tool":...,"arguments":{...}}; such a step is read by the tolerant path below.
func callsLackArgumentsJSON(st chatStep) bool {
	for _, c := range st.Calls {
		if c.ArgumentsJSON == "" {
			return true
		}
	}
	return false
}
