// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// Lab build 20: "Where do I find the licence?" / "Where do I enter the licence key?" got slow plain answers (66 s / 28 s), "How do I install a licence?" the hint. A "where is it" question about a
// product object is answered with the object's page; the data controls of build 20 stay data.
func TestLocateQuestionsGetThePageHint(t *testing.T) {
	yes := []struct{ q, object string }{
		{"Where do I find the licence?", "license"},
		{"Where do I find the license?", "license"},
		{"Where do I enter the licence key?", "license"},
		{"Where can I enter my license key?", "license"},
		{"How do I see the licence status?", "license"},
		{"Where is the licence?", "license"},
		{"where's the license page", "license"},
		{"Where can I see my backups?", "backup"},
		{"Where do I find the web certificate?", "certificate"},
		{"Where do I open the notification settings?", "notification"},
		{"Lisansı nerede bulurum?", "license"},
		{"Lisansi nerede bulurum", "license"},
		{"Lisans anahtarını nereye girerim?", "license"},
		{"Lisans anahtarini nereye girerim", "license"},
		{"Lisansı nasıl görürüm?", "license"},
		{"Yedekleri nerede görebilirim?", "backup"},
	}
	for _, c := range yes {
		r, ok := detectAction(c.q)
		if !ok || r.Class != actLocate || r.Object != c.object || !r.HowTo {
			t.Errorf("%q: got %+v ok=%v, want locate %s", c.q, r, ok, c.object)
		}
	}
	// The text: EN and TR, the page path of the object, never "cannot create".
	en := actionHintText("en", actionRequest{Class: actLocate, Object: "license", HowTo: true})
	tr := actionHintText("tr", actionRequest{Class: actLocate, Object: "license", HowTo: true})
	if !strings.Contains(en, "Settings → License") || !strings.HasPrefix(en, "The licence") || strings.Contains(en, "cannot") {
		t.Errorf("en: %q", en)
	}
	if !strings.Contains(tr, "Ayarlar → Lisans") || !strings.HasPrefix(tr, "Lisans ") {
		t.Errorf("tr: %q", tr)
	}
}

// The build 20 data controls and other "where"/"see" questions about the data stay data (no hint).
func TestLocateDoesNotTakeDataQuestions(t *testing.T) {
	no := []string{
		"Where do users log in from?",
		"How can I see who deleted a table yesterday?",
		"Which users were deleted this week?",
		"How many backups ran this week?",
		"Where did the failed logins of resutfd come from?",
		"Where can I see the reports created by scott?",
		"Where do I find the users who created tables today?",
		"Show the licence", // not a question about where
		"Who changed the licence?",
		"Where is the licence of user scott?",
		"Dün kaç sorgu çalıştı?",
		"Dün hangi kullanıcılar tablo sildi?",
		"Bu hafta kaç yedek alındı?",
		"Kullanıcılar nerede oturum açtı?",
		"Kullanıcılar nereden giriş yapıyor?",
		"Dün kullanıcıları nerede gördüm?",
		"Where do I find the alert rules fired today?",
		"Where do I see 5 failed logins?",
	}
	for _, q := range no {
		if r, ok := detectAction(q); ok && r.Class == actLocate {
			t.Errorf("%q must not be a locate hint: %+v", q, r)
		}
	}
}
