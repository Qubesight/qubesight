// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

// False alarm: the finding is removed from both sources, an exception is added to the rule (not written in the next run), it is written to the audit record; if requested the matching
// word is removed from the built-in rule (a content record) and "return to default" brings it back; the exception can be deleted.
func TestSensitiveFalsePositiveExceptionAndRuleEdit(t *testing.T) {
	env := newScanEnv(t)
	t.Cleanup(env.a.waitReclassify) // let the background classification finish before the test database is dropped
	ctx := context.Background()
	seed := func() {
		t.Helper()
		for _, q := range []string{
			`INSERT INTO scan_targets (id, engine, host) VALUES ('tg-1', 'postgresql', '10.0.0.5') ON CONFLICT DO NOTHING`,
			`INSERT INTO scan_findings (target_id, db_name, schema_name, table_name, column_name, rule_id, rule_name, label, level, score, how, matched) VALUES
				('tg-1', 'crm', 'public', 'urun', 'ad', 'col_person_name', 'Kişi adı', 'PII', 'medium', 52, 'name', '=ad'),
				('tg-1', 'crm', 'public', 'urun', 'kod', 'col_person_name', 'Kişi adı', 'PII', 'medium', 52, 'name', 'kod'),
				('tg-1', 'crm', 'public', 'musteri', 'ad', 'col_person_name', 'Kişi adı', 'PII', 'medium', 52, 'name', '=ad') ON CONFLICT DO NOTHING`,
			`INSERT INTO log_findings (db_name, obj, column_name, rule_id, rule_name, label, level, score, how, matched) VALUES
				('crm', 'public.urun', 'ad', 'col_person_name', 'Kişi adı', 'PII', 'medium', 52, 'name', '=ad') ON CONFLICT DO NOTHING`,
		} {
			if _, err := env.pg.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed()
	call := func(method, path string, body any, h http.HandlerFunc, role auth.Role) *httptest.ResponseRecorder {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "alex", Role: role})))
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}
	count := func(q string) int {
		var n int
		if err := env.pg.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	fp := FalsePositiveRequest{Source: "scan", DB: "crm", Object: "public.urun", Column: "ad", RuleID: "col_person_name", Reason: "ürün adı, kişi değil"}
	// Only the administrator marks.
	if rec := call("POST", "/x", fp, env.a.handleSensitiveFalsePositive, auth.RoleAnalyst); rec.Code != http.StatusForbidden {
		t.Fatalf("analist işaretleyememeli: %d", rec.Code)
	}
	rec := call("POST", "/x", fp, env.a.handleSensitiveFalsePositive, auth.RoleAdmin)
	if rec.Code != 200 {
		t.Fatalf("işaretleme: %d %s", rec.Code, rec.Body.String())
	}
	var res FalsePositiveResult
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	// Column scope: urun.ad is removed from both sources; urun.kod and musteri.ad stay.
	if res.Removed != 2 || count(`SELECT count(*) FROM scan_findings`) != 2 || count(`SELECT count(*) FROM log_findings`) != 0 {
		t.Fatalf("silinen %d; kalan tarama %d", res.Removed, count(`SELECT count(*) FROM scan_findings`))
	}
	if count(`SELECT count(*) FROM audit_events WHERE action = 'sensitive_false_positive_marked' AND actor = 'alex'`) != 1 {
		t.Fatal("denetim kaydı yok")
	}
	// Even if the next run writes the same finding again the exception deletes it.
	seed()
	if n, _ := purgeScanExceptions(ctx, env.pg); n != 1 {
		t.Fatalf("istisna yeniden yazılan tarama bulgusunu silmedi: %d", n)
	}
	if n, _ := purgeLogExceptions(ctx, env.pg); n != 1 {
		t.Fatalf("istisna yeniden yazılan log bulgusunu silmedi: %d", n)
	}
	// Table scope + remove the matching word from the rule: musteri.ad.
	fp2 := FalsePositiveRequest{Source: "scan", DB: "crm", Object: "public.musteri", Column: "ad", RuleID: "col_person_name", Scope: "table", RemoveWord: true}
	rec = call("POST", "/x", fp2, env.a.handleSensitiveFalsePositive, auth.RoleAdmin)
	if rec.Code != 200 {
		t.Fatalf("tablo kapsamı: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res.RemovedWord != "=ad" || res.Exception.Column != "*" {
		t.Fatalf("sözcük/kapsam: %+v", res)
	}
	rules, err := env.a.Sensitive.RuleList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var pn RuleInfo
	for _, r := range rules {
		if r.ID == "col_person_name" {
			pn = r
		}
	}
	if !pn.Overridden || slices.Contains(pn.Tokens, "=ad") || !slices.Contains(pn.Tokens, "=adi") {
		t.Fatalf("yerleşik kural düzenlenmedi: overridden=%v tokens=%v", pn.Overridden, pn.Tokens)
	}
	// The rule list carries the exceptions.
	rec = call("GET", "/x", nil, env.a.handleSensitiveRules, auth.RoleAnalyst)
	var lst struct {
		Rules []RuleInfo `json:"rules"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &lst)
	var exs []RuleException
	for _, r := range lst.Rules {
		if r.ID == "col_person_name" {
			exs = r.Exceptions
		}
	}
	if len(exs) != 2 {
		t.Fatalf("istisnalar: %+v", exs)
	}
	// A built-in rule is edited by the administrator: a word is added; an invalid one (empty list) is rejected.
	edit := pn.Rule
	edit.Tokens = append(edit.Tokens, "nick")
	body := map[string]any{"name": edit.Name, "tokens": edit.Tokens, "prefixes": edit.Prefixes, "weight": 60}
	req := httptest.NewRequest("PUT", "/api/v1/assurance/sensitive/rules/col_person_name", bytes.NewReader(mustJSON(body)))
	req.SetPathValue("id", "col_person_name")
	req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "alex", Role: auth.RoleAdmin})))
	r2 := httptest.NewRecorder()
	env.a.handleSensitiveRuleSave(r2, req)
	if r2.Code != 200 {
		t.Fatalf("yerleşik kural düzenleme: %d %s", r2.Code, r2.Body.String())
	}
	bad := map[string]any{"name": edit.Name, "tokens": []string{}, "prefixes": []string{}}
	req = httptest.NewRequest("PUT", "/x", bytes.NewReader(mustJSON(bad)))
	req.SetPathValue("id", "col_person_name")
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alex", Role: auth.RoleAdmin}))
	r2 = httptest.NewRecorder()
	env.a.handleSensitiveRuleSave(r2, req)
	if r2.Code != http.StatusBadRequest {
		t.Fatalf("boş liste reddedilmeli: %d", r2.Code)
	}
	// Return to default: the code definition comes back.
	req = httptest.NewRequest("DELETE", "/x", nil)
	req.SetPathValue("id", "col_person_name")
	req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "alex", Role: auth.RoleAdmin})))
	r2 = httptest.NewRecorder()
	env.a.handleSensitiveRuleDelete(r2, req)
	rules, _ = env.a.Sensitive.RuleList(ctx)
	for _, r := range rules {
		if r.ID == "col_person_name" && (r.Overridden || !slices.Contains(r.Tokens, "=ad")) {
			t.Fatalf("varsayılana dönmedi: %d %+v", r2.Code, r)
		}
	}
	// The exception is deleted (with an audit record).
	req = httptest.NewRequest("DELETE", "/x", nil)
	req.SetPathValue("id", strconv.FormatInt(exs[0].ID, 10))
	req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "alex", Role: auth.RoleAdmin})))
	r2 = httptest.NewRecorder()
	env.a.handleSensitiveExceptionDelete(r2, req)
	if r2.Code != 200 || count(`SELECT count(*) FROM sensitivity_rule_exceptions`) != 1 || count(`SELECT count(*) FROM audit_events WHERE action = 'sensitive_rule_exception_deleted'`) != 1 {
		t.Fatalf("istisna silme: %d", r2.Code)
	}
	// Olmayan bulgu: 404.
	if rec := call("POST", "/x", FalsePositiveRequest{Source: "log", Object: "yok", Column: "x", RuleID: "col_email"}, env.a.handleSensitiveFalsePositive, auth.RoleAdmin); rec.Code != 404 {
		t.Fatalf("olmayan bulgu: %d", rec.Code)
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
