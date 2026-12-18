// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"strings"
	"testing"
	"time"
)

var now0 = time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

func TestInspectAcceptsAProperChainAndNormalisesTheKey(t *testing.T) {
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{})
	chain := certPEM(l.der, p.inter.Raw)
	cand, rep := Inspect(chain, keyPKCS8(t, l.key), []string{"qubesight.test", "127.0.0.1"}, now0)
	if cand == nil || !rep.OK {
		t.Fatalf("want ok, got %+v", rep.Findings)
	}
	if rep.Info.CommonName != "qubesight.test" || rep.Info.IssuerCommonName != "Test Issuing CA" || rep.Info.SelfSigned {
		t.Fatalf("info: %+v", rep.Info)
	}
	if rep.Info.KeyType != "ECDSA P-256" || len(rep.Info.Chain) != 2 || rep.Info.DaysLeft < 360 {
		t.Fatalf("info: %+v", rep.Info)
	}
	if !strings.HasPrefix(string(cand.KeyPEM), "-----BEGIN PRIVATE KEY-----") {
		t.Fatalf("the key is stored as PKCS#8")
	}
	if len(codes(rep, LevelError)) != 0 || has(rep, "host_not_covered") || has(rep, "chain_incomplete") {
		t.Fatalf("unexpected findings: %+v", rep.Findings)
	}
}

func TestInspectAcceptsLegacyKeyEncodings(t *testing.T) {
	p := newPKI(t, now0)
	rk := rsaKey(t, 2048)
	lr := p.issue(now0, leafOpts{key: rk})
	pkcs1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rk)})
	if c, rep := Inspect(certPEM(lr.der, p.inter.Raw), pkcs1, nil, now0); c == nil || rep.Info.KeyType != "RSA 2048" {
		t.Fatalf("PKCS#1: %+v", rep.Findings)
	}
	ek, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	le := p.issue(now0, leafOpts{key: ek})
	sec1, _ := x509.MarshalECPrivateKey(ek)
	if c, rep := Inspect(certPEM(le.der, p.inter.Raw), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1}), nil, now0); c == nil || rep.Info.KeyType != "ECDSA P-384" {
		t.Fatalf("SEC1: %+v", rep.Findings)
	}
}

func TestInspectRejectsWhatWouldLockAdministratorsOut(t *testing.T) {
	p := newPKI(t, now0)
	good := p.issue(now0, leafOpts{})
	other := p.issue(now0, leafOpts{})
	encKey := func() []byte {
		blk, err := x509.EncryptPEMBlock(rand.Reader, "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey(t, 2048)), []byte("secret"), x509.PEMCipherAES256) //nolint:staticcheck // legacy encrypted keys are what customers have; the test proves they are refused
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(blk)
	}()
	cases := []struct {
		name string
		cert []byte
		key  []byte
		want string
	}{
		{"missing certificate", nil, keyPKCS8(t, good.key), "certificate_missing"},
		{"not pem", []byte("hello"), keyPKCS8(t, good.key), "certificate_invalid_pem"},
		{"key in the certificate field", keyPKCS8(t, good.key), keyPKCS8(t, good.key), "private_key_in_certificate_field"},
		{"certificate in the key field", certPEM(good.der), certPEM(good.der), "certificate_in_key_field"},
		{"key is not pem", certPEM(good.der), []byte("nope"), "private_key_invalid_pem"},
		{"encrypted key", certPEM(good.der), encKey, "private_key_encrypted"},
		{"key does not match", certPEM(good.der), keyPKCS8(t, other.key), "key_mismatch"},
		{"expired", certPEM(p.issue(now0, leafOpts{notBefore: now0.Add(-400 * 24 * time.Hour), notAfter: now0.Add(-24 * time.Hour)}).der), nil, "expired"},
		{"not yet valid", certPEM(p.issue(now0, leafOpts{notBefore: now0.Add(48 * time.Hour)}).der), nil, "not_yet_valid"},
		{"no subject alternative name", certPEM(p.issue(now0, leafOpts{noSAN: true}).der), nil, "san_missing"},
		{"client-auth only", certPEM(p.issue(now0, leafOpts{eku: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}).der), nil, "not_server_auth"},
		{"key usage without signing", certPEM(p.issue(now0, leafOpts{keyUsage: x509.KeyUsageCertSign}).der), nil, "key_usage_missing"},
		{"weak RSA key", certPEM(p.issue(now0, leafOpts{key: rsaKey(t, 1024)}).der), nil, "weak_key"},
		{"unsupported ed25519 key", certPEM(p.issue(now0, leafOpts{key: edKey(t)}).der), nil, "unsupported_key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cand, rep := Inspect(c.cert, c.key, nil, now0)
			if cand != nil || rep.OK {
				t.Fatalf("must be refused, got %+v", rep.Findings)
			}
			if !has(rep, c.want) {
				t.Fatalf("want %s, got %v", c.want, codes(rep, ""))
			}
		})
	}
}

