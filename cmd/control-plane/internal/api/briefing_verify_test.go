// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"
)

func l4Facts() briefingFacts {
	return briefingFacts{
		Ingest: &briefIngest{Last24h: 2131, Median7d: 9493, Groups: []briefIngestGroup{{Name: "SQLSERVER", Last24h: 2131, Median7d: 9493, ActiveDays: 7}}},
		Alerts: &briefAlerts{Open: 30, New24h: 20, ByCategory: map[string]int64{"data_activity": 10}, NewByCat: map[string]int64{"data_activity": 6, "policy": 6, "report_alert": 8}},
	}
}

func TestCompareNums(t *testing.T) {
	for _, c := range []struct {
		cur, base int64
		dir       string
		pct       int
	}{{2131, 9493, "lower", 78}, {150, 100, "higher", 50}, {101, 100, "same", 1}, {5, 0, "none", 0}} {
		got := compareNums(c.cur, c.base)
		if got.Dir != c.dir || got.Pct != c.pct {
			t.Errorf("%d vs %d: %+v", c.cur, c.base, got)
		}
	}
	if s := compareNums(2131, 9493).text("the typical day"); s != "78 % lower than the typical day" {
		t.Fatalf("hazır cümle: %q", s)
	}
}

func TestBriefingPromptCarriesReadyComparisons(t *testing.T) {
	f := l4Facts()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	p := briefingPrompt(f, nil, "Europe/Istanbul", now.Add(-24*time.Hour), now, 6000)
	for _, want := range []string{"78 % lower than the typical day", "opened in the last 24 h in total", "these add up to 20"} {
		if !strings.Contains(p, want) {
			t.Fatalf("istemde %q yok:\n%s", want, p)
		}
	}
	if strings.Contains(p, "map[") {
		t.Fatalf("Go harita biçimi modele gitmemeli:\n%s", p)
	}
}

// 2.0.124 local model test: a direction error ("high" for a low) and a total error ("8 new alarms") fall back to the template.
func TestVerifyBriefingVariantRejectsDirectionAndTotals(t *testing.T) {
	f := l4Facts()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	prompt := briefingPrompt(f, nil, "Europe/Istanbul", now.Add(-24*time.Hour), now, 6000)
	bad := &briefingVariant{Summary: L("Son 24 saatte 2131 olay işlendi; bu, günlük ortalamanın (9493) belirgin şekilde üzerinde.", "2131 events were processed, significantly higher than the typical daily average of 9493.")}
	v := verifyBriefingVariant(bad, f, nil, prompt)
	if strings.Contains(v.Summary.TR, "üzerinde") || strings.Contains(v.Summary.EN, "higher") {
		t.Fatalf("yanlış yönlü metin şablonla değişmeli: %+v", v.Summary)
	}
	if v.Fallback == "" || v.FallbackEN == "" {
		t.Fatal("görünür açıklama olmalı")
	}
	bad = &briefingVariant{Summary: L("8 yeni alarm açıldı: 6 veri etkinliği, 6 politika, 8 rapor alarmı.", "8 new alarms opened: 6 data activity, 6 policy, 8 report alerts.")}
	if v := verifyBriefingVariant(bad, f, nil, prompt); strings.Contains(v.Summary.EN, "8 new alarms") {
		t.Fatalf("toplam hatası şablona dönmeli: %+v", v.Summary)
	}
	good := &briefingVariant{Summary: L("Son 24 saatte 2131 olay işlendi; tipik günden %78 daha düşük. 20 yeni alarm açıldı.", "2131 events were processed, 78 % lower than the typical day. 20 new alarms opened.")}
	v = verifyBriefingVariant(good, f, nil, prompt)
	if v.Fallback != "" || !strings.Contains(v.Summary.EN, "78 % lower") {
		t.Fatalf("doğru metin korunmalı: %+v", v)
	}
	invented := &briefingVariant{Summary: L("Son 24 saatte 4242 olay işlendi.", "4242 events were processed.")}
	if v := verifyBriefingVariant(invented, f, nil, prompt); v.Fallback == "" {
		t.Fatal("olgularda olmayan sayı reddedilmeli")
	}
}

// 2.0.138 lab: the local model wrote English into the summary_tr field; an English sentence was visible in the Turkish UI. Now it falls back to the template.
func TestVerifyBriefingVariantRejectsEnglishInTurkishField(t *testing.T) {
	f := l4Facts()
	now := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	prompt := briefingPrompt(f, nil, "Europe/Istanbul", now.Add(-24*time.Hour), now, 6000)
	en := "2131 events were processed, 78 % lower than the typical day. 20 new alarms opened."
	v := verifyBriefingVariant(&briefingVariant{Summary: L(en, en)}, f, nil, prompt)
	if v.Summary.TR == en || briefTextIsEnglish(v.Summary.TR) {
		t.Fatalf("İngilizce yazılmış Türkçe alan şablona dönmeli: %q", v.Summary.TR)
	}
	if v.Fallback == "" {
		t.Fatal("görünür açıklama olmalı")
	}
	if !briefTextIsEnglish("The team should investigate the status of the agents") || briefTextIsEnglish("Son 24 saatte 2131 olay işlendi; tipik günden %78 daha düşük.") || briefTextIsEnglish("Guardium sağlığı normal değil, 1 ajan kapalı") {
		t.Fatal("dil sezgisi yanlış")
	}
}
