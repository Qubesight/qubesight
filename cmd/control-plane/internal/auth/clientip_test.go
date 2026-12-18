// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// withTrust sets the trust set for the duration of the test and then returns to the default (loopback only).
func withTrust(t *testing.T, cidrs string, deny ...string) {
	t.Helper()
	nets, err := ParseTrustedProxies(cidrs)
	if err != nil {
		t.Fatal(err)
	}
	var d []net.IP
	for _, s := range deny {
		d = append(d, net.ParseIP(s))
	}
	SetTrustedProxies(nets, d)
	t.Cleanup(func() { SetTrustedProxies(nil, nil) })
}

func clientIPOf(remote string, hdr ...string) string {
	r := httptest.NewRequest("GET", "/api/v1/x", nil)
	r.RemoteAddr = remote
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Add(hdr[i], hdr[i+1])
	}
	return ClientIP(r)
}

// The real address of a client behind the front door (the trusted container network) is read; a client on the corporate network (with a private address) cannot connect to the control-plane
// directly and choose an address with a header. The old behaviour trusted every private address (negative check: a forged
// X-Forwarded-For from 192.0.2.50 used to return "6.6.6.6").
func TestClientIPTrustsOnlyConfiguredProxies(t *testing.T) {
	withTrust(t, "10.89.0.0/24", "10.89.0.1")

	// The front door (10.89.0.5) wrote the real address.
	if got := clientIPOf("10.89.0.5:40000", "X-Forwarded-For", "192.0.2.23"); got != "192.0.2.23" {
		t.Fatalf("ön kapı arkasındaki istemci: %q", got)
	}
	// X-Real-IP if there is no X-Forwarded-For.
	if got := clientIPOf("10.89.0.5:40000", "X-Real-IP", "192.0.2.24"); got != "192.0.2.24" {
		t.Fatalf("X-Real-IP: %q", got)
	}
	// The UI server (the Next.js rewrite) adds the front door's address to the chain: trusted proxies are skipped from the right.
	if got := clientIPOf("10.89.0.7:40000", "X-Forwarded-For", "192.0.2.23, 10.89.0.5"); got != "192.0.2.23" {
		t.Fatalf("iki vekilli zincir: %q", got)
	}
	// The value the client wrote leftmost is not read after an honest proxy.
	if got := clientIPOf("10.89.0.5:40000", "X-Forwarded-For", "6.6.6.6, 192.0.2.23"); got != "192.0.2.23" {
		t.Fatalf("sahte sol değer: %q", got)
	}
	// If a client on the corporate network connects directly and sends a header, the headers are ignored.
	for _, h := range [][]string{{"X-Forwarded-For", "6.6.6.6"}, {"X-Real-IP", "6.6.6.6"}} {
		if got := clientIPOf("192.0.2.50:5555", h...); got != "192.0.2.50" {
			t.Fatalf("güvenilmeyen bağlantının %s başlığı kullanıldı: %q", h[0], got)
		}
	}
	// The container network's gateway (host / address translation) is not counted as a proxy even though it is inside the network.
	if got := clientIPOf("10.89.0.1:5555", "X-Forwarded-For", "6.6.6.6"); got != "10.89.0.1" {
		t.Fatalf("ağ geçidinin başlığına güvenildi: %q", got)
	}
	// If the front door reports a connection with address translation (the gateway), that address is written: since the gateway is not counted as a proxy the chain is not walked further.
	if got := clientIPOf("10.89.0.5:40000", "X-Forwarded-For", "6.6.6.6, 10.89.0.1"); got != "10.89.0.1" {
		t.Fatalf("geçitten ötesi okunmamalı: %q", got)
	}
	// An unreadable value breaks the chain.
	if got := clientIPOf("10.89.0.5:40000", "X-Forwarded-For", "evil, 192.0.2.23"); got != "192.0.2.23" {
		t.Fatalf("okunamayan değer: %q", got)
	}
	// Loopback is always trusted (in development Next.js is on the same machine).
	if got := clientIPOf("127.0.0.1:5555", "X-Forwarded-For", "192.0.2.23"); got != "192.0.2.23" {
		t.Fatalf("geri döngü: %q", got)
	}
	if got := clientIPOf("[::1]:5555", "X-Forwarded-For", "2001:db8::7"); got != "2001:db8::7" {
		t.Fatalf("IPv6 geri döngü: %q", got)
	}
}

// Default (no configuration): only loopback is trusted; the headers of direct connections with private addresses are ignored.
func TestClientIPDefaultTrustsOnlyLoopback(t *testing.T) {
	SetTrustedProxies(nil, nil)
	if got := clientIPOf("10.20.30.40:5555", "X-Forwarded-For", "6.6.6.6"); got != "10.20.30.40" {
		t.Fatalf("özel adresli doğrudan bağlantı başlıkla adres seçti: %q", got)
	}
	if got := clientIPOf("127.0.0.1:5555", "X-Forwarded-For", "203.0.113.9"); got != "203.0.113.9" {
		t.Fatalf("geri döngüdeki vekil: %q", got)
	}
	if got := clientIPOf("203.0.113.1:5555"); got != "203.0.113.1" {
		t.Fatalf("başlıksız: %q", got)
	}
}

func TestParseTrustedProxies(t *testing.T) {
	nets, err := ParseTrustedProxies(" 10.89.0.0/24, 192.0.2.5 ,2001:db8::1")
	if err != nil || len(nets) != 3 || nets[1].String() != "192.0.2.5/32" || nets[2].String() != "2001:db8::1/128" {
		t.Fatalf("liste: %v %v", nets, err)
	}
	if _, err := ParseTrustedProxies("gateway"); err == nil {
		t.Fatal("ad kabul edilmemeli")
	}
}

func TestRouteGateways(t *testing.T) {
	p := filepath.Join(t.TempDir(), "route")
	// 10.89.0.1 -> little-endian 0100590A.
	body := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t0100590A\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" +
		"eth0\t0000590A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	gws := routeGateways(p)
	if len(gws) != 1 || gws[0].String() != "10.89.0.1" {
		t.Fatalf("geçitler: %v", gws)
	}
}
