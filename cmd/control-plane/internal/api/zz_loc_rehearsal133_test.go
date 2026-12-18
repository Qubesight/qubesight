// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"testing"
)

// Response body check of the 2.0.133 rehearsal round 1 findings: Turkish-only / English-only responses are now bilingual.
func TestRehearsal133BodiesArePaired(t *testing.T) {
	tr := regexp.MustCompile(`[çğıöşüÇĞİÖŞÜ]`)
	cases := []struct {
		name string
		body map[string]any
	}{
		{"sensitive rule", map[string]any{"error": "en az bir sözcük ya da önek zorunlu", "valid": false}},
		{"group", map[string]any{"status": "failed", "error": "grup adı zorunlu", "detail": "grup adı zorunlu"}},
		{"benchmark busy", map[string]any{"error": "already_running", "message": "bir benchmark zaten çalışıyor"}},
		{"benchmark cancelled", map[string]any{"state": "cancelled", "error": "benchmarktan vazgeçildi"}},
		{"sftp", map[string]any{"ok": false, "error": "SFTP sunucu adresi geçersiz"}},
		{"bootstrap", map[string]any{"status": "failed", "detail": "Eksik bilgi"}},
		{"tls mode", map[string]any{"status": "failed", "error": `unknown mode "" (verify, ca or insecure)`, "detail": `unknown mode "" (verify, ca or insecure)`}},
		{"json syntax", map[string]any{"status": "failed", "error": "invalid character 'n' looking for beginning of object key string"}},
		{"alert rule", map[string]any{"error": "kural bulunamadı"}},
		{"ldap", map[string]any{"error": "LDAP URL zorunlu (ldaps://host:636)"}},
		{"ssh", map[string]any{"detail": "Bağlantı hatası: SSH bağlantısı kurulamadı: dial tcp :22: connect: connection refused"}},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		writeJSON(rec, 400, c.body)
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"error", "detail", "message"} {
			if v, ok := c.body[k].(string); !ok || v == "already_running" {
				continue
			}
			en, _ := got[k+"_en"].(string)
			if en == "" {
				t.Errorf("%s: %s_en yok: %s", c.name, k, rec.Body.String())
				continue
			}
			if tr.MatchString(en) {
				t.Errorf("%s: %s_en Türkçe harf içeriyor: %q", c.name, k, en)
			}
			if trs, _ := got[k].(string); trs == en {
				t.Errorf("%s: %s Türkçe değil: %q", c.name, k, trs)
			}
		}
	}
}

func TestErrLRegistryPairsPlainWrites(t *testing.T) {
	err := errL("örnek satır boş yedek", "the sample line is empty backup")
	rec := httptest.NewRecorder()
	writeJSON(rec, 200, map[string]any{"error": err.Error()})
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["error_en"] != "the sample line is empty backup" {
		t.Fatalf("errL kaydı kullanılmadı: %s", rec.Body.String())
	}
}

func TestBootstrapShortMessagesHaveEnglish(t *testing.T) {
	for tr, want := range map[string]string{"Eksik bilgi": "Missing information", "Geçersiz istek gövdesi": "Invalid request body"} {
		if got := bootstrapEN(tr); got != want {
			t.Errorf("bootstrapEN(%q) = %q, want %q", tr, got, want)
		}
	}
	if textEN("hız sınırı") != "rate limited" || textEN("yük çözülemedi: x") != "the payload could not be decoded: x" {
		t.Fatal("outbox constants not translated")
	}
}

func TestBenchmarkRelayPairsWorkerAnswers(t *testing.T) {
	b := &benchmarkAdmin{}
	rec := httptest.NewRecorder()
	b.relay(rec, 409, []byte(`{"error":"already_running","message":"bir benchmark zaten çalışıyor","status":{"state":"running","error":""}}`))
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["message_en"] != "a benchmark is already running" {
		t.Fatalf("message_en yok: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	b.relay(rec, 200, []byte(`{"state":"cancelled","error":"benchmarktan vazgeçildi"}`))
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["error_en"] != "the benchmark was cancelled" {
		t.Fatalf("error_en yok: %s", rec.Body.String())
	}
}

// A rule with an empty name through POST /assurance/sensitive/rules must say "kural adı zorunlu" (rule name required, 400), not "kural bulunamadı" (rule not found, 404): the toggle shortcut works only when an id is present.
func TestNewRuleWithEmptyNameIsNotAToggle(t *testing.T) {
	if isCustomRuleToggle("", "", true) {
		t.Fatal("kimliksiz (yeni) kural aç/kapa sayıldı")
	}
	if !isCustomRuleToggle("rule-x", "", true) || isCustomRuleToggle("rule-x", "ad", true) || isCustomRuleToggle("rule-x", "", false) {
		t.Fatal("aç/kapa kısayolu beklenen koşulda değil")
	}
}
