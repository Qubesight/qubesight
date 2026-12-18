// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// A deleted ready template (with a definition row or built-in) comes back with "Restore ready templates"; a ready template the user changed and
// a custom template the user deleted stay as they are. Negative control: the templates deleted before the restore are not in the catalog.
func TestRestoreBuiltinReportTemplates(t *testing.T) {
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
	starter := starterReportTemplates()[0].Name // "Tüm Aktivite (Özet)"
	edited := starterReportTemplates()[1].Name
	core := coreReportItems()[0].ReportName
	custom := "Benim Raporum"

	// The user changes a ready template, adds and deletes a custom template, deletes a ready template and a built-in report.
	list, err := cat.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range list {
		if list[i].Name == edited {
			list[i].Description = "değiştirildi"
		}
	}
	list = append(list, ReportDefinition{Name: custom, Columns: []string{"time"}})
	if err := cat.Replace(ctx, list); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{custom, starter, core} {
		if _, err := cat.Delete(ctx, name, ""); err != nil {
			t.Fatal(err)
		}
	}
	names := func() map[string]ReportDefinition {
		l, err := cat.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]ReportDefinition{}
		for _, d := range l {
			m[d.Name] = d
		}
		return m
	}
	deleted, _ := cat.Deleted(ctx)
	if _, ok := names()[starter]; ok || !deleted[reportNameKey(starter)] || !deleted[reportNameKey(core)] {
		t.Fatalf("ön koşul: silinen hazır şablon ve yerleşik rapor gizli olmalı")
	}

	// The restore is done through the endpoint (handler) open only to the administrator.
	rm := NewReportManager(cat, nil)
	rec := httptest.NewRecorder()
	rm.Handler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/system/reports/restore-builtins", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("restore-builtins: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Restored []string `json:"restored"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, n := range resp.Restored {
		got[n] = true
	}
	// 2.0.140: the built-in "Qubesight ..." reports merged with the surviving reports that do the same job; the restore does not bring them back.
	if len(resp.Restored) != 1 || !got[starter] || got[core] {
		t.Fatalf("geri gelen: %v (beklenen yalnız %q; %q kalana katıldı, geri gelmemeli)", resp.Restored, starter, core)
	}
	m := names()
	if _, ok := m[starter]; !ok {
		t.Fatalf("%q geri gelmedi", starter)
	}
	if m[edited].Description != "değiştirildi" {
		t.Fatalf("değiştirilmiş hazır şablonun üzerine yazıldı: %+v", m[edited])
	}
	if _, ok := m[custom]; ok {
		t.Fatalf("kullanıcının sildiği özel şablon geri gelmemeli")
	}
	deleted, _ = cat.Deleted(ctx)
	if deleted[reportNameKey(starter)] || !deleted[reportNameKey(core)] || !deleted[reportNameKey(custom)] {
		t.Fatalf("silme işaretleri: %v", deleted)
	}
	// The second call changes nothing.
	again, err := cat.RestoreBuiltins(ctx)
	if err != nil || len(again) != 0 {
		t.Fatalf("ikinci geri yükleme: %v %v", again, err)
	}
}
