// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// Every built-in report and ready template must have an English name and description; if the category is Turkish it must have an English one too.
func TestBuiltinReportsHaveEnglishText(t *testing.T) {
	names := []string{}
	categories := map[string]bool{}
	for _, item := range coreReportItems() {
		names = append(names, item.ReportName)
		categories[item.Category] = true
	}
	for _, def := range builtinReportDefinitions() {
		names = append(names, def.Name)
		categories[def.Category] = true
	}
	for _, name := range names {
		text, ok := builtinReportENByKey[reportNameKey(name)]
		if !ok {
			t.Errorf("%q: İngilizce metin yok", name)
			continue
		}
		if strings.TrimSpace(text.Name) == "" || strings.TrimSpace(text.Description) == "" {
			t.Errorf("%q: İngilizce ad/açıklama boş: %+v", name, text)
		}
		if strings.Contains(text.Description, "Md.") {
			t.Errorf("%q: İngilizce açıklamada 'Md.' kalmış: %s", name, text.Description)
		}
	}
	if len(builtinReportEN) != len(builtinReportENByKey) {
		t.Errorf("builtinReportEN anahtarları büyük/küçük harf farkıyla çakışıyor")
	}
	for cat := range categories {
		if cat == "" || !strings.ContainsAny(cat, "çğıöşüÇĞİÖŞÜ") {
			continue
		}
		if strings.TrimSpace(reportCategoryEN[cat]) == "" {
			t.Errorf("kategori %q: İngilizce başlık yok", cat)
		}
	}
}

// The English text is added only to a ready report; a changed description and a user report stay as they are.
func TestLocalizeReportCatalogItem(t *testing.T) {
	desc := builtinReportDescriptions()
	audit := defaultAuditReportTemplates()[0]

	got := localizeReportCatalogItem(GuardiumReportItem{ReportName: audit.Name, Description: audit.Description, Category: audit.Category, Builtin: true}, desc)
	if got.ReportName != audit.Name || got.NameEN != "Failed Login Attempts" || got.DescriptionEN == "" || got.CategoryEN != "Audit · Authentication and Access" {
		t.Fatalf("hazır şablon: %+v", got)
	}

	edited := localizeReportCatalogItem(GuardiumReportItem{ReportName: audit.Name, Description: "Bizim açıklamamız", Builtin: true}, desc)
	if edited.NameEN == "" || edited.DescriptionEN != "" {
		t.Fatalf("değiştirilmiş açıklama İngilizceyle ezilmemeli: %+v", edited)
	}

	custom := localizeReportCatalogItem(GuardiumReportItem{ReportName: "Benim Raporum", Description: "Özel", Category: "Özel Raporlar"}, desc)
	if custom.NameEN != "" || custom.DescriptionEN != "" || custom.CategoryEN != "" {
		t.Fatalf("kullanıcı raporu: %+v", custom)
	}

	// The default description generated in the catalog for a user report with an empty description is translated; the name and category belong to the user.
	def := localizeReportCatalogItem(GuardiumReportItem{ReportName: "Benim Raporum", Description: "Kullanıcı tanımlı özel rapor (7 seçili kolon).", Category: "Özel Raporlar"}, desc)
	if def.DescriptionEN != "User-defined custom report (7 selected columns)." || def.NameEN != "" || def.CategoryEN != "" {
		t.Fatalf("varsayılan açıklama: %+v", def)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, k := range []string{"report_name", "description", "category", "builtin", "name_en", "description_en", "category_en"} {
		if _, ok := m[k]; !ok {
			t.Errorf("JSON alanı eksik: %s (%s)", k, raw)
		}
	}
}
