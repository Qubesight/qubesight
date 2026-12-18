// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
)

// 2.0.139 assurance chain: the sensitive_read alarm type. Pure helpers + a live round on real ClickHouse and PostgreSQL.

func TestSensitiveReadIgnoredTupleMatch(t *testing.T) {
	ign := map[string][]string{"batch": {""}, "ayse": {"10.0.0.7"}, "veli": {"n/a"}}
	cases := []struct {
		user string
		ips  []string
		want bool
	}{
		{"BATCH", []string{"1.1.1.1"}, true},             // bucket IP empty: all clients
		{"ayse", []string{"10.0.0.7", "10.0.0.8"}, true}, // istemcilerden biri demette
		{"ayse", []string{"10.0.0.8"}, false},            // another client
		{"veli", nil, true},                              // Guardium yer tutucusu = her istemci
		{"mehmet", []string{"10.0.0.7"}, false},
	}
	for _, c := range cases {
		if got := ignoredRead(ign, c.user, c.ips); got != c.want {
			t.Errorf("%s %v: %v", c.user, c.ips, got)
		}
	}
	if p := withDefaultMinLevel(map[string]any{}, "medium"); p["min_level"] != "medium" {
		t.Errorf("varsayılan düzey: %v", p)
	}
	if p := withDefaultMinLevel(map[string]any{"min_level": "high"}, "medium"); p["min_level"] != "high" {
		t.Errorf("kuralın düzeyi korunur: %v", p)
	}
	if p := withDefaultMinLevel(map[string]any{"groups": []any{float64(3)}}, "medium"); p["min_level"] != nil {
		t.Errorf("grup kapsamında düzey eklenmez: %v", p)
	}
}

func TestSensitiveReadBuiltinSeededDisabledAndRegistered(t *testing.T) {
	var found bool
	for _, r := range builtinRules() {
		if r.ID == "sensitive-read" {
			found = true
			if r.Enabled || r.Kind != sensitiveReadKind || r.Severity != "medium" || r.Params["min_level"] != "medium" || r.Category != AlertCatData {
				t.Fatalf("yerleşik kural: %+v", r)
			}
		}
	}
	if !found {
		t.Fatal("sensitive-read yerleşik kuralı yok")
	}
	if _, ok := builtinRuleEN["sensitive-read"]; !ok {
		t.Fatal("İngilizce metin yok")
	}
	if _, ok := alertKinds()[sensitiveReadKind]; !ok {
		t.Fatal("değerlendirici yok")
	}
	if _, ok := explainTemplates[sensitiveReadKind]; !ok || !activityKinds[sensitiveReadKind] {
		t.Fatal("açıklama şablonu / İncele eşlemesi yok")
	}
	if err := validateRuleParams(AlertRule{Kind: sensitiveReadKind, Params: map[string]any{"max_alerts_per_day": 0}}); err == nil {
		t.Fatal("max_alerts_per_day 0 reddedilmeli")
	}
	if err := validateRuleParams(AlertRule{Kind: sensitiveReadKind, Params: map[string]any{"window_minutes": 5000}}); err == nil {
		t.Fatal("window_minutes > 1440 reddedilmeli")
	}
}

func ptrBool(b bool) *bool { return &b }
