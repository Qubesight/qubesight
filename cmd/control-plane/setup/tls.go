// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// HTTPS for the offline wizard.
//
// The wizard carries a one-time token and the administrator's password, so whenever it is reachable from the network it
// speaks HTTPS. Bound to a loopback address it keeps serving plain HTTP by default: nothing leaves the machine and a
// remote operator uses an SSH tunnel (the browser treats http://localhost as a secure context). --tls on|off overrides
// the default; "off" is refused for anything but loopback.
//
// The certificate is self-signed and kept in <secrets-dir>/tls/server.{crt,key}: the files the gateway imports as its
// install-time seed, so the browser meets the same certificate before and after the installation (see internal/tlsmgr
// LoadOrCreateSeed for the rules, in particular that somebody else's certificate is never overwritten).

// isLoopbackHost reports whether a --host value binds to the local machine only. An empty host means every interface.
func isLoopbackHost(host string) bool {
	h := strings.Trim(strings.TrimSpace(host), "[]")
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// wizardUsesTLS resolves --tls auto|on|off for the address the wizard binds to.
func wizardUsesTLS(mode, host string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "auto":
		return !isLoopbackHost(host), nil
	case "on", "true", "yes":
		return true, nil
	case "off", "false", "no":
		if !isLoopbackHost(host) {
			return false, fmt.Errorf("--tls off is only allowed with a loopback --host (127.0.0.1, ::1, localhost): the setup token and the administrator password must not travel in clear text over the network; use an SSH tunnel or leave HTTPS on")
		}
		return false, nil
	}
	return false, fmt.Errorf("--tls must be auto, on or off, got %q", mode)
}

// wizardCertificate returns the certificate of the wizard's HTTPS listener. The names are this machine's own (localhost,
// the host name, the interface addresses), the address the wizard is bound to and --public-host.
func wizardCertificate(secretsDir, host, publicHost string, now time.Time) (*tlsmgr.SeedResult, error) {
	var extra []string
	if h := strings.Trim(strings.TrimSpace(host), "[]"); h != "" && h != "0.0.0.0" && h != "::" {
		extra = append(extra, h)
	}
	if p := strings.TrimSpace(publicHost); p != "" {
		extra = append(extra, p)
	}
	return tlsmgr.LoadOrCreateSeed(filepath.Join(secretsDir, "tls"), tlsmgr.LocalNames(extra...), now)
}

// newWizardServer returns the HTTP server and the listener to serve it on. Without a certificate it is a plain HTTP server.
// With one, the listener tells TLS from plain HTTP by the first byte of each connection: TLS clients get the wizard, plain
// clients are redirected to https:// on the same port (only the liveness probe /healthz answers in the clear).
func newWizardServer(addr string, handler http.Handler, listener net.Listener, seed *tlsmgr.SeedResult, logf func(string, ...any)) (*http.Server, net.Listener) {
	srv := &http.Server{
		Addr:         addr,
		Handler:      handler,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
	}
	if seed == nil {
		return srv, listener
	}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil && r.URL.Path != "/healthz" {
			tlsmgr.RedirectToHTTPS(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
	srv.ErrorLog = tlsmgr.HTTPErrorLog(logf)
	cfg := &tls.Config{Certificates: []tls.Certificate{seed.Certificate}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
	return srv, tlsmgr.NewSniffListener(listener, cfg)
}

// certificateNotes are the extra banner lines about the certificate.
func certificateNotes(seed *tlsmgr.SeedResult) []string {
	if seed == nil {
		return nil
	}
	lines := []string{
		fmt.Sprintf("CERT:  SHA-256 %s", seed.Info.Fingerprint),
		"       The certificate is self-signed: if the browser warns, check that its SHA-256 fingerprint is the one above and continue.",
		"       The product's gateway imports the same certificate: after the installation the fingerprint is the same (a browser that keeps its exception per port asks once more).",
	}
	switch seed.Note {
	case "existing_unusable", "existing_incomplete":
		lines = append(lines, "NOTE:  <secrets-dir>/tls holds files that are not ours (or unusable); they were left untouched and a temporary certificate is used.")
	case "not_writable":
		lines = append(lines, "NOTE:  <secrets-dir>/tls is not writable; a temporary certificate is used (the gateway will generate its own).")
	}
	return lines
}
