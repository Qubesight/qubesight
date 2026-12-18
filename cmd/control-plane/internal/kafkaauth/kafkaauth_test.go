// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package kafkaauth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

// If the cluster CA is in the environment connections use TLS and are verified with that CA; if not, clear text; an unreadable value does not let the connection be made.
func TestTLSFromEnv(t *testing.T) {
	t.Setenv(TLSCAEnv, "")
	if c, err := TLSFromEnv(); c != nil || err != nil {
		t.Fatalf("CA yokken açık metin: %v %v", c, err)
	}
	ca := testCAPEM(t)
	t.Setenv(TLSCAEnv, base64.StdEncoding.EncodeToString(ca))
	d, err := Dialer(0)
	if err != nil || d.TLS == nil || d.TLS.RootCAs == nil || d.TLS.ServerName != "" || d.TLS.InsecureSkipVerify {
		t.Fatalf("Dialer TLS: %+v %v", d, err)
	}
	tr, err := Transport()
	if err != nil || tr.TLS == nil {
		t.Fatalf("Transport TLS: %v", err)
	}
	for _, bad := range []string{"%%%", base64.StdEncoding.EncodeToString([]byte("sertifika değil"))} {
		t.Setenv(TLSCAEnv, bad)
		if _, err := Dialer(0); err == nil {
			t.Fatalf("geçersiz CA reddedilmeli: %q", bad)
		}
	}
}

// testCAPEM: a throwaway self-signed CA certificate (PEM) for the TLS environment test.
func testCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "t"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
