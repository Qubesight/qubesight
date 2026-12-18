// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package pgdsn

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	t.Setenv(TLSCAEnv, "")
	cases := map[string]string{
		// Single server and key=value: unchanged.
		"postgres://u:p@h:5432/db?sslmode=disable":   "postgres://u:p@h:5432/db?sslmode=disable",
		"host=a,b port=1,2 target_session_attrs=any": "host=a,b port=1,2 target_session_attrs=any",
		// Multi-server URL -> key=value; the password escape is decoded and re-quoted.
		"postgres://qubesight_admin:p%40ss%27w@192.0.2.10:5432,192.0.2.183:15432/qubesight_metadata?sslmode=disable": "connect_timeout='5' dbname='qubesight_metadata' host='192.0.2.10,192.0.2.183' password='p@ss\\'w' port='5432,15432' sslmode='disable' target_session_attrs='read-write' user='qubesight_admin'",
		// A server with no port gets 5432; a user-defined target_session_attrs is preserved.
		"postgresql://u@a,b:6432/d?target_session_attrs=any": "connect_timeout='5' dbname='d' host='a,b' port='5432,6432' target_session_attrs='any' user='u'",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("\n in: %s\ngot: %s\nwant %s", in, got, want)
		}
	}
}

func TestNormalizeAddsClusterTLS(t *testing.T) {
	t.Setenv(TLSCAEnv, "")
	if got := Normalize("host=a sslmode=disable"); got != "host=a sslmode=disable" {
		t.Fatalf("CA yokken DSN değişmemeli: %q", got)
	}
	t.Setenv(TLSCAEnv, testCA(t))
	kv := Normalize("host='10.0.0.1,10.0.0.2' port='5432,5432' user='u' password='p' dbname='d' sslmode=disable target_session_attrs=read-write")
	if !strings.HasSuffix(kv, "sslmode=verify-ca sslrootcert='"+caPath(t, kv)+"'") {
		t.Fatalf("anahtar=değer: %q", kv)
	}
	multi := Normalize("postgres://u:p@h1:5432,h2:15432/db?sslmode=disable")
	if !strings.Contains(multi, "sslmode=verify-ca sslrootcert=") || strings.Count(multi, "sslmode=") != 2 {
		t.Fatalf("çok sunuculu URL: %q", multi)
	}
	single := Normalize("postgres://u:p@h1:5432/db?sslmode=disable")
	if !strings.Contains(single, "sslmode=verify-ca") || !strings.Contains(single, "sslrootcert=") || strings.Contains(single, "disable") {
		t.Fatalf("tek sunuculu URL: %q", single)
	}
	if got := Normalize("host=a sslmode=verify-full sslrootcert=/x"); got != "host=a sslmode=verify-full sslrootcert=/x" {
		t.Fatalf("açıkça verify-full isteyen DSN'e dokunulmamalı: %q", got)
	}
	t.Setenv(TLSCAEnv, base64.StdEncoding.EncodeToString([]byte("sertifika değil")))
	if got := Normalize("host=a sslmode=disable"); got != "host=a sslmode=disable" {
		t.Fatalf("geçersiz CA'da DSN değişmemeli: %q", got)
	}
}

func testCA(t *testing.T) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "qs-test-ca"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func caPath(t *testing.T, dsn string) string {
	t.Helper()
	i := strings.Index(dsn, "sslrootcert='")
	if i < 0 {
		t.Fatalf("sslrootcert yok: %q", dsn)
	}
	p := dsn[i+len("sslrootcert='"):]
	p = p[:strings.Index(p, "'")]
	if b, err := os.ReadFile(p); err != nil || !strings.Contains(string(b), "BEGIN CERTIFICATE") {
		t.Fatalf("CA dosyası yazılmamış: %v", err)
	}
	return p
}

// SSLMode reads the last value (like the driver); when Normalize is applied twice TLS is not added a second time.
func TestSSLModeAndNormalizeIdempotent(t *testing.T) {
	cases := map[string]string{
		"postgres://u:p@h:5432/db?sslmode=require":       "require",
		"postgres://u:p@h:5432/db":                       "",
		"host=a sslmode=disable":                         "disable",
		"host=a sslmode='disable' sslmode=verify-ca x=1": "verify-ca",
		"host=a user=u":                                  "",
		"postgresql://u@h/db?sslmode=VERIFY-FULL&x=y":    "verify-full",
	}
	for in, want := range cases {
		if got := SSLMode(in); got != want {
			t.Errorf("SSLMode(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv(TLSCAEnv, testCA(t))
	for _, in := range []string{
		"host='a,b' port='5432,5432' user='u' password='p' dbname='d' sslmode='disable' target_session_attrs=read-write",
		"postgres://u:p@h1:5432,h2:15432/db?sslmode=disable",
		"postgres://u:p@h1:5432/db?sslmode=disable",
	} {
		once := Normalize(in)
		if twice := Normalize(once); twice != once {
			t.Errorf("Normalize iki kez uygulanınca değişmemeli:\n once %s\ntwice %s", once, twice)
		}
		if SSLMode(once) != "verify-ca" {
			t.Errorf("küme CA'sıyla verify-ca beklenirdi: %s", once)
		}
	}
}
