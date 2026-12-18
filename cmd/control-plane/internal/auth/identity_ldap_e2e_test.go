// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/ldaptest"
)

// TestLDAPRealDirectoryTLSE2E tests the LDAPS, StartTLS, wrong CA and cleartext paths with the product's own LDAP code against a real directory (e.g. a temporary OpenLDAP).
// It is skipped if the environment variables are absent:
//
//	QUBESIGHT_TEST_LDAP_HOST            directory address (must be in the certificate's SAN)
//	QUBESIGHT_TEST_LDAP_PORT            plain/StartTLS port (e.g. 389)
//	QUBESIGHT_TEST_LDAPS_PORT           LDAPS port (e.g. 636)
//	QUBESIGHT_TEST_LDAP_CA_FILE         the CA that signed the server certificate (PEM)
//	QUBESIGHT_TEST_LDAP_BASE_DN         user search root
//	QUBESIGHT_TEST_LDAP_USER            test user (uid)
//	QUBESIGHT_TEST_LDAP_PASSWORD_FILE   the test user's password (from a file; not written to the screen)
//	QUBESIGHT_TEST_LDAP_BIND_DN         (optional) service account; anonymous search if empty
//	QUBESIGHT_TEST_LDAP_BIND_PASSWORD_FILE (optional)
//	QUBESIGHT_TEST_LDAP_ALT_HOST        (optional) a name that goes to the same server but is NOT in the certificate: name mismatch is tested
//	QUBESIGHT_TEST_LDAP_NOTLS_PORT      (optional) the port of a directory at the same address that has NO TLS at all: a StartTLS rejection does not fall back to cleartext
func TestLDAPRealDirectoryTLSE2E(t *testing.T) {
	host := os.Getenv("QUBESIGHT_TEST_LDAP_HOST")
	if host == "" {
		t.Skip("QUBESIGHT_TEST_LDAP_HOST yok: gerçek dizin E2E testi atlandı")
	}
	readFile := func(env string) string {
		p := os.Getenv(env)
		if p == "" {
			return ""
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s okunamadı: %v", env, err)
		}
		return strings.TrimSpace(string(b))
	}
	caPEM, userPW, bindPW := readFile("QUBESIGHT_TEST_LDAP_CA_FILE"), readFile("QUBESIGHT_TEST_LDAP_PASSWORD_FILE"), readFile("QUBESIGHT_TEST_LDAP_BIND_PASSWORD_FILE")
	user, port, sport := os.Getenv("QUBESIGHT_TEST_LDAP_USER"), os.Getenv("QUBESIGHT_TEST_LDAP_PORT"), os.Getenv("QUBESIGHT_TEST_LDAPS_PORT")
	base := func(url string, startTLS bool, ca string) LDAPConfig {
		c := DefaultLDAPConfig()
		c.Enabled, c.URL, c.StartTLS, c.CACertPEM, c.TimeoutSeconds = true, url, startTLS, ca, 5
		c.BaseDN = os.Getenv("QUBESIGHT_TEST_LDAP_BASE_DN")
		c.BindDN, c.BindPassword = os.Getenv("QUBESIGHT_TEST_LDAP_BIND_DN"), bindPW
		c.DefaultRole = string(RoleAnalyst)
		return c
	}
	wrongCA := ldaptest.NewCA(t, "Wrong CA").PEM
	login := func(name string, c LDAPConfig) {
		t.Helper()
		res := c.Test()
		if !res.OK {
			t.Fatalf("%s bağlantı testi: %+v", name, res)
		}
		t.Logf("%s: %s", name, res.Steps[1].Detail)
		out := c.TestLogin(user, userPW, DefaultSoDPolicy())
		if !out.OK || out.Identity == nil {
			t.Fatalf("%s deneme girişi: %+v", name, out)
		}
		if _, err := c.Authenticate(user, "yanlis-parola-e2e"); !errors.Is(err, ErrLDAPInvalid) {
			t.Fatalf("%s yanlış parola ErrLDAPInvalid olmalı: %v", name, err)
		}
		t.Logf("%s: giriş OK (dn=%s, rol=%s), uyarılar=%v", name, out.Identity.DN, out.ResolvedRole, res.Warnings)
	}
	reject := func(name string, c LDAPConfig, want string) {
		t.Helper()
		res := c.Test()
		if res.OK {
			t.Fatalf("%s reddedilmeli: %+v", name, res)
		}
		last := res.Steps[len(res.Steps)-1]
		if !strings.Contains(last.Detail, want) {
			t.Fatalf("%s: %q bekleniyordu: %s", name, want, last.Detail)
		}
		if _, err := c.Authenticate(user, userPW); !errors.Is(err, ErrLDAPUnavailable) {
			t.Fatalf("%s giriş reddedilmeli: %v", name, err)
		}
		t.Logf("%s: reddedildi: %s", name, last.Detail)
	}

	ldaps, ldapURL := "ldaps://"+host+":"+sport, "ldap://"+host+":"+port
	login("LDAPS + CA", base(ldaps, false, caPEM))
	login("StartTLS + CA", base(ldapURL, true, caPEM))
	reject("LDAPS + yanlış CA", base(ldaps, false, wrongCA), "güvenilen bir CA tarafından imzalanmamış")
	reject("StartTLS + yanlış CA", base(ldapURL, true, wrongCA), "güvenilen bir CA tarafından imzalanmamış")
	reject("LDAPS + CA yok (sistem kökleri)", base(ldaps, false, ""), "güvenilen bir CA tarafından imzalanmamış")
	reject("ldaps:// düz porta", base("ldaps://"+host+":"+port, false, caPEM), "TLS konuşmuyor")
	// A directory without TLS (e.g. lab .36): StartTLS is rejected, the connection is closed, there is no fall back to cleartext.
	if np := os.Getenv("QUBESIGHT_TEST_LDAP_NOTLS_PORT"); np != "" {
		reject("StartTLS, TLS'siz dizin", base("ldap://"+host+":"+np, true, caPEM), "düz metne DÜŞÜLMEDİ")
		reject("LDAPS, TLS'siz dizin", base("ldaps://"+host+":"+np, false, caPEM), "TLS konuşmuyor")
	}
	if alt := os.Getenv("QUBESIGHT_TEST_LDAP_ALT_HOST"); alt != "" {
		reject("LDAPS + ad uyuşmazlığı", base("ldaps://"+alt+":"+sport, false, caPEM), "sertifika bu adres için verilmemiş")
		reject("StartTLS + ad uyuşmazlığı", base("ldap://"+alt+":"+port, true, caPEM), "sertifika bu adres için verilmemiş")
	}
	clear := base(ldapURL, false, "")
	clear.AllowCleartext = true
	if !clear.Cleartext() {
		t.Fatal("düz metin sayılmalı")
	}
	login("düz metin (uyarılı)", clear)
	if res := clear.Test(); len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "açık gider") {
		t.Fatalf("düz metin uyarısı yok: %+v", res.Warnings)
	}
	noConsent := clear
	noConsent.AllowCleartext = false
	if noConsent.Validate() == nil {
		t.Fatal("onaysız düz metin reddedilmeli")
	}
}
