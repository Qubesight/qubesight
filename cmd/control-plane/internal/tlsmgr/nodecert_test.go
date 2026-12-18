// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The browser installer (scripts/installer/lib/tls.mjs) builds its self-signed certificate in pure JavaScript and the gateway imports
// it as the install-time seed, so the two implementations must agree. This test runs the real generator with Node and feeds the result
// through the gateway's strict validator and a real TLS handshake.
func TestInstallerCertificateIsAcceptedByTheGatewayValidator(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir, _ := os.Getwd()
	var script string
	for d := dir; d != filepath.Dir(d); d = filepath.Dir(d) {
		if p := filepath.Join(d, "scripts", "installer", "lib", "tls.mjs"); fileExists(p) {
			script = p
			break
		}
	}
	if script == "" {
		t.Skip("scripts/installer/lib/tls.mjs not found")
	}
	prog := `import(process.argv[1]).then((m) => process.stdout.write(JSON.stringify(m.generateSelfSigned({ hosts: ['qs.example.test', '10.1.2.3', '::1', '2001:db8::7', 'Mixed.Example.TEST'] }))))`
	out, err := exec.Command(node, "-e", prog, "file://"+script).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var gen struct {
		CertPEM     string `json:"certPem"`
		KeyPEM      string `json:"keyPem"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(out, &gen); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cand, rep := Inspect([]byte(gen.CertPEM), []byte(gen.KeyPEM), []string{"qs.example.test", "10.1.2.3", "::1", "2001:db8::7", "mixed.example.test"}, now)
	if cand == nil || !rep.OK {
		t.Fatalf("the gateway must accept the installer's certificate: %+v", rep.Findings)
	}
	for _, f := range rep.Findings {
		if f.Level != LevelInfo {
			t.Errorf("unexpected %s finding %s %s for a fresh installer certificate", f.Level, f.Code, f.Detail)
		}
	}
	if !rep.Info.SelfSigned || rep.Info.KeyType != "ECDSA P-256" || rep.Info.DaysLeft < 395 || rep.Info.DaysLeft > 398 {
		t.Fatalf("info: %+v", rep.Info)
	}
	// both sides print the same fingerprint, formatted the way browsers show it
	if rep.Info.Fingerprint != gen.Fingerprint {
		t.Fatalf("fingerprint mismatch: Go %s, Node %s", rep.Info.Fingerprint, gen.Fingerprint)
	}
	if got := cand.Leaf.Subject.CommonName; got != "qs.example.test" {
		t.Fatalf("CN %q", got)
	}
	for _, ip := range []string{"10.1.2.3", "::1", "2001:db8::7"} {
		if err := cand.Leaf.VerifyHostname(ip); err != nil {
			t.Errorf("%s must be covered: %v", ip, err)
		}
	}
	// a handshake in which the client pins exactly this certificate verifies the name and the address
	pool := x509.NewCertPool()
	pool.AddCert(cand.Leaf)
	c1, c2 := net.Pipe()
	srv := tls.Server(c1, &tls.Config{Certificates: []tls.Certificate{cand.Certificate}, MinVersion: tls.VersionTLS12})
	go func() { _ = srv.Handshake() }()
	_ = c1.SetDeadline(time.Now().Add(5 * time.Second))
	_ = c2.SetDeadline(time.Now().Add(5 * time.Second))
	cli := tls.Client(c2, &tls.Config{RootCAs: pool, ServerName: "qs.example.test", MinVersion: tls.VersionTLS12})
	if err := cli.Handshake(); err != nil {
		t.Fatalf("handshake against the installer's certificate: %v", err)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
