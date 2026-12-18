// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// 2.0.107: priv_change preview was given {user, statements}; the kind does not read them, the result contained all users and the assistant
// thought the filter had been applied. Unsupported keys are reported in the preview and rejected in the assistant tools.
func TestUnsupportedRuleParamsPrivChange(t *testing.T) {
	got := unsupportedRuleParams("priv_change", map[string]any{"user": "NO_SUCH_USER_XYZ", "statements": []any{"GRANT"}, "max_event_age_hours": 72, "exclude_users_regex": "^SYS$"})
	if !reflect.DeepEqual(got, []string{"statements", "user"}) {
		t.Fatalf("desteklenmeyen: %v", got)
	}
	if got := unsupportedRuleParams("priv_change", map[string]any{"max_event_age_hours": 72, "auto_resolve_hours": 0, "include_restored": true, "mail_include_sql": true}); len(got) != 0 {
		t.Fatalf("katalog parametreleri desteklenmeyen sayıldı: %v", got)
	}
	if got := unsupportedRuleParams("no_such_kind", map[string]any{"user": "x"}); got != nil {
		t.Fatalf("bilinmeyen tür: %v", got)
	}
}

// The defaults of every kind in the catalogue, the catalogue parameters and the parameters of the built-in rules must count as supported (so that there is no false
// warning or assistant rejection).
func TestSupportedRuleParamsCoverCatalogAndBuiltins(t *testing.T) {
	for _, k := range alertKindCatalog() {
		params := map[string]any{}
		for key, v := range k.Defaults {
			params[key] = v
		}
		for _, p := range k.Params {
			params[p.Key] = p.Default
		}
		if k.ConditionsParam != "" {
			params[k.ConditionsParam] = "x"
		}
		if k.Scoped {
			params["min_level"], params["groups"] = "high", []any{1}
		}
		if got := unsupportedRuleParams(k.Kind, params); len(got) != 0 {
			t.Errorf("%s: katalog anahtarları desteklenmeyen sayıldı: %v", k.Kind, got)
		}
	}
	for _, r := range builtinRules() {
		if got := unsupportedRuleParams(r.Kind, r.Params); len(got) != 0 {
			t.Errorf("yerleşik kural %s (%s): %v", r.ID, r.Kind, got)
		}
	}
}

func TestMarkIgnoredParamsNote(t *testing.T) {
	res := BacktestResult{Note: "önceki", NoteEN: "earlier"}
	markIgnoredParams(&res, AlertRule{Kind: "priv_change", Params: map[string]any{"user": "X"}})
	if !reflect.DeepEqual(res.IgnoredParams, []string{"user"}) || !strings.Contains(res.NoteEN, "WITHOUT them: user") || !strings.HasSuffix(res.NoteEN, "earlier") || !strings.Contains(res.Note, "user") {
		t.Fatalf("not: %+v", res)
	}
	clean := BacktestResult{}
	markIgnoredParams(&clean, AlertRule{Kind: "priv_change", Params: map[string]any{"max_event_age_hours": 72}})
	if clean.IgnoredParams != nil || clean.Note != "" {
		t.Fatalf("desteklenen parametrede not olmamalı: %+v", clean)
	}
}

func TestAIRejectUnsupportedParams(t *testing.T) {
	err := aiRejectUnsupportedParams("priv_change", map[string]any{"user": "APP_USER"})
	var te *mcpToolError
	if !errors.As(err, &te) || !strings.Contains(te.msg, "does not support these params: user") || !strings.Contains(te.msg, "max_event_age_hours") {
		t.Fatalf("hata: %v", err)
	}
	if err := aiRejectUnsupportedParams("login_burst", map[string]any{"threshold": 3, "window_minutes": 5}); err != nil {
		t.Fatalf("desteklenen parametre reddedildi: %v", err)
	}
}
