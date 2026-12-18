// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// A certificate issued from the root is verified for the installation's names and private addresses; a certificate produced with the root key for a name on the internet is rejected by the name constraint
// that browsers also enforce (even if the key is stolen, an arbitrary site is not trusted).
func TestProductCAIssuesConstrainedGUICertificates(t *testing.T) {
	now := time.Now()
	caPEM, caKey, err := NewProductCA("lab", []string{"10.0.2.10", "oracle.corp.example", "100.64.0.7", "203.0.113.7"}, now)
	if err != nil {
		t.Fatal(err)
	}
	chain, keyPEM, skipped, err := IssueFromProductCA(caPEM, caKey, []string{"10.0.2.10", "10.0.2.200", "oracle.corp.example", "qs.corp.example", "evil.example.com", "8.8.8.8", "203.0.113.7"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(skipped, ",") != "evil.example.com,8.8.8.8" {
		t.Fatalf("kısıtlama dışındaki adlar atlanmalı: %v", skipped)
	}
	certs, f := ParseCertificates(chain)
	if f != nil || len(certs) != 2 || certs[0].IsCA || !certs[1].IsCA {
		t.Fatalf("zincir yaprak + kök olmalı: %v %d", f, len(certs))
	}
	if _, f := ParsePrivateKey(keyPEM); f != nil {
		t.Fatalf("anahtar: %v", f)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certs[1])
	for _, h := range []string{"10.0.2.10", "10.0.2.200", "oracle.corp.example", "qs.corp.example", "localhost", "203.0.113.7"} {
		if _, err := certs[0].Verify(x509.VerifyOptions{Roots: roots, DNSName: h, CurrentTime: now}); err != nil {
			t.Fatalf("%s doğrulanmalı: %v", h, err)
		}
	}
	if certs[0].NotAfter.Sub(now) > SelfSignedValidity+time.Minute {
		t.Fatalf("yaprak en çok 397 gün: %v", certs[0].NotAfter)
	}
	// An internet name with a stolen root key: verification rejects it.
	ca, ck, err := parseCA(caPEM, caKey)
	if err != nil {
		t.Fatal(err)
	}
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for _, bad := range []*x509.Certificate{
		{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "google.com"}, DNSNames: []string{"google.com"}},
		{SerialNumber: big.NewInt(8), Subject: pkix.Name{CommonName: "8.8.8.8"}, IPAddresses: []net.IP{net.ParseIP("8.8.8.8")}},
	} {
		bad.NotBefore, bad.NotAfter, bad.ExtKeyUsage = now.Add(-time.Minute), now.Add(time.Hour), []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		der, err := x509.CreateCertificate(rand.Reader, bad, ca, &k.PublicKey, ck)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		name := bad.Subject.CommonName
		if _, err := c.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: now}); err == nil {
			t.Fatalf("%s kökün ad kısıtlamasıyla reddedilmeli", name)
		}
	}
	if !ProductCAPermits(caPEM, "10.1.2.3") || ProductCAPermits(caPEM, "github.com") {
		t.Fatal("ProductCAPermits")
	}
	if fp := PEMFingerprint(caPEM); fp != Fingerprint(certs[1].Raw) {
		t.Fatalf("parmak izi: %s", fp)
	}
	_ = pem.EncodeToMemory
}
