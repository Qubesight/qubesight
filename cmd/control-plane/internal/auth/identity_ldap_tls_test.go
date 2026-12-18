// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/ldaptest"
)

// LDAP transport security: LDAPS and StartTLS work with a custom CA; a wrong CA, name mismatch, expired certificate and a port that does not speak TLS
// are rejected with a clear message; if StartTLS is not supported the connection is closed, credentials are never sent in cleartext.

var loopback = []net.IP{net.ParseIP("127.0.0.1")}

func tlsCfgFor(url, ca string, startTLS bool) LDAPConfig {
	c := ldapConfig("unused")
	c.URL, c.AllowCleartext, c.StartTLS, c.CACertPEM, c.TimeoutSeconds = url, false, startTLS, ca, 3
	return c
}

// expectTLSReject checks that, in the "connect" step of the connection test, login and the test login are rejected with the same bilingual error.
func expectTLSReject(t *testing.T, name string, c LDAPConfig, srv *ldaptest.Server, wantTR, wantEN string) {
	t.Helper()
	res := c.Test()
	last := res.Steps[len(res.Steps)-1]
	if res.OK || last.Name != "connect" || last.OK || !strings.Contains(last.Detail, wantTR) || !strings.Contains(last.DetailEN, wantEN) {
		t.Fatalf("%s: bağlantı testi reddetmeli (%q / %q): %+v", name, wantTR, wantEN, res)
	}
	_, err := c.Authenticate("alice", "Alice#Pass-2026")
	if !errors.Is(err, ErrLDAPUnavailable) || !strings.Contains(err.Error(), wantTR) || !strings.Contains(AsLocText(err).EN, wantEN) {
		t.Fatalf("%s: giriş aynı hatayla reddedilmeli: %v", name, err)
	}
	if out := c.TestLogin("alice", "Alice#Pass-2026", DefaultSoDPolicy()); out.OK || !strings.Contains(out.Error, wantTR) || !strings.Contains(out.ErrorEN, wantEN) {
		t.Fatalf("%s: deneme girişi aynı hatayla reddedilmeli: %+v", name, out)
	}
	if srv != nil && (len(srv.Binds()) != 0 || srv.PlainOps() != 0) {
		t.Fatalf("%s: reddedilen bağlantıda bağlama/düz metin istek olmamalı: binds=%v plain=%d", name, srv.Binds(), srv.PlainOps())
	}
}

func TestLDAPSAndStartTLSWithCustomCA(t *testing.T) {
	ca := ldaptest.NewCA(t, "QubeSight Test LDAP CA")
	tlsCfg := ca.ServerTLS(t, ldaptest.ServerOpts{DNSNames: []string{"localhost"}, IPs: loopback})

	for _, mode := range []struct {
		name     string
		implicit bool
		scheme   string
		startTLS bool
	}{{"LDAPS", true, "ldaps://", false}, {"StartTLS", false, "ldap://", true}} {
		srv := ldaptest.Start(t, people(), tlsCfg, mode.implicit)
		c := tlsCfgFor(mode.scheme+srv.Addr(), ca.PEM, mode.startTLS)
		if c.Cleartext() {
			t.Fatalf("%s: şifreli sayılmalı", mode.name)
		}
		res := c.Test()
		if !res.OK || len(res.Warnings) != 0 {
			t.Fatalf("%s testi: %+v", mode.name, res)
		}
		connect := res.Steps[1]
		if !strings.Contains(connect.Detail, mode.name) || !strings.Contains(connect.Detail, "TLS 1.") || !strings.Contains(connect.Detail, "IP 127.0.0.1") ||
			!strings.Contains(connect.DetailEN, "encrypted connection established") {
			t.Fatalf("%s: bağlantı adımı TLS ayrıntısını göstermeli: %+v", mode.name, connect)
		}
		if _, err := c.Authenticate("alice", "Alice#Pass-2026"); err != nil {
			t.Fatalf("%s giriş: %v", mode.name, err)
		}
		if out := c.TestLogin("bob", "Bob#Pass-2026", DefaultSoDPolicy()); !out.OK || out.ResolvedRole != string(RoleAuditor) {
			t.Fatalf("%s deneme girişi: %+v", mode.name, out)
		}
		// No bind/search went in cleartext.
		if srv.PlainOps() != 0 || len(srv.Binds()) == 0 {
			t.Fatalf("%s: tüm istekler TLS içinde olmalı: plain=%d binds=%v", mode.name, srv.PlainOps(), srv.Binds())
		}
		if mode.startTLS && srv.StartTLSRequests() == 0 {
			t.Fatalf("StartTLS isteği gönderilmeli")
		}

		// Connecting by name (the localhost DNS SAN) is verified too.
		byName := c
		byName.URL = mode.scheme + "localhost:" + portOf(srv.Addr())
		if _, err := byName.Authenticate("alice", "Alice#Pass-2026"); err != nil {
			t.Fatalf("%s ad ile: %v", mode.name, err)
		}
	}
}

