// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"

	"encoding/json"

	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/capabilities"
)

func TestDataPolicySelection(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	for in, want := range map[string]dataPolicy{"open": dataOpen, "SMART": dataSmart, " strict ": dataStrict} {
		if got, ok := parseDataPolicy(in); !ok || got != want {
			t.Errorf("parse %q = %q %v", in, got, ok)
		}
	}
	if _, ok := parseDataPolicy("all"); ok {
		t.Fatal("unknown policy accepted")
	}
	// Old providers: mask_literals true (the 067 default) -> smart; false (the administrator explicitly turned it off) -> open; options takes precedence.
	if (llmProvider{MaskLiterals: true}).dataPolicy() != dataSmart || (llmProvider{MaskLiterals: false}).dataPolicy() != dataOpen {
		t.Fatal("legacy mapping")
	}
	if (llmProvider{MaskLiterals: true, Options: llmOptions{DataPolicy: "strict"}}).dataPolicy() != dataStrict {
		t.Fatal("options must win")
	}
	// New provider: default smart; if mask_literals false is given, open; data_policy open -> mask_literals false.
	p := llmProvider{}
	if err := applyProviderDataPolicy(&p, "", false); err != nil || p.dataPolicy() != dataSmart || !p.MaskLiterals {
		t.Fatalf("new provider default: %+v %v", p, err)
	}
	p = llmProvider{MaskLiterals: false}
	_ = applyProviderDataPolicy(&p, "", true)
	if p.dataPolicy() != dataOpen {
		t.Fatalf("explicit mask_literals=false: %v", p.dataPolicy())
	}
	p = llmProvider{ID: 3, MaskLiterals: true}
	_ = applyProviderDataPolicy(&p, "open", false)
	if p.dataPolicy() != dataOpen || p.MaskLiterals {
		t.Fatalf("open must clear mask_literals: %+v", p)
	}
	if err := applyProviderDataPolicy(&p, "bogus", false); err == nil {
		t.Fatal("bogus policy accepted")
	}
	// MCP key: smart if there is no scope (old keys included).
	if dataPolicyFromScopes([]string{"mcp"}) != dataSmart || dataPolicyFromScopes([]string{"mcp", "data:open"}) != dataOpen || dataPolicyFromScopes([]string{"data:strict", "mcp"}) != dataStrict {
		t.Fatal("scope mapping")
	}
	if got := withDataPolicyScope("{mcp,mcp_write,data:open}", dataStrict); got != "{mcp,mcp_write,data:strict}" {
		t.Fatalf("scope rewrite: %s", got)
	}
	if got := withDataPolicyScope("{mcp,data:open}", dataSmart); got != "{mcp}" {
		t.Fatalf("smart removes the scope: %s", got)
	}
}

func TestMaskForModelPolicies(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	res := map[string]any{
		"answer": map[string]any{"en": "3 events by ROOT"}, // non-SQL text as is
		"events": []any{map[string]any{"user": "ROOT", "sql": "SELECT * FROM users WHERE tckn='10000000146' OR 1=1"}},
		"sample": "select * from t where email='ali@x.com'",
	}
	ctx := context.Background()
	out, st := maskForModel(ctx, res, dataSmart)
	b := rawJSON(out)
	s := string(b)
	for _, leak := range []string{"10000000146", "ali@x.com"} {
		if strings.Contains(s, leak) {
			t.Fatalf("smart leaked %q: %s", leak, s)
		}
	}
	if !strings.Contains(s, "<TCKN>") || !strings.Contains(s, "<EMAIL>") || !strings.Contains(s, `"sql_signals":["tautology","detector:sqli_exploitation"]`) || !strings.Contains(s, "3 events by ROOT") || st.Statements != 2 {
		t.Fatalf("smart result: %s (%d)", s, st.Statements)
	}
	out, _ = maskForModel(ctx, res, dataStrict)
	b = rawJSON(out)
	s = string(b)
	if strings.Contains(s, "WHERE") || strings.Contains(s, "tckn") || !strings.Contains(s, "<SQL withheld (strict): verb=SELECT objects=users") || !strings.Contains(s, "signals=tautology") {
		t.Fatalf("strict must carry no SQL text: %s", s)
	}
	out, _ = maskForModel(ctx, res, dataOpen)
	if b = rawJSON(out); !strings.Contains(string(b), "10000000146") {
		t.Fatal("open must pass values")
	}
	if info := maskingInfo(dataSmart, st); info["policy"] != "smart" || info["note"] == nil {
		t.Fatalf("masking info: %v", info)
	}
}

func rawJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return buf.Bytes()
}
