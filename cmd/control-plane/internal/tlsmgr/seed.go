// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ---- the certificate of an installer's own HTTPS listener ----
//
// The offline setup wizard (qubesight-setup) serves its UI over HTTPS when it is reachable from the network. It keeps its
// self-signed certificate in <secrets>/tls/server.{crt,key}: the very files the gateway imports as its install-time seed
// (docker-compose mounts secrets/tls at /seed), so the browser meets the same certificate before and after the installation.
// The rules mirror scripts/installer/lib/tls.mjs: a certificate that is not positively ours is never overwritten.

// Seed sources.
const (
	SeedGenerated = "generated" // created (and, when the directory allows, written) now
	SeedReused    = "reused"    // our certificate from an earlier run, still valid and covering every name
	SeedExisting  = "existing"  // somebody else's usable certificate (a customer's), used as it is
)

// SeedResult is the certificate chosen for an installer's listener.
type SeedResult struct {
	Certificate tls.Certificate
	Info        Info
	Source      string
	// Persisted: the files in the directory are the ones in use. False for a temporary certificate that lives in memory.
	Persisted bool
	// Note explains why a temporary certificate was used: existing_unusable | existing_incomplete | not_writable.
	Note string
}

// isOurCertificate: a self-signed certificate with O=QubeSight, i.e. one this tool generated. Everything else belongs to
// somebody else (a customer's corporate certificate included) and is never overwritten.
func isOurCertificate(c *x509.Certificate) bool {
	return isSelfSigned(c) && slices.Contains(c.Subject.Organization, "QubeSight")
}

// IsProductSelfSigned reports whether the first certificate of a PEM chain is a self-signed certificate this product generated (the
// gateway's default or the installer's): such a certificate may be re-issued automatically, a customer's never.
func IsProductSelfSigned(certPEM []byte) bool {
	certs, f := ParseCertificates(certPEM)
	return f == nil && len(certs) > 0 && isOurCertificate(certs[0])
}

// LoadOrCreateSeed returns the certificate for an installer's HTTPS listener (and, through the files in dir, for the gateway):
//
//   - nothing in dir: a self-signed certificate for hosts is generated and written (certificate 0644, key 0644: the gateway
//     reads the files as an unprivileged user, and the parent directory - the secrets directory - is closed to everybody else);
//   - our own certificate from an earlier run is reused while it has at least ExpiringSoonDays left and covers every name in
//     hosts; otherwise it is replaced;
//   - anything that is not positively ours (a customer's certificate, an unreadable or incomplete pair) is NEVER overwritten:
//     a usable one is used as it is, otherwise a temporary certificate is generated in memory and Note says why;
//   - a directory that cannot be written leaves the generated certificate in memory (Persisted=false, Note=not_writable).
func LoadOrCreateSeed(dir string, hosts []string, now time.Time) (*SeedResult, error) {
	crt, key := filepath.Join(dir, "server.crt"), filepath.Join(dir, "server.key")
	_, errCrt := os.Stat(crt)
	_, errKey := os.Stat(key)
	haveCrt, haveKey := errCrt == nil, errKey == nil

	build := func(certPEM, keyPEM []byte, source string, persisted bool, note string) (*SeedResult, error) {
		cand, rep := Inspect(certPEM, keyPEM, nil, now)
		if cand == nil {
			return nil, fmt.Errorf("the certificate is not usable: %s", describeErrors(rep))
		}
		info := cand.Info
		return &SeedResult{Certificate: cand.Certificate, Info: info, Source: source, Persisted: persisted, Note: note}, nil
	}
	temporary := func(note string) (*SeedResult, error) {
		certPEM, keyPEM, err := GenerateSelfSigned(hosts, now)
		if err != nil {
			return nil, err
		}
		return build(certPEM, keyPEM, SeedGenerated, false, note)
	}

	if haveCrt != haveKey {
		return temporary("existing_incomplete")
	}
	if haveCrt {
		certPEM, err1 := os.ReadFile(crt)
		keyPEM, err2 := os.ReadFile(key)
		if err1 != nil || err2 != nil {
			return temporary("existing_incomplete")
		}
		certs, finding := ParseCertificates(certPEM)
		if finding != nil || len(certs) == 0 {
			return temporary("existing_incomplete") // unreadable: it is not positively ours
		}
		leaf := certs[0]
		ours := isOurCertificate(leaf)
		cand, rep := Inspect(certPEM, keyPEM, hosts, now)
		if !ours {
			if cand != nil {
				return build(certPEM, keyPEM, SeedExisting, true, "")
			}
			return temporary("existing_unusable")
		}
		if cand != nil && cand.Info.DaysLeft >= ExpiringSoonDays && !rep.Has("host_not_covered") {
			_ = os.Chmod(key, 0o644) // a key written by another tool with 0600 must stay readable for the gateway
			return build(certPEM, keyPEM, SeedReused, true, "")
		}
		// ours, but expired / expiring / missing a name / the key does not belong to it: replace it below
	}

	certPEM, keyPEM, err := GenerateSelfSigned(hosts, now)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return build(certPEM, keyPEM, SeedGenerated, false, "not_writable")
	}
	if err := writeFileAtomic(crt, certPEM, 0o644); err != nil {
		return build(certPEM, keyPEM, SeedGenerated, false, "not_writable")
	}
	if err := writeFileAtomic(key, keyPEM, 0o644); err != nil {
		_ = os.Remove(crt) // never leave a certificate without its key behind
		return build(certPEM, keyPEM, SeedGenerated, false, "not_writable")
	}
	return build(certPEM, keyPEM, SeedGenerated, true, "")
}

// LocalNames lists the names a certificate for this machine should cover: localhost and the loopback addresses, the host
// name, the addresses of the network interfaces (link-local IPv6 addresses are never typed into a browser) and any extra
// names (a public host name, the address the listener is bound to). Invalid entries are dropped, at most maxSANs are kept.
func LocalNames(extra ...string) []string {
	list := []string{"localhost", "127.0.0.1", "::1"}
	if host, err := os.Hostname(); err == nil && host != "" {
		host = strings.ToLower(host)
		list = append(list, host)
		if !strings.Contains(host, ".") {
			list = append(list, host+".local")
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLoopback() || ipn.IP.IsLinkLocalUnicast() || ipn.IP.IsLinkLocalMulticast() {
				continue
			}
			list = append(list, ipn.IP.String())
		}
	}
	list = append(list, extra...)
	dns, ips := NormalizeHosts(list)
	out := make([]string, 0, len(dns)+len(ips))
	out = append(out, dns...)
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	if len(out) > maxSANs {
		out = out[:maxSANs]
	}
	return out
}
