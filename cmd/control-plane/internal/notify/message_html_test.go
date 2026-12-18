// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"strings"
	"testing"
	"time"
)

// Alarm e-mail: severity with its readable name, category code with its readable name, group/regulation lists as labels, sensitivity level
// label + classes, key facts before details; values are escaped; in English the same layout with English texts.
func TestAlertEmailHTMLIsReadable(t *testing.T) {
	n := Notification{Kind: "alert", Severity: SeverityHigh, Title: "Hassas nesnede UPDATE: GRAYBENCH.public.odeme", Summary: "1 kullanıcı …", AlertID: 197920, RuleID: "rule-abc",
		Time: time.Date(2026, 11, 9, 12, 9, 48, 0, time.UTC), RawSQL: "UPDATE public.odeme SET id = id WHERE false",
		Fields: []Field{
			{Name: "Kural", Value: "PCI grubunda veri değişikliği (DML)"}, {Name: "Kategori", Value: "data_activity"},
			{Name: "Nesne", Value: "GRAYBENCH.public.odeme"}, {Name: "İşlem", Value: "UPDATE"}, {Name: "Hassasiyet", Value: "critical FIN/PCI"},
			{Name: "Kapsam", Value: "Sınıf – Ödeme kartı (PCI)"}, {Name: "Grup", Value: "Hassas – Kritik, Sınıf – Ödeme kartı (PCI), <b>x</b>"},
			{Name: "Düzenleme", Value: "PCI DSS 10.2.1"},
		}}
	h := n.HTML()
	for _, want := range []string{">YÜKSEK<", ">ALARM<", "Veri hareketi", ">Kritik<", ">FIN<", ">PCI<", ">Hassas – Kritik<", ">Sınıf – Ödeme kartı (PCI)<", "&lt;b&gt;x&lt;/b&gt;",
		">Ayrıntılar<", "Alarm #197920", "9 Kas 2026 12:09:48 UTC", "UPDATE public.odeme", ">Çalışan SQL<"} {
		if !strings.Contains(h, want) {
			t.Errorf("HTML'de %q yok", want)
		}
	}
	if strings.Contains(h, "data_activity") || strings.Contains(h, "<b>x</b>") {
		t.Error("kategori kodu ya da kaçışlanmamış değer görünüyor")
	}
	if strings.Index(h, ">GRAYBENCH.public.odeme<") > strings.Index(h, ">Ayrıntılar<") {
		t.Error("temel bilgiler (nesne) ayrıntılardan önce gelmeli")
	}
	if strings.Index(h, "PCI grubunda veri değişikliği") < strings.Index(h, ">Ayrıntılar<") {
		t.Error("kural adı ayrıntılarda olmalı")
	}
	en := n
	en.Lang = LangEN
	he := en.HTML()
	for _, want := range []string{">HIGH<", ">ALERT<", "Data activity", ">Details<", "Alert #197920", "Security notification"} {
		if !strings.Contains(he, want) {
			t.Errorf("İngilizce HTML'de %q yok", want)
		}
	}
	r := n
	r.Resolved = true
	if !strings.Contains(r.HTML(), ">ÇÖZÜLDÜ<") {
		t.Error("çözülen alarmda ÇÖZÜLDÜ etiketi yok")
	}
	n.Link = "https://qs.example/assurance/alerts?alert=197920"
	if hl := n.HTML(); !strings.Contains(hl, "QubeSight&#39;ta incele") || !strings.Contains(hl, `href="https://qs.example/assurance/alerts?alert=197920"`) {
		t.Error("bağlantı düğmesi yok")
	}
}

func TestSQLHTMLKeepsLayoutWithoutPre(t *testing.T) {
	got := sqlHTML("SELECT a,  b\n\tFROM t WHERE x < 1 AND y = 'o''k'")
	want := "SELECT a, &nbsp;b<br>&nbsp;&nbsp;&nbsp;&nbsp;FROM t WHERE x &lt; 1 AND y = &#39;o&#39;&#39;k&#39;"
	if got != want {
		t.Fatalf("sqlHTML:\n got %q\nwant %q", got, want)
	}
}
