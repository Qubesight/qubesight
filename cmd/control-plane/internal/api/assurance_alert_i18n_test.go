// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

const turkishLetters = "ıİşŞğĞçÇöÖüÜ"

// Every built-in rule must have an English name and description; no non-built-in id may remain in the table.
func TestBuiltinRulesHaveEnglish(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range builtinRules() {
		seen[r.ID] = true
		en, ok := builtinRuleEN[r.ID]
		if !ok {
			t.Errorf("%s: İngilizce ad/açıklama yok (builtinRuleEN)", r.ID)
			continue
		}
		if strings.TrimSpace(en[0]) == "" || strings.TrimSpace(en[1]) == "" {
			t.Errorf("%s: İngilizce ad ya da açıklama boş", r.ID)
		}
		if strings.ContainsAny(en[0]+en[1], turkishLetters) {
			t.Errorf("%s: İngilizce metinde Türkçe harf var: %q / %q", r.ID, en[0], en[1])
		}
		rr := r
		localizeRule(&rr)
		if rr.NameEN != en[0] || rr.DescriptionEN != en[1] {
			t.Errorf("%s: localizeRule İngilizceyi eklemedi", r.ID)
		}
		if rr.Name != r.Name || rr.Description != r.Description {
			t.Errorf("%s: localizeRule Türkçe metni değiştirdi", r.ID)
		}
	}
	for id := range builtinRuleEN {
		if !seen[id] {
			t.Errorf("builtinRuleEN içinde yerleşik olmayan kimlik: %s", id)
		}
	}
}

// A rule created by the user stays as written.
func TestLocalizeRuleCustomUnchanged(t *testing.T) {
	r := AlertRule{ID: "rule-abc", Name: "Benim kuralım", Description: "açıklama"}
	localizeRule(&r)
	if r.NameEN != "" || r.DescriptionEN != "" {
		t.Fatalf("özel kurala İngilizce eklendi: %+v", r)
	}
	if got := ruleNameEN(r); got != "Benim kuralım" {
		t.Fatalf("ruleNameEN özel kuralda adı korumalı, alınan %q", got)
	}
	// Even if it carries a built-in id, if built_in=false (a custom rule) it is not touched.
	r2 := AlertRule{ID: "login-burst", Name: "x", BuiltIn: false}
	localizeRule(&r2)
	if r2.NameEN != "" {
		t.Fatalf("built_in=false kurala İngilizce eklendi")
	}
}

// The English title of old rows (title_en empty) is derived from known patterns; an unknown title returns empty.
func TestAlertTitleENFallback(t *testing.T) {
	cases := []struct{ rule, tr, en string }{
		{"health-no-channel", "Etkin bildirim kanalı yok", "No enabled notification channel"},
		{"guardium-policy-alert", "Guardium politika alarmı", "Guardium policy alert"},
		{"login-burst", "Başarısız giriş yoğunluğu: sa ← 10.0.0.5", "Failed login burst: sa ← 10.0.0.5"},
		{"guardium-agent-down", "Guardium Universal Connector pasif: couchbase:3:x", "Guardium Universal Connector inactive: couchbase:3:x"},
		{"guardium-agent-down", "Guardium S-TAP / ajan pasif", "Guardium S-TAP / agent inactive"},
		{"guardium-agent-down", "Guardium S-TAP motorlarının bir kısmı pasif: db1", "Some Guardium S-TAP engines inactive: db1"},
		{"guardium-unit-down", "Guardium Kollektör çevrimdışı: coll1", "Guardium Collector offline: coll1"},
		{"guardium-resource", "Guardium Kollektör: coll1 /var disk doluluğu", "Guardium Collector: coll1 /var disk usage"},
		{"sensitive-delete", "Hassas nesnede DELETE: crm.customers", "DELETE on sensitive object: crm.customers"},
		{"health-disk", `Disk dolu: ClickHouse diski "default" %91`, `Disk full: ClickHouse disk "default" at 91%`},
		{"health-restore-failed", "Restore hataları: son 24 saatte 3 dosya", "Restore errors: 3 files in the last 24 hours"},
		{"health-storage-lifecycle", "Disk dolu: gelen olaylar bekletiliyor (%95)", "Disk full: incoming events on hold (95%)"},
		{"login-burst", "Başarısız giriş yoğunluğu (kaba kuvvet): 4 ek eşleşme bastırıldı", "Failed login burst (brute force): 4 additional matches suppressed"},
		{"login-burst", "[TEST] Başarısız giriş yoğunluğu: u ← 1.2.3.4", "[TEST] Failed login burst: u ← 1.2.3.4"},
		{"rule-x", "Kullanıcının serbest başlığı", ""},
	}
	for _, c := range cases {
		if got := alertTitleENFallback(c.rule, c.tr); got != c.en {
			t.Errorf("%q → %q, beklenen %q", c.tr, got, c.en)
		}
	}
	a := Alert{RuleID: "health-disk", RuleName: "Disk dolu", Title: "Disk dolu: ClickHouse diski \"d\" %90"}
	localizeAlert(&a)
	if a.RuleNameEN != "Server disk full" || a.TitleEN != `Disk full: ClickHouse disk "d" at 90%` {
		t.Fatalf("localizeAlert: %+v", a)
	}
	// A saved English title is not overwritten by the derived one.
	b := Alert{RuleID: "health-disk", Title: "Disk dolu", TitleEN: "Stored EN"}
	localizeAlert(&b)
	if b.TitleEN != "Stored EN" {
		t.Fatalf("kayıtlı title_en ezildi: %q", b.TitleEN)
	}
}

// Bilingual titles of the Guardium health alarms: the old-row translation (Turkish pattern -> English) must be the same as the newly generated
// English title (the patterns must not drift from the detector).
func TestGuardiumHealthTitlesBilingual(t *testing.T) {
	views := []healthStateView{
		{Role: healthRoleUC, Name: "couchbase:3:x", Reason: reasonInactive},
		{Role: healthRoleStap, Name: "db1", Reason: reasonEnginesPartial, Detail: "2/3"},
		{Role: healthRoleStap, Name: "db2", Reason: reasonResponseStale, Detail: "20 dk"},
		{Role: healthRoleStap, Name: "db3", Reason: "other", State: "down"},
		{Role: healthRoleCollector, Name: "coll1", Reason: reasonOffline},
		{Role: healthRoleAppNode, Name: "app1", Reason: reasonUnreachable},
		{Role: healthRoleGIM, Name: "gim1", Reason: reasonModuleFailed, Detail: "1"},
		{Role: healthRoleGIM, Name: "gim2", Reason: reasonModulePending, Detail: "1"},
	}
	for _, v := range views {
		var title, summary Loc
		switch v.Role {
		case healthRoleUC, healthRoleStap:
			title, summary = healthAgentSummary(v, 90)
		case healthRoleGIM:
			title, summary = healthGIMSummary(v, 90)
		default:
			title, summary = healthUnitSummary(v, 90)
		}
		if title.TR == "" || title.EN == "" || summary.TR == "" || summary.EN == "" {
			t.Errorf("%s: boş metin: %+v %+v", v.Name, title, summary)
		}
		if strings.ContainsAny(title.EN+summary.EN, turkishLetters) {
			t.Errorf("%s: İngilizce metinde Türkçe harf: %q / %q", v.Name, title.EN, summary.EN)
		}
		if got := alertTitleENFallback("guardium-agent-down", title.TR); got != title.EN {
			t.Errorf("%q: eski satır çevirisi %q, dedektörün İngilizcesi %q", title.TR, got, title.EN)
		}
	}
}
