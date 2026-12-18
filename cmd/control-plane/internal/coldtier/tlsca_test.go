// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package coldtier

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testCA: a private CA plus a server certificate signed by that CA (IP SANs).
type testCA struct {
	caPEM   string
	cert    tls.Certificate
	caCert  *x509.Certificate
	leafDER []byte
}

func newTestCA(t *testing.T, ips ...string) *testCA {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "qs-test-ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "witness-1"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(40 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, ip := range ips {
		tpl.IPAddresses = append(tpl.IPAddresses, net.ParseIP(ip))
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{caPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})), caCert: caCert, leafDER: der,
		cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey}}
}

func tlsServer(t *testing.T, ca *testCA, h http.Handler) (host string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(h)
	s.Listener.Close()
	s.Listener = l
	s.TLS = &tls.Config{Certificates: []tls.Certificate{ca.cert}}
	s.StartTLS()
	t.Cleanup(s.Close)
	return l.Addr().String()
}

func healthHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/minio/health/live" {
			w.WriteHeader(200)
			return
		}
		w.WriteHeader(404)
	})
}

func openFor(t *testing.T, ep string, secure bool, ca string) *Store {
	t.Helper()
	st, err := Open(Config{Mode: ModeExternal, Endpoint: ep, Secure: secure, Bucket: "qs-bucket-1", AccessKey: "ak", SecretKey: "sk", CAPEM: ca}.Normalize())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Old stored JSON (no placement/ca_pem fields) loads unchanged and stays valid.
func TestConfigOldStoredJSONLoadsUnchanged(t *testing.T) {
	old := `{"mode":"local","hot_days":365,"hot_mode":"disk","hot_disk_percent":85,"cold_years":5,"endpoint":"minio:9000","secure":false,"bucket":"qubesight-worm","region":"us-east-1","access_key":"k","secret_enc":"x","live_finalize_hours":36}`
	var c Config
	if err := json.Unmarshal([]byte(old), &c); err != nil {
		t.Fatal(err)
	}
	c = c.Normalize()
	c.SecretKey = "s"
	if c.Placement != "" || c.CAPEM != "" {
		t.Fatalf("yeni alanlar boş olmalı: %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("eski ayar geçerli kalmalı: %v", err)
	}
	// The new fields are not written to the JSON when empty (output is identical for old readers).
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), "placement") || strings.Contains(string(b), "ca_pem") {
		t.Fatalf("boş alanlar JSON'da olmamalı: %s", b)
	}
}

