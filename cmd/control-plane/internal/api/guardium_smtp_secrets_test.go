// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

func smtpSettingsGM(t *testing.T) *GuardiumManager {
	t.Helper()
	t.Setenv("WORKER_URL", "")
	gm := &GuardiumManager{}
	gm.SetDB(testutil.Postgres(t))
	return gm
}

// SEC-02 #7: the stored password of the outgoing e-mail server in Settings -> General is not kept if the server or user is changed and
// saved without entering a password (the alert mail would send it to the server the administrator chose); on the same server it is kept.
func TestSMTPSettingsMailPasswordNotKeptForNewServer(t *testing.T) {
	gm := smtpSettingsGM(t)
	ctx := context.Background()
	base := map[string]any{"snmp_version": "v2c", "snmp_community": "qsRead2026", "mail_host": "smtp.corp.local", "mail_port": 587, "mail_username": "alerts",
		"mail_password": "MAIL-PW", "mail_starttls": "TLS", "mail_from": "qs@corp.local"}
	if code, out := postJSON(gm.SMTPSettingsHandler, base); code != 200 {
		t.Fatalf("kayıt: %d %v", code, out)
	}
	with := func(patch map[string]any) map[string]any {
		b := map[string]any{}
		for k, v := range base {
			b[k] = v
		}
		b["mail_password"] = ""
		for k, v := range patch {
			b[k] = v
		}
		return b
	}
	for _, patch := range []map[string]any{{"mail_host": "evil.example"}, {"mail_host": "evil.example", "mail_password": "********"}, {"mail_username": "other"}} {
		if code, out := postJSON(gm.SMTPSettingsHandler, with(patch)); code != 400 || !strings.Contains(out["error"].(string), "yeniden girin") {
			t.Fatalf("%v: kayıtlı parola yeni sunucu için korunmamalı: %d %v", patch, code, out)
		}
	}
	if s, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); s.MailHost != "smtp.corp.local" || s.MailPassword != "MAIL-PW" {
		t.Fatalf("reddedilen kayıt ayarı değiştirmemeli: %s", s.MailHost)
	}
	if code, out := postJSON(gm.SMTPSettingsHandler, with(map[string]any{"mail_from": "alarm@corp.local"})); code != 200 {
		t.Fatalf("aynı sunucuda kayıt: %d %v", code, out)
	}
	if s, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); s.MailPassword != "MAIL-PW" || s.MailFrom != "alarm@corp.local" {
		t.Fatalf("aynı sunucuda parola korunmalı: %+v", s)
	}
	if code, out := postJSON(gm.SMTPSettingsHandler, with(map[string]any{"mail_host": "smtp2.corp.local", "mail_password": "NEW-PW"})); code != 200 {
		t.Fatalf("yeni sunucu parolayla kaydedilmeli: %d %v", code, out)
	}
}

