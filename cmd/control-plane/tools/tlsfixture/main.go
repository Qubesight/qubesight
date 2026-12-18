// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command tlsfixture imitates a "customer CA" for GUI certificate tests: it produces a root CA -> intermediate CA -> server certificate chain or signs a CSR.
// The browser smoke test (ui/scripts/tls-ui-smoke.cjs) uses it to try the customer's real flows: chain + key upload and
// "generate CSR -> CA signs it -> upload the certificate without a key".
//
//	go run ./tools/tlsfixture chain -dir DIR -hosts qs.example,10.0.0.5        # DIR/{root.pem,chain.pem,leaf.key}
//	go run ./tools/tlsfixture sign  -dir DIR -csr request.pem [-out chain.pem]  # signs with DIR/ca.*; chain = server + intermediate certificate
//
// DIR belongs to this tool alone (the CA keys stay there). The output (stdout) is a JSON summary of the files written. Not used in production: the keys are plain files,
// the CAs are disposable.
package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "tlsfixture: "+format+"\n", args...)
	os.Exit(1)
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 100))
	if err != nil {
		fatal("%v", err)
	}
	return n.Add(n, big.NewInt(1))
}

type ca struct {
	root, inter       *x509.Certificate
	rootKey, interKey *ecdsa.PrivateKey
}

func pemCert(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func pemKey(k crypto.PrivateKey) []byte {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		fatal("%v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func readPEM(path, blockType string) *pem.Block {
	data, err := os.ReadFile(path)
	if err != nil {
		fatal("%v", err)
	}
	b, _ := pem.Decode(data)
	if b == nil || b.Type != blockType {
		fatal("%s: expected a %s block", path, blockType)
	}
	return b
}

func write(path string, data []byte, mode os.FileMode) {
	if err := os.WriteFile(path, data, mode); err != nil {
		fatal("%v", err)
	}
}

// loadOrCreateCA keeps one root and one intermediate CA in dir (ca.*.pem / ca.*.key).
func loadOrCreateCA(dir string) *ca {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fatal("%v", err)
	}
	rootCrt, rootKey, interCrt, interKey := filepath.Join(dir, "ca.root.pem"), filepath.Join(dir, "ca.root.key"), filepath.Join(dir, "ca.inter.pem"), filepath.Join(dir, "ca.inter.key")
	if _, err := os.Stat(rootCrt); err == nil {
		c := &ca{}
		var err error
		if c.root, err = x509.ParseCertificate(readPEM(rootCrt, "CERTIFICATE").Bytes); err != nil {
			fatal("%v", err)
		}
		if c.inter, err = x509.ParseCertificate(readPEM(interCrt, "CERTIFICATE").Bytes); err != nil {
			fatal("%v", err)
		}
		rk, err := x509.ParsePKCS8PrivateKey(readPEM(rootKey, "PRIVATE KEY").Bytes)
		if err != nil {
			fatal("%v", err)
		}
		ik, err := x509.ParsePKCS8PrivateKey(readPEM(interKey, "PRIVATE KEY").Bytes)
		if err != nil {
			fatal("%v", err)
		}
		c.rootKey, c.interKey = rk.(*ecdsa.PrivateKey), ik.(*ecdsa.PrivateKey)
		return c
	}
	now := time.Now()
	c := &ca{}
	var err error
	if c.rootKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		fatal("%v", err)
	}
	rootTpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "Customer Test Root CA", Organization: []string{"Customer Corp"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(5 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, rootTpl, rootTpl, &c.rootKey.PublicKey, c.rootKey)
	if err != nil {
		fatal("%v", err)
	}
	c.root, _ = x509.ParseCertificate(der)
	if c.interKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		fatal("%v", err)
	}
	interTpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "Customer Test Issuing CA", Organization: []string{"Customer Corp"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(3 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	if der, err = x509.CreateCertificate(rand.Reader, interTpl, c.root, &c.interKey.PublicKey, c.rootKey); err != nil {
		fatal("%v", err)
	}
	c.inter, _ = x509.ParseCertificate(der)
	write(rootCrt, pemCert(c.root.Raw), 0o644)
	write(rootKey, pemKey(c.rootKey), 0o600)
	write(interCrt, pemCert(c.inter.Raw), 0o644)
	write(interKey, pemKey(c.interKey), 0o600)
	return c
}

// issue signs a server certificate for pub with the intermediate CA.
func (c *ca) issue(pub crypto.PublicKey, cn string, dns []string, ips []net.IP) []byte {
	now := time.Now()
	tpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: cn, Organization: []string{"Customer Corp"}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: dns, IPAddresses: ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, c.inter, pub, c.interKey)
	if err != nil {
		fatal("%v", err)
	}
	return der
}

func splitHosts(list string) (dns []string, ips []net.IP) {
	for _, h := range strings.Split(list, ",") {
		h = strings.Trim(strings.TrimSpace(h), "[]")
		if h == "" {
			continue
		}
		if ip := net.ParseIP(h); ip != nil {
			ips = append(ips, ip)
		} else {
			dns = append(dns, strings.ToLower(h))
		}
	}
	return
}

func main() {
	if len(os.Args) < 2 {
		fatal("usage: tlsfixture chain|sign [flags]")
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	dir := fs.String("dir", "", "directory that holds the CA and the output (required)")
	hosts := fs.String("hosts", "", "chain: comma separated names and IP addresses (the first is the common name)")
	csrPath := fs.String("csr", "", "sign: the certificate request (PEM)")
	out := fs.String("out", "", "sign: where to write the chain (default DIR/signed-chain.pem)")
	_ = fs.Parse(os.Args[2:])
	if *dir == "" {
		fatal("-dir is required")
	}
	c := loadOrCreateCA(*dir)
	summary := map[string]string{"root": filepath.Join(*dir, "ca.root.pem")}
	switch cmd {
	case "chain":
		dns, ips := splitHosts(*hosts)
		if len(dns)+len(ips) == 0 {
			fatal("-hosts is required")
		}
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			fatal("%v", err)
		}
		cn := "qubesight"
		if len(dns) > 0 {
			cn = dns[0]
		} else {
			cn = ips[0].String()
		}
		leaf := c.issue(&key.PublicKey, cn, dns, ips)
		chain := append(pemCert(leaf), pemCert(c.inter.Raw)...)
		write(filepath.Join(*dir, "chain.pem"), chain, 0o644)
		write(filepath.Join(*dir, "leaf.key"), pemKey(key), 0o600)
		summary["chain"], summary["key"] = filepath.Join(*dir, "chain.pem"), filepath.Join(*dir, "leaf.key")
	case "sign":
		if *csrPath == "" {
			fatal("-csr is required")
		}
		req, err := x509.ParseCertificateRequest(readPEM(*csrPath, "CERTIFICATE REQUEST").Bytes)
		if err != nil {
			fatal("%v", err)
		}
		if err := req.CheckSignature(); err != nil {
			fatal("the request's signature is invalid: %v", err)
		}
		leaf := c.issue(req.PublicKey, req.Subject.CommonName, req.DNSNames, req.IPAddresses)
		dest := *out
		if dest == "" {
			dest = filepath.Join(*dir, "signed-chain.pem")
		}
		write(dest, append(pemCert(leaf), pemCert(c.inter.Raw)...), 0o644)
		summary["chain"] = dest
	default:
		fatal("unknown command %q", cmd)
	}
	enc, _ := json.Marshal(summary)
	fmt.Println(string(enc))
}