func portOf(addr string) string {
	_, p, _ := net.SplitHostPort(addr)
	return p
}

func TestLDAPTLSRejectsWrongCAHostnameAndExpiry(t *testing.T) {
	ca := ldaptest.NewCA(t, "QubeSight Test LDAP CA")
	other := ldaptest.NewCA(t, "Some Other CA")
	good := ca.ServerTLS(t, ldaptest.ServerOpts{DNSNames: []string{"localhost"}, IPs: loopback})
	wrongName := ca.ServerTLS(t, ldaptest.ServerOpts{DNSNames: []string{"ldap.other.test"}})
	expired := ca.ServerTLS(t, ldaptest.ServerOpts{IPs: loopback, NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(-24 * time.Hour)})

	for _, mode := range []struct {
		name     string
		implicit bool
		scheme   string
		startTLS bool
	}{{"LDAPS", true, "ldaps://", false}, {"StartTLS", false, "ldap://", true}} {
		srv := ldaptest.Start(t, people(), good, mode.implicit)
		// Wrong CA: the PEM of another CA.
		expectTLSReject(t, mode.name+"/yanlış CA", tlsCfgFor(mode.scheme+srv.Addr(), other.PEM, mode.startTLS), srv,
			"güvenilen bir CA tarafından imzalanmamış", "not signed by a trusted CA")
		// CA empty: only the system roots are trusted, the test CA is not accepted silently.
		expectTLSReject(t, mode.name+"/CA yok", tlsCfgFor(mode.scheme+srv.Addr(), "", mode.startTLS), srv,
			"güvenilen bir CA tarafından imzalanmamış", "not signed by a trusted CA")

		// Name mismatch: the certificate is only for ldap.other.test; the connection is to 127.0.0.1.
		srvName := ldaptest.Start(t, people(), wrongName, mode.implicit)
		expectTLSReject(t, mode.name+"/ad uyuşmazlığı", tlsCfgFor(mode.scheme+srvName.Addr(), ca.PEM, mode.startTLS), srvName,
			"sertifika bu adres için verilmemiş", "was not issued for this address")
		// The certificate has an IP SAN but no DNS name: connecting with "localhost" is rejected too.
		ipOnly := ca.ServerTLS(t, ldaptest.ServerOpts{IPs: loopback})
		srvIP := ldaptest.Start(t, people(), ipOnly, mode.implicit)
		expectTLSReject(t, mode.name+"/IP-only sertifika, ad ile", tlsCfgFor(mode.scheme+"localhost:"+portOf(srvIP.Addr()), ca.PEM, mode.startTLS), srvIP,
			"sertifika bu adres için verilmemiş", "was not issued for this address")

		// The certificate has only a DNS name (localhost): connecting by IP is rejected (an IP SAN is needed).
		dnsOnly := ca.ServerTLS(t, ldaptest.ServerOpts{DNSNames: []string{"localhost"}})
		srvDNS := ldaptest.Start(t, people(), dnsOnly, mode.implicit)
		expectTLSReject(t, mode.name+"/DNS-only sertifika, IP ile", tlsCfgFor(mode.scheme+srvDNS.Addr(), ca.PEM, mode.startTLS), srvDNS,
			"sertifika bu adres için verilmemiş", "was not issued for this address")

		// Expired certificate.
		srvExp := ldaptest.Start(t, people(), expired, mode.implicit)
		expectTLSReject(t, mode.name+"/süresi dolmuş", tlsCfgFor(mode.scheme+srvExp.Addr(), ca.PEM, mode.startTLS), srvExp,
			"süresi dolmuş", "has expired")

		// If verification is explicitly turned off (insecure_skip_verify) it connects even with a wrong CA but gives a warning.
		skip := tlsCfgFor(mode.scheme+srv.Addr(), other.PEM, mode.startTLS)
		skip.InsecureSkipVerify = true
		if res := skip.Test(); !res.OK || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "insecure_skip_verify") || !strings.Contains(res.WarningsEN[0], "man-in-the-middle") {
			t.Fatalf("%s insecure_skip_verify uyarısı: %+v", mode.name, res)
		}
	}
}

