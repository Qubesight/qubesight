// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/tlsmgr"
)

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.1.2.3": true, "::1": true, "[::1]": true, "localhost": true, "LOCALHOST": true, " 127.0.0.1 ": true,
		"": false, "0.0.0.0": false, "::": false, "192.168.1.5": false, "qs.example": false, "10.0.0.1": false,
	} {
		if got := isLoopbackHost(host); got != want {
			t.Errorf("isLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestWizardUsesTLSFollowsTheBindAddress(t *testing.T) {
	cases := []struct {
		mode, host string
		want       bool
		wantErr    bool
	}{
		{"auto", "127.0.0.1", false, false}, // nothing leaves the machine: unchanged behaviour, scripts keep working
		{"", "localhost", false, false},
		{"AUTO", "::1", false, false},
		{"auto", "0.0.0.0", true, false}, // reachable from the network: HTTPS
		{"auto", "", true, false},
		{"auto", "192.168.1.5", true, false},
		{"on", "127.0.0.1", true, false},
		{"true", "127.0.0.1", true, false},
		{"off", "127.0.0.1", false, false},
		{"off", "::1", false, false},
		{"off", "0.0.0.0", false, true}, // clear text over the network is refused
		{"off", "", false, true},
		{"off", "192.168.1.5", false, true},
		{"maybe", "127.0.0.1", false, true},
	}
	for _, c := range cases {
		got, err := wizardUsesTLS(c.mode, c.host)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("wizardUsesTLS(%q, %q) = %v, %v; want %v (error %v)", c.mode, c.host, got, err, c.want, c.wantErr)
		}
	}
	if _, err := wizardUsesTLS("off", "0.0.0.0"); err == nil || !strings.Contains(err.Error(), "SSH tunnel") {
		t.Errorf("the refusal must say what to do instead: %v", err)
	}
}

func TestWizardCertificateIsKeptInTheSecretsDirectoryForTheGateway(t *testing.T) {
	secrets := filepath.Join(t.TempDir(), "secrets")
	if err := os.MkdirAll(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	a, err := wizardCertificate(secrets, "10.20.30.40", "qs.lab.example", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if a.Source != tlsmgr.SeedGenerated || !a.Persisted {
		t.Fatalf("%+v", a)
	}
	crt, key := filepath.Join(secrets, "tls", "server.crt"), filepath.Join(secrets, "tls", "server.key")
	if runtime.GOOS != "windows" {
		for _, f := range []string{crt, key} {
			fi, err := os.Stat(f)
			if err != nil || fi.Mode().Perm() != 0o644 {
				t.Fatalf("%s: the gateway (an unprivileged user) must be able to read the seed: %v %v", f, err, fi)
			}
		}
		if fi, _ := os.Stat(secrets); fi.Mode().Perm() != 0o700 {
			t.Fatalf("the secrets directory itself stays closed: %o", fi.Mode().Perm())
		}
	}
	for _, name := range []string{"localhost", "127.0.0.1", "10.20.30.40", "qs.lab.example"} {
		if err := a.Certificate.Leaf.VerifyHostname(name); err != nil {
			t.Errorf("%s must be covered: %v", name, err)
		}
	}
	// a wildcard bind address is not a name
	b, err := wizardCertificate(secrets, "0.0.0.0", "qs.lab.example", time.Now())
	if err != nil || b.Source != tlsmgr.SeedReused || b.Info.Fingerprint != a.Info.Fingerprint {
		t.Fatalf("the same certificate must be used on the next start (the browser's exception survives): %v %+v", err, b)
	}
	if err := a.Certificate.Leaf.VerifyHostname("0.0.0.0"); err == nil {
		t.Error("0.0.0.0 is not an address anybody types")
	}
}

func startWizard(t *testing.T, seed *tlsmgr.SeedResult) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			_, _ = io.WriteString(w, "ok")
		default:
			if r.TLS != nil {
				w.Header().Set("X-TLS", r.TLS.NegotiatedProtocol+"/"+tlsVersion(r.TLS.Version))
			}
			_, _ = io.WriteString(w, "wizard")
		}
	})
	srv, serve := newWizardServer(ln.Addr().String(), handler, ln, seed, t.Logf)
	go func() { _ = srv.Serve(serve) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func tlsVersion(v uint16) string {
	switch v {
	case tls.VersionTLS12:
		return "1.2"
	case tls.VersionTLS13:
		return "1.3"
	}
	return "other"
}

func TestWizardServerServesHTTPSAndRedirectsPlainHTTPOnTheSamePort(t *testing.T) {
	seed, err := wizardCertificate(filepath.Join(t.TempDir(), "secrets"), "127.0.0.1", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	addr := startWizard(t, seed)

	pool := x509.NewCertPool()
	pool.AddCert(seed.Certificate.Leaf)
	secure := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	resp, err := secure.Get("https://" + addr + "/")
	if err != nil {
		t.Fatalf("a client that trusts exactly the wizard's certificate must connect: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "wizard" || !strings.HasPrefix(resp.Header.Get("X-TLS"), "/1.") {
		t.Fatalf("https: %q %v", body, resp.Header)
	}

	plain := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = plain.Get("http://" + addr + "/api/x?y=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTemporaryRedirect || resp.Header.Get("Location") != "https://"+addr+"/api/x?y=1" {
		t.Fatalf("plain HTTP must be redirected: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, err = plain.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("the liveness probe answers in the clear: %d %q", resp.StatusCode, body)
	}
	// TLS 1.1 is refused
	if c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS11}); err == nil { //nolint:gosec
		c.Close()
		t.Fatal("TLS 1.1 must be refused")
	}
}

func TestWizardServerIsPlainWithoutACertificate(t *testing.T) {
	addr := startWizard(t, nil)
	resp, err := (&http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get("http://" + addr + "/anything")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "wizard" {
		t.Fatalf("plain mode must serve the wizard itself, not redirect: %d %q", resp.StatusCode, body)
	}
}

func TestCertificateNotes(t *testing.T) {
	if len(certificateNotes(nil)) != 0 {
		t.Fatal("plain HTTP has nothing to say about a certificate")
	}
	seed, err := wizardCertificate(filepath.Join(t.TempDir(), "secrets"), "127.0.0.1", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	notes := strings.Join(certificateNotes(seed), "\n")
	if !strings.Contains(notes, "SHA-256 "+seed.Info.Fingerprint) || !strings.Contains(notes, "self-signed") || strings.Contains(notes, "NOTE:") {
		t.Fatalf("%s", notes)
	}
	seed.Note = "existing_unusable"
	if !strings.Contains(strings.Join(certificateNotes(seed), "\n"), "NOTE:") {
		t.Fatal("an unusable seed directory must be mentioned")
	}
	seed.Note = "not_writable"
	if !strings.Contains(strings.Join(certificateNotes(seed), "\n"), "not writable") {
		t.Fatal("a read-only directory must be mentioned")
	}
}
