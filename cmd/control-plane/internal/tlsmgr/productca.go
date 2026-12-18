// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// Product CA: one root certificate per installation (cluster-wide in HA). The GUI certificate of every node is issued by it, so a browser that trusts
// the root once trusts the installer hand-over, every node, the virtual IP, renewals and a restore from backup (the root lives in PostgreSQL and comes
// back with the configuration backup). An administrator's own certificate (Settings -> GUI certificate) still takes precedence.
//
// The root is name constrained: it can only issue for private and link-local address ranges, the server's own addresses and the DNS domains known
// when it was created. Whoever steals its key still cannot mint a certificate a trusting browser would accept for an arbitrary internet site.

// ProductCAValidity is the lifetime of the installation root.
const ProductCAValidity = 10 * 365 * 24 * time.Hour

// privateRanges are always permitted for IP subject alternative names.
var privateRanges = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"::1/128", "fc00::/7", "fe80::/10"}

// caDomains derives the permitted DNS domains: localhost, every DNS name and its parent domain (oracle.example.lan -> example.lan).
func caDomains(dns []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		d = strings.Trim(strings.ToLower(d), ".")
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	add("localhost")
	for _, d := range dns {
		if strings.HasPrefix(d, "*.") {
			d = d[2:]
		}
		add(d)
		if i := strings.IndexByte(d, '.'); i > 0 && strings.Contains(d[i+1:], ".") {
			add(d[i+1:]) // parent domain with at least two labels (a single-label parent domain can be like "com")
		}
	}
	return out
}

// NewProductCA creates the installation root for the given names (they define the permitted name constraints). label distinguishes
// installations in a browser's certificate list.
func NewProductCA(label string, hosts []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	dns, ips := NormalizeHosts(withLoopback(hosts))
	var ranges []*net.IPNet
	for _, c := range privateRanges {
		_, n, _ := net.ParseCIDR(c)
		ranges = append(ranges, n)
	}
	for _, ip := range ips {
		if !ipPermitted(ranges, ip) {
			bits := 128
			if ip.To4() != nil {
				ip, bits = ip.To4(), 32
			}
			ranges = append(ranges, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 40 {
		label = "QubeSight"
	}
	tpl := &x509.Certificate{
		SerialNumber:                serial,
		Subject:                     pkix.Name{CommonName: "QubeSight Root CA " + label, Organization: []string{"QubeSight"}},
		NotBefore:                   now.Add(-5 * time.Minute),
		NotAfter:                    now.Add(ProductCAValidity),
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid:       true,
		IsCA:                        true,
		MaxPathLenZero:              true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         caDomains(dns),
		PermittedIPRanges:           ranges,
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

func ipPermitted(ranges []*net.IPNet, ip net.IP) bool {
	for _, n := range ranges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func dnsPermitted(domains []string, name string) bool {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	for _, d := range domains {
		if name == d || strings.HasSuffix(name, "."+d) {
			return true
		}
	}
	return false
}

func parseCA(certPEM, keyPEM []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, nil, errors.New("product CA: PEM unreadable")
	}
	ca, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok || !ca.IsCA {
		return nil, nil, errors.New("product CA: not an ECDSA CA")
	}
	return ca, ek, nil
}

// IssueFromProductCA issues a GUI server certificate for the names the root permits (others are returned in skipped: a browser would reject
// the whole certificate for one name outside the constraints). The returned chain is leaf + root.
func IssueFromProductCA(caCertPEM, caKeyPEM []byte, hosts []string, now time.Time) (chainPEM, keyPEM []byte, skipped []string, err error) {
	return IssueFromProductCAFor(caCertPEM, caKeyPEM, hosts, now, SelfSignedValidity)
}

// IssueFromProductCAFor is the form of IssueFromProductCA whose lifetime is given (it does not exceed the root's lifetime). Certificates not presented to a browser (external ingest
// TLS: syslog, Kafka) are not bound to browsers' 397-day limit.
func IssueFromProductCAFor(caCertPEM, caKeyPEM []byte, hosts []string, now time.Time, validity time.Duration) (chainPEM, keyPEM []byte, skipped []string, err error) {
	ca, caKey, err := parseCA(caCertPEM, caKeyPEM)
	if err != nil {
		return nil, nil, nil, err
	}
	dns, ips := NormalizeHosts(withLoopback(hosts))
	var okDNS []string
	for _, d := range dns {
		if dnsPermitted(ca.PermittedDNSDomains, d) {
			okDNS = append(okDNS, d)
		} else {
			skipped = append(skipped, d)
		}
	}
	var okIPs []net.IP
	for _, ip := range ips {
		if len(ca.PermittedIPRanges) == 0 || ipPermitted(ca.PermittedIPRanges, ip) {
			okIPs = append(okIPs, ip)
		} else {
			skipped = append(skipped, ip.String())
		}
	}
	if len(okDNS)+len(okIPs) > maxSANs {
		return nil, nil, skipped, fmt.Errorf("at most %d names are allowed", maxSANs)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, nil, err
	}
	notAfter := now.Add(validity)
	if notAfter.After(ca.NotAfter) {
		notAfter = ca.NotAfter
	}
	cn := subjectName(okDNS, okIPs)
	if len(cn) > 64 {
		cn = "QubeSight"
	}
	tpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"QubeSight"}},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              okDNS,
		IPAddresses:           okIPs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})...)
	return chain, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), skipped, nil
}

// PEMFingerprint is the SHA-256 fingerprint (AA:BB:... form, like Info.Fingerprint) of the first certificate in the PEM.
func PEMFingerprint(certPEM []byte) string {
	b, _ := pem.Decode(certPEM)
	if b == nil {
		return ""
	}
	return Fingerprint(b.Bytes)
}

// ProductCAPermits reports whether the root may issue for host (used to warn when a configured name cannot be covered).
func ProductCAPermits(caCertPEM []byte, host string) bool {
	b, _ := pem.Decode(caCertPEM)
	if b == nil {
		return false
	}
	ca, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return false
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return len(ca.PermittedIPRanges) == 0 || ipPermitted(ca.PermittedIPRanges, ip)
	}
	return dnsPermitted(ca.PermittedDNSDomains, host)
}