func TestInspectWarnsAboutWhatIsMerelySuboptimal(t *testing.T) {
	p := newPKI(t, now0)
	soon := p.issue(now0, leafOpts{notAfter: now0.Add(10 * 24 * time.Hour)})
	cand, rep := Inspect(certPEM(soon.der, p.inter.Raw), keyPKCS8(t, soon.key), []string{"qubesight.test", "other.example", "10.9.9.9"}, now0)
	if cand == nil {
		t.Fatalf("warnings must not refuse: %+v", rep.Findings)
	}
	for _, want := range []string{"expires_soon", "host_not_covered"} {
		if !has(rep, want) {
			t.Fatalf("want warning %s in %v", want, codes(rep, ""))
		}
	}
	var uncovered []string
	for _, f := range rep.Findings {
		if f.Code == "host_not_covered" {
			uncovered = append(uncovered, f.Detail)
		}
	}
	if strings.Join(uncovered, ",") != "other.example,10.9.9.9" {
		t.Fatalf("uncovered hosts: %v", uncovered)
	}
	// a leaf on its own (no intermediate) is flagged because most browsers cannot complete the chain
	if _, rep := Inspect(certPEM(soon.der), keyPKCS8(t, soon.key), nil, now0); !has(rep, "chain_incomplete") {
		t.Fatalf("a lone CA-signed leaf should warn about the chain: %v", codes(rep, ""))
	}
	if _, rep := Inspect(certPEM(p.issue(now0, leafOpts{isCA: true}).der), nil, nil, now0); !has(rep, "leaf_is_ca") {
		t.Fatalf("a CA certificate as the server certificate should warn")
	}
}

func TestInspectReordersTheChainAroundTheCertificateThatMatchesTheKey(t *testing.T) {
	p := newPKI(t, now0)
	l := p.issue(now0, leafOpts{})
	// intermediate first, leaf second (a common paste mistake)
	cand, rep := Inspect(certPEM(p.inter.Raw, l.der), keyPKCS8(t, l.key), nil, now0)
	if cand == nil {
		t.Fatalf("%+v", rep.Findings)
	}
	if !has(rep, "chain_order") || cand.Leaf.Subject.CommonName != "qubesight.test" {
		t.Fatalf("the leaf must be first: %v", codes(rep, ""))
	}
	block, _ := pem.Decode(cand.ChainPEM)
	first, _ := x509.ParseCertificate(block.Bytes)
	if first.Subject.CommonName != "qubesight.test" {
		t.Fatalf("stored chain must be leaf-first, got %s", first.Subject.CommonName)
	}
	// an unrelated certificate in the chain is reported but does not block
	stranger := newPKI(t, now0)
	if c, rep := Inspect(certPEM(l.der, p.inter.Raw, stranger.root.Raw), keyPKCS8(t, l.key), nil, now0); c == nil || !has(rep, "chain_broken") {
		t.Fatalf("unrelated certificate: %v", codes(rep, ""))
	}
}