func TestConfigPlacementAndCAValidation(t *testing.T) {
	ca := newTestCA(t, "127.0.0.1")
	base := Config{Mode: ModeExternal, HotDays: 365, ColdYears: 5, Endpoint: "192.0.2.5:9400", Secure: true, Bucket: "qubesight-worm", AccessKey: "k", SecretKey: "s", CAPEM: ca.caPEM, Placement: PlacementWitness}.Normalize()
	if err := base.Validate(); err != nil {
		t.Fatalf("geçerli tanık yerleşimi: %v", err)
	}
	cases := map[string]func(c *Config){
		"yerleşim bilinmiyor":    func(c *Config) { c.Placement = "mars" },
		"tanık http olamaz":      func(c *Config) { c.Secure = false },
		"tanık CA ister":         func(c *Config) { c.CAPEM = "" },
		"tanık external ister":   func(c *Config) { c.Mode = ModeLocal },
		"tanık adresi IP olmalı": func(c *Config) { c.Endpoint = "witness.example.com:9400" },
		"CA özel anahtar kabul etmez": func(c *Config) {
			c.CAPEM = ca.caPEM + "\n-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"
		},
		"CA PEM değil":        func(c *Config) { c.CAPEM = "not a pem" },
		"CA http'de anlamsız": func(c *Config) { c.Placement = ""; c.Secure = false },
		"CA bozuk sertifika":  func(c *Config) { c.CAPEM = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n" },
		"CA çok büyük":        func(c *Config) { c.CAPEM = strings.Repeat("A", 70<<10) },
	}
	for name, mut := range cases {
		c := base
		mut(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: hata beklenirdi", name)
		}
	}
	// A CA without a placement is valid too (the organization's own S3 with its own CA).
	c := base
	c.Placement = ""
	if err := c.Validate(); err != nil {
		t.Fatalf("yerleşimsiz CA: %v", err)
	}
}

func TestStoreURLSchemeFollowsSecure(t *testing.T) {
	if got := openFor(t, "192.0.2.5:9400", true, "").URL("k/x"); got != "https://192.0.2.5:9400/qs-bucket-1/k/x" {
		t.Fatal(got)
	}
	if got := openFor(t, "minio:9000", false, "").URL("k/x"); got != "http://minio:9000/qs-bucket-1/k/x" {
		t.Fatal(got)
	}
}

// TLS endpoint with a private CA: verified with the CA (certificate info is returned), fails immediately with "tls" without the CA, and still fails if the name/IP is not in the certificate.
func TestStoreHealthPrivateCA(t *testing.T) {
	ca := newTestCA(t, "127.0.0.1")
	host := tlsServer(t, ca, healthHandler())

	h := openFor(t, host, true, ca.caPEM).Health(contextBG(t))
	if !h.OK || h.CertSHA256 == "" || h.CertNotAfter.IsZero() || h.CertDaysLeft(time.Now()) < 30 || h.CertDaysLeft(time.Now()) > 41 {
		t.Fatalf("CA ile sağlıklı olmalı ve sertifika bilgisi dönmeli: %+v", h)
	}
	if d := h.CertDaysLeft(time.Now()); d >= CertWarnDays {
		t.Fatalf("test sertifikası 40 günlük: uyarı eşiği altında olmalı, %d gün", d)
	}

	t0 := time.Now()
	h = openFor(t, host, true, "").Health(contextBG(t))
	if h.OK || h.Reason != ReasonTLS || time.Since(t0) > HealthTimeout+500*time.Millisecond {
		t.Fatalf("CA olmadan TLS hatası ve hızlı olmalı: %+v (%s)", h, time.Since(t0))
	}

	// Name/IP not in the certificate: the certificate was not issued for this IP (ClickHouse does not check this; Go does).
	_, port, _ := net.SplitHostPort(host)
	ca2 := newTestCA(t, "198.51.100.9")
	host2 := tlsServer(t, ca2, healthHandler())
	h = openFor(t, host2, true, ca2.caPEM).Health(contextBG(t))
	if h.OK || h.Reason != ReasonTLS {
		t.Fatalf("SAN'da olmayan IP reddedilmeli: %+v", h)
	}
	_ = port
}

func TestStoreHealthFailureReasonsAreFast(t *testing.T) {
	// Closed port.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := l.Addr().String()
	l.Close()
	t0 := time.Now()
	h := openFor(t, closed, false, "").Health(contextBG(t))
	if h.OK || h.Reason != ReasonRefused || time.Since(t0) > time.Second {
		t.Fatalf("kapalı port: %+v %s", h, time.Since(t0))
	}
	// Unresolvable name.
	t0 = time.Now()
	h = openFor(t, "qs-no-such-host.invalid:9000", false, "").Health(contextBG(t))
	if h.OK || h.Reason != ReasonDNS || time.Since(t0) > 2500*time.Millisecond {
		t.Fatalf("çözülmeyen ad: %+v %s", h, time.Since(t0))
	}
	// A listener that accepts but never responds (like dropped packets): times out within 2 s.
	bl, _ := net.Listen("tcp", "127.0.0.1:0")
	defer bl.Close()
	go func() {
		for {
			c, err := bl.Accept()
			if err != nil {
				return
			}
			_ = c // no response, no close
		}
	}()
	t0 = time.Now()
	h = openFor(t, bl.Addr().String(), false, "").Health(contextBG(t))
	d := time.Since(t0)
	if h.OK || h.Reason != ReasonTimeout || d < 1500*time.Millisecond || d > HealthTimeout+600*time.Millisecond {
		t.Fatalf("yanıtsız dinleyici: %+v %s (2 sn'ye yakın zaman aşımı beklenir)", h, d)
	}
}

// S3-compatible store without a health endpoint: falls back to HEAD bucket; if the store answers with an S3 error (authorization), it is reachable.
func TestStoreHealthFallsBackToSignedHeadBucket(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/minio/health/live" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(403)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code><Message>denied</Message></Error>`))
	}))
	defer s.Close()
	h := openFor(t, strings.TrimPrefix(s.URL, "http://"), false, "").Health(contextBG(t))
	if !h.OK {
		t.Fatalf("S3 hatasıyla yanıt veren depo erişilebilir sayılmalı: %+v", h)
	}
	// 5xx: depo bozuk.
	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer s2.Close()
	if h := openFor(t, strings.TrimPrefix(s2.URL, "http://"), false, "").Health(contextBG(t)); h.OK || h.Reason != ReasonHTTP {
		t.Fatalf("503: %+v", h)
	}
}

// The minio-go client uses the same CA too: access to the locked bucket works with the CA and fails with a certificate error without it.
func TestStoreClientUsesCA(t *testing.T) {
	ca := newTestCA(t, "127.0.0.1")
	host := tlsServer(t, ca, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(200) // HEAD bucket: var
	}))
	with, err := openFor(t, host, true, ca.caPEM).Inspect(contextBG(t))
	_ = with
	if err != nil && (strings.Contains(err.Error(), "x509") || strings.Contains(err.Error(), "certificate")) {
		t.Fatalf("CA ile sertifika hatası olmamalı: %v", err)
	}
	_, err = openFor(t, host, true, "").Inspect(contextBG(t))
	if err == nil {
		t.Fatal("CA olmadan erişim başarısız olmalı (sertifika doğrulanamaz; minio-go yeniden dener, süre dolunca düşer)")
	}
}

func contextBG(t *testing.T) context.Context {
	t.Helper()
	c, cancel := ProbeCtx(context.Background())
	t.Cleanup(cancel)
	return c
}
