// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"strings"
	"testing"
	"time"
)

// Bun/BoringSSL (Claude Code CLI) rejects a chain whose root has IP name constraints when the leaf carries IP addresses
// (UNSUPPORTED_CONSTRAINT_TYPE), even for a DNS connection. The product-CA certificate therefore gets a DNS-only companion that
// the gateway serves when the client sends a DNS server name; IP clients (no SNI) keep the full certificate.
func TestDNSCompanionServedBySNI(t *testing.T) {
	now := time.Now()
	hosts := []string{"192.0.2.10", "192.0.2.200", "vip.example", "db.example"}
	caPEM, caKey, err := NewProductCA("lab", hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	chain, keyPEM, _, err := IssueFromProductCA(caPEM, caKey, hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	if !NeedsDNSCompanion(caPEM, chain) {
		t.Fatal("a product-CA leaf with IP addresses needs a companion")
	}
	comp, err := IssueDNSCompanion(caPEM, caKey, chain)
	if err != nil || comp == nil {
		t.Fatalf("companion: %v", err)
	}
	if !CompanionMatches(chain, comp) {
		t.Fatal("CompanionMatches")
	}
	cas, _ := ParseCertificates(caPEM)
	if len(cas[0].PermittedIPRanges) == 0 {
		t.Fatal("the root keeps its IP name constraints")
	}
	roots := x509.NewCertPool()
	roots.AddCert(cas[0])

	dir := t.TempDir()
	m, err := New(Config{Dir: dir, Hosts: []string{"127.0.0.1"}, Now: func() time.Time { return now }, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	if !m.Status().DNSLeafSupported {
		t.Fatal("DNSLeafSupported")
	}
	if _, _, err := m.Install(chain, keyPEM); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetDNSCompanion(comp); err != nil {
		t.Fatal(err)
	}
	st := m.Status()
	if st.DNSLeaf == nil || st.DNSLeaf.Fingerprint != PEMFingerprint(comp) || len(st.DNSLeaf.IPAddresses) != 0 {
		t.Fatalf("status: %+v", st.DNSLeaf)
	}

	ln, err := tls.Listen("tcp", "127.0.0.1:0", m.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = c.(*tls.Conn).Handshake(); c.Close() }()
		}
	}()
	dial := func(serverName string) *x509.Certificate {
		t.Helper()
		// Dial 127.0.0.1 but verify for serverName: a DNS name is sent as SNI, an IP address is not (RFC 6066).
		c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: roots, ServerName: serverName, MinVersion: tls.VersionTLS12, Time: func() time.Time { return now }})
		if err != nil {
			t.Fatalf("%s: %v", serverName, err)
		}
		defer c.Close()
		return c.ConnectionState().PeerCertificates[0]
	}
	for _, name := range []string{"vip.example", "db.example", "localhost"} {
		got := dial(name)
		if len(got.IPAddresses) != 0 || Fingerprint(got.Raw) != PEMFingerprint(comp) {
			t.Fatalf("%s must get the DNS-only companion, got IPs %v", name, got.IPAddresses)
		}
	}
	for _, ip := range []string{"192.0.2.200", "127.0.0.1"} {
		got := dial(ip)
		if len(got.IPAddresses) == 0 || Fingerprint(got.Raw) != PEMFingerprint(chain) {
			t.Fatalf("%s (no SNI) must get the full certificate", ip)
		}
	}
	// A DNS name the certificates do not cover gets the full certificate (no companion for foreign names).
	if c, err := m.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.example"}); err != nil || Fingerprint(c.Certificate[0]) != PEMFingerprint(chain) {
		t.Fatalf("uncovered name: %v", err)
	}

	// The companion survives a restart; a new certificate has none until one is attached; a rollback brings it back.
	m2, err := New(Config{Dir: dir, Hosts: []string{"127.0.0.1"}, Now: func() time.Time { return now }, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	if d := m2.Status().DNSLeaf; d == nil || d.Fingerprint != PEMFingerprint(comp) {
		t.Fatalf("after restart: %+v", d)
	}
	if _, err := m2.Regenerate(nil); err != nil {
		t.Fatal(err)
	}
	if m2.Status().DNSLeaf != nil {
		t.Fatal("a new certificate must not inherit the companion")
	}
	if c, _ := m2.GetCertificate(&tls.ClientHelloInfo{ServerName: "localhost"}); c.Leaf == nil && len(c.Certificate) == 0 {
		t.Fatal("no certificate")
	}
	if _, err := m2.Rollback(); err != nil {
		t.Fatal(err)
	}
	if d := m2.Status().DNSLeaf; d == nil || d.Fingerprint != PEMFingerprint(comp) {
		t.Fatalf("after rollback: %+v", d)
	}
	// The same certificate installed again (cluster sync) keeps its companion.
	if _, _, err := m2.Install(chain, keyPEM); err != nil || m2.Status().DNSLeaf == nil {
		t.Fatalf("reinstall: %v", err)
	}
}

func TestDNSCompanionRejected(t *testing.T) {
	now := time.Now()
	hosts := []string{"192.0.2.10", "vip.example"}
	caPEM, caKey, _ := NewProductCA("lab", hosts, now)
	chain, keyPEM, _, _ := IssueFromProductCA(caPEM, caKey, hosts, now)
	m, err := New(Config{Now: func() time.Time { return now }, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Install(chain, keyPEM); err != nil {
		t.Fatal(err)
	}
	// another leaf's companion (different key)
	other, _, _, _ := IssueFromProductCA(caPEM, caKey, hosts, now)
	otherComp, _ := IssueDNSCompanion(caPEM, caKey, other)
	// a companion from another root
	ca2, ca2Key, _ := NewProductCA("x", hosts, now)
	foreign, err := issueWithKeyOf(t, ca2, ca2Key, chain, now)
	if err != nil {
		t.Fatal(err)
	}
	for name, pem := range map[string][]byte{"other key": otherComp, "full leaf with IPs": chain, "foreign root": foreign, "garbage": []byte("x")} {
		if _, err := m.SetDNSCompanion(pem); err == nil {
			t.Fatalf("%s must be rejected", name)
		}
	}
	if m.Status().DNSLeaf != nil {
		t.Fatal("nothing attached")
	}
	// No companion for certificates the root did not issue or that carry no IP address.
	ss, _, _ := GenerateSelfSigned(hosts, now)
	if NeedsDNSCompanion(caPEM, ss) {
		t.Fatal("self-signed")
	}
	if comp, err := IssueDNSCompanion(caPEM, caKey, comp0(t, caPEM, caKey, chain)); err != nil || comp != nil {
		t.Fatalf("a DNS-only leaf needs no companion: %v", err)
	}
	if comp, err := IssueDNSCompanion(ca2, ca2Key, chain); err != nil || comp != nil {
		t.Fatalf("another root does not issue a companion for this leaf: %v", err)
	}
}

func comp0(t *testing.T, caPEM, caKey, chain []byte) []byte {
	t.Helper()
	c, err := IssueDNSCompanion(caPEM, caKey, chain)
	if err != nil || c == nil {
		t.Fatalf("companion: %v", err)
	}
	return c
}

// issueWithKeyOf issues a DNS-only certificate for the public key of chain's leaf from another root (must be rejected).
func issueWithKeyOf(t *testing.T, caPEM, caKey, chain []byte, now time.Time) ([]byte, error) {
	t.Helper()
	ca, key, err := parseCA(caPEM, caKey)
	if err != nil {
		return nil, err
	}
	certs, _ := ParseCertificates(chain)
	leaf := certs[0]
	tpl := &x509.Certificate{SerialNumber: leaf.SerialNumber, Subject: leaf.Subject, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{strings.ToLower(leaf.DNSNames[0])}, IPAddresses: []net.IP{}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, leaf.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})...), nil
}