// SEC-02 #9: GET /api/v1/guardium/smtp is open to every role (analyst, dba, auditor); the SNMP v2c community is returned masked like the v3 passwords.
// On save the mask (the screen sending the setting back as it is) keeps the stored community; if a new value is entered it is written.
func TestSMTPSettingsSNMPCommunityMasked(t *testing.T) {
	gm := smtpSettingsGM(t)
	ctx := context.Background()
	get := func() (map[string]any, string) {
		rec := httptest.NewRecorder()
		gm.SMTPSettingsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/smtp", nil))
		if rec.Code != 200 {
			t.Fatalf("GET: %d %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out["settings"].(map[string]any), rec.Body.String()
	}
	// When there is no record, the default community is masked too.
	if s, _ := get(); s["snmp_community"] != "********" {
		t.Fatalf("varsayılan community maskeli dönmeli: %v", s["snmp_community"])
	}
	code, out := postJSON(gm.SMTPSettingsHandler, map[string]any{"snmp_version": "v2c", "snmp_community": "qsRead2026", "public_host": "192.0.2.10"})
	if code != 200 || out["settings"].(map[string]any)["snmp_community"] != "********" {
		t.Fatalf("kayıt yanıtı community'yi maskelemeli: %d %v", code, out)
	}
	s, raw := get()
	if s["snmp_community"] != "********" || strings.Contains(raw, "qsRead2026") {
		t.Fatalf("GET community'yi açık döndürmemeli: %s", raw)
	}
	// The screen sends the setting back with the mask (another field changes): the stored community is kept.
	s["public_host"] = "192.0.2.11"
	if code, out := postJSON(gm.SMTPSettingsHandler, s); code != 200 {
		t.Fatalf("maskeli gidiş-dönüş kaydı: %d %v", code, out)
	}
	if got, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); got.SnmpCommunity != "qsRead2026" || got.PublicHost != "192.0.2.11" {
		t.Fatalf("maske kayıtlı community'yi korumalı: %q %q", got.SnmpCommunity, got.PublicHost)
	}
	// Even if the mask reaches the save layer directly it is not written as the community.
	cur, _ := gm.getSMTPSettings(ctx)
	cur.SnmpCommunity = "********"
	if err := gm.saveSMTPSettings(ctx, cur); err != nil {
		t.Fatal(err)
	}
	if got, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); got.SnmpCommunity != "qsRead2026" {
		t.Fatalf("kayıt katmanı maskeyi yazmamalı: %q", got.SnmpCommunity)
	}
	// If a new value is entered it is written.
	s["snmp_community"] = "newRead-2027"
	if code, out := postJSON(gm.SMTPSettingsHandler, s); code != 200 {
		t.Fatalf("yeni community: %d %v", code, out)
	}
	if got, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); got.SnmpCommunity != "newRead-2027" {
		t.Fatalf("yeni community yazılmalı: %q", got.SnmpCommunity)
	}
}

