// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// privateCA produces a private CA and gives a server certificate (localhost / 127.0.0.1) signed by it. The CA's PEM text is NOT in the system trust
// store: this is the case of an SMTP server signed by an internal CA (verification must fail if there is no CA option).
func privateCA(t *testing.T) (leaf tls.Certificate, caPEM string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{
		SerialNumber: big.NewInt(100), Subject: pkix.Name{CommonName: "QubeSight test private CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, IsCA: true, BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTpl := &x509.Certificate{
		SerialNumber: big.NewInt(101), Subject: pkix.Name{CommonName: "localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
}

// TestSMTPPrivateCAOptions: a TLS SMTP server signed by an internal CA, with both STARTTLS and implicit TLS (SMTPS) --
// fails with no CA option, works with "CA certificate (PEM)", works with "skip verification"; fails again with a wrong CA.
func TestSMTPPrivateCAOptions(t *testing.T) {
	leaf, caPEM := privateCA(t)
	_, otherCA := privateCA(t) // another CA: it did not sign this server
	for _, mode := range []struct {
		name     string
		security string
		implicit bool
	}{{"starttls", "starttls", false}, {"implicit tls", "tls", true}} {
		mode := mode
		t.Run(mode.name, func(t *testing.T) {
			s := startMiniSMTP(t, &leaf, mode.implicit, "", "")
			_, port := s.Addr()
			base := SMTPConfig{Host: "localhost", Port: port, Security: mode.security, From: "qs@example.com", To: []string{"a@example.com"}}
			c, cancel := ctx5()
			defer cancel()
			send := func(cfg SMTPConfig) error { return SendEmail(c, cfg, EmailMessage{Subject: "s", Text: "t"}) }

			// 1) No option: the certificate chain is not trusted, the send fails.
			if err := send(base); err == nil || !strings.Contains(strings.ToLower(err.Error()), "certificate") {
				t.Fatalf("CA'sız gönderim sertifika hatasıyla başarısız olmalıydı: %v", err)
			}
			if s.Count() != 0 {
				t.Fatalf("doğrulama başarısızken posta teslim edilmemeli: %d", s.Count())
			}
			// 2) Wrong CA: fails again.
			wrong := base
			wrong.CAPEM = otherCA
			if err := send(wrong); err == nil {
				t.Fatal("başka bir CA ile imzalı sunucu kabul edildi")
			}
			// 3) Correct CA (PEM): works, delivered over TLS.
			withCA := base
			withCA.CAPEM = caPEM
			if err := send(withCA); err != nil {
				t.Fatalf("CA (PEM) ile gönderim başarısız: %v", err)
			}
			if s.Count() != 1 || !s.Mails[0].TLS {
				t.Fatalf("TLS ile bir posta beklenirdi: %+v", s.Mails)
			}
			// 4) Skip verification: no CA but it works (still encrypted with TLS).
			skip := base
			skip.InsecureSkipVerify = true
			if err := send(skip); err != nil {
				t.Fatalf("doğrulamayı atla ile gönderim başarısız: %v", err)
			}
			if s.Count() != 2 || !s.Mails[1].TLS {
				t.Fatalf("ikinci posta TLS ile teslim edilmeliydi: %+v", s.Mails)
			}
		})
	}
}

// TestSMTPCAPEMBadValue: an invalid CA text gives a clear error on send (it is not silently ignored).
func TestSMTPCAPEMBadValue(t *testing.T) {
	leaf, _ := privateCA(t)
	s := startMiniSMTP(t, &leaf, false, "", "")
	_, port := s.Addr()
	c, cancel := ctx5()
	defer cancel()
	cfg := SMTPConfig{Host: "localhost", Port: port, Security: "starttls", From: "qs@example.com", To: []string{"a@example.com"}, CAPEM: "not a pem"}
	if err := SendEmail(c, cfg, EmailMessage{Subject: "s", Text: "t"}); err == nil || !strings.Contains(err.Error(), "CA sertifikasında") {
		t.Fatalf("geçersiz CA PEM açık hata vermeliydi: %v", err)
	}
}
