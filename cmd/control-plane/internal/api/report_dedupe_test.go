// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.140 item 1: default reports doing the same job were reduced to one. Migration: linked delivery/alarm/compliance customization is redirected to the surviving report, a changed
// report stays as a copy, nothing breaks when the step runs again, the old name still resolves; there are no duplicates on a new installation.

func dedupeCatalog(t *testing.T) (*ReportCatalog, *sql.DB) {
	t.Helper()
	pg := testutil.Postgres(t)
	ctx := context.Background()
	cat := NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	for _, step := range []func(context.Context) error{cat.ImportLegacy, cat.EnsureStarterTemplates, cat.EnsureAuditTemplates} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return cat, pg
}

// dedupeAsOf2139 brings the installation to the 2.0.139 state: the surviving session/SQL reports in the old definition, the removed reports with their shipped definitions and the core reports visible.
func dedupeAsOf2139(t *testing.T, cat *ReportCatalog, pg *sql.DB) {
	t.Helper()
	ctx := context.Background()
	put := func(name string, d ReportDefinition) {
		d.Name = name
		d, err := normalizeReportDefinition(d)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(d)
		if _, err := pg.ExecContext(ctx, `INSERT INTO report_definitions (report_id, name, name_key, definition, display_order) VALUES ($1,$2,$3,$4,0)
			ON CONFLICT (name_key) DO UPDATE SET definition = EXCLUDED.definition`, d.ID, d.Name, reportNameKey(d.Name), data); err != nil {
			t.Fatal(err)
		}
	}
	// the survivors in the old definition
	for key, variants := range survivorUpgrades2140() {
		cur, _ := cat.Find(ctx, key)
		d := variants[0]
		d.ID, d.Category, d.Description, d.Limit = cur.ID, cur.Category, cur.Description, 250
		put(cur.Name, d)
	}
	ship := retiredShipped2140()
	for _, r := range retiredReports2140 {
		if r.Core {
			continue
		}
		d := ship[reportNameKey(r.Old)][0]
		d.Limit = 250
		put(r.Old, d)
	}
}

