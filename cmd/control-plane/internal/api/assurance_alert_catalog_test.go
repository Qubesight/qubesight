// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// The catalogue matches the evaluators one to one: every kind is registered in the catalogue, every catalogue entry has an evaluator; the built-in rules and
// the new rule defaults pass catalogue validation; for kinds with a condition selection the evaluator really recognises every listed condition.
func TestAlertKindCatalogMatchesEvaluators(t *testing.T) {
	kinds := alertKinds()
	cat := alertKindCatalog()
	seen := map[string]bool{}
	for _, k := range cat {
		if seen[k.Kind] {
			t.Fatalf("katalogda iki kez: %s", k.Kind)
		}
		seen[k.Kind] = true
		if _, ok := kinds[k.Kind]; !ok {
			t.Errorf("katalogdaki %s için değerlendirici yok", k.Kind)
		}
		if k.Label.TR == "" || k.Label.EN == "" || k.Desc.TR == "" || k.Desc.EN == "" || k.Example.TR == "" || k.Example.EN == "" {
			t.Errorf("%s: iki dilli ad/açıklama/örnek eksik", k.Kind)
		}
		if k.Mode != "event" && k.Mode != "state" {
			t.Errorf("%s: mode %q", k.Kind, k.Mode)
		}
		if !validSeverity(k.Severity) {
			t.Errorf("%s: severity %q", k.Kind, k.Severity)
		}
		for _, c := range k.Conditions {
			if c.Label.TR == "" || c.Label.EN == "" || c.Desc.TR == "" || c.Desc.EN == "" {
				t.Errorf("%s/%s: koşul metni eksik", k.Kind, c.Value)
			}
		}
		keys := map[string]bool{}
		for _, p := range k.Params {
			if keys[p.Key] {
				t.Errorf("%s: parametre iki kez: %s", k.Kind, p.Key)
			}
			keys[p.Key] = true
			if p.Label.TR == "" || p.Label.EN == "" {
				t.Errorf("%s/%s: parametre adı eksik", k.Kind, p.Key)
			}
			for _, fc := range p.ForConditions {
				found := false
				for _, c := range k.Conditions {
					found = found || c.Value == fc
				}
				if !found {
					t.Errorf("%s/%s: for_conditions bilinmeyen koşul %q", k.Kind, p.Key, fc)
				}
			}
		}
		// The new rule defaults must be saveable (the report kind also needs a report selection).
		r := AlertRule{Kind: k.Kind, Params: k.Defaults}
		if err := validateRuleParams(r); err != nil {
			t.Errorf("%s varsayılanları: %v", k.Kind, err)
		}
		if err := validateCatalogParams(r); err != nil {
			t.Errorf("%s varsayılanları (katalog): %v", k.Kind, err)
		}
	}
	for k := range kinds {
		if !seen[k] {
			t.Errorf("%s türü katalogda yok (düzenleyici açıklayamaz)", k)
		}
	}
	for _, r := range builtinRules() {
		if err := validateCatalogParams(r); err != nil {
			t.Errorf("yerleşik %s katalog doğrulamasından geçmiyor: %v", r.ID, err)
		}
	}
	// The conditions of kinds with a condition selection are the same set as the evaluators' switches (if a new condition is added this is updated too).
	want := map[string][]string{
		"cold_tier":            {"violation", "lag", "tamper", "store"},
		"guardium_health":      {"unit_down", "unit_tls", "agent_down", "gim_fault", "stap_events", "data_stale", "resource"},
		"guardium_archive_gap": {"live_not_in_archive", "archive_missing"},
		"report":               {"not_empty", "empty"},
		"object_op":            {"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "DDL", "DCL", "EXEC"},
	}
	for kind, vals := range want {
		info, _ := alertKindInfo(kind)
		got := map[string]bool{}
		for _, c := range info.Conditions {
			got[c.Value] = true
		}
		if len(got) != len(vals) {
			t.Errorf("%s koşulları: %v", kind, info.Conditions)
		}
		for _, v := range vals {
			if !got[v] {
				t.Errorf("%s: %s koşulu katalogda yok", kind, v)
			}
		}
	}
}

func TestValidateCatalogParamsRejectsBadInput(t *testing.T) {
	bad := []struct {
		kind   string
		params map[string]any
		want   string
	}{
		{"cold_tier", map[string]any{}, "koşul"},
		{"cold_tier", map[string]any{"checks": []any{}}, "koşul"},
		{"cold_tier", map[string]any{"checks": []any{"violation", "upload_magic"}}, "bilinmeyen koşul"},
		{"cold_tier", map[string]any{"checks": []any{"lag"}, "max_lag_minutes": 5}, "max_lag_minutes"},
		{"guardium_health", map[string]any{"check": "nope"}, "bilinmeyen koşul"},
		{"guardium_archive_gap", map[string]any{"checks": []any{"archive_missing"}, "max_age_hours": 1.5}, "tam sayı"},
		{"report", map[string]any{"condition": "sometimes", "report_name": "x"}, "bilinmeyen koşul"},
		{"report", map[string]any{"report_name": "x"}, "koşul"},
		{"report", map[string]any{"condition": "empty", "report_name": "x", "window_minutes": 2}, "window_minutes"},
		{"report", map[string]any{"condition": "not_empty", "report_name": "x", "sample_rows": 50}, "sample_rows"},
		{"report", map[string]any{"condition": "not_empty", "report_name": "x", "interval_minutes": "abc"}, "tam sayı"},
		{"health_disk", map[string]any{"used_percent": 150}, "used_percent"},
		{"health_component", map[string]any{"critical_only": "evet"}, "true ya da false"},
		{"source_silence", map[string]any{"mode": "sometimes"}, "mode"},
		{"source_silence", map[string]any{"exclude_assets_regex": "(("}, "düzenli ifade"},
		{"object_op", map[string]any{"ops": []any{}}, "en az bir işlem"},
	}
	for _, c := range bad {
		err := validateCatalogParams(AlertRule{Kind: c.kind, Params: c.params})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %v: hata %v, beklenen %q", c.kind, c.params, err, c.want)
		}
	}
	good := []struct {
		kind   string
		params map[string]any
	}{
		{"cold_tier", map[string]any{"check": "violation"}},                                      // old single condition
		{"cold_tier", map[string]any{"checks": []any{"lag", "tamper"}, "max_lag_minutes": 30.0}}, // JSON number
		{"guardium_health", map[string]any{"checks": []string{"resource"}, "disk_percent": 1, "min_minutes": ""}},
		{"report", map[string]any{"condition": "empty", "report_name": "x", "window_minutes": 15}},
		{"health_component", map[string]any{"critical_only": "false"}},
	}
	for _, c := range good {
		if err := validateCatalogParams(AlertRule{Kind: c.kind, Params: c.params}); err != nil {
			t.Errorf("%s %v geçerli olmalıydı: %v", c.kind, c.params, err)
		}
	}
}

