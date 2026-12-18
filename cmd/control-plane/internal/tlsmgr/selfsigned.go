// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"
)

// SelfSignedValidity is how long a generated self-signed certificate lives. Browsers (Chrome and Safari in particular)
// refuse server certificates valid for more than ~398 days even when the user trusts them, so it stays under that and
// is renewed automatically (Manager.Maintain).
const SelfSignedValidity = 397 * 24 * time.Hour

// maxSANs bounds the names in one certificate.
const maxSANs = 50

// Key types accepted by CreateCSR.
const (
	KeyECDSAP256 = "ecdsa-p256"
	KeyRSA2048   = "rsa-2048"
	KeyRSA3072   = "rsa-3072"
)

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 127)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, err
	}
	return n.Add(n, big.NewInt(1)), nil // positive, up to 127 bits
}

// withLoopback always adds the names an administrator on the machine itself would use.
func withLoopback(hosts []string) []string {
	return append(append([]string{}, hosts...), "localhost", "127.0.0.1", "::1")
}

func subjectName(dns []string, ips []net.IP) string {
	switch {
	case len(dns) > 0:
		return dns[0]
	case len(ips) > 0:
		return ips[0].String()
	}
	return "QubeSight"
}

// GenerateSelfSigned creates an ECDSA P-256 server certificate for the given names (localhost, 127.0.0.1 and ::1 are
// always included) and returns the certificate and the PKCS#8 key as PEM.
func GenerateSelfSigned(hosts []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	dns, ips := NormalizeHosts(withLoopback(hosts))
	if len(dns)+len(ips) > maxSANs {
		return nil, nil, fmt.Errorf("at most %d names are allowed", maxSANs)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	cn := subjectName(dns, ips)
	if len(cn) > 64 {
		cn = "QubeSight"
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"QubeSight"}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(SelfSignedValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

// CSR is a created certificate signing request and the key that stays on the server.
type CSR struct {
	CommonName string    `json:"common_name"`
	Hosts      []string  `json:"hosts"`
	KeyType    string    `json:"key_type"`
	CreatedAt  time.Time `json:"created_at"`
	PEM        string    `json:"csr_pem"`
}

func generateKey(keyType string) (crypto.Signer, string, error) {
	switch keyType {
	case "", KeyECDSAP256:
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		return k, KeyECDSAP256, err
	case KeyRSA2048:
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		return k, KeyRSA2048, err
	case KeyRSA3072:
		k, err := rsa.GenerateKey(rand.Reader, 3072)
		return k, KeyRSA3072, err
	}
	return nil, "", errors.New("unsupported key type")
}

// NewCSR builds a CSR for the names and returns it with its private key (PKCS#8 PEM). In an HA cluster the control plane uses it to keep
// the pending request in PostgreSQL, so the signed certificate can be applied on whichever node holds the virtual IP.
func NewCSR(commonName string, hosts []string, keyType string, now time.Time) (CSR, []byte, error) {
	return createCSR(commonName, hosts, keyType, now)
}

// createCSR builds a CSR for the names and returns it with its private key (PKCS#8 PEM).
func createCSR(commonName string, hosts []string, keyType string, now time.Time) (CSR, []byte, error) {
	dns, ips := NormalizeHosts(hosts)
	if len(dns)+len(ips) == 0 {
		return CSR{}, nil, errors.New("at least one host name or IP address is required")
	}
	if len(dns)+len(ips) > maxSANs {
		return CSR{}, nil, fmt.Errorf("at most %d names are allowed", maxSANs)
	}
	commonName = strings.TrimSpace(commonName)
	if commonName == "" {
		commonName = subjectName(dns, ips)
	}
	if len(commonName) > 64 {
		return CSR{}, nil, errors.New("the common name is longer than 64 characters")
	}
	key, kt, err := generateKey(keyType)
	if err != nil {
		return CSR{}, nil, err
	}
	tpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: commonName}, DNSNames: dns, IPAddresses: ips}
	der, err := x509.CreateCertificateRequest(rand.Reader, tpl, key)
	if err != nil {
		return CSR{}, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return CSR{}, nil, err
	}
	var names []string
	names = append(names, dns...)
	for _, ip := range ips {
		names = append(names, ip.String())
	}
	return CSR{CommonName: commonName, Hosts: names, KeyType: kt, CreatedAt: now.UTC(), PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))},
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}
