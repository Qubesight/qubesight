// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// httpHarness calls the Assurance Center endpoints through the real mux, with a role context.
type httpHarness struct {
	t   *testing.T
	mux *http.ServeMux
}

func newHTTPHarness(t *testing.T, a *Assurance) httpHarness {
	t.Helper()
	mux := http.NewServeMux()
	a.RegisterRoutes(mux, capabilities.DefaultRegistry()) // if there is a pattern conflict it panics here
	return httpHarness{t: t, mux: mux}
}

func (h httpHarness) do(role auth.Role, user, method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if role != "" {
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: user, Username: user, Role: role}))
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestAssuranceHTTPRoutesAndRBAC(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newAlertEnv(t)
	ctx := context.Background()
	a := &Assurance{GM: env.gm, Audit: env.audit, Notify: env.ns, Sensitive: env.sens, Alerts: env.eng}
	env.eng.assurance = a
	env.catalogSeed(t)
	h := newHTTPHarness(t, a)

	// Kimliksiz istek reddedilir.
	if code, _ := h.do("", "", "GET", "/api/v1/assurance/alerts", nil); code != http.StatusUnauthorized {
		t.Fatalf("kimliksiz istek: %d", code)
	}

	// The auditor can read but cannot change.
	code, body := h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/alert-rules", nil)
	rules, _ := body["rules"].([]any)
	if code != 200 || len(rules) != len(builtinRules()) {
		t.Fatalf("kural listesi: %d %d", code, len(rules))
	}
	for _, c := range []struct{ method, path string }{
		{"PUT", "/api/v1/assurance/alert-rules/sensitive-delete"},
		{"POST", "/api/v1/assurance/alert-rules/sensitive-delete/simulate"},
		{"PUT", "/api/v1/assurance/sensitive/catalog"},
		{"POST", "/api/v1/assurance/sensitive/reclassify"},
		{"POST", "/api/v1/assurance/alerts/1/ack"},
	} {
		if code, _ := h.do(auth.RoleAuditor, "aud", c.method, c.path, map[string]any{}); code != http.StatusForbidden {
			t.Errorf("denetçi %s %s: %d (403 beklenir)", c.method, c.path, code)
		}
	}
	// access_manager (separation of duties) cannot reach the alarm/sensitive data/rule endpoints.
	for _, p := range []string{"/api/v1/assurance/alerts", "/api/v1/assurance/alert-rules", "/api/v1/assurance/sensitive/catalog", "/api/v1/assurance/alert-coverage"} {
		if code, _ := h.do(auth.RoleAccessManager, "iam", "GET", p, nil); code != http.StatusForbidden {
			t.Errorf("access_manager GET %s: %d (403 beklenir)", p, code)
		}
	}

	// Coverage matrix: INSERT and DELETE on a sensitive table with alarm and delivery.
	code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/alert-coverage", nil)
	if code != 200 {
		t.Fatalf("kapsama: %d", code)
	}
	matrix := body["matrix"].(map[string]any)
	for _, op := range []string{"INSERT", "DELETE", "UPDATE", "TRUNCATE", "DDL"} {
		cell := matrix["high"].(map[string]any)[op].(map[string]any)
		if cell["covered"] != true {
			t.Errorf("high × %s kapsanmalı: %v", op, cell)
		}
		// No channel rule is bound yet (channel_ids empty = all channels); the SMTP channel is enabled -> there is delivery.
		if cell["delivering"] != true {
			t.Errorf("high × %s teslimatlı olmalı: %v", op, cell)
		}
	}
	// Object rules at medium level (min_level=high) do not cover it: honest reporting.
	if cell := matrix["medium"].(map[string]any)["DELETE"].(map[string]any); cell["covered"] == true {
		t.Errorf("medium × DELETE kapsanmamalı: %v", cell)
	}
	specials := map[string]bool{}
	for _, s := range body["specials"].([]any) {
		m := s.(map[string]any)
		specials[m["key"].(string)] = m["covered"] == true
	}
	for _, k := range []string{"audit_disable", "source_silence", "login_burst", "priv_change", "platform_health", "delivery_health"} {
		if !specials[k] {
			t.Errorf("özel kapsam %s eksik", k)
		}
	}
	// Disabling the rule lowers the coverage (the evidence is honest).
	if code, _ := h.do(auth.RoleAdmin, "root", "PUT", "/api/v1/assurance/alert-rules/sensitive-insert", map[string]any{"enabled": false}); code != 200 {
		t.Fatalf("kural kapatma: %d", code)
	}
	_, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/alert-coverage", nil)
	// The off-hours rule covers conditionally; the "always alarm" coverage drops (honest evidence).
	if cell := body["matrix"].(map[string]any)["high"].(map[string]any)["INSERT"].(map[string]any); cell["covered"] == true || cell["conditional"] != true {
		t.Errorf("INSERT kuralı kapatılınca koşullu kapsama düşmeli: %v", cell)
	}
	// SELECT is covered only conditionally, by bulk read/off-hours.
	if cell := matrix["high"].(map[string]any)["SELECT"].(map[string]any); cell["covered"] == true || cell["conditional"] != true {
		t.Errorf("SELECT koşullu kapsanmalı: %v", cell)
	}

	// Administrator: changes the rule severity, verifies the logic with simulate.
	if code, body = h.do(auth.RoleAdmin, "root", "PUT", "/api/v1/assurance/alert-rules/sensitive-delete", map[string]any{"severity": "high"}); code != 200 || body["severity"] != "high" {
		t.Fatalf("kural güncelle: %d %v", code, body)
	}
	code, body = h.do(auth.RoleAdmin, "root", "POST", "/api/v1/assurance/alert-rules/sensitive-delete/simulate",
		map[string]any{"event": map[string]any{"db_user": "bob", "verb": "DELETE", "sql_query": "DELETE FROM payments", "objects": "payments", "db_name": "crm", "server_type": "MSSQL", "server_ip": "10.0.0.1"}})
	if code != 200 || body["matched"] != true {
		t.Fatalf("simulate: %d %v", code, body)
	}
	if code, _ = h.do(auth.RoleAdmin, "root", "POST", "/api/v1/assurance/alert-rules/yok/simulate", map[string]any{"event": map[string]any{}}); code != http.StatusBadRequest {
		t.Fatalf("bilinmeyen kural: %d", code)
	}
	// An invalid parameter is rejected (user error 400).
	if code, _ = h.do(auth.RoleAdmin, "root", "PUT", "/api/v1/assurance/alert-rules/login-burst", map[string]any{"params": map[string]any{"threshold": 0}}); code != http.StatusBadRequest {
		t.Fatalf("geçersiz parametre: %d", code)
	}
	// Custom rule create + delete; a built-in rule cannot be deleted.
	code, body = h.do(auth.RoleAdmin, "root", "POST", "/api/v1/assurance/alert-rules", map[string]any{"name": "Özel: müşteri tablosu silme", "kind": "object_op", "severity": "critical",
		"category": "data", "params": map[string]any{"ops": []string{"DELETE"}, "min_level": "high"}})
	if code != 201 {
		t.Fatalf("özel kural: %d %v", code, body)
	}
	id := body["id"].(string)
	if code, _ = h.do(auth.RoleAdmin, "root", "DELETE", "/api/v1/assurance/alert-rules/"+id, nil); code != 200 {
		t.Fatalf("özel kural silme: %d", code)
	}
	if code, _ = h.do(auth.RoleAdmin, "root", "DELETE", "/api/v1/assurance/alert-rules/sensitive-delete", nil); code != http.StatusConflict {
		t.Fatalf("yerleşik kural silinememeli: %d", code)
	}

	// Backtest ucu.
	if code, body = h.do(auth.RoleAnalyst, "ana", "POST", "/api/v1/assurance/alert-rules/sensitive-delete/backtest", map[string]any{"hours": 24}); code != 200 {
		t.Fatalf("backtest: %d %v", code, body)
	}

	// Synthetic alarm with delivery -> alarm list (include_test) + detail + delivery records.
	code, body = h.do(auth.RoleAdmin, "root", "POST", "/api/v1/assurance/alert-rules/audit-disabled/simulate",
		map[string]any{"deliver": true, "event": map[string]any{"db_user": "root", "verb": "setParameter", "sql_query": `db.adminCommand({ setParameter: 1, auditAuthorizationSuccess: false })`, "server_type": "MONGODB", "server_ip": "10.0.0.9"}})
	if code != 200 || body["matched"] != true || body["alert_id"] == nil || body["alert_id"].(float64) == 0 {
		t.Fatalf("teslimatlı simulate: %d %v", code, body)
	}
	alertID := int64(body["alert_id"].(float64))
	_, list := h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/alerts?include_test=1", nil)
	if n := len(list["alerts"].([]any)); n != 1 {
		t.Fatalf("alarm listesi: %d", n)
	}
	_, list = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/alerts", nil)
	if list["alerts"] != nil && len(list["alerts"].([]any)) != 0 {
		t.Fatalf("test alarmı varsayılan listede olmamalı: %v", list["alerts"])
	}
	path := "/api/v1/assurance/alerts/" + jsonInt(alertID)
	code, body = h.do(auth.RoleAuditor, "aud", "GET", path, nil)
	if code != 200 || body["alert"] == nil {
		t.Fatalf("alarm ayrıntısı: %d %v", code, body)
	}
	if dl, _ := body["deliveries"].([]any); len(dl) != 1 {
		t.Fatalf("teslim kayıtları: %v", body["deliveries"])
	}
	if code, _ = h.do(auth.RoleAnalyst, "ana", "POST", path+"/ack", map[string]any{"note": "inceleniyor"}); code != 200 {
		t.Fatalf("ack: %d", code)
	}
	if code, _ = h.do(auth.RoleAnalyst, "ana", "POST", path+"/ack", map[string]any{}); code != http.StatusConflict {
		t.Fatalf("ikinci ack 409 olmalı: %d", code)
	}
	if code, _ = h.do(auth.RoleAnalyst, "ana", "POST", path+"/resolve", map[string]any{"note": "yanlış alarm"}); code != 200 {
		t.Fatalf("resolve: %d", code)
	}
	if code, _ = h.do(auth.RoleAnalyst, "ana", "GET", "/api/v1/assurance/alerts/99999", nil); code != http.StatusNotFound {
		t.Fatalf("olmayan alarm: %d", code)
	}

	// Source health, components.
	if buildinfo.EnterpriseCode {
		if code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sources/health", nil); code != 200 || body["mode"] == nil {
			t.Fatalf("kaynak sağlığı: %d %v", code, body)
		}
	} else if code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sources/health", nil); code != http.StatusNotImplemented || body["capability"] != "dead_mans_switch" {
		// The source health (dead man's switch) route is Enterprise code: a Community build answers 501 for it.
		t.Fatalf("Community: kaynak sağlığı 501 dead_mans_switch olmalı: %d %v", code, body)
	}
	if code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/platform/components", nil); code != 200 || body["components"] == nil || body["dns"] == nil {
		t.Fatalf("bileşenler: %d %v", code, body)
	}

	// Sensitive data: overview, catalogue, manual label, rule, access matrix.
	code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sensitive/overview", nil)
	if code != 200 || body["total"] == nil || body["total"].(float64) < 3 {
		t.Fatalf("hassas genel bakış: %d %v", code, body)
	}
	code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sensitive/catalog?q=customers", nil)
	entries, _ := body["entries"].([]any)
	if code != 200 || len(entries) != 1 {
		t.Fatalf("katalog: %d %v", code, body)
	}
	first := entries[0].(map[string]any)
	if first["basis"] == nil || first["level"] == "none" {
		t.Fatalf("sınıflandırma gerekçesi (basis) olmalı: %v", first)
	}
	code, _ = h.do(auth.RoleAdmin, "root", "PUT", "/api/v1/assurance/sensitive/catalog", map[string]any{"db_name": "crm", "object": "orders", "level": "critical", "labels": []string{"financial"}, "note": "müşteri siparişleri"})
	if code != 200 {
		t.Fatalf("manuel etiket: %d", code)
	}
	_, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sensitive/catalog?q=orders", nil)
	if e := body["entries"].([]any); len(e) != 1 || e[0].(map[string]any)["source"] != "manual" || e[0].(map[string]any)["level"] != "critical" {
		t.Fatalf("manuel etiket kataloğa yansımalı: %v", body["entries"])
	}
	if code, _ = h.do(auth.RoleAdmin, "root", "DELETE", "/api/v1/assurance/sensitive/catalog?db_name=crm&object=orders", nil); code != 200 {
		t.Fatalf("manuel etiket silme: %d", code)
	}
	if code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sensitive/rules", nil); code != 200 || len(body["rules"].([]any)) == 0 {
		t.Fatalf("hassasiyet kuralları: %d %v", code, body)
	}
	if code, _ = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sensitive/access", nil); code != http.StatusBadRequest {
		t.Fatalf("object zorunlu: %d", code)
	}
	if code, body = h.do(auth.RoleAuditor, "aud", "GET", "/api/v1/assurance/sensitive/access?object=customers", nil); code != 200 {
		t.Fatalf("erişim matrisi: %d %v", code, body)
	}
	// Reclassify (administrator).
	if code, body = h.do(auth.RoleAdmin, "root", "POST", "/api/v1/assurance/sensitive/reclassify", nil); code != 200 {
		t.Fatalf("reclassify: %d %v", code, body)
	}
	// Add/delete a custom sensitivity rule.
	code, body = h.do(auth.RoleAdmin, "root", "POST", "/api/v1/assurance/sensitive/rules", map[string]any{"name": "Üyelik tabloları", "label": "PII", "weight": 70, "tokens": []string{"uyelik", "member"}, "description": "özel"})
	if code != 200 {
		t.Fatalf("özel hassasiyet kuralı: %d %v", code, body)
	}
	if rid, _ := body["id"].(string); rid != "" {
		if code, _ = h.do(auth.RoleAdmin, "root", "DELETE", "/api/v1/assurance/sensitive/rules/"+rid, nil); code != 200 {
			t.Fatalf("özel hassasiyet kuralı silme: %d", code)
		}
	}

	// Did all these changes land in the self-audit chain? (alarm/sensitive categories)
	_ = env.audit.Flush(ctx)
	evs, _, err := env.audit.List(ctx, AuditFilter{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range evs {
		seen[e.Action] = true
	}
	for _, want := range []string{"rule_updated", "rule_created", "rule_deleted", "rule_simulated", "alert_ack", "alert_resolve", "label_set", "label_cleared", "reclassify"} {
		if !seen[want] {
			t.Errorf("self-audit kaydı eksik: %s (var: %v)", want, keysOf(seen))
		}
	}
	if !strings.Contains(strings.Join(keysOf(seen), ","), "rule_updated") {
		t.Fatal("rule_updated yok")
	}
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// httptestRequest/serve: helpers that return the raw response to try headers other than the body (e.g. Content-Disposition).
func httptestRequest(method, path, role string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	return req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: role, Username: role, Role: auth.Role(role)}))
}

func serve(h httpHarness, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

// rc3 RB6: a refused alert-rule save is recorded with the status the caller got (400), not 200.
func TestRuleSaveFailureAuditCarriesStatus(t *testing.T) {
	env := newAlertEnv(t)
	ctx := context.Background()
	a := &Assurance{GM: env.gm, Audit: env.audit, Notify: env.ns, Sensitive: env.sens, Alerts: env.eng}
	env.eng.assurance = a
	h := newHTTPHarness(t, a)
	if code, body := h.do(auth.RoleAdmin, "root", "PUT", "/api/v1/assurance/alert-rules/rule-missing", map[string]any{"name": "x", "kind": "no-such-kind"}); code != http.StatusBadRequest {
		t.Fatalf("save: %d %v", code, body)
	}
	_ = env.audit.Flush(ctx)
	evs, _, err := env.audit.List(ctx, AuditFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Action == "rule_save_failed" {
			if e.HTTPStatus != http.StatusBadRequest || e.Outcome != "failure" {
				t.Fatalf("record: status %d outcome %s", e.HTTPStatus, e.Outcome)
			}
			return
		}
	}
	t.Fatal("no rule_save_failed record")
}
