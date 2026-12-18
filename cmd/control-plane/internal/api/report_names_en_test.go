// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 2.0.107: report names appeared in Turkish in the English UI (the question-answer's "All events: SQL Aktivitesi (Tümü)" line, chat
// tool output). Every ready report must have an English name and this name must not carry Turkish letters.
func TestEveryCatalogReportHasEnglishName(t *testing.T) {
	names := []string{}
	for _, item := range coreReportItems() {
		names = append(names, item.ReportName)
	}
	for _, def := range builtinReportDefinitions() {
		names = append(names, def.Name)
	}
	names = append(names, askRepAllSQL, askRepSelect, askRepDML, askRepDDL, askRepDCL, askRepExec, askRepFailed, askRepViolations, askRepUserSum)
	for _, n := range names {
		en := builtinReportNameEN(n)
		if strings.TrimSpace(en) == "" {
			t.Errorf("%q: İngilizce ad yok", n)
			continue
		}
		if strings.ContainsAny(en, "çğıöşüÇĞİÖŞÜ") {
			t.Errorf("%q: İngilizce adda Türkçe harf var: %q", n, en)
		}
		if d := builtinReportENByKey[reportNameKey(n)].Description; strings.ContainsAny(d, "çğıöşüÇĞİÖŞÜ") {
			t.Errorf("%q: İngilizce açıklamada Türkçe harf var: %q", n, d)
		}
	}
	for name, text := range builtinReportEN {
		if strings.ContainsAny(text.Name, "çğıöşüÇĞİÖŞÜ") {
			t.Errorf("builtinReportEN[%q]: İngilizce adda Türkçe harf var: %q", name, text.Name)
		}
	}
}

// The question-answer's report carries name_en; name stays as the Turkish identity (for opening in Reports).
func TestAskReportCarriesEnglishName(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		plan askPlan
		name string
		en   string
	}{
		{askPlan{}, askRepAllSQL, "SQL Activity (All)"},
		{askPlan{Filters: []askFilter{{Key: "op", Kind: "op", Value: "GRANT"}}}, askRepDCL, builtinReportNameEN(askRepDCL)},
	}
	for _, c := range cases {
		rep := askReportFor(c.plan, map[string]bool{}, "", now.Add(-time.Hour), now)
		if rep.Name != c.name || rep.NameEN == "" || rep.NameEN != c.en {
			t.Fatalf("rapor: %q / %q, beklenen %q / %q", rep.Name, rep.NameEN, c.name, c.en)
		}
		raw, _ := json.Marshal(rep)
		if !strings.Contains(string(raw), `"name_en":"`+c.en+`"`) {
			t.Fatalf("JSON'da name_en yok: %s", raw)
		}
	}
}

// The list_reports tool (MCP + chat) adds name_en to a ready report, does not add it to a user report, does not touch the identity.
func TestAddReportNamesEN(t *testing.T) {
	out := map[string]any{"reports": []any{
		map[string]any{"report_name": askRepFailed},
		map[string]any{"report_name": "Benim Raporum"},
		"bozuk",
	}}
	addReportNamesEN(out)
	list := out["reports"].([]any)
	first := list[0].(map[string]any)
	if first["report_name"] != askRepFailed || first["name_en"] != builtinReportNameEN(askRepFailed) || first["name_en"] == "" {
		t.Fatalf("hazır rapor: %+v", first)
	}
	if _, ok := list[1].(map[string]any)["name_en"]; ok {
		t.Fatalf("kullanıcı raporuna name_en eklenmemeli: %+v", list[1])
	}
	if addReportNamesEN(map[string]any{}) == nil {
		t.Fatal("boş yanıt nil dönmemeli")
	}
}