func TestLDAPStartTLSUnsupportedNeverFallsBackToCleartext(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false) // StartTLS desteklemeyen dizin
	ca := ldaptest.NewCA(t, "QubeSight Test LDAP CA")
	c := tlsCfgFor("ldap://"+srv.Addr(), ca.PEM, true)
	expectTLSReject(t, "StartTLS yok", c, srv, "düz metne DÜŞÜLMEDİ", "did NOT fall back to cleartext")
	if srv.StartTLSRequests() == 0 {
		t.Fatal("StartTLS istenmeli")
	}
	if srv.PlainOps() != 0 || len(srv.Searches()) != 0 {
		t.Fatalf("StartTLS reddinden sonra düz metin bağlama/arama gönderilmemeli: plain=%d searches=%v", srv.PlainOps(), srv.Searches())
	}
	// Even if allow_cleartext is on, there is no downgrade if StartTLS is selected.
	c.AllowCleartext = true
	if _, err := c.Authenticate("alice", "Alice#Pass-2026"); !errors.Is(err, ErrLDAPUnavailable) || srv.PlainOps() != 0 {
		t.Fatalf("allow_cleartext + StartTLS: düşüş olmamalı: %v plain=%d", err, srv.PlainOps())
	}
}

func TestLDAPSAgainstPlainPortAndStalledStartTLS(t *testing.T) {
	ca := ldaptest.NewCA(t, "QubeSight Test LDAP CA")
	// ldaps:// to a plain LDAP port: rejected with a clear hint.
	plain := ldaptest.Start(t, people(), nil, false)
	c := tlsCfgFor("ldaps://"+plain.Addr(), ca.PEM, false)
	if _, err := c.Authenticate("alice", "Alice#Pass-2026"); !errors.Is(err, ErrLDAPUnavailable) || !strings.Contains(err.Error(), "TLS konuşmuyor") || !strings.Contains(AsLocText(err).EN, "port") {
		t.Fatalf("ldaps → düz port: %v", err)
	}
	if plain.PlainOps() != 0 {
		t.Fatal("düz metin istek gitmemeli")
	}

	// A server that accepts StartTLS and never answers the TLS handshake: the login ends at the timeout, it does not hang.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 512)
				if _, err := conn.Read(buf); err != nil {
					return
				}
				// ExtendedResponse (message 1, success) and then silence.
				_, _ = conn.Write([]byte{0x30, 0x0c, 0x02, 0x01, 0x01, 0x78, 0x07, 0x0a, 0x01, 0x00, 0x04, 0x00, 0x04, 0x00})
				time.Sleep(10 * time.Second)
			}(conn)
		}
	}()
	st := tlsCfgFor("ldap://"+ln.Addr().String(), ca.PEM, true)
	st.TimeoutSeconds = 1
	start := time.Now()
	if _, err := st.Authenticate("alice", "Alice#Pass-2026"); !errors.Is(err, ErrLDAPUnavailable) {
		t.Fatalf("asılı StartTLS hata vermeli: %v", err)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("zaman aşımına uyulmalı: %v", took)
	}
}

func TestLDAPCleartextIsWarned(t *testing.T) {
	srv := ldaptest.Start(t, people(), nil, false)
	c := ldapConfig(srv.Addr()) // ldap:// + allow_cleartext
	if !c.Cleartext() {
		t.Fatal("ldap:// StartTLS'siz şifresiz sayılmalı")
	}
	res := c.Test()
	if !res.OK || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "açık gider") || !strings.Contains(res.WarningsEN[0], "StartTLS") {
		t.Fatalf("düz metin uyarısı: %+v", res)
	}
	if !strings.Contains(res.Steps[1].Detail, "şifresiz") {
		t.Fatalf("bağlantı adımı şifresiz olduğunu söylemeli: %+v", res.Steps[1])
	}
	for url, want := range map[string]string{"LDAP://h:389": "cleartext", "ldap://h": "cleartext", "LDAPS://h:636": "ldaps", "ldaps://h": "ldaps", "": ""} {
		x := c
		x.URL = url
		if x.Transport() != want || x.Cleartext() != (want == "cleartext") {
			t.Errorf("%q: Transport=%q Cleartext=%v", url, x.Transport(), x.Cleartext())
		}
		x.StartTLS = true
		if want == "cleartext" && (x.Transport() != "starttls" || x.Cleartext()) {
			t.Errorf("%q + StartTLS: Transport=%q", url, x.Transport())
		}
	}
}

func TestLDAPTestWarnsOnSoonExpiringCertificate(t *testing.T) {
	ca := ldaptest.NewCA(t, "QubeSight Test LDAP CA")
	srv := ldaptest.Start(t, people(), ca.ServerTLS(t, ldaptest.ServerOpts{IPs: loopback, NotAfter: time.Now().Add(10 * 24 * time.Hour)}), true)
	res := tlsCfgFor("ldaps://"+srv.Addr(), ca.PEM, false).Test()
	if !res.OK || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "gün içinde doluyor") || !strings.Contains(res.WarningsEN[0], "expires in") {
		t.Fatalf("yakında dolacak sertifika uyarısı: %+v", res)
	}
}
