// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression check against the real client that failed: Bun (BoringSSL; the Claude Code CLI runs on it). Opt-in: set
// QS_TEST_BUN to a bun binary (e.g. `npm i bun@1.3` -> node_modules/.bin/bun). Without the companion Bun refuses the
// product-CA chain with UNSUPPORTED_CONSTRAINT_TYPE; with it, a DNS-name connection succeeds.
//
//	QS_TEST_BUN=/path/to/bun go test -run TestBunAcceptsDNSCompanion ./internal/tlsmgr
func TestBunAcceptsDNSCompanion(t *testing.T) {
	bun := os.Getenv("QS_TEST_BUN")
	if bun == "" {
		t.Skip("QS_TEST_BUN not set")
	}
	now := time.Now()
	hosts := []string{"127.0.0.1", "localhost", "192.0.2.200"}
	caPEM, caKey, err := NewProductCA("bun", hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	chain, keyPEM, _, err := IssueFromProductCA(caPEM, caKey, hosts, now)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Config{Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Install(chain, keyPEM); err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", m.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	script := filepath.Join(dir, "probe.mjs")
	_ = os.WriteFile(caFile, caPEM, 0o600)
	_ = os.WriteFile(script, []byte(`const r = await fetch(process.argv[2]).then(r => "ok " + r.status).catch(e => "err " + (e.code || e.cause?.code || e.message)); console.log(r);`), 0o600)
	probe := func() string {
		cmd := exec.Command(bun, script, fmt.Sprintf("https://localhost:%d/", port))
		cmd.Env = append(os.Environ(), "NODE_EXTRA_CA_CERTS="+caFile)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bun: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := probe(); !strings.Contains(got, "UNSUPPORTED_CONSTRAINT_TYPE") {
		t.Logf("without the companion Bun answered %q (the BoringSSL limitation may be gone in this Bun version)", got)
	}
	comp, err := IssueDNSCompanion(caPEM, caKey, chain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetDNSCompanion(comp); err != nil {
		t.Fatal(err)
	}
	if got := probe(); got != "ok 200" {
		t.Fatalf("with the companion Bun must connect by DNS name: %q", got)
	}
}