func TestInspectIdentifiesSelfSignedAndGeneratedCertificatesAreUsable(t *testing.T) {
	certPEM, keyPEM, err := GenerateSelfSigned([]string{"qubesight.example", "192.0.2.10"}, now0)
	if err != nil {
		t.Fatal(err)
	}
	cand, rep := Inspect(certPEM, keyPEM, []string{"qubesight.example", "192.0.2.10", "localhost", "127.0.0.1", "::1"}, now0)
	if cand == nil || !rep.Info.SelfSigned || has(rep, "host_not_covered") {
		t.Fatalf("%+v", rep.Findings)
	}
	if rep.Info.KeyType != "ECDSA P-256" || rep.Info.DaysLeft < 395 || rep.Info.DaysLeft > 397 {
		t.Fatalf("a generated certificate must stay under the 398-day browser limit: %+v", rep.Info)
	}
	if rep.Info.CommonName != "qubesight.example" {
		t.Fatalf("CN: %s", rep.Info.CommonName)
	}
	// a real TLS handshake: the client trusts exactly this certificate and verifies the name and the IP
	pool := x509.NewCertPool()
	pool.AddCert(cand.Leaf)
	srvConn, cliConn := net.Pipe()
	srv := tls.Server(srvConn, &tls.Config{Certificates: []tls.Certificate{cand.Certificate}, MinVersion: tls.VersionTLS12})
	go func() { _ = srv.Handshake() }()
	cli := tls.Client(cliConn, &tls.Config{RootCAs: pool, ServerName: "qubesight.example", MinVersion: tls.VersionTLS12})
	_ = cliConn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = srvConn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := cli.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	for _, name := range []string{"192.0.2.10", "localhost", "127.0.0.1", "::1"} {
		if err := cand.Leaf.VerifyHostname(name); err != nil {
			t.Fatalf("%s must be covered: %v", name, err)
		}
	}
}

func TestGenerateSelfSignedRejectsTooManyNamesAndIgnoresJunk(t *testing.T) {
	var many []string
	for i := 0; i < 60; i++ {
		many = append(many, "h"+strings.Repeat("x", i%5+1)+string(rune('a'+i%26))+string(rune('a'+i/26))+".example")
	}
	if _, _, err := GenerateSelfSigned(many, now0); err == nil {
		t.Fatalf("more than %d names must be refused", maxSANs)
	}
	certPEM, _, err := GenerateSelfSigned([]string{"bad host!", "-bad.example", "", "ok.example"}, now0)
	if err != nil {
		t.Fatal(err)
	}
	certs, _ := ParseCertificates(certPEM)
	if got := strings.Join(certs[0].DNSNames, ","); got != "ok.example,localhost" {
		t.Fatalf("names: %s", got)
	}
}

func TestNormalizeHosts(t *testing.T) {
	dns, ips := NormalizeHosts([]string{"A.Example, b.example ", "[::1]", "10.0.0.1", "10.0.0.1", "a.example", "*.wild.example", "x_y.example", ""})
	if strings.Join(dns, ",") != "a.example,b.example,*.wild.example,x_y.example" {
		t.Fatalf("dns: %v", dns)
	}
	if len(ips) != 2 || ips[0].String() != "::1" || ips[1].String() != "10.0.0.1" {
		t.Fatalf("ips: %v", ips)
	}
}

func TestFingerprintFormat(t *testing.T) {
	f := Fingerprint([]byte("abc"))
	if len(f) != 95 || strings.Count(f, ":") != 31 || f != strings.ToUpper(f) {
		t.Fatalf("fingerprint %q", f)
	}
}

func TestWeakSignatureAlgorithmsAreRecognised(t *testing.T) {
	for _, a := range []x509.SignatureAlgorithm{x509.MD2WithRSA, x509.MD5WithRSA, x509.SHA1WithRSA, x509.ECDSAWithSHA1} {
		if !weakSignature(a) {
			t.Fatalf("%v must be weak", a)
		}
	}
	for _, a := range []x509.SignatureAlgorithm{x509.SHA256WithRSA, x509.SHA384WithRSA, x509.ECDSAWithSHA256, x509.ECDSAWithSHA384, x509.SHA256WithRSAPSS, x509.PureEd25519} {
		if weakSignature(a) {
			t.Fatalf("%v must be acceptable", a)
		}
	}
}
