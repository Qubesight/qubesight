// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"strings"
	"testing"
	"time"
)

func langSample() Notification {
	return Notification{Kind: "alert", Severity: SeverityHigh, Resolved: true, Test: true, Time: time.Unix(0, 0),
		Title: "Yedek gecikmiş: clickhouse", TitleEN: "Backup overdue: clickhouse",
		Summary: "Son başarılı yedek 3 gün önce.", SummaryEN: "Last successful backup 3 days ago.",
		Fields:  []Field{{Name: "Kullanıcı", NameEN: "User", Value: "ali"}, {Name: "Durum", NameEN: "State", Value: "olaylar bekletiliyor", ValueEN: "events on hold"}, {Name: "Ham", Value: "değişmez"}},
		Actions: []Action{{Kind: ActionReview, Label: "QubeSight'ta incele", LabelEN: "Review in QubeSight", URL: "https://qs/x"}}}
}

func TestLocalizeTurkishIsUnchanged(t *testing.T) {
	n := langSample()
	got := n.Localize("tr")
	if got.Title != n.Title || got.Summary != n.Summary || got.Fields[1].Value != n.Fields[1].Value || got.Actions[0].Label != n.Actions[0].Label {
		t.Fatalf("Türkçe bildirim değişti: %+v", got)
	}
	if !strings.Contains(got.Subject(), "[ÇÖZÜLDÜ]") || !strings.Contains(got.HTML(), "SINAMA BİLDİRİMİ") {
		t.Fatalf("Türkçe sabit metinler: %q", got.Subject())
	}
	if NormalizeLang("xx") != LangTR || NormalizeLang(" EN ") != LangEN {
		t.Fatal("NormalizeLang")
	}
}

func TestLocalizeEnglish(t *testing.T) {
	n := langSample()
	en := n.Localize("en")
	if en.Title != "Backup overdue: clickhouse" || en.Summary != "Last successful backup 3 days ago." {
		t.Fatalf("başlık/özet: %q / %q", en.Title, en.Summary)
	}
	if en.Fields[0].Name != "User" || en.Fields[1].Value != "events on hold" || en.Fields[2].Name != "Ham" || en.Fields[2].Value != "değişmez" {
		t.Fatalf("alanlar: %+v", en.Fields)
	}
	if en.Actions[0].Label != "Review in QubeSight" {
		t.Fatalf("eylem: %+v", en.Actions)
	}
	subj, body, txt := en.Subject(), en.HTML(), en.PlainText()
	if !strings.Contains(subj, "[RESOLVED]") || strings.Contains(subj, "ÇÖZÜLDÜ") || !strings.Contains(body, "TEST NOTIFICATION") || !strings.Contains(txt, "User: ali") {
		t.Fatalf("İngilizce gövde: %q\n%s", subj, txt)
	}
	// Localize produces a copy: the queued record (the original) keeps both languages.
	if n.Fields[0].Name != "Kullanıcı" || n.Actions[0].Label != "QubeSight'ta incele" || n.Lang != "" {
		t.Fatalf("orijinal değişti: %+v", n)
	}
}

// 2.0.107: SD keys follow the notification language. In Turkish (default) the keys are the same as before; in English they come from the English name,
// a field with no English name (Ham) keeps its Turkish name; the fixed keys (severity, kind, test) are the same in both languages.
func TestSyslogKeysFollowLanguage(t *testing.T) {
	tr := langSample()
	en := langSample()
	en.Lang = LangEN
	a, b := tr.ToSyslog(""), en.ToSyslog("")
	sa, sb := a.SD["qubesight@32473"], b.SD["qubesight@32473"]
	for _, k := range []string{"Kullanıcı", "Durum", "Ham", "severity", "kind", "test"} {
		if _, ok := sa[k]; !ok {
			t.Fatalf("Türkçede %q anahtarı yok: %v", k, sa)
		}
	}
	for _, k := range []string{"User", "State", "Ham", "severity", "kind", "test"} {
		if _, ok := sb[k]; !ok {
			t.Fatalf("İngilizcede %q anahtarı yok: %v", k, sb)
		}
	}
	if _, ok := sb["Kullanıcı"]; ok {
		t.Fatalf("İngilizcede Türkçe anahtar kaldı: %v", sb)
	}
	if sb["State"] != "events on hold" || !strings.HasPrefix(b.Text, "Backup overdue") || b.CEFName != "Backup overdue: clickhouse" {
		t.Fatalf("İngilizce syslog: %+v", b)
	}
	if sa["Durum"] != "olaylar bekletiliyor" || !strings.HasPrefix(a.Text, "Yedek gecikmiş") {
		t.Fatalf("Türkçe syslog: %+v", a)
	}
}

// 2.0.108: while the notification language setting is not saved the installation's language is used (previously every new installation started in Turkish).
func TestDefaultLangFollowsTheInstallation(t *testing.T) {
	for env, want := range map[string]string{"en": LangEN, "EN": LangEN, "tr": LangTR, "fr": "", "": ""} {
		t.Setenv(DefaultLangEnv, env)
		if got := DefaultLang(); got != want {
			t.Errorf("%s=%q: %q, beklenen %q", DefaultLangEnv, env, got, want)
		}
	}
}
