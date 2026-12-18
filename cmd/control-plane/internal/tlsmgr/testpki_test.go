// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"
)

// pki is a tiny certificate authority for the tests: a root, an intermediate and leaf certificates with the knobs the
// validation rules look at.
type pki struct {
	t        *testing.T
	root     *x509.Certificate
	rootKey  crypto.Signer
	inter    *x509.Certificate
	interKey crypto.Signer
	serial   int64
}

func (p *pki) nextSerial() *big.Int {
	p.serial++
	return big.NewInt(p.serial + 1000)
}

func newPKI(t *testing.T, now time.Time) *pki {
	t.Helper()
	p := &pki{t: t}
	var err error
	p.rootKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rootTpl := &x509.Certificate{
		SerialNumber: p.nextSerial(), Subject: pkix.Name{CommonName: "Test Root CA", Organization: []string{"Test"}},
		NotBefore: now.Add(-48 * time.Hour), NotAfter: now.Add(10 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, rootTpl, rootTpl, p.rootKey.Public(), p.rootKey)
	if err != nil {
		t.Fatal(err)
	}
	if p.root, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	p.interKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	interTpl := &x509.Certificate{
		SerialNumber: p.nextSerial(), Subject: pkix.Name{CommonName: "Test Issuing CA", Organization: []string{"Test"}},
		NotBefore: now.Add(-24 * time.Hour), NotAfter: now.Add(5 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err = x509.CreateCertificate(rand.Reader, interTpl, p.root, p.interKey.Public(), p.rootKey)
	if err != nil {
		t.Fatal(err)
	}
	if p.inter, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	return p
}

// leafOpts shape a leaf certificate; zero values give a good server certificate.
type leafOpts struct {
	cn        string
	dns       []string
	ips       []string
	notBefore time.Time
	notAfter  time.Time
	eku       []x509.ExtKeyUsage
	noEKU     bool
	keyUsage  x509.KeyUsage
	isCA      bool
	key       crypto.Signer // default ECDSA P-256
	sigAlg    x509.SignatureAlgorithm
	noSAN     bool
}

type leaf struct {
	cert *x509.Certificate
	key  crypto.Signer
	der  []byte
}

func (p *pki) issue(now time.Time, o leafOpts) leaf {
	p.t.Helper()
	key := o.key
	if key == nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			p.t.Fatal(err)
		}
		key = k
	}
	if o.cn == "" {
		o.cn = "qubesight.test"
	}
	if o.dns == nil && !o.noSAN {
		o.dns = []string{"qubesight.test", "localhost"}
	}
	if o.ips == nil && !o.noSAN {
		o.ips = []string{"127.0.0.1"}
	}
	if o.notBefore.IsZero() {
		o.notBefore = now.Add(-time.Hour)
	}
	if o.notAfter.IsZero() {
		o.notAfter = now.Add(365 * 24 * time.Hour)
	}
	if o.eku == nil && !o.noEKU {
		o.eku = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	if o.keyUsage == 0 {
		o.keyUsage = x509.KeyUsageDigitalSignature
	}
	tpl := &x509.Certificate{
		SerialNumber: p.nextSerial(), Subject: pkix.Name{CommonName: o.cn, Organization: []string{"Customer"}},
		NotBefore: o.notBefore, NotAfter: o.notAfter, KeyUsage: o.keyUsage, ExtKeyUsage: o.eku,
		BasicConstraintsValid: true, IsCA: o.isCA, SignatureAlgorithm: o.sigAlg,
	}
	if !o.noSAN {
		tpl.DNSNames = o.dns
		for _, s := range o.ips {
			tpl.IPAddresses = append(tpl.IPAddresses, net.ParseIP(s))
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, p.inter, key.Public(), p.interKey)
	if err != nil {
		p.t.Fatalf("issue: %v", err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		p.t.Fatal(err)
	}
	return leaf{cert: c, key: key, der: der}
}

func certPEM(ders ...[]byte) []byte {
	var out []byte
	for _, d := range ders {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: d})...)
	}
	return out
}

func keyPKCS8(t *testing.T, k crypto.Signer) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func rsaKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func edKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// codes lists the finding codes of a report at a level ("" = all).
func codes(r Report, level string) []string {
	var out []string
	for _, f := range r.Findings {
		if level == "" || f.Level == level {
			out = append(out, f.Code)
		}
	}
	return out
}

func has(r Report, code string) bool {
	for _, f := range r.Findings {
		if f.Code == code {
			return true
		}
	}
	return false
}
