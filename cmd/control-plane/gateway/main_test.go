// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/gateway"
	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// serve starts a gateway on loopback ports and returns the UI address; tm == nil means plain HTTP.
func serve(t *testing.T, tm *tlsmgr.Manager) string {
	t.Helper()
	g, err := gateway.New(gateway.Config{TLS: tm, AdminToken: "x", UIDefault: "http://127.0.0.1:1", APIDefault: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = g.Serve(ctx, "127.0.0.1:0", "127.0.0.1:0", "127.0.0.1:0"); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("gateway did not stop")
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ui, _, _ := g.Addrs(); ui != "" {
			return ui
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the gateway did not start listening")
	return ""
}

func TestHealthcheckPlainAndTLS(t *testing.T) {
	m, err := tlsmgr.New(tlsmgr.Config{Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	tlsAddr := serve(t, m)
	if err := healthcheck(tlsAddr, true); err != nil {
		t.Fatalf("a TLS gateway must be healthy: %v", err)
	}
	// the plain probe alone also answers (the sniffing listener keeps the health endpoint reachable)
	if err := healthcheck(tlsAddr, false); err != nil {
		t.Fatalf("plain probe against a TLS gateway: %v", err)
	}

	plainAddr := serve(t, nil)
	if err := healthcheck(plainAddr, false); err != nil {
		t.Fatalf("a plain gateway must be healthy: %v", err)
	}
	// a gateway that is configured for TLS but cannot do a handshake is not healthy
	if err := healthcheck(plainAddr, true); err == nil {
		t.Fatal("expecting TLS from a listener that only speaks HTTP must fail the probe")
	}
	// nothing listening
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	if err := healthcheck(dead, false); err == nil {
		t.Fatal("a closed port is not healthy")
	}
	if err := healthcheck("not-an-address", false); err == nil {
		t.Fatal("a malformed address is an error")
	}
	// the usual ":8080" form (all interfaces) resolves to the loopback probe
	_, port, _ := net.SplitHostPort(tlsAddr)
	if err := healthcheck(":"+port, true); err != nil {
		t.Fatalf(":port form: %v", err)
	}
}

func TestEnvHelpers(t *testing.T) {
	for val, want := range map[string]bool{"on": true, "ON": true, "true": true, "1": true, "yes": true, "off": false, "false": false, "0": false, "No": false, "": true, "banana": true} {
		t.Setenv("QS_TEST_SWITCH", val)
		if got := envBool("QS_TEST_SWITCH", true); got != want {
			t.Errorf("envBool(%q, true) = %v, want %v", val, got, want)
		}
	}
	t.Setenv("QS_TEST_SWITCH", "banana")
	if envBool("QS_TEST_SWITCH", false) {
		t.Error("an unrecognised value keeps the default (false)")
	}
	if got := splitList("a.example, b.example  10.0.0.1,,\tc"); !reflect.DeepEqual(got, []string{"a.example", "b.example", "10.0.0.1", "c"}) {
		t.Errorf("splitList: %q", got)
	}
}

func TestSecretFromValueOrFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(file, []byte("  from-file \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GATEWAY_TLS_TOKEN", "")
	t.Setenv("GATEWAY_TLS_TOKEN_FILE", file)
	if got := tlsToken(); got != "from-file" {
		t.Fatalf("file: %q", got)
	}
	t.Setenv("GATEWAY_TLS_TOKEN", " direct ")
	if got := tlsToken(); got != "direct" {
		t.Fatalf("value wins over the file: %q", got)
	}
	t.Setenv("GATEWAY_TLS_TOKEN", "")
	t.Setenv("GATEWAY_TLS_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if got := tlsToken(); got != "" {
		t.Fatalf("an unreadable file means no token (management disabled), got %q", got)
	}
	t.Setenv("GATEWAY_ADMIN_TOKEN", "adm")
	if token() != "adm" || tlsToken() != "" {
		t.Fatal("the two tokens are independent")
	}
}
