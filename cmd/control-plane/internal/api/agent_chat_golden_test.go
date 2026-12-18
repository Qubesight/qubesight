// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// 2.0.139: the chat loop was reorganised so that agents can also run in the background. For the user the chat must stay byte for byte the same: in the same
// scenario, all requests sent to the model (system prompt, messages, schema, limits) and the returned answer are identical to the digest taken BEFORE the reorganisation.
// 2.0.141: the system prompt says "data activity monitoring" instead of "database activity monitoring" (product wording); nothing else in the requests changed.
const chatGoldenRequestsSHA = "e6e372c0af1953ab847ea996c752d35e617bf1e2b1e9df311f8e439f2e455176"

func TestChatLoopRequestsUnchangedByAgentRefactor(t *testing.T) {
	prov := &fakeChatLLM{replies: []string{
		step("call_tools", [][2]string{{"ask_activity", `{"question":"ahmet dün ne yaptı?"}`}, {"run_report", `{"report_name":"SQL","from":"2026-11-12T00:00:00Z"}`}}, ""),
		step("call_tools", [][2]string{{"ask_activity", `{"question":"tekrar"}`}}, ""),
		step("answer", nil, "Ahmet dün **42** sorgu çalıştırdı.", "R1"),
	}}
	tools := []chatTool{
		{Name: "ask_activity", Description: "d1", Schema: json.RawMessage(`{"type":"object"}`), Run: func(_ context.Context, args map[string]any) (any, error) {
			return map[string]any{"total": 42, "sql_text": "SELECT * FROM t WHERE tckn='10000000146' AND mail='ali@example.com'",
				"report": map[string]any{"name": "SQL Aktivitesi", "from": "2026-11-12T00:00:00Z", "to": "2026-11-13T00:00:00Z"}}, nil
		}},
		{Name: "run_report", Description: "d2", Schema: json.RawMessage(`{"type":"object"}`), Run: func(_ context.Context, args map[string]any) (any, error) {
			return map[string]any{"rows": []any{map[string]any{"a": 1}}, "time": "2026-11-12T10:00:00Z"}, nil
		}},
	}
	var events []chatEvent
	ag := testAgent(&chatCatalogProvider{Provider: prov, catalog: chatToolCatalog(tools)}, tools, &events)
	ag.policy = dataSmart
	ans, err := ag.run(context.Background(), []chatMessage{{Role: "user", Content: "ahmet dün ne yaptı?"}})
	if err != nil {
		t.Fatal(err)
	}
	ans.Usage.MS = 0
	for _, e := range events { // duration measurement is outside the byte comparison
		if m, ok := e.Data.(map[string]any); ok {
			delete(m, "ms")
		}
	}
	b, _ := json.Marshal(map[string]any{"reqs": prov.reqs, "answer": ans, "events": events})
	sum := sha256.Sum256(b)
	got := hex.EncodeToString(sum[:])
	if got != chatGoldenRequestsSHA {
		t.Fatalf("chat requests changed: %s", got)
	}
}