func TestMultiCheckEvaluatesEverySelectedCondition(t *testing.T) {
	var called []string
	fn := multiCheck(func(_ context.Context, _ *AlertEngine, ec evalContext) (evalResult, error) {
		c := pStr(ec.Rule.Params, "check", "")
		if _, has := ec.Rule.Params["checks"]; has {
			t.Fatal("alt değerlendiriciye checks dizisi geçmemeli")
		}
		called = append(called, c)
		return stateful([]Match{{Fingerprint: "fp|" + c}}), nil
	})
	params := map[string]any{"checks": []any{"lag", "store"}, "check": "lag", "max_lag_minutes": 60}
	res, err := fn(context.Background(), nil, evalContext{Rule: AlertRule{Params: params}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(called, ",") != "lag,store" || len(res.Matches) != 2 || !res.Stateful {
		t.Fatalf("çağrılar %v eşleşmeler %+v", called, res.Matches)
	}
	if _, ok := params["checks"]; !ok {
		t.Fatal("kuralın kendi parametreleri değişmemeli")
	}
	// Only the old "check": a single call.
	called = nil
	if _, err := fn(context.Background(), nil, evalContext{Rule: AlertRule{Params: map[string]any{"check": "tamper"}}}); err != nil || strings.Join(called, ",") != "tamper" {
		t.Fatalf("tek koşul: %v %v", called, err)
	}
	// The error propagates.
	boom := multiCheck(func(context.Context, *AlertEngine, evalContext) (evalResult, error) {
		return evalResult{}, errors.New("boom")
	})
	if _, err := boom(context.Background(), nil, evalContext{Rule: AlertRule{Params: map[string]any{"checks": []any{"a", "b"}}}}); err == nil {
		t.Fatal("hata yutuldu")
	}
}

// Report kind: the "not empty" and "empty" conditions produce an alarm in a real engine round, an e-mail goes out (report name, row count, sample rows), only a single alarm
// remains while the condition lasts, the report does not run again before the interval elapses, the alarm resolves when the condition goes away. An unknown report/wrong parameter is rejected at save.
func TestReportKindRuleFiresForFullAndEmptyAndResolves(t *testing.T) {
	env := newAlertEnv(t, "none")
	ctx := context.Background()
	rows := map[string][][]string{"Mallory deletes": {{"mallory", "DELETE FROM payments WHERE id = 1"}, {"mallory", "DELETE FROM payments WHERE id = 2"}}, "Nightly job": nil}
	runs := map[string]int{}
	env.eng.resolveReportFn = func(_ context.Context, name string) (alertReportSpec, error) {
		if _, ok := rows[name]; !ok {
			return alertReportSpec{}, errLf("rapor bulunamadı: %q", "report not found: %q", name)
		}
		return alertReportSpec{Name: name}, nil
	}
	var lastWindow time.Duration
	env.eng.reportRunFn = func(_ context.Context, spec alertReportSpec, from, to time.Time, limit int) (*alertReportResult, error) {
		runs[spec.Name]++
		lastWindow = to.Sub(from)
		r := rows[spec.Name]
		if len(r) > limit {
			r = r[:limit]
		}
		return &alertReportResult{Cols: []string{"DB User Name", "Full Sql"}, Rows: r, Total: int64(len(rows[spec.Name]))}, nil
	}
	mk := func(name, report, cond string, extra map[string]any) AlertRule {
		p := map[string]any{"report_name": report, "condition": cond, "window_minutes": 60, "interval_minutes": 15, "sample_rows": 5}
		for k, v := range extra {
			p[k] = v
		}
		r, err := env.eng.SaveRule(ctx, "", RuleInput{Name: name, Kind: "report", Params: p, Severity: "high", ChannelIDs: []string{env.chID}}, "admin")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return r
	}
	full := mk("TEST dolu", "Mallory deletes", "not_empty", nil)
	empty := mk("TEST boş", "Nightly job", "empty", nil)
	tooMany := mk("TEST eşik", "Mallory deletes", "not_empty", map[string]any{"min_rows": 3})

	// Validation at save: unknown report, no report selected, wrong condition.
	for _, in := range []RuleInput{
		{Name: "x1", Kind: "report", Params: map[string]any{"report_name": "Yok böyle rapor", "condition": "empty"}},
		{Name: "x2", Kind: "report", Params: map[string]any{"condition": "empty"}},
		{Name: "x3", Kind: "report", Params: map[string]any{"report_name": "Nightly job", "condition": "maybe"}},
		{Name: "x4", Kind: "cold_tier", Params: map[string]any{}},
	} {
		if _, err := env.eng.SaveRule(ctx, "", in, "admin"); err == nil {
			t.Fatalf("%s kaydedilmemeliydi", in.Name)
		}
	}

	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	fa, ea, ta := env.alertsBy(t, full.ID), env.alertsBy(t, empty.ID), env.alertsBy(t, tooMany.ID)
	if len(fa) != 1 || len(ea) != 1 || len(ta) != 0 {
		t.Fatalf("alarmlar: dolu=%d boş=%d eşik=%d", len(fa), len(ea), len(ta))
	}
	if lastWindow != time.Hour {
		t.Fatalf("pencere %v", lastWindow)
	}
	if !strings.Contains(fa[0].Title, "Mallory deletes") || !strings.Contains(fa[0].Title, "2 satır") || fa[0].Evidence["row_count"] != float64(2) {
		t.Fatalf("dolu alarmı: %q %v", fa[0].Title, fa[0].Evidence)
	}
	if !strings.Contains(ea[0].Title, "boş") || ea[0].Evidence["condition"] != "empty" {
		t.Fatalf("boş alarmı: %q", ea[0].Title)
	}
	env.drainOutbox(t)
	mails := env.smtp.Mails()
	if len(mails) != 2 {
		t.Fatalf("e-posta sayısı %d", len(mails))
	}
	var sawRows bool
	for _, m := range mails {
		body := decodeMailBodies(m.Data)
		if strings.Contains(body, "DELETE FROM payments WHERE id = 2") && strings.Contains(body, "Mallory deletes") {
			sawRows = true
		}
	}
	if !sawRows {
		t.Fatal("dolu rapor e-postasında örnek satırlar yok")
	}

	// Second round: the interval has not elapsed -> the report does not run, a single alarm remains, no new mail.
	before := runs["Mallory deletes"]
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if runs["Mallory deletes"] != before {
		t.Fatalf("aralık dolmadan rapor yeniden çalıştı (%d → %d)", before, runs["Mallory deletes"])
	}
	// The interval elapsed (the last run is moved back); the conditions went away: the full report emptied, the empty report filled -> both alarms resolve.
	if _, err := env.pg.Exec(`UPDATE alert_rule_state SET last_run_at = NOW() - interval '20 minutes'`); err != nil {
		t.Fatal(err)
	}
	rows["Mallory deletes"] = nil
	rows["Nightly job"] = [][]string{{"etl", "INSERT INTO dw.t SELECT …"}}
	if err := env.eng.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{full.ID, empty.ID} {
		as := env.alertsBy(t, id)
		if len(as) != 1 || as[0].Status != "resolved" || as[0].Resolution != "auto" {
			t.Fatalf("%s çözülmedi: %+v", id, as)
		}
	}

	// State rule trial (Simulate): if there is no condition a single [TEST] notification explicitly marked "sample" goes out.
	sim, err := env.eng.Simulate(ctx, tooMany.ID, SyntheticEvent{}, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if sim.Matched || sim.AlertID == 0 || sim.Delivered < 1 {
		t.Fatalf("simulate: %+v", sim)
	}
	if a, _ := env.eng.GetAlert(ctx, sim.AlertID); !a.Test || !strings.HasPrefix(a.Title, "[TEST]") || !strings.Contains(a.Title, "örnek") {
		t.Fatalf("örnek test alarmı: %+v", a)
	}

	// Preview without saving: the report runs now, sample rows come back in the fields.
	rows["Mallory deletes"] = [][]string{{"mallory", "DELETE FROM payments"}}
	pv, err := env.eng.PreviewRule(ctx, RuleInput{Kind: "report", Params: map[string]any{"report_name": "Mallory deletes", "condition": "not_empty", "window_minutes": 15}}, 0)
	if err != nil || pv.Total != 1 || !pv.Stateful {
		t.Fatalf("önizleme: %+v %v", pv, err)
	}
	if _, err := env.eng.PreviewRule(ctx, RuleInput{Kind: "report", Params: map[string]any{"report_name": "Mallory deletes", "condition": "not_empty", "window_minutes": 1}}, 0); err == nil {
		t.Fatal("geçersiz pencere önizlemede reddedilmeli")
	}
}

// API: rule save and preview return 400 on a wrong parameter; the list carries the catalogue.
func TestAlertRuleAPIValidationAndCatalog(t *testing.T) {
	env := newAlertEnv(t, "none")
	a := env.eng.assurance
	mux := http.NewServeMux()
	a.RegisterRoutes(mux, capabilities.DefaultRegistry())
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		var rd *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		} else {
			rd = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rd)
		req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "admin", Role: auth.RoleAdmin})))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	rec := call("GET", "/api/v1/assurance/alert-rules", nil)
	if rec.Code != 200 {
		t.Fatalf("liste %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Catalog []AlertKindInfo `json:"catalog"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Catalog) != len(alertKinds()) {
		t.Fatalf("katalog: %d %v", len(list.Catalog), err)
	}
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"name": "TEST a", "kind": "cold_tier", "params": map[string]any{}}, "koşul"},
		{map[string]any{"name": "TEST b", "kind": "cold_tier", "params": map[string]any{"checks": []string{"upload"}}}, "bilinmeyen koşul"},
		{map[string]any{"name": "TEST c", "kind": "report", "params": map[string]any{"condition": "empty", "report_name": ""}}, "rapor"},
		{map[string]any{"name": "TEST d", "kind": "health_disk", "params": map[string]any{"used_percent": 0}}, "used_percent"},
	} {
		rec := call("POST", "/api/v1/assurance/alert-rules", c.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%v: %d %s", c.body["name"], rec.Code, rec.Body)
		}
	}
	rec = call("POST", "/api/v1/assurance/alert-rules/preview", map[string]any{"rule": map[string]any{"kind": "guardium_health", "params": map[string]any{}}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("önizleme doğrulaması: %d %s", rec.Code, rec.Body)
	}
	rec = call("POST", "/api/v1/assurance/alert-rules", map[string]any{"name": "TEST ok", "kind": "cold_tier", "params": map[string]any{"checks": []string{"lag", "store"}, "max_lag_minutes": 30}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("geçerli kural: %d %s", rec.Code, rec.Body)
	}
}