func dedupeRefs(t *testing.T, pg *sql.DB) (delSQL, delSess int64, alSess int64) {
	t.Helper()
	ctx := context.Background()
	ins := func(name, report, params string) int64 {
		var id int64
		if err := pg.QueryRowContext(ctx, `INSERT INTO report_deliveries (name, report_name, params, window_kind, schedule, columns) VALUES ($1,$2,$3::jsonb,'last_24h','{}'::jsonb,'["time","db_user"]'::jsonb) RETURNING id`,
			name, report, params).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	delSQL = ins("gönderim sql", "SQL Detayı", `[{"key":"db_user","value":"=ALI"}]`)
	delSess = ins("gönderim oturum", "Oturum ve Bağlantılar", `[{"key":"login_attempt","value":"=all"}]`)
	snap := `{"id":"x","name":"Oturum ve Bağlantılar","columns":["time"],"saved_params":[{"key":"login_attempt","value":"=all"}]}`
	if err := pg.QueryRowContext(ctx, `INSERT INTO report_alerts (name, report_name, definition, params) VALUES ('alarm oturum','Oturum ve Bağlantılar',$1::jsonb,'[]'::jsonb) RETURNING id`, snap).Scan(&alSess); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.ExecContext(ctx, `INSERT INTO compliance_control_overrides (framework, control_key, override) VALUES ('pci','10.2.1',$1::jsonb)`,
		`{"evidence_report":"SQL Detayı","evidence_report_en":"SQL Detail"}`); err != nil {
		t.Fatal(err)
	}
	return
}

func TestRetireDuplicateReportsMigration(t *testing.T) {
	cat, pg := dedupeCatalog(t)
	ctx := context.Background()
	dedupeAsOf2139(t, cat, pg)
	delSQL, delSess, alSess := dedupeRefs(t, pg)

	// The customer did not change "Oturum ve Bağlantılar"; "Qubesight Full Sql" however has a saved filter (a changed built-in).
	if _, err := pg.ExecContext(ctx, `INSERT INTO guardium_report_saved_params (report_name, param_key, param_value) VALUES ('Qubesight Full Sql','db_user','=ALI')`); err != nil {
		t.Fatal(err)
	}

	res, err := cat.EnsureRetiredReports2140(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.KeptAsCopy) != 0 || len(res.Skipped) != 0 {
		t.Fatalf("beklenmeyen: %+v", res)
	}
	for _, gone := range []string{"Oturum ve Bağlantılar", "SQL Detayı", legacySensitiveReportName, "Guardium Activity Audit (Tüm Veritabanı Aktiviteleri)", "Guardium DB User Activity (Kullanıcı Dağılımı)"} {
		var n int
		_ = pg.QueryRowContext(ctx, `SELECT COUNT(*) FROM report_definitions WHERE name_key = $1`, reportNameKey(gone)).Scan(&n)
		if n != 0 {
			t.Errorf("%q kaldırılmalıydı", gone)
		}
	}
	// The surviving session report was upgraded to row-session mode, the SQL report to the new columns (they had not been changed).
	sess, _ := cat.Find(ctx, sessionsReportName)
	if sess == nil || sess.Summary != sessionsSummaryKind {
		t.Fatalf("oturum raporu yükselmeliydi: %+v", sess)
	}
	sqlr, _ := cat.Find(ctx, sqlAllReportName)
	has := func(cols []string, c string) bool {
		for _, x := range cols {
			if x == c {
				return true
			}
		}
		return false
	}
	if sqlr == nil || !has(sqlr.Columns, "records_affected") || !has(sqlr.Columns, "response_time") || !has(sqlr.Columns, "error") {
		t.Fatalf("SQL raporu katılan raporun kolonlarını almalı: %+v", sqlr)
	}
	// Linked records were redirected to the surviving report; SQL Detayı's "SQL with text" filter was added to the delivery's own set; the session delivery's column selection was reset.
	var rn string
	var params, cols []byte
	if err := pg.QueryRowContext(ctx, `SELECT report_name, params, columns FROM report_deliveries WHERE id = $1`, delSQL).Scan(&rn, &params, &cols); err != nil {
		t.Fatal(err)
	}
	if rn != sqlAllReportName || !strings.Contains(string(params), `"sql_query"`) || !strings.Contains(string(params), `=ALI`) || !strings.Contains(string(cols), "db_user") {
		t.Errorf("SQL gönderimi: %s %s %s", rn, params, cols)
	}
	if err := pg.QueryRowContext(ctx, `SELECT report_name, columns FROM report_deliveries WHERE id = $1`, delSess).Scan(&rn, &cols); err != nil {
		t.Fatal(err)
	}
	if rn != sessionsReportName || string(cols) != "[]" {
		t.Errorf("oturum gönderimi: %s %s", rn, cols)
	}
	var snap []byte
	if err := pg.QueryRowContext(ctx, `SELECT report_name, definition FROM report_alerts WHERE id = $1`, alSess).Scan(&rn, &snap); err != nil {
		t.Fatal(err)
	}
	if rn != sessionsReportName || !strings.Contains(string(snap), sessionsSummaryKind) {
		t.Errorf("alarm: %s %s", rn, snap)
	}
	var ov []byte
	_ = pg.QueryRowContext(ctx, `SELECT override FROM compliance_control_overrides WHERE framework='pci'`).Scan(&ov)
	if !strings.Contains(string(ov), `"`+sqlAllReportName+`"`) || strings.Contains(string(ov), "SQL Detayı") {
		t.Errorf("uyum özelleştirmesi: %s", ov)
	}
	// Core reports: unchanged ones were hidden, the one with a filter was kept; old names resolve.
	del, _ := cat.Deleted(ctx)
	for _, n := range []string{"Qubesight Sessions", "Qubesight Guardium Logins", "Qubesight Birleşik Rapor (Sessions + Full SQL)"} {
		if !del[reportNameKey(n)] {
			t.Errorf("%q gizlenmeliydi", n)
		}
	}
	if del[reportNameKey("Qubesight Full Sql")] || len(res.KeptCore) != 1 {
		t.Errorf("değiştirilmiş çekirdek rapor korunmalı: %+v", res.KeptCore)
	}
	for old, want := range map[string]string{"Oturum ve Bağlantılar": sessionsReportName, "SQL Detayı": sqlAllReportName, "Qubesight Sessions": sessionsReportName, "Guardium Activity Audit (Tüm Veritabanı Aktiviteleri)": allActivityName} {
		if got, ok := cat.ResolveAlias(ctx, old); !ok || got != want {
			t.Errorf("alias %q -> %q %v, want %q", old, got, ok, want)
		}
		if d, err := cat.Find(ctx, old); err != nil || d == nil || d.Name != want {
			t.Errorf("Find(%q) = %+v %v", old, d, err)
		}
	}
	if _, ok := cat.ResolveAlias(ctx, "Qubesight Full Sql"); ok {
		t.Error("korunan rapor için alias olmamalı")
	}
	// Nothing breaks when it runs again; even if the key is deleted and it runs again the result is the same (idempotent).
	if r2, err := cat.EnsureRetiredReports2140(ctx); err != nil || !r2.AlreadyDone {
		t.Fatalf("ikinci çalıştırma: %+v %v", r2, err)
	}
	if _, err := pg.ExecContext(ctx, `DELETE FROM report_catalog_migrations WHERE migration_key = $1`, dedupeKey2140); err != nil {
		t.Fatal(err)
	}
	r3, err := cat.EnsureRetiredReports2140(ctx)
	if err != nil || len(r3.KeptAsCopy) != 0 || r3.Deliveries != 0 || r3.Alerts != 0 {
		t.Fatalf("yeniden çalıştırma: %+v %v", r3, err)
	}
	var cnt int
	_ = pg.QueryRowContext(ctx, `SELECT COUNT(*) FROM report_deliveries WHERE report_name = $1`, sqlAllReportName).Scan(&cnt)
	if cnt != 1 {
		t.Errorf("gönderim sayısı değişmemeli: %d", cnt)
	}
}

func TestRetireDuplicateReportsKeepsCustomerChanges(t *testing.T) {
	cat, pg := dedupeCatalog(t)
	ctx := context.Background()
	dedupeAsOf2139(t, cat, pg)
	// The customer added their own filter and column to "Oturum ve Bağlantılar".
	d, _ := cat.Find(ctx, "Oturum ve Bağlantılar")
	d.SavedParams = append(d.SavedParams, p("db_user", "=ALI"))
	d.Columns = append(d.Columns, "os_user")
	data, _ := json.Marshal(d)
	if _, err := pg.ExecContext(ctx, `UPDATE report_definitions SET definition = $1 WHERE name_key = $2`, data, reportNameKey("Oturum ve Bağlantılar")); err != nil {
		t.Fatal(err)
	}
	_, delSess, _ := dedupeRefs(t, pg)
	res, err := cat.EnsureRetiredReports2140(ctx)
	if err != nil {
		t.Fatal(err)
	}
	copyName := "Oturum ve Bağlantılar" + retiredCopySuffix
	if res.KeptAsCopy["Oturum ve Bağlantılar"] != copyName {
		t.Fatalf("değiştirilmiş rapor kopya olarak kalmalı: %+v", res.KeptAsCopy)
	}
	kept, _ := cat.Find(ctx, copyName)
	if kept == nil || paramSet(kept.SavedParams) != paramSet(d.SavedParams) || len(kept.Columns) != len(d.Columns) {
		t.Fatalf("müşteri değişiklikleri korunmalı: %+v", kept)
	}
	// The linked delivery and the old name follow the customer's copy; the other (unchanged) reports were still merged into the survivor.
	var rn string
	if err := pg.QueryRowContext(ctx, `SELECT report_name FROM report_deliveries WHERE id = $1`, delSess).Scan(&rn); err != nil || rn != copyName {
		t.Fatalf("gönderim kopyayı izlemeli: %q %v", rn, err)
	}
	if got, ok := cat.ResolveAlias(ctx, "Oturum ve Bağlantılar"); !ok || got != copyName {
		t.Fatalf("eski ad kopyayı açmalı: %q %v", got, ok)
	}
	if n := len(res.Merged); n < 4 {
		t.Fatalf("değişmeyen raporlar katılmalıydı: %v", res.Merged)
	}
}

func TestRetireDuplicateReportsDoesNotTouchWhenSurvivorWasDeleted(t *testing.T) {
	cat, pg := dedupeCatalog(t)
	ctx := context.Background()
	dedupeAsOf2139(t, cat, pg)
	if _, err := pg.ExecContext(ctx, `DELETE FROM report_definitions WHERE name_key = $1`, reportNameKey(sqlAllReportName)); err != nil {
		t.Fatal(err)
	}
	res, err := cat.EnsureRetiredReports2140(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := cat.Find(ctx, "SQL Detayı"); d == nil {
		t.Fatal("kalan rapor silinmişse eski rapor yerinde kalmalı (müşteri hiçbir raporsuz kalmasın)")
	}
	if len(res.Skipped) == 0 {
		t.Fatalf("atlananlar bildirilmeli: %+v", res)
	}
}

func TestRetireDuplicateReportsIsClusterSafe(t *testing.T) {
	cat, pg := dedupeCatalog(t)
	dedupeAsOf2139(t, cat, pg)
	dedupeRefs(t, pg)
	var wg sync.WaitGroup
	results := make([]Retire2140Result, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = cat.EnsureRetiredReports2140(context.Background())
		}(i)
	}
	wg.Wait()
	applied := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("eşzamanlı çalıştırma hatası: %v", errs[i])
		}
		if !results[i].AlreadyDone {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("dört düğümden tam biri uygulamalı, %d uyguladı", applied)
	}
}

