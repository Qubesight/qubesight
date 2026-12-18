// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updateauth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"strconv"
	"testing"
	"time"
)

// ---- AWS: embedded region certificates and per-region verification (2.0.101) ----

func TestDefaultAWSRegionCerts(t *testing.T) {
	certs := DefaultAWSRegionCerts()
	if len(certs) < 30 {
		t.Fatalf("gömülü AWS bölge sertifikası az: %d", len(certs))
	}
	for _, r := range []string{"us-east-1", "us-east-2", "us-west-2", "eu-central-1", "eu-west-1"} { // regions of the listing
		c, ok := certs[r]
		if !ok {
			t.Fatalf("%s sertifikası yok", r)
		}
		if _, isRSA := c.PublicKey.(*rsa.PublicKey); !isRSA {
			t.Fatalf("%s RSA değil", r)
		}
		if time.Now().After(c.NotAfter) {
			t.Fatalf("%s sertifikasının süresi dolmuş: %s", r, c.NotAfter)
		}
	}
	for r := range certs {
		if len(r) > 3 && (r[:3] == "cn-" || r[:7] == "us-gov-") {
			t.Fatalf("aws ana bölümü dışı bölge gömülmüş: %s", r)
		}
	}
}

func selfSigned(t *testing.T, cn string) (*x509.Certificate, *rsa.PrivateKey) {
	t.Helper()
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, k
}

