// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"net"
	"strings"
	"testing"
	"time"
)

// Cluster certificate endpoints: /tls/export gives the active certificate with its key (only with the certificate token), /tls/install activates it with the "cluster"
// source and new connections see it immediately.
func TestClusterCertificateExportAndInstall(t *testing.T) {
	a := startTLSGateway(t, nil)
	b := startTLSGateway(t, nil)

	for _, tok := range []string{"", "wrong", adminTok} {
		if code, _, _ := a.admReq(t, "GET", "/tls/export", tok, nil); code != 401 {
			t.Fatalf("export with token %q: %d", tok, code)
		}
		if code, _, _ := a.admReq(t, "POST", "/tls/install", tok, map[string]any{}); code != 401 {
			t.Fatalf("install with token %q: %d", tok, code)
		}
	}
	if code, _, h := a.admReq(t, "POST", "/tls/export", tlsTok, nil); code != 405 || h.Get("Allow") != "GET" {
		t.Fatalf("export method: %d %q", code, h.Get("Allow"))
	}

	code, ex, _ := a.admReq(t, "GET", "/tls/export", tlsTok, nil)
	cert, _ := ex["certificate"].(string)
	key, _ := ex["private_key"].(string)
	info, _ := ex["info"].(map[string]any)
	if code != 200 || !strings.Contains(cert, "BEGIN CERTIFICATE") || !strings.Contains(key, "PRIVATE KEY") || info["fingerprint_sha256"] != a.servedFingerprint(t, a.ui) {
		t.Fatalf("export: %d %v", code, info)
	}
	if strings.Contains(a.logs.String(), "PRIVATE KEY") {
		t.Fatal("the key must never reach the log")
	}

	code, out, _ := b.admReq(t, "POST", "/tls/install", tlsTok, map[string]any{"certificate": cert, "private_key": key})
	got, _ := out["info"].(map[string]any)
	if code != 200 || out["ok"] != true || got["source"] != "cluster" || got["fingerprint_sha256"] != info["fingerprint_sha256"] {
		t.Fatalf("install: %d %v", code, out)
	}
	if sc, _ := out["self_check"].(map[string]any); sc["ok"] != true {
		t.Fatalf("self check: %v", out["self_check"])
	}
	if b.servedFingerprint(t, b.ui) != info["fingerprint_sha256"] {
		t.Fatal("the other gateway must serve the cluster certificate at once")
	}
	if !strings.Contains(b.logs.String(), "cluster certificate") || strings.Contains(b.logs.String(), "PRIVATE KEY") {
		t.Fatalf("the change is logged, the key never:\n%s", b.logs.String())
	}

	// installing the same certificate again changes nothing (it is only marked as the cluster certificate)
	if code, out, _ = b.admReq(t, "POST", "/tls/install", tlsTok, map[string]any{"certificate": cert, "private_key": key}); code != 200 {
		t.Fatalf("re-install: %d %v", code, out)
	}

	// a certificate without its key, a key of another certificate or unknown fields are refused and nothing changes
	other, _, _ := customerChain(t, []string{"other.example"}, []net.IP{net.ParseIP("127.0.0.1")}, time.Now().Add(300*24*time.Hour))
	for _, body := range []any{
		map[string]any{"certificate": cert},
		map[string]any{"certificate": other, "private_key": key},
		map[string]any{"certificate": cert, "private_key": key, "source": "custom"},
	} {
		if code, _, _ := b.admReq(t, "POST", "/tls/install", tlsTok, body); code != 422 && code != 400 {
			t.Fatalf("a bad install must be refused: %d", code)
		}
	}
	if b.servedFingerprint(t, b.ui) != info["fingerprint_sha256"] {
		t.Fatal("a refused install must not change the served certificate")
	}
}

func TestClusterEndpointsNeedTLS(t *testing.T) {
	x := startTLSGateway(t, func(c *Config) { c.TLS = nil })
	if code, out, _ := x.admReq(t, "GET", "/tls/export", tlsTok, nil); code != 409 || out["error"] != "tls_disabled" {
		t.Fatalf("export with TLS off: %d %v", code, out)
	}
	if code, out, _ := x.admReq(t, "POST", "/tls/install", tlsTok, `{}`); code != 409 || out["error"] != "tls_disabled" {
		t.Fatalf("install with TLS off: %d %v", code, out)
	}
}
