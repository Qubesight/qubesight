// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Values written as a LINE to Guardium's interactive CLI session (SNMPv3 passwords, the administrator user name/password for the OAuth client) cannot contain a newline: the CLI counts every newline as the submission of an
// input line and a newline inside the value would run an extra command in the same (privileged) session. The container log service name is also added to the Docker API path.

func TestGuardiumCLIInputSafe(t *testing.T) {
	for _, ok := range []string{"", "abc12345", "pass word", "p@ss!w0rd#", "şifre1234", "a\"b"} {
		if !guardiumCLIInputSafe(ok) {
			t.Errorf("%q güvenli sayılmalı", ok)
		}
	}
	for _, bad := range []string{"a\nb", "a\rb", "a\x00b", "a\tb", "a\x1bb", "a\x7fb", "a\u0085b", "a b", "a b", "\n"} {
		if guardiumCLIInputSafe(bad) {
			t.Errorf("%q reddedilmeli", bad)
		}
	}
}

func TestSNMPv3PassphrasesWithLineBreaksNeverReachTheGuardiumCLI(t *testing.T) {
	// passwords that stay within the length limits (8-12 / 8-20 bytes) but carry a newline: rejected without establishing the SSH connection
	err := (&GuardiumManager{}).configureGuardiumSNMPAgentCLI(context.Background(), "127.0.0.1", "cli", "x", guardiumSNMPCommunityRequest{
		Version: "v3", V3Username: "qsuser", V3AuthProto: "SHA", V3AuthPass: "abcd\nshow", V3PrivProto: "AES", V3PrivPass: "longenough12345678"}, sshTrust{})
	if err == nil || !strings.Contains(err.Error(), "satır sonu") {
		t.Fatalf("Auth parolasındaki satır sonu reddedilmeli: %v", err)
	}
	err = (&GuardiumManager{}).configureGuardiumSNMPAgentCLI(context.Background(), "127.0.0.1", "cli", "x", guardiumSNMPCommunityRequest{
		Version: "v3", V3Username: "qsuser", V3AuthProto: "SHA", V3AuthPass: "abcd1234", V3PrivProto: "AES", V3PrivPass: "priv\nquit\nxx"}, sshTrust{})
	if err == nil || !strings.Contains(err.Error(), "satır sonu") {
		t.Fatalf("Priv parolasındaki satır sonu reddedilmeli: %v", err)
	}

	// the HTTP endpoint also rejects the same values with 400 (without reaching the store/SSH at all)
	gm := &GuardiumManager{}
	for _, body := range []string{
		`{"cm_ip":"10.0.0.1","ip":"10.0.0.2","version":"v3","v3_username":"qsuser","v3_auth_password":"abcd\nshow","v3_priv_password":"longenough12345678"}`,
		`{"cm_ip":"10.0.0.1","ip":"10.0.0.2","version":"v3","v3_username":"qsuser","v3_auth_password":"abcd1234","v3_priv_password":"longenough1234\nquit"}`,
	} {
		rec := httptest.NewRecorder()
		gm.GuardiumSNMPCommunityHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/health/snmp/community", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "satır sonu") {
			t.Errorf("uç nokta satır sonlu parolayı 400 ile reddetmeli: %d %s", rec.Code, rec.Body.String())
		}
	}
}

func TestBootstrapRefusesAdminCredentialsThatCouldInjectGrdapiText(t *testing.T) {
	gm := &GuardiumManager{}
	for name, body := range map[string]string{
		"satır sonlu kullanıcı adı": `{"cm_ip":"10.0.0.1","cli_username":"cli","cli_password":"x","admin_username":"a\ngrdapi create_user username=pwn","admin_password":"x"}`,
		"satır sonlu parola":        `{"cm_ip":"10.0.0.1","cli_username":"cli","cli_password":"x","admin_username":"admin","admin_password":"x\nquit"}`,
		"çift tırnaklı parola":      `{"cm_ip":"10.0.0.1","cli_username":"cli","cli_password":"x","admin_username":"admin","admin_password":"x\" scope=\"admin"}`,
		"ters eğik çizgili ad":      `{"cm_ip":"10.0.0.1","cli_username":"cli","cli_password":"x","admin_username":"a\\","admin_password":"x"}`,
	} {
		rec := httptest.NewRecorder()
		gm.BootstrapHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/bootstrap", strings.NewReader(body)))
		out := rec.Body.String()
		if !strings.Contains(out, "içeremez") || !strings.Contains(out, "failed") {
			t.Errorf("%s: yönetici kimlik bilgisi reddedilmeli (SSH'a ulaşmadan): %s", name, out)
		}
		if strings.Contains(out, "SSH Bağlantısı") {
			t.Errorf("%s: SSH adımına geçilmemeli: %s", name, out)
		}
	}
}

func TestContainerLogServiceNameCannotEscapeTheContainerPath(t *testing.T) {
	for _, ok := range []string{"control-plane", "worker", "restore-mysql", "vector", "redpanda", "clickhouse", "postgres", "ui"} {
		if !logServiceRe.MatchString(ok) {
			t.Errorf("meşru servis adı reddedildi: %q", ok)
		}
	}
	streamer, _ := NewLogStreamer()
	for _, bad := range []string{"../../images/json", "x/../../../info", "a?stdout=false", "a#b", "a b", "A", "-x", "x%2f..%2f", strings.Repeat("a", 64), "a.b", "a\nb"} {
		if logServiceRe.MatchString(bad) {
			t.Errorf("kötü niyetli servis adı kabul edildi: %q", bad)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs", nil)
		q := req.URL.Query()
		q.Set("service", bad)
		req.URL.RawQuery = q.Encode()
		streamer.StreamLogsHandler(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("servis %q: 400 beklenirdi, %d döndü", bad, rec.Code)
		}
	}
}

func TestBootstrapRefusesCentralManagerAddressesThatAreNotHosts(t *testing.T) {
	for _, ok := range []string{"10.0.0.1", "cm.example.com", "central-manager", "2001:db8::1"} {
		if !validGuardiumHost(ok) {
			t.Errorf("meşru adres reddedildi: %q", ok)
		}
	}
	gm := &GuardiumManager{}
	for _, bad := range []string{"10.0.0.1/../x", "evil.example?x=1", "user:pw@evil.example", "evil.example#", "a b", "evil.example:8443", "10.0.0.1\n.2", "-oProxyCommand=id", strings.Repeat("a", 300)} {
		if validGuardiumHost(bad) {
			t.Errorf("geçersiz adres kabul edildi: %q", bad)
		}
		body := `{"cm_ip":` + jsonText(bad) + `,"cli_username":"cli","cli_password":"x"}`
		rec := httptest.NewRecorder()
		gm.BootstrapHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/bootstrap", strings.NewReader(body)))
		if !strings.Contains(rec.Body.String(), "geçerli bir IP") || strings.Contains(rec.Body.String(), "SSH Bağlantısı") {
			t.Errorf("%q: SSH'a hiç geçilmeden reddedilmeli: %s", bad, rec.Body.String())
		}
	}
}