func awsSign(t *testing.T, k *rsa.PrivateKey, doc string) string {
	h := sha256.Sum256([]byte(doc))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func errCode(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestAWSRegionCertSelection(t *testing.T) {
	east, eastKey := selfSigned(t, "aws-us-east-1")
	_, otherKey := selfSigned(t, "attacker")
	cfg := &Config{AWSRegionCerts: map[string]*x509.Certificate{"us-east-1": east}, AWSProductCodes: []string{"briebnn91oikda1uo4l2s88f7"}}
	doc := `{"accountId":"111","instanceId":"i-1","region":"us-east-1","marketplaceProductCodes":["briebnn91oikda1uo4l2s88f7"]}`
	if sub, err := cfg.checkAWS(doc, awsSign(t, eastKey, doc)); err != nil || sub.Instance != "i-1" {
		t.Fatalf("geçerli Marketplace belgesi kabul edilmeli: %v", err)
	}
	if _, err := cfg.checkAWS(doc, awsSign(t, otherKey, doc)); errCode(err) != "aws_invalid" {
		t.Fatalf("başka anahtarla imzalı belge reddedilmeli: %v", err)
	}
	// Document with a tampered region: no eu-west-1 certificate, no extra certificate -> rejected (even if signed with the us-east-1 certificate).
	moved := `{"accountId":"111","instanceId":"i-1","region":"eu-west-1","marketplaceProductCodes":["briebnn91oikda1uo4l2s88f7"]}`
	if _, err := cfg.checkAWS(moved, awsSign(t, eastKey, moved)); errCode(err) != "aws_invalid" {
		t.Fatalf("sertifikası olmayan bölge reddedilmeli: %v", err)
	}
	plain := `{"accountId":"111","instanceId":"i-2","region":"us-east-1","marketplaceProductCodes":null}`
	if _, err := cfg.checkAWS(plain, awsSign(t, eastKey, plain)); errCode(err) != "not_marketplace" {
		t.Fatalf("ürün kodu olmayan örnek not_marketplace almalı: %v", err)
	}
	tampered := `{"accountId":"111","instanceId":"i-9","region":"us-east-1","marketplaceProductCodes":["briebnn91oikda1uo4l2s88f7"]}`
	if _, err := cfg.checkAWS(tampered, awsSign(t, eastKey, doc)); errCode(err) != "aws_invalid" {
		t.Fatalf("değiştirilmiş belge reddedilmeli: %v", err)
	}
	if _, err := (&Config{AWSRegionCerts: cfg.AWSRegionCerts}).checkAWS(doc, awsSign(t, eastKey, doc)); errCode(err) != "proof_unsupported" {
		t.Fatalf("ürün kodu tanımsızken proof_unsupported: %v", err)
	}
}

// ---- Azure attested document (PKCS#7) ----

// DER helpers (for producing test PKCS#7).
func derTLV(tag byte, parts ...[]byte) []byte {
	var body []byte
	for _, p := range parts {
		body = append(body, p...)
	}
	out := []byte{tag}
	n := len(body)
	switch {
	case n < 128:
		out = append(out, byte(n))
	case n < 256:
		out = append(out, 0x81, byte(n))
	case n < 65536:
		out = append(out, 0x82, byte(n>>8), byte(n))
	default:
		out = append(out, 0x83, byte(n>>16), byte(n>>8), byte(n))
	}
	return append(out, body...)
}

func mustDER(t *testing.T, v any) []byte {
	b, err := asn1.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type azChain struct {
	root, inter, leaf *x509.Certificate
	leafKey           *rsa.PrivateKey
}

func newAzChain(t *testing.T, leafDNS string) azChain {
	t.Helper()
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	ik, _ := rsa.GenerateKey(rand.Reader, 2048)
	lk, _ := rsa.GenerateKey(rand.Reader, 2048)
	nb, na := time.Now().Add(-time.Hour), time.Now().Add(48*time.Hour)
	rt := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Root"}, NotBefore: nb, NotAfter: na, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	rd, _ := x509.CreateCertificate(rand.Reader, rt, rt, &rk.PublicKey, rk)
	root, _ := x509.ParseCertificate(rd)
	it := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Test Inter"}, NotBefore: nb, NotAfter: na, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	id, _ := x509.CreateCertificate(rand.Reader, it, root, &ik.PublicKey, rk)
	inter, _ := x509.ParseCertificate(id)
	lt := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: leafDNS}, DNSNames: []string{leafDNS}, NotBefore: nb, NotAfter: na,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IssuingCertificateURL: []string{"http://www.microsoft.com/pkiops/certs/test.crt"}}
	ld, _ := x509.CreateCertificate(rand.Reader, lt, inter, &lk.PublicKey, ik)
	leaf, _ := x509.ParseCertificate(ld)
	return azChain{root: root, inter: inter, leaf: leaf, leafKey: lk}
}

// buildP7: PKCS#7 SignedData with content + (optional) signed attributes; if sigOver is not nil the signature is computed over those bytes (tampering test).
func buildP7(t *testing.T, ch azChain, content []byte, withAttrs bool, badDigest bool) []byte {
	t.Helper()
	sha := pkix.AlgorithmIdentifier{Algorithm: oidSHA256, Parameters: asn1.NullRawValue}
	rsaAlg := pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 1, 1}, Parameters: asn1.NullRawValue}
	toSign := content
	var signedAttrs []byte
	if withAttrs {
		d := sha256.Sum256(content)
		if badDigest {
			d[0] ^= 0xff
		}
		ctAttr := derTLV(0x30, mustDER(t, oidContentType), derTLV(0x31, mustDER(t, oidData)))
		mdAttr := derTLV(0x30, mustDER(t, oidMessageDigest), derTLV(0x31, mustDER(t, d[:])))
		set := derTLV(0x31, ctAttr, mdAttr)
		toSign = set
		signedAttrs = append([]byte{0xa0}, set[1:]...)
	}
	h := sha256.Sum256(toSign)
	sig, err := rsa.SignPKCS1v15(rand.Reader, ch.leafKey, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	sid := derTLV(0x30, ch.leaf.RawIssuer, mustDER(t, ch.leaf.SerialNumber))
	si := derTLV(0x30, mustDER(t, 1), sid, mustDER(t, sha), signedAttrs, mustDER(t, rsaAlg), mustDER(t, sig))
	encap := derTLV(0x30, mustDER(t, oidData), derTLV(0xa0, mustDER(t, content)))
	sd := derTLV(0x30, mustDER(t, 1), derTLV(0x31, mustDER(t, sha)), encap, derTLV(0xa0, ch.leaf.Raw), derTLV(0x31, si))
	return derTLV(0x30, mustDER(t, oidSignedData), derTLV(0xa0, sd))
}

func azContent(t *testing.T, nonce time.Time, publisher, product string, expires time.Time) []byte {
	b, _ := json.Marshal(map[string]any{"nonce": strconv.FormatInt(nonce.Unix(), 10), "subscriptionId": "sub-1", "vmId": "vm-1",
		"plan":      map[string]string{"name": "enterprise-25", "product": product, "publisher": publisher},
		"timeStamp": map[string]string{"createdOn": nonce.UTC().Format("01/02/06 15:04:05 -0700"), "expiresOn": expires.UTC().Format("01/02/06 15:04:05 -0700")}})
	return b
}

