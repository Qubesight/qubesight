// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

// Sensitive data: active scan and log discovery findings in a single list; source/filter/sort/page and CSV export (with an audit record).
func TestSensitiveFindingsUnifiedListAndExport(t *testing.T) {
	env := newScanEnv(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO scan_targets (id, engine, host, display_name) VALUES ('tg-1', 'postgresql', '10.0.0.5', 'CRM DB'), ('tg-2', 'mysql', '10.0.0.6', '')`,
		`UPDATE scan_targets SET status = 'ignored' WHERE id = 'tg-2'`,
		`INSERT INTO scan_findings (target_id, db_name, schema_name, table_name, column_name, rule_id, rule_name, label, level, score, how, matched, regulations, first_seen, last_seen) VALUES
			('tg-1', 'crm', 'public', 'musteri', 'kart_no', 'val_card', 'Kart', 'PCI', 'critical', 97, 'value', 'NNNN', '["PCI DSS"]', '2026-11-01T10:00:00Z', '2026-11-05T10:00:00Z'),
			('tg-1', 'crm', 'public', 'musteri', 'ad', 'col_person_name', 'Ad', 'PII', 'medium', 52, 'name', 'ad', '[]', '2026-11-03T10:00:00Z', '2026-11-05T10:00:00Z'),
			('tg-1', 'crm', 'public', 'musteri', '', 'tbl', 'Tablo', 'PII', 'low', 20, 'name', '', '[]', '2026-11-01T10:00:00Z', '2026-11-01T10:00:00Z'),
			('tg-2', 'x', '', 'y', 'z', 'col_email', 'E-posta', 'PII', 'medium', 56, 'name', 'z', '[]', '2026-11-01T10:00:00Z', '2026-11-01T10:00:00Z')`,
		`INSERT INTO log_findings (db_name, obj, column_name, rule_id, rule_name, label, level, score, how, matched, regulations, engine, asset, first_seen, last_seen) VALUES
			('hr', 'public.maas', 'iban', 'val_iban', 'IBAN', 'FIN', 'high', 88, 'value', 'TRNN', '["KVKK"]', 'postgresql', '10.0.0.7:5432', '2026-11-04T10:00:00Z', '2026-11-06T10:00:00Z')`,
	} {
		if _, err := env.pg.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	list := func(qs string) (int64, []SensitiveFinding) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/v1/assurance/sensitive/findings"+qs, nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "u", Role: auth.RoleAnalyst}))
		env.a.handleSensitiveFindings(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", qs, rec.Code, rec.Body.String())
		}
		var out struct {
			Total    int64              `json:"total"`
			Findings []SensitiveFinding `json:"findings"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Total, out.Findings
	}
	// Column-level findings, excluding the ignored target: scan 2, log 1. Most sensitive first.
	total, fs := list("")
	if total != 3 || len(fs) != 3 || fs[0].Column != "kart_no" || fs[1].Source != "log" || fs[1].Object != "public.maas" || fs[0].Object != "public.musteri" || fs[0].Location != "CRM DB" {
		t.Fatalf("birleşik liste: %d %+v", total, fs)
	}
	if fs[1].Location != "10.0.0.7:5432" || len(fs[0].Regulations) != 1 {
		t.Fatalf("konum/düzenleme: %+v", fs)
	}
	if n, _ := list("?source=log"); n != 1 {
		t.Fatalf("log süzgeci: %d", n)
	}
	if n, x := list("?source=scan&how=name"); n != 1 || x[0].Column != "ad" {
		t.Fatalf("tarama + ad kanıtı: %d %+v", n, x)
	}
	if _, x := list("?sort=first_seen"); x[0].Column != "iban" {
		t.Fatalf("en yeni bulunan önce: %+v", x[0])
	}
	if _, x := list("?sort=column&dir=asc"); x[0].Column != "ad" || x[2].Column != "kart_no" {
		t.Fatalf("kolona göre artan: %+v", x)
	}
	if _, x := list("?sort=object&dir=desc"); x[0].Object != "public.maas" {
		t.Fatalf("nesneye göre azalan: %+v", x[0])
	}
	for _, bad := range []string{"?sort=drop", "?sort=column&dir=sideways"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/x"+bad, nil)
		env.a.handleSensitiveFindings(rec, req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "u", Role: auth.RoleAnalyst})))
		if rec.Code != 400 {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	if n, x := list("?q=maas"); n != 1 || x[0].Column != "iban" {
		t.Fatalf("arama: %d", n)
	}
	if n, x := list("?limit=1&offset=1"); n != 3 || len(x) != 1 || x[0].Column != "iban" {
		t.Fatalf("sayfa: %d %+v", n, x)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/assurance/sensitive/findings?source=other", nil)
	env.a.handleSensitiveFindings(rec, req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "u", Role: auth.RoleAnalyst})))
	if rec.Code != 400 {
		t.Fatalf("geçersiz kaynak: %d", rec.Code)
	}
	// Export: everything that matches the filter, no page limit; an audit record is written.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/api/v1/assurance/sensitive/findings/export?label=PII", nil)
	env.a.handleSensitiveFindingsExport(rec, req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "u", Role: auth.RoleAnalyst}))))
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") || !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("dışa aktarma: %d %v", rec.Code, rec.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rec.Body.String(), "\xef\xbb\xbf"))).ReadAll()
	if err != nil || len(rows) != 2 || rows[0][0] != "source" || rows[1][5] != "ad" {
		t.Fatalf("CSV: %v %v", rows, err)
	}
	var audited int
	if err := env.pg.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE action = 'sensitive_findings_exported'`).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("denetim kaydı: %d %v", audited, err)
	}
}
