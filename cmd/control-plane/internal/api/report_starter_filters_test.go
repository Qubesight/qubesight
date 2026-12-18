// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.139: the five starter templates filter what their name says. Fixed set: SQL, session open/close, access with object, access record without text, failed SQL,
// partially successful SQL, failed session and exception with error text. Every report goes through a real ClickHouse query with its own filters.
func TestStarterReportsSelectTheRowsTheirNamesPromise(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := gm.ReportCatalog.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gm.ReportCatalog.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	at := func(m int) string { return now.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05.000") }
	insertEvents(t, conn, []testEvent{
		{ts: at(60), reqType: "DB_SQL", user: "u1sql", ip: "10.0.0.1", verb: "SELECT", sql: "SELECT * FROM t", objects: "t", sessionID: "S1", sessionStart: at(60)},
		{ts: at(55), reqType: "SESSION_CONNECT", user: "u2conn", ip: "10.0.0.2", verb: "CONNECT", sessionID: "S2"},
		{ts: at(50), reqType: "SESSION_DISCONNECT", user: "u3disc", ip: "10.0.0.2", verb: "DISCONNECT", sessionID: "S2"},
		{ts: at(45), reqType: "DB_SQL", user: "u4fail", ip: "10.0.0.1", verb: "INSERT", sql: "INSERT INTO orders VALUES (1)", objects: "orders", succeeded: "FALSE", errText: "ORA-00001", sessionID: "S1"},
		{ts: at(40), reqType: "DB_ACCESS", user: "u5acc", ip: "10.0.0.1", verb: "SELECT", objects: "x", sessionID: "S1"},
		{ts: at(35), reqType: "EXCEPTION", user: "u6exc", ip: "10.0.0.1", rule: "SQL_ERROR", errText: "SQL_ERROR: syntax", sessionID: "S1"},
		{ts: at(30), reqType: "SESSION_CONNECT", user: "u7badlogin", ip: "10.0.0.3", verb: "CONNECT", succeeded: "FALSE", sessionID: "S3"},
		{ts: at(25), reqType: "DB_SQL", user: "u8partial", ip: "10.0.0.1", verb: "UPDATE", sql: "UPDATE t SET a=1", objects: "t", succeeded: "PARTIAL", sessionID: "S1"},
	})
	run := func(name string) (users []string, rows []map[string]any) {
		t.Helper()
		def, _ := gm.ReportCatalog.Find(ctx, name)
		if def == nil {
			t.Fatalf("şablon yok: %s", name)
		}
		params := map[string]any{}
		for _, sp := range def.SavedParams {
			params[sp.Key] = sp.Value
		}
		body := map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": name,
			"from_date": now.Add(-3 * time.Hour).Format(time.RFC3339), "to_date": now.Add(time.Minute).Format(time.RFC3339),
			"fetch_size": 100, "index_from": 1, "parameters": params, "progressive": true}
		b, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(b))))
		var out struct {
			Data  []map[string]any `json:"data"`
			Error string           `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error != "" {
			t.Fatalf("%s: %v %s", name, err, w.Body.String())
		}
		for _, r := range out.Data {
			users = append(users, fmt.Sprint(r["DB User Name"]))
		}
		sort.Strings(users)
		return users, out.Data
	}
	// All Activity: unfiltered, all eight rows; the session close row explains itself with its command class.
	users, rows := run("Tüm Aktivite (Özet)")
	if len(users) != 8 {
		t.Fatalf("Tüm Aktivite: %v", users)
	}
	for _, r := range rows {
		if r["DB User Name"] == "u3disc" && r["Command Class"] != "SESSION" {
			t.Fatalf("DISCONNECT satırının komut sınıfı: %v", r["Command Class"])
		}
		if r["DB User Name"] == "u1sql" && r["Command Class"] != "SELECT" {
			t.Fatalf("SELECT satırının komut sınıfı: %v", r["Command Class"])
		}
	}
	want := map[string]string{
		// 2.0.140: "SQL Detayı" and "Oturum ve Bağlantılar" were merged into the survivors (SQL Aktivitesi (Tümü), Tüm Oturumlar; see report_sessions_test.go).
		// records that have an object
		"Nesne Erişimi": "u1sql,u4fail,u5acc,u8partial",
		// failed/partially failed or error text filled
		"Hatalar ve Başarısız İşlemler": "u4fail,u6exc,u7badlogin,u8partial",
	}
	for name, exp := range want {
		got, _ := run(name)
		if strings.Join(got, ",") != exp {
			t.Errorf("%s: %v, beklenen %s", name, got, exp)
		}
	}
}

func upgradeEnv(t *testing.T) (*ReportCatalog, func(name string, d ReportDefinition)) {
	t.Helper()
	pg := testutil.Postgres(t)
	ctx := context.Background()
	cat := NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := cat.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cat.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cat.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	// Existing installation: the shipped OLD (unfiltered) versions are stored.
	put := func(name string, d ReportDefinition) {
		cur, _ := cat.Find(ctx, name)
		if cur == nil {
			return // 2.0.140: "SQL Detayı" and "Oturum ve Bağlantılar" are no longer in the seed (merged into the survivors; report_dedupe.go)
		}
		d.ID = cur.ID
		d, _ = normalizeReportDefinition(d)
		data, _ := json.Marshal(d)
		if _, err := pg.ExecContext(ctx, `UPDATE report_definitions SET definition = $1 WHERE name_key = $2`, data, reportNameKey(name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range shippedStarterTemplates2138() {
		put(o.Name, o)
	}
	for name, pair := range templateUpgrades2139() {
		if name == "Başarısız SQL Komutları" {
			put(name, pair[0])
		}
	}
	return cat, put
}

// Upgrade: an unchanged one is renewed, what the user edited is not touched, a deleted one does not come back, the second run does nothing.
func TestStarterTemplateUpgrade2139(t *testing.T) {
	cat, put := upgradeEnv(t)
	ctx := context.Background()
	pg, _ := cat.db()
	// The user changed the description of "Hatalar ve Başarısız İşlemler"; deleted "Nesne Erişimi"; narrowed the columns of "Tüm Aktivite (Özet)".
	errRep, _ := cat.Find(ctx, "Hatalar ve Başarısız İşlemler")
	errRep.Description = "benim açıklamam"
	put("Hatalar ve Başarısız İşlemler", *errRep)
	allAct, _ := cat.Find(ctx, "Tüm Aktivite (Özet)")
	allAct.Columns = []string{"time", "db_user"}
	put("Tüm Aktivite (Özet)", *allAct)
	if _, err := cat.Delete(ctx, "Nesne Erişimi", ""); err != nil {
		t.Fatal(err)
	}
	// The number of linked deliveries and report alarms is reported.
	if _, err := pg.ExecContext(ctx, `INSERT INTO report_deliveries (name, report_name, window_kind, schedule) VALUES ('d1', 'Başarısız SQL Komutları', 'last_24h', '{}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	res, err := cat.EnsureTemplateFixes2139(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(res.Upgraded)
	wantUp := []string{"Başarısız SQL Komutları"}
	if !reflect.DeepEqual(res.Upgraded, wantUp) {
		t.Fatalf("yükseltilenler: %v, beklenen %v", res.Upgraded, wantUp)
	}
	if res.Deliveries["Başarısız SQL Komutları"] != 1 || len(res.Alerts) != 0 {
		t.Fatalf("bağlı gönderim/alarm: %+v", res)
	}
	byName := map[string]ReportDefinition{}
	for _, d := range append(starterReportTemplates(), defaultAuditReportTemplates()...) {
		byName[d.Name] = d
	}
	for _, name := range wantUp {
		got, _ := cat.Find(ctx, name)
		if !sameReportDef(*got, byName[name]) {
			t.Errorf("%s yeni sürüme eşit değil: %+v", name, got)
		}
	}
	if got, _ := cat.Find(ctx, "Hatalar ve Başarısız İşlemler"); got.Description != "benim açıklamam" || len(got.SavedParams) != 0 {
		t.Fatalf("düzenlenen rapora dokunulmamalı: %+v", got)
	}
	if got, _ := cat.Find(ctx, "Tüm Aktivite (Özet)"); !reflect.DeepEqual(got.Columns, []string{"sql_timestamp", "db_user"}) || len(got.SavedParams) != 0 {
		t.Fatalf("kıstırılan rapora dokunulmamalı: %+v", got)
	}
	if got, _ := cat.Find(ctx, "Nesne Erişimi"); got != nil {
		t.Fatal("silinen rapor geri eklenmemeli")
	}
	// It runs once; afterwards it is not touched even if the user manually puts back the old version.
	res2, err := cat.EnsureTemplateFixes2139(ctx)
	if err != nil || len(res2.Upgraded) != 0 {
		t.Fatalf("ikinci çalıştırma: %+v %v", res2, err)
	}
	// New installation: the templates are already the new version; the upgrade touches none of them.
	cat2, _ := upgradeEnvFresh(t)
	res3, err := cat2.EnsureTemplateFixes2139(ctx)
	if err != nil || len(res3.Upgraded) != 0 {
		t.Fatalf("yeni kurulum: %+v %v", res3, err)
	}
}

func upgradeEnvFresh(t *testing.T) (*ReportCatalog, struct{}) {
	t.Helper()
	pg := testutil.Postgres(t)
	ctx := context.Background()
	if _, err := pg.ExecContext(ctx, `DELETE FROM report_definitions; DELETE FROM report_deleted_names; DELETE FROM report_catalog_migrations`); err != nil {
		t.Fatal(err)
	}
	cat := NewReportCatalog(staticDBProvider{db: pg}, filepath.Join(t.TempDir(), "reports.json"))
	if err := cat.ImportLegacy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cat.EnsureStarterTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cat.EnsureAuditTemplates(ctx); err != nil {
		t.Fatal(err)
	}
	return cat, struct{}{}
}

// The chain of old fixes is not broken: the old definition of an installation from before 2.0.138 is also upgraded in 2.0.139 after the 2.0.75 / 2.0.127 fixes.
func TestStarterTemplateUpgradeChainFromOlderShapes2139(t *testing.T) {
	cat, put := upgradeEnv(t)
	ctx := context.Background()
	old, _ := cat.Find(ctx, "Tüm Aktivite (Özet)")
	old.Columns = templateOldServerCols2127["Tüm Aktivite (Özet)"]
	old.Description = templateOldAllActivityDesc2075
	old.TimeRange = "24h"
	put("Tüm Aktivite (Özet)", *old)
	pg, _ := cat.db()
	if _, err := pg.ExecContext(ctx, `DELETE FROM report_catalog_migrations WHERE migration_key IN ($1, $2, $3)`, templateFixKey2075, templateFixKey2127, templateFixKey2139); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.EnsureTemplateFixes(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.EnsureTemplateFixes2127(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := cat.EnsureTemplateFixes2139(ctx)
	if err != nil || !containsStr(res.Upgraded, "Tüm Aktivite (Özet)") {
		t.Fatalf("zincir: %+v %v", res, err)
	}
	got, _ := cat.Find(ctx, "Tüm Aktivite (Özet)")
	if !sameReportDef(*got, starterReportTemplates()[0]) {
		t.Fatalf("zincir sonu: %+v", got)
	}
}

// Every ready report either carries at least one filter or is deliberately marked unfiltered (reportsWithoutFilterByDesign); a marked report is really unfiltered.
func TestDefaultReportsHaveFilterOrMarker(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range builtinReportDefinitions() {
		seen[d.Name] = true
		hasFilter := len(d.SavedParams) > 0
		reason, marked := reportsWithoutFilterByDesign[d.Name]
		switch {
		case !hasFilter && !marked:
			t.Errorf("%s: süzgeci yok ve 'tüm olaylar' işareti yok", d.Name)
		case hasFilter && marked:
			t.Errorf("%s: işaretli (%s) ama süzgeci var; işareti kaldırın", d.Name, reason)
		}
	}
	for name := range reportsWithoutFilterByDesign {
		if !seen[name] {
			t.Errorf("işaretli rapor yok: %s", name)
		}
	}
}

// The ready reports differ from each other and the name does not contradict the filter and columns: two reports (apart from the column list) do not carry the same filter + sort, and
// the column names mentioned in the description are in the column list.
func TestDefaultReportsAreDistinctAndColumnsMatchTheirPromise(t *testing.T) {
	type sig struct{ filters, sort, summary string }
	by := map[sig]string{}
	for _, d := range builtinReportDefinitions() {
		if len(d.SavedParams) == 0 || d.Summary != "" || d.IsAggregated {
			continue
		}
		ps := make([]string, 0, len(d.SavedParams))
		for _, p := range d.SavedParams {
			ps = append(ps, p.Key+"|"+p.Value)
		}
		sort.Strings(ps)
		cols := strings.Join(normTimeCols2127(d.Columns), ",")
		k := sig{strings.Join(ps, ";") + "#" + cols, d.Sort.Column + d.Sort.Order, d.Summary}
		if prev, dup := by[k]; dup {
			t.Errorf("%s ve %s aynı süzgeç, kolon ve sıralamayı taşıyor", prev, d.Name)
		}
		by[k] = d.Name
	}
	// Row reports whose name says error/failure bring the error column.
	for _, d := range builtinReportDefinitions() {
		n := strings.ToLower(d.Name)
		if d.Summary == "" && !d.IsAggregated && (strings.Contains(n, "başarısız sql") || strings.Contains(n, "hatalar ve")) && !containsStr(d.Columns, "error") {
			t.Errorf("%s: hata kolonu yok", d.Name)
		}
	}
}

// The TR and EN descriptions carry the same numbers and standard references (PCI 10.2.1.4, ISO A.8.15...); every starter template's English is updated when its Turkish changes.
func TestDefaultReportDescriptionsAgreeBetweenLanguages(t *testing.T) {
	tokens := regexp.MustCompile(`\d[\d.]*\d|\d`)
	for _, d := range builtinReportDefinitions() {
		en, ok := builtinReportEN[d.Name]
		if !ok {
			continue // a missing English is in another test (TestBuiltinReportsHaveEnglishText)
		}
		a, b := tokens.FindAllString(d.Description, -1), tokens.FindAllString(en.Description, -1)
		sort.Strings(a)
		sort.Strings(b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: sayı/standart başvuruları farklı: TR %v EN %v", d.Name, a, b)
		}
	}
	// The description of three starter templates explains their filter (2.0.140: SQL Detayı and Oturum ve Bağlantılar were merged into the survivors).
	need := map[string][2]string{
		"Tüm Aktivite (Özet)":           {"oturum açma/kapama", "session open/close"},
		"Nesne Erişimi":                 {"adı olan", "name an object"},
		"Hatalar ve Başarısız İşlemler": {"en yeniden eskiye", "newest first"},
	}
	for name, w := range need {
		var tr string
		for _, d := range starterReportTemplates() {
			if d.Name == name {
				tr = d.Description
			}
		}
		if !strings.Contains(tr, w[0]) || !strings.Contains(builtinReportEN[name].Description, w[1]) {
			t.Errorf("%s: açıklama süzgeci anlatmıyor (TR %q / EN %q)", name, tr, builtinReportEN[name].Description)
		}
	}
}
