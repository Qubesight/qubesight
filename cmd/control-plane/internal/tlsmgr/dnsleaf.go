// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ---- DNS-only companion of a product-CA certificate (SNI) ----
//
// The product root is name constrained for DNS names AND IP ranges (productca.go). Some TLS stacks cannot evaluate an IP
// name constraint against a leaf that carries IP addresses: Bun 1.3 (BoringSSL), which the Claude Code CLI and other
// JavaScript tools run on, rejects the whole chain with UNSUPPORTED_CONSTRAINT_TYPE, even when it connected by a DNS name
// and the constraints are satisfied. A leaf without IP addresses under the same root passes there.
//
// So the GUI certificate issued by the root gets a companion: the same key, the same validity, the same DNS names, no IP
// addresses, issued by the same root. The gateway serves it when the client sends a DNS server name (SNI); a client that
// connects by IP address sends no SNI and keeps getting the full certificate. The root's constraints stay as they are.
// Certificates the product root did not issue (an administrator's own certificate, the self-signed ones) get no companion.

// NeedsDNSCompanion reports whether the leaf of chainPEM was issued by the product root caCertPEM and needs a DNS-only
// companion: the root has IP name constraints and the leaf has both DNS names and IP addresses.
func NeedsDNSCompanion(caCertPEM, chainPEM []byte) bool {
	ca, leaf, err := companionInputs(caCertPEM, chainPEM)
	return err == nil && ca != nil && leaf != nil
}

// companionInputs returns the root and the leaf when a companion is needed (nil, nil, nil when it is not).
func companionInputs(caCertPEM, chainPEM []byte) (*x509.Certificate, *x509.Certificate, error) {
	cas, f := ParseCertificates(caCertPEM)
	if f != nil || len(cas) == 0 {
		return nil, nil, errors.New("product CA: certificate unreadable")
	}
	ca := cas[0]
	certs, f := ParseCertificates(chainPEM)
	if f != nil || len(certs) == 0 {
		return nil, nil, errors.New("leaf certificate unreadable")
	}
	leaf := certs[0]
	if len(ca.PermittedIPRanges) == 0 && len(ca.ExcludedIPRanges) == 0 {
		return nil, nil, nil
	}
	if len(leaf.IPAddresses) == 0 || len(leaf.DNSNames) == 0 || leaf.CheckSignatureFrom(ca) != nil {
		return nil, nil, nil
	}
	return ca, leaf, nil
}

// IssueDNSCompanion issues the DNS-only companion of the leaf in chainPEM (leaf + root PEM). It needs only the leaf's public
// key, not its private key: the gateway pairs the companion with the key it already holds. It returns nil, nil when the
// leaf needs no companion (see NeedsDNSCompanion).
func IssueDNSCompanion(caCertPEM, caKeyPEM, chainPEM []byte) ([]byte, error) {
	ca, leaf, err := companionInputs(caCertPEM, chainPEM)
	if err != nil || ca == nil {
		return nil, err
	}
	pca, caKey, err := parseCA(caCertPEM, caKeyPEM)
	if err != nil {
		return nil, err
	}
	if !pca.Equal(ca) || !publicKeyEqual(pca.PublicKey, caKey.Public()) {
		return nil, errors.New("product CA: certificate and key do not belong together")
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	cn := leaf.DNSNames[0]
	if len(cn) > 64 {
		cn = "QubeSight"
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"QubeSight"}},
		NotBefore:             leaf.NotBefore,
		NotAfter:              leaf.NotAfter,
		KeyUsage:              leaf.KeyUsage,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              slices.Clone(leaf.DNSNames),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, pca, leaf.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pca.Raw})...), nil
}

// CompanionMatches reports whether companionPEM is a DNS-only companion of the leaf in chainPEM (same public key). An empty
// companion never matches.
func CompanionMatches(chainPEM, companionPEM []byte) bool {
	a, f1 := ParseCertificates(chainPEM)
	b, f2 := ParseCertificates(companionPEM)
	return f1 == nil && f2 == nil && len(a) > 0 && len(b) > 0 && publicKeyEqual(a[0].PublicKey, b[0].PublicKey) && len(b[0].IPAddresses) == 0
}

// checkCompanion validates a companion chain against the active certificate: same public key, DNS names only and all of
// them names of the active certificate, verifies against the active certificate's issuer, valid now.
func checkCompanion(main *tls.Certificate, mainPEM, companionPEM []byte, now time.Time) (*tls.Certificate, error) {
	if main == nil || len(main.Certificate) == 0 {
		return nil, errors.New("no certificate is active")
	}
	mainLeaf := main.Leaf
	if mainLeaf == nil {
		var err error
		if mainLeaf, err = x509.ParseCertificate(main.Certificate[0]); err != nil {
			return nil, err
		}
	}
	certs, f := ParseCertificates(companionPEM)
	if f != nil || len(certs) == 0 {
		return nil, errors.New("the companion certificate is unreadable")
	}
	leaf := certs[0]
	if !publicKeyEqual(leaf.PublicKey, mainLeaf.PublicKey) {
		return nil, errors.New("the companion certificate has another key than the active certificate")
	}
	if len(leaf.IPAddresses) > 0 || len(leaf.URIs) > 0 || len(leaf.EmailAddresses) > 0 || len(leaf.DNSNames) == 0 {
		return nil, errors.New("the companion certificate must carry DNS names only")
	}
	for _, d := range leaf.DNSNames {
		if !slices.ContainsFunc(mainLeaf.DNSNames, func(m string) bool { return strings.EqualFold(m, d) }) {
			return nil, fmt.Errorf("the companion certificate names %s, which the active certificate does not", d)
		}
	}
	// Trust anchors: the certificates the active chain carries besides its leaf (the product root).
	mainCerts, f := ParseCertificates(mainPEM)
	if f != nil || len(mainCerts) < 2 {
		return nil, errors.New("the active certificate carries no issuer to check the companion against")
	}
	roots := x509.NewCertPool()
	for _, c := range mainCerts[1:] {
		roots.AddCert(c)
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return nil, fmt.Errorf("the companion certificate does not verify under the active certificate's issuer: %w", err)
	}
	pair := &tls.Certificate{PrivateKey: main.PrivateKey, Leaf: leaf}
	for _, c := range certs {
		pair.Certificate = append(pair.Certificate, c.Raw)
	}
	return pair, nil
}