func azCfg(ch azChain, now time.Time, withInter bool) *Config {
	roots := x509.NewCertPool()
	roots.AddCert(ch.root)
	c := &Config{AzureRoots: roots, AzurePlans: ParseAzurePlanRules("fklabs/qubesight"), Now: func() time.Time { return now }}
	if withInter {
		c.AzureIntermediates = []*x509.Certificate{ch.inter}
	}
	return c
}

func TestAzureAttested(t *testing.T) {
	now := time.Now()
	ch := newAzChain(t, "metadata.azure.com")
	b64 := func(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
	good := azContent(t, now.Add(-time.Minute), "fklabs", "qubesight", now.Add(6*time.Hour))
	cfg := azCfg(ch, now, true)

	if sub, err := cfg.checkAzure(b64(buildP7(t, ch, good, false, false))); err != nil || sub.Kind != "azure" || sub.Instance != "vm-1" {
		t.Fatalf("geçerli belge (özniteliksiz) kabul edilmeli: %v", err)
	}
	if _, err := cfg.checkAzure(b64(buildP7(t, ch, good, true, false))); err != nil {
		t.Fatalf("geçerli belge (imzalı öznitelikli) kabul edilmeli: %v", err)
	}
	if _, err := cfg.checkAzure(b64(buildP7(t, ch, good, true, true))); errCode(err) != "azure_invalid" {
		t.Fatalf("yanlış messageDigest reddedilmeli: %v", err)
	}
	// Content tampered (the signature is over the old content): the signature does not verify.
	p7 := buildP7(t, ch, good, false, false)
	bad := azContent(t, now.Add(-time.Minute), "fklabs", "qubesightX", now.Add(6*time.Hour))
	if len(bad) == len(good) {
		t.Fatal("test: aynı uzunluk beklenmez")
	}
	idx := -1
	for i := 0; i+len(good) <= len(p7); i++ {
		if string(p7[i:i+len(good)]) == string(good) {
			idx = i
		}
	}
	tam := append([]byte{}, p7...)
	tam[idx+5] ^= 0x01 // one byte of the content
	if _, err := cfg.checkAzure(b64(tam)); errCode(err) != "azure_invalid" {
		t.Fatalf("değiştirilmiş içerik reddedilmeli: %v", err)
	}
	if _, err := cfg.checkAzure(b64(buildP7(t, ch, azContent(t, now.Add(-time.Minute), "someone", "qubesight", now.Add(time.Hour)), false, false))); errCode(err) != "not_marketplace" {
		t.Fatalf("başka yayıncının planı not_marketplace almalı: %v", err)
	}
	if _, err := cfg.checkAzure(b64(buildP7(t, ch, azContent(t, now.Add(-time.Minute), "", "", now.Add(time.Hour)), false, false))); errCode(err) != "not_marketplace" {
		t.Fatalf("plansız VM not_marketplace almalı: %v", err)
	}
	if _, err := cfg.checkAzure(b64(buildP7(t, ch, azContent(t, now.Add(-40*time.Minute), "fklabs", "qubesight", now.Add(time.Hour)), false, false))); errCode(err) != "azure_stale" {
		t.Fatalf("eski nonce azure_stale almalı: %v", err)
	}
	if _, err := cfg.checkAzure(b64(buildP7(t, ch, azContent(t, now.Add(-time.Minute), "fklabs", "qubesight", now.Add(-time.Second)), false, false))); errCode(err) != "azure_stale" {
		t.Fatalf("süresi dolmuş belge azure_stale almalı: %v", err)
	}
	// Untrusted root.
	other := newAzChain(t, "metadata.azure.com")
	if _, err := azCfg(other, now, true).checkAzure(b64(buildP7(t, ch, good, false, false))); errCode(err) != "azure_invalid" {
		t.Fatalf("güvenilmeyen kök reddedilmeli: %v", err)
	}
	// The name is not metadata.azure.com.
	evil := newAzChain(t, "evil.example.com")
	if _, err := azCfg(evil, now, true).checkAzure(b64(buildP7(t, evil, good, false, false))); errCode(err) != "azure_invalid" {
		t.Fatalf("metadata.azure.com olmayan imzalayan reddedilmeli: %v", err)
	}
	// The intermediate certificate is not embedded: it is fetched from AIA; rejected if it cannot be fetched.
	noInter := azCfg(ch, now, false)
	if _, err := noInter.checkAzure(b64(buildP7(t, ch, good, false, false))); errCode(err) != "azure_invalid" {
		t.Fatalf("ara sertifikasız (AIA yok) reddedilmeli: %v", err)
	}
	fetched := 0
	noInter.AzureFetch = func(u string) (*x509.Certificate, error) { fetched++; return ch.inter, nil }
	if _, err := noInter.checkAzure(b64(buildP7(t, ch, good, false, false))); err != nil || fetched != 1 {
		t.Fatalf("AIA ara sertifikasıyla kabul edilmeli: %v (fetch %d)", err, fetched)
	}
	// Even if AIA returns an attacker's intermediate certificate, it does not chain to the root.
	noInter.AzureFetch = func(string) (*x509.Certificate, error) { return other.inter, nil }
	if _, err := noInter.checkAzure(b64(buildP7(t, ch, good, false, false))); errCode(err) != "azure_invalid" {
		t.Fatalf("köke bağlanmayan AIA sertifikası reddedilmeli: %v", err)
	}
	if _, err := (&Config{}).checkAzure(b64(buildP7(t, ch, good, false, false))); errCode(err) != "proof_unsupported" {
		t.Fatalf("Azure planı tanımsızken proof_unsupported: %v", err)
	}
	// Authorize redirect.
	if _, _, err := cfg.Authorize(Request{Channel: "stable", Path: "patches/x", Proof: Proof{Type: "azure-attested", Signature: "@@"}}); errCode(err) != "azure_invalid" {
		t.Fatalf("Authorize azure-attested'i Azure doğrulamasına yönlendirmeli: %v", err)
	}
}

func TestDefaultAzureTrust(t *testing.T) {
	if len(DefaultAzureIntermediates()) < 4 {
		t.Fatal("gömülü Azure ara sertifikaları eksik")
	}
	if len(pemCerts(azureRootsPEM)) != 2 {
		t.Fatal("gömülü Azure kökleri 2 olmalı (DigiCert Global Root G2 + Microsoft TLS RSA Root G2)")
	}
	if _, err := DefaultAIAFetch("http://evil.example.com/x.crt"); err == nil {
		t.Fatal("izinli olmayan AIA adresi reddedilmeli")
	}
}

// Real Azure document (manual): QS_AZURE_ATTESTED_JSON=<IMDS response file> go test -run TestRealAzureAttested ./internal/updateauth
// For a test VM without a plan the expected result is not_marketplace (meaning the signature and the embedded chain were verified). The file does not go into the repo.
func TestRealAzureAttested(t *testing.T) {
	path := os.Getenv("QS_AZURE_ATTESTED_JSON")
	if path == "" {
		t.Skip("QS_AZURE_ATTESTED_JSON yok")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r struct{ Signature string }
	_ = json.Unmarshal(raw, &r)
	der, _ := base64.StdEncoding.DecodeString(r.Signature)
	p7, err := verifyPKCS7(der)
	if err != nil {
		t.Fatalf("gerçek PKCS#7 doğrulanamadı: %v", err)
	}
	var doc azureAttested
	_ = json.Unmarshal(p7.Content, &doc)
	n, _ := strconv.ParseInt(doc.Nonce, 10, 64)
	cfg := &Config{AzureRoots: DefaultAzureRoots(), AzureIntermediates: DefaultAzureIntermediates(), AzurePlans: ParseAzurePlanRules("fklabs/qubesight"),
		Now: func() time.Time { return time.Unix(n, 0).Add(time.Minute) }}
	if os.Getenv("QS_AZURE_AIA_ONLY") == "1" { // no embedded intermediate certificate: must be fetched from AIA (live network)
		cfg.AzureIntermediates, cfg.AzureFetch = nil, DefaultAIAFetch
	}
	_, err = cfg.checkAzure(r.Signature)
	want := os.Getenv("QS_AZURE_ATTESTED_WANT")
	if want == "" {
		want = "not_marketplace"
	}
	if errCode(err) != want && !(want == "ok" && err == nil) {
		t.Fatalf("gerçek belge: beklenen %s, gelen %v", want, err)
	}
	t.Logf("gerçek Azure belgesi: imza + gömülü zincir doğrulandı, sonuç %v", err)
}
