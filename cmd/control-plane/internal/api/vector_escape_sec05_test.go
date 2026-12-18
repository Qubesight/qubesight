// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
)

// SEC-05 #8: libyaml counts U+2028/U+2029/U+0085 as line breaks; if they enter the "source: |" block unescaped the VRL is cut and the configuration cannot be loaded.
func TestPolicyTextCannotBreakTheYAMLBlock(t *testing.T) {
	const evil = "a b c\u0085d\u0090e"
	for name, got := range map[string]string{"vrlText": vrlText(evil), "vrlRegex": vrlRegex(evil), "vrlRegex kaçışlı": vrlRegex(`a\` + " " + `b`)} {
		if strings.IndexFunc(got, yamlBreakRune) >= 0 {
			t.Fatalf("%s satır ayırıcı bıraktı: %q", name, got)
		}
	}
	if !strings.Contains(vrlRegex("x y"), `x\x{2028}y`) {
		t.Fatalf("düzenli ifadede anlam korunmalı: %q", vrlRegex("x y"))
	}
	// Real configuration output: no policy field can carry a character that can end a block scalar.
	policies := []db.SystemPolicy{
		{ID: "1", Name: "ad x", PolicyType: "IGNORE", RegexPattern: "a b"},
		{ID: "2", Name: "p", PolicyType: "SYSTEM_ALERT", RegexPattern: "EXACT:abc", Severity: "high"},
		{ID: "3", Name: "r\u0085", PolicyType: "PARSER_RULE", RegexPattern: `(?P<a>x)` + " ", FieldMappings: "{}"},
	}
	out, err := renderVectorConfigWith(policies, ingestGate{})
	if err != nil {
		t.Fatal(err)
	}
	if i := strings.IndexFunc(string(out), yamlBreakRune); i >= 0 {
		t.Fatalf("üretilen yapılandırmada satır ayırıcı var: %q", string(out)[max(0, i-40):min(len(out), i+40)])
	}
}

func TestPolicyValidationSEC05(t *testing.T) {
	bad := []db.SystemPolicy{
		// A PARSER_RULE pattern is a regular expression even with the "EXACT:" prefix: if invalid, the VRL compilation would bring down the whole configuration.
		{Name: "x", PolicyType: "PARSER_RULE", RegexPattern: "EXACT:(", FieldMappings: "{}"},
		// Exact-match text cannot carry a line separator (it turns into a space and matches no line).
		{Name: "x", PolicyType: "IGNORE", RegexPattern: "EXACT:abc zz: 1 #"},
	}
	for _, p := range bad {
		if err := validateSystemPolicy(p); err == nil {
			t.Fatalf("reddedilmeli: %+v", p)
		}
	}
	// In an ignore rule "EXACT:(" is plain text; it stays valid.
	if err := validateSystemPolicy(db.SystemPolicy{Name: "x", PolicyType: "IGNORE", RegexPattern: "EXACT:("}); err != nil {
		t.Fatalf("birebir metin kabul edilmeli: %v", err)
	}
	// In a regular expression a line separator is accepted escaped.
	if err := validateSystemPolicy(db.SystemPolicy{Name: "x", PolicyType: "IGNORE", RegexPattern: "a b"}); err != nil {
		t.Fatalf("düzenli ifade kabul edilmeli: %v", err)
	}
}
