// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

import (
	"bytes"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/releasekeys"
)

var now0 = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

type fixture struct {
	cfg     *Config
	licPriv ed25519.PrivateKey
	awsKey  *rsa.PrivateKey
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	ks := license.NewTrustedKeyStore()
	_ = ks.AddPublicKey(releasekeys.ID(pub), pub)
	cf, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	awsKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "aws-test"}, NotBefore: now0.Add(-time.Hour), NotAfter: now0.Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &awsKey.PublicKey, awsKey)
	cert, _ := x509.ParseCertificate(der)
	return &fixture{licPriv: priv, awsKey: awsKey, cfg: &Config{LicenseKeys: ks, KeyPairID: "K2TEST", SigningKey: cf, Resource: "https://updates.example/patches/*",
		TTL: time.Hour, Now: func() time.Time { return now0 }, AWSCerts: []*x509.Certificate{cert}, AWSProductCodes: []string{"prodcode123"}}}
}

func (f *fixture) lic(t *testing.T, edition string, expires time.Time, priv ed25519.PrivateKey) string {
	t.Helper()
	if priv == nil {
		priv = f.licPriv
	}
	tok, err := license.SignTokenKID(priv, releasekeys.ID(priv.Public().(ed25519.PublicKey)), license.LicenseClaims{LicenseID: "QS-1", CustomerID: "acme", Edition: edition,
		IssuedAt: now0.Add(-48 * time.Hour).Unix(), ExpiresAt: expires.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (f *fixture) iid(t *testing.T, codes []string) (string, string) {
	doc, _ := json.Marshal(map[string]any{"accountId": "111122223333", "instanceId": "i-0abc", "region": "eu-central-1", "marketplaceProductCodes": codes})
	h := sha256.Sum256(doc)
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.awsKey, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return string(doc), base64.StdEncoding.EncodeToString(sig)
}

func code(err error) string {
	if e, ok := err.(*Error); ok {
		return e.Code
	}
	if err == nil {
		return ""
	}
	return "other"
}

func TestAuthorizeLicenseProof(t *testing.T) {
	f := newFixture(t)
	req := Request{Channel: "stable", Path: "patches/2.1.0/qubesight-2.1.0-amd64.qspatch"}
	req.Proof = Proof{Type: "license", License: f.lic(t, "enterprise", now0.Add(30*24*time.Hour), nil)}
	g, sub, err := f.cfg.Authorize(req)
	if err != nil || g.Query == "" || sub.LicenseID != "QS-1" || !g.ExpiresAt.Equal(now0.Add(time.Hour)) {
		t.Fatalf("enterprise license: %v %+v %+v", err, g, sub)
	}
	for name, c := range map[string]struct {
		proof Proof
		want  string
	}{
		"community": {Proof{Type: "license", License: f.lic(t, "community", now0.Add(24*time.Hour), nil)}, "not_enterprise"},
		"expired":   {Proof{Type: "license", License: f.lic(t, "enterprise", now0.Add(-24*time.Hour), nil)}, "license_expired"},
		"untrusted": {Proof{Type: "license", License: func() string {
			_, p, _ := ed25519.GenerateKey(rand.Reader)
			return f.lic(t, "enterprise", now0.Add(time.Hour), p)
		}()}, "license_invalid"},
		"tampered": {Proof{Type: "license", License: f.lic(t, "enterprise", now0.Add(time.Hour), nil) + "x"}, "license_invalid"},
		"no proof": {Proof{}, "proof_missing"},
		"empty":    {Proof{Type: "license"}, "license_invalid"},
	} {
		r := req
		r.Proof = c.proof
		if _, _, err := f.cfg.Authorize(r); code(err) != c.want {
			t.Errorf("%s: want %s, got %v", name, c.want, err)
		}
	}
	bad := req
	bad.Path = "channels/stable/manifest.json"
	if _, _, err := f.cfg.Authorize(bad); code(err) != "bad_request" {
		t.Errorf("non-patch path: %v", err)
	}
	bad.Path = "patches/../secret"
	if _, _, err := f.cfg.Authorize(bad); code(err) != "bad_request" {
		t.Errorf("dotdot path: %v", err)
	}
}

func TestAuthorizeAWSProof(t *testing.T) {
	f := newFixture(t)
	doc, sig := f.iid(t, []string{"prodcode123"})
	req := Request{Channel: "stable", Path: "patches/2.1.0/x.qspatch", Proof: Proof{Type: "aws-iid", Document: doc, Signature: sig}}
	if _, sub, err := f.cfg.Authorize(req); err != nil || sub.Instance != "i-0abc" {
		t.Fatalf("aws: %v %+v", err, sub)
	}
	other, osig := f.iid(t, []string{"someoneelse"})
	req.Proof = Proof{Type: "aws-iid", Document: other, Signature: osig}
	if _, _, err := f.cfg.Authorize(req); code(err) != "not_marketplace" {
		t.Fatalf("foreign product code: %v", err)
	}
	// If the document is modified after signing.
	req.Proof = Proof{Type: "aws-iid", Document: strings.Replace(doc, "someone", "x", 1) + " ", Signature: sig}
	if _, _, err := f.cfg.Authorize(req); code(err) != "aws_invalid" {
		t.Fatalf("tampered document: %v", err)
	}
	f.cfg.AWSCerts = nil
	req.Proof = Proof{Type: "aws-iid", Document: doc, Signature: sig}
	if _, _, err := f.cfg.Authorize(req); code(err) != "proof_unsupported" {
		t.Fatalf("aws not configured: %v", err)
	}
}

func TestSignedURLRoundTrip(t *testing.T) {
	f := newFixture(t)
	g, err := f.cfg.Sign(now0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.ParseQuery(g.Query)
	pub := &f.cfg.SigningKey.PublicKey
	if err := VerifySignedURL("https://updates.example/patches/2.1.0/a.qspatch", q, pub, "K2TEST", now0); err != nil {
		t.Fatalf("valid: %v", err)
	}
	if err := VerifySignedURL("https://updates.example/channels/x", q, pub, "K2TEST", now0); err == nil {
		t.Error("out of scope accepted")
	}
	if err := VerifySignedURL("https://updates.example/patches/a", q, pub, "K2TEST", now0.Add(2*time.Hour)); err == nil {
		t.Error("expired accepted")
	}
	q2, _ := url.ParseQuery(g.Query)
	pol, _ := cfDecode(q2.Get("Policy"))
	q2.Set("Policy", cfEncode(bytes.Replace(pol, []byte("updates.example/patches/*"), []byte("updates.example/*"), 1)))
	if err := VerifySignedURL("https://updates.example/channels/x", q2, pub, "K2TEST", now0); err == nil {
		t.Error("widened policy accepted")
	}
	if err := VerifySignedURL("https://updates.example/patches/a", q, pub, "OTHER", now0); err == nil {
		t.Error("wrong key pair accepted")
	}
}

func TestLambdaEventAndMockEdge(t *testing.T) {
	f := newFixture(t)
	f.cfg.Now = nil // real clock: the fake edge checks with time.Now
	f.cfg.LicenseKeys = license.NewTrustedKeyStore()
	_ = f.cfg.LicenseKeys.AddPublicKey(releasekeys.ID(f.licPriv.Public().(ed25519.PublicKey)), f.licPriv.Public().(ed25519.PublicKey))
	lic := f.lic(t, "enterprise", time.Now().Add(24*time.Hour), nil)

	// Lambda function URL event.
	body, _ := json.Marshal(Request{Channel: "stable", Path: "patches/1/x.qspatch", Proof: Proof{Type: "license", License: lic}})
	ev, _ := json.Marshal(map[string]any{"rawPath": "/v1/authorize", "body": base64.StdEncoding.EncodeToString(body), "isBase64Encoded": true,
		"requestContext": map[string]any{"http": map[string]any{"method": "POST", "sourceIp": "203.0.113.9"}}})
	var logs []string
	h := Handler(f.cfg, func(format string, a ...any) { logs = append(logs, format) })
	out, err := InvokeEvent(h, ev)
	if err != nil {
		t.Fatal(err)
	}
	var resp functionURLResponse
	_ = json.Unmarshal(out, &resp)
	if resp.StatusCode != 200 || !strings.Contains(resp.Body, "Key-Pair-Id=K2TEST") {
		t.Fatalf("lambda response: %+v", resp)
	}
	if len(logs) != 1 || strings.Contains(strings.Join(logs, ""), lic) {
		t.Fatalf("one decision line, never the proof: %v", logs)
	}

	// Fake CloudFront: packages without a signature get 403, with a signature 200 + Range.
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "patches", "1"), 0o755)
	_ = os.MkdirAll(filepath.Join(root, "channels", "stable"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "patches", "1", "x.qspatch"), []byte("0123456789"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "channels", "stable", "manifest.json"), []byte("{}"), 0o644)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		MockEdge(root, srv.URL, &Config{LicenseKeys: f.cfg.LicenseKeys, KeyPairID: "K2TEST", SigningKey: f.cfg.SigningKey, Resource: srv.URL + "/patches/*", TTL: time.Hour}, &f.cfg.SigningKey.PublicKey, nil).ServeHTTP(w, r)
	}))
	defer srv.Close()
	if r, _ := http.Get(srv.URL + "/channels/stable/manifest.json"); r.StatusCode != 200 {
		t.Fatalf("public manifest: %d", r.StatusCode)
	}
	if r, _ := http.Get(srv.URL + "/patches/1/x.qspatch"); r.StatusCode != 403 {
		t.Fatalf("unsigned patch: %d", r.StatusCode)
	}
	ar, err := http.Post(srv.URL+"/v1/authorize", "application/json", bytes.NewReader(body))
	if err != nil || ar.StatusCode != 200 {
		t.Fatalf("authorize: %v %d", err, ar.StatusCode)
	}
	var g Grant
	_ = json.NewDecoder(ar.Body).Decode(&g)
	req, _ := http.NewRequest("GET", srv.URL+"/patches/1/x.qspatch?"+g.Query, nil)
	req.Header.Set("Range", "bytes=4-")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 206 || string(b) != "456789" {
		t.Fatalf("signed ranged download: %d %q", r.StatusCode, b)
	}
	noLic, _ := json.Marshal(Request{Channel: "stable", Path: "patches/1/x.qspatch"})
	if ar, _ := http.Post(srv.URL+"/v1/authorize", "application/json", bytes.NewReader(noLic)); ar.StatusCode != 403 {
		t.Fatalf("no proof: %d", ar.StatusCode)
	}
}