func TestFreshInstallHasNoDuplicateDefaultReports(t *testing.T) {
	cat, _ := dedupeCatalog(t)
	ctx := context.Background()
	if _, err := cat.EnsureRetiredReports2140(ctx); err != nil {
		t.Fatal(err)
	}
	rm := &ReportManager{Catalog: cat}
	rec := httptest.NewRecorder()
	rm.ReportTemplatesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/reports/catalog", nil))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Reports []struct {
			ReportName string `json:"report_name"`
		} `json:"reports"`
		Aliases map[string]string `json:"aliases"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, r := range out.Reports {
		listed[r.ReportName] = true
	}
	for _, r := range retiredReports2140 {
		if listed[r.Old] {
			t.Errorf("yeni kurulumda %q olmamalı", r.Old)
		}
		if !listed[r.Survivor] {
			t.Errorf("kalan rapor %q listede olmalı", r.Survivor)
		}
		if out.Aliases[r.Old] != r.Survivor {
			t.Errorf("eski ad %q yanıtın aliases alanında %q'ye çözülmeli: %q", r.Old, r.Survivor, out.Aliases[r.Old])
		}
	}
	// A duplicate does not come back when the ready templates are restored either.
	if _, err := cat.RestoreBuiltins(ctx); err != nil {
		t.Fatal(err)
	}
	del, _ := cat.Deleted(ctx)
	for _, r := range retiredReports2140 {
		if r.Core && !del[reportNameKey(r.Old)] {
			t.Errorf("%q geri yüklemeyle geri gelmemeli", r.Old)
		}
	}
	// There are no names removed in the seed.
	for _, d := range builtinReportDefinitions() {
		for _, r := range retiredReports2140 {
			if reportNameKey(d.Name) == reportNameKey(r.Old) {
				t.Errorf("tohum %q'yi hâlâ içeriyor", r.Old)
			}
		}
	}
}
