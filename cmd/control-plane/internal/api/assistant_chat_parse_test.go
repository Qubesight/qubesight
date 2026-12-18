// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

func TestParseChatStepLenient(t *testing.T) {
	// 2.0.95 lab: the model wrote the "calls" field as empty text; the raw JSON was shown to the user as the answer.
	st := parseChatStep(`{"action":"answer","answer":"Kayıtlı rapor önerisi hazırlandı.","calls":"","confidence":"","reports":["R1"],"verdict":""}`)
	if st.Action != "answer" || st.Answer != "Kayıtlı rapor önerisi hazırlandı." || len(st.Reports) != 1 || st.Reports[0] != "R1" {
		t.Fatalf("lenient answer = %+v", st)
	}
	// arguments as an object (not text) and reports as text.
	st = parseChatStep("```json\n{\"calls\":[{\"tool\":\"list_alerts\",\"arguments\":{\"limit\":5}}],\"reports\":\"R1, R2\"}\n```")
	if st.Action != "call_tools" || len(st.Calls) != 1 || st.Calls[0].Tool != "list_alerts" || st.Calls[0].ArgumentsJSON != `{"limit":5}` || len(st.Reports) != 2 {
		t.Fatalf("lenient calls = %+v", st)
	}
	// The strict form as is.
	st = parseChatStep(`{"action":"call_tools","calls":[{"tool":"ask_activity","arguments_json":"{\"question\":\"x\"}"}],"answer":"","reports":[],"verdict":"","confidence":""}`)
	if st.Action != "call_tools" || st.Calls[0].ArgumentsJSON != `{"question":"x"}` {
		t.Fatalf("strict = %+v", st)
	}
	// Plain text answer.
	if st = parseChatStep("Merhaba"); st.Action != "answer" || st.Answer != "Merhaba" {
		t.Fatalf("plain = %+v", st)
	}
}
