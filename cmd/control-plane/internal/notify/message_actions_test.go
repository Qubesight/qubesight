// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func actionNotification() Notification {
	return Notification{
		Kind: "alert", Severity: SeverityHigh, Title: "Guardium: aşırı aktivite", Summary: "APP_BATCH saatte 120 bin kayıt üretiyor", Time: time.Date(2026, 10, 19, 1, 2, 3, 0, time.UTC),
		Fields: []Field{{Name: "DB kullanıcısı", Value: "APP_BATCH"}},
		Actions: []Action{
			{Kind: ActionIgnore, Label: "Bu aktiviteyi ignore et", Style: "primary", Ref: "ign_1", URL: "https://qs.example/a/qsa_AAAA"},
			{Kind: ActionDismiss, Label: "İzlemeye devam et", Style: "secondary", Ref: "ign_1", URL: "https://qs.example/a/qsa_BBBB"},
			{Kind: ActionReview, Label: "Bağlantısı henüz üretilmemiş eylem", Ref: "ign_1"},
		},
	}
}

func TestActionsRenderOnlyWhenTheyHaveALink(t *testing.T) {
	n := actionNotification()
	if got := len(n.LiveActions()); got != 2 {
		t.Fatalf("yalnız bağlantılı eylemler gösterilmeli, %d buldum", got)
	}
	text := n.PlainText()
	for _, want := range []string{"Bu aktiviteyi ignore et: https://qs.example/a/qsa_AAAA", "İzlemeye devam et: https://qs.example/a/qsa_BBBB"} {
		if !strings.Contains(text, want) {
			t.Errorf("düz metinde %q yok:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Bağlantısı henüz üretilmemiş") {
		t.Errorf("bağlantısız eylem düz metinde görünmemeli:\n%s", text)
	}
	h := n.HTML()
	for _, want := range []string{`href="https://qs.example/a/qsa_AAAA"`, `href="https://qs.example/a/qsa_BBBB"`, ">Bu aktiviteyi ignore et</a>", "background:#2563eb"} {
		if !strings.Contains(h, want) {
			t.Errorf("HTML'de %q yok:\n%s", want, h)
		}
	}
	if strings.Contains(h, "Bağlantısı henüz üretilmemiş") {
		t.Errorf("bağlantısız eylem HTML'de görünmemeli:\n%s", h)
	}
}

func TestActionLabelsAndLinksAreEscapedInHTML(t *testing.T) {
	n := Notification{Severity: SeverityLow, Title: "t", Actions: []Action{{Kind: ActionIgnore, Label: `<img src=x onerror=alert(1)>`, URL: `https://qs.example/a/x"onmouseover="alert(1)`}}}
	h := n.HTML()
	if strings.Contains(h, "<img src=x") || strings.Contains(h, `"onmouseover="`) {
		t.Fatalf("etiket ya da bağlantı kaçışlanmamış:\n%s", h)
	}
}

func TestActionsSurviveTheOutboxRoundTripWithoutALink(t *testing.T) {
	// Only Ref is written to the queue; the link is produced at send time. Ref must survive the JSON round trip, URL must stay empty.
	n := actionNotification()
	for i := range n.Actions {
		n.Actions[i].URL = ""
	}
	raw, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "qsa_") || strings.Contains(string(raw), `"url"`) {
		t.Fatalf("kuyruk yükünde bağlantı/belirteç olmamalı: %s", raw)
	}
	var back Notification
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Actions) != 3 || back.Actions[0].Ref != "ign_1" || back.Actions[0].Kind != ActionIgnore {
		t.Fatalf("eylemler korunmadı: %+v", back.Actions)
	}
	if len(back.LiveActions()) != 0 {
		t.Fatalf("bağlantısız eylem canlı sayılmamalı")
	}
}

func TestNotificationWithoutActionsRendersAsBefore(t *testing.T) {
	n := Notification{Severity: SeverityHigh, Title: "x", Summary: "y"}
	if strings.Contains(n.HTML(), "<table role=\"presentation\"") {
		t.Fatalf("eylem yokken düğme tablosu üretilmemeli")
	}
	if strings.Contains(n.PlainText(), ": http") {
		t.Fatalf("eylem yokken bağlantı satırı üretilmemeli")
	}
}