// oldWorkerSNMP simulates a worker (2.0.4 and earlier) that exposes the community in the clear: even on an installation where only the control-plane was updated, the listener state and raw packets
// must still not carry the community.
func oldWorkerSNMP(t *testing.T, community string) {
	t.Helper()
	stats := `{"running":true,"community":"` + community + `","last_agent":"` + community + `@192.0.2.8","last_error":"community uyuşmazlığı (\"` + community + `x\")","traps_total":12345678901}`
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/worker/snmp-stats":
			_, _ = w.Write([]byte(stats))
		case "/api/v1/worker/snmp-raw-packets":
			_, _ = w.Write([]byte(`{"status":"ok","stats":` + stats + `,"packets":[{"id":"p1","community":"` + community + `","snmp_version":"v1 / v2c","status":"leef_forwarded",` +
				`"hex_dump":"00000000  30 82 01 0a 02 01 01 04  0a ` + community + `","raw_ascii":"0.......` + community + `LEEF:1.0|IBM|Guardium","leef_lines":["LEEF:1.0|IBM|Guardium|11.0|x|dbUser=u"]},` +
				`{"id":"p2","status":"community_mismatch","error":"community uyuşmazlığı (\"` + community + `x\")","hex_dump":"00000000  30 0a","raw_ascii":"0."}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(worker.Close)
	t.Setenv("WORKER_URL", worker.URL)
}

// SEC-02 R2: GET /api/v1/guardium/smtp masked settings.snmp_community but the snmp_listener in the same response (the worker's snmp-stats) exposed the community in the clear.
func TestSMTPSettingsResponseCarriesNoCommunityAnywhere(t *testing.T) {
	gm := smtpSettingsGM(t)
	if code, out := postJSON(gm.SMTPSettingsHandler, map[string]any{"snmp_version": "v2c", "snmp_community": "qsTrap2026", "public_host": "192.0.2.10"}); code != 200 {
		t.Fatalf("kayıt: %d %v", code, out)
	}
	oldWorkerSNMP(t, "qsTrap2026")
	rec := httptest.NewRecorder()
	gm.SMTPSettingsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/smtp", nil))
	if rec.Code != 200 {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "qsTrap2026") {
		t.Fatalf("yanıtın hiçbir yerinde community olmamalı: %s", rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	l, _ := out["snmp_listener"].(map[string]any)
	if l["community_set"] != true || l["last_agent"] != "v1/v2c@192.0.2.8" || l["running"] != true {
		t.Fatalf("dinleyici durumu tanı için yine işe yaramalı: %v", l)
	}
}

// SEC-02 R2: GET /api/v1/guardium/snmp/raw-packets (a diagnostic screen open to every role) does not give the community in the state, in the packet record or in the dump; the packet state, version and
// LEEF lines remain.
func TestSNMPRawPacketsCarryNoCommunity(t *testing.T) {
	oldWorkerSNMP(t, "qsTrap2026")
	rec := httptest.NewRecorder()
	(&GuardiumManager{}).SNMPRawPacketsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/snmp/raw-packets?limit=5", nil))
	if rec.Code != 200 {
		t.Fatalf("ham paketler: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "qsTrap2026") {
		t.Fatalf("ham paket yanıtında community olmamalı: %s", body)
	}
	var out struct {
		Stats   map[string]any   `json:"stats"`
		Packets []map[string]any `json:"packets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Packets) != 2 || out.Packets[0]["status"] != "leef_forwarded" || out.Packets[0]["snmp_version"] != "v1 / v2c" || len(out.Packets[0]["leef_lines"].([]any)) != 1 {
		t.Fatalf("paket kaydı tanı bilgisini korumalı: %v", out.Packets)
	}
	if out.Packets[1]["hex_dump"] != "00000000  30 0a" || out.Packets[1]["status"] != "community_mismatch" {
		t.Fatalf("community taşımayan paketin dökümü kalmalı: %v", out.Packets[1])
	}
	if !strings.Contains(body, `"traps_total":12345678901`) || out.Stats["community_set"] != true {
		t.Fatalf("durum sayaçları olduğu gibi kalmalı: %s", body)
	}
}

// SEC-02 review: while SNMPv3 is on, the worker accepts the default-community v1/v2c trap only if the operator has never saved v3 passwords;
// it reads this from SnmpV3CredentialsStored. It must be false when there is no record or on the v2c profile, true once v3 passwords are saved; it must not be written to the API.
func TestSMTPSettingsReportsStoredV3Credentials(t *testing.T) {
	gm := smtpSettingsGM(t)
	ctx := context.Background()
	if s, err := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); err != nil || s.SnmpV3CredentialsStored || s.SnmpVersion != "v3" {
		t.Fatalf("kayıt yokken ürün varsayılanı (v3, parola yok) dönmeli: %v %+v", err, s)
	}
	if code, out := postJSON(gm.SMTPSettingsHandler, map[string]any{"snmp_version": "v2c", "snmp_community": "qubesight"}); code != 200 {
		t.Fatalf("v2c kayıt: %d %v", code, out)
	}
	if s, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); s.SnmpV3CredentialsStored {
		t.Fatal("v3 parolası kaydedilmeden SnmpV3CredentialsStored doğru olmamalı")
	}
	code, out := postJSON(gm.SMTPSettingsHandler, map[string]any{"snmp_version": "v3", "snmp_community": "qubesight", "snmp_v3_user": "qsv3",
		"snmp_v3_auth_password": "authpass1", "snmp_v3_priv_password": "privpass12"})
	if code != 200 {
		t.Fatalf("v3 kayıt: %d %v", code, out)
	}
	if _, leaked := out["settings"].(map[string]any)["SnmpV3CredentialsStored"]; leaked {
		t.Fatal("iç bayrak API yanıtına yazılmamalı")
	}
	if s, _ := gm.GetSMTPSettingsWithDecryptedPasswords(ctx); !s.SnmpV3CredentialsStored {
		t.Fatal("v3 parolaları kaydedilince SnmpV3CredentialsStored doğru olmalı")
	}
	if s, _ := gm.getSMTPSettings(ctx); !s.SnmpV3CredentialsStored {
		t.Fatal("maskeli okumada da bayrak doğru olmalı")
	}
}
