// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// /tls/dns-leaf: the DNS-only companion of a product-CA certificate is served on the real listener to clients that send a DNS
// server name (Bun/BoringSSL cannot evaluate the root's IP name constraints against a leaf with IP addresses); clients that
// connect by IP address keep the full certificate.
func TestDNSLeafServedBySNI(t *testing.T) {
	x := startTLSGateway(t, nil)
	now := time.Now()
	hosts := []string{"127.0.0.1", "gw.test", "192.0.2.200"}
	caPEM, caKey, err := tlsmgr.NewProductCA("gw", hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	chain, keyPEM, _, err := tlsmgr.IssueFromProductCA(caPEM, caKey, hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	comp, err := tlsmgr.IssueDNSCompanion(caPEM, caKey, chain)
	if err != nil || comp == nil {
		t.Fatalf("companion: %v", err)
	}
	for _, tok := range []string{"", "wrong", adminTok} {
		if code, _, _ := x.admReq(t, "POST", "/tls/dns-leaf", tok, map[string]any{"certificate": string(comp)}); code != 401 {
			t.Fatalf("dns-leaf with token %q: %d", tok, code)
		}
	}
	if code, out, _ := x.admReq(t, "POST", "/tls/install", tlsTok, map[string]any{"certificate": string(chain), "private_key": string(keyPEM)}); code != 200 {
		t.Fatalf("install: %d %v", code, out)
	}
	// a companion of another certificate is refused; unknown fields too
	other, _, _, _ := tlsmgr.IssueFromProductCA(caPEM, caKey, hosts, now)
	otherComp, _ := tlsmgr.IssueDNSCompanion(caPEM, caKey, other)
	if code, out, _ := x.admReq(t, "POST", "/tls/dns-leaf", tlsTok, map[string]any{"certificate": string(otherComp)}); code != 422 || out["error"] != "dns_leaf_rejected" {
		t.Fatalf("foreign companion: %d %v", code, out)
	}
	if code, _, _ := x.admReq(t, "POST", "/tls/dns-leaf", tlsTok, map[string]any{"certificate": string(comp), "private_key": "x"}); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	code, out, _ := x.admReq(t, "POST", "/tls/dns-leaf", tlsTok, map[string]any{"certificate": string(comp)})
	if code != 200 || out["ok"] != true {
		t.Fatalf("dns-leaf: %d %v", code, out)
	}
	if _, st, _ := x.admReq(t, "GET", "/tls", tlsTok, nil); st["status"].(map[string]any)["dns_leaf"] == nil || st["status"].(map[string]any)["dns_leaf_supported"] != true {
		t.Fatalf("status: %v", st)
	}

	cas, _ := tlsmgr.ParseCertificates(caPEM)
	roots := x509.NewCertPool()
	roots.AddCert(cas[0])
	dial := func(serverName string) *x509.Certificate {
		t.Helper()
		c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", x.ui, &tls.Config{RootCAs: roots, ServerName: serverName, MinVersion: tls.VersionTLS12})
		if err != nil {
			t.Fatalf("%s: %v", serverName, err)
		}
		defer c.Close()
		return c.ConnectionState().PeerCertificates[0]
	}
	if got := dial("gw.test"); len(got.IPAddresses) != 0 || tlsmgr.Fingerprint(got.Raw) != tlsmgr.PEMFingerprint(comp) {
		t.Fatalf("SNI gw.test must get the DNS-only certificate, got IPs %v", got.IPAddresses)
	}
	if got := dial("127.0.0.1"); len(got.IPAddresses) == 0 || tlsmgr.Fingerprint(got.Raw) != tlsmgr.PEMFingerprint(chain) {
		t.Fatal("an IP client (no SNI) must get the full certificate")
	}
	// the gateway's self-check (loopback, no SNI) keeps comparing the full certificate
	if x.servedFingerprint(t, x.ui) != tlsmgr.PEMFingerprint(chain) {
		t.Fatal("self-check fingerprint")
	}
}
