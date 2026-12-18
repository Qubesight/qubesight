// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/tlsmgr"
)

const (
	adminTok = "tok-123"
	tlsTok   = "tls-tok-456"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// tlsGW is a running gateway (all three listeners on loopback ports) in front of two fake replicas.
type tlsGW struct {
	g              *Gateway
	m              *tlsmgr.Manager
	logs           *syncBuf
	uiHits         *atomic.Int64
	ui, api, admin string
	cancel         context.CancelFunc
	finished       chan struct{} // closed when Serve has returned
	serveErr       error
}

func startTLSGateway(t *testing.T, mut func(*Config)) *tlsGW {
	t.Helper()
	x := &tlsGW{logs: &syncBuf{}, uiHits: &atomic.Int64{}}
	uiRep := replica(t, "ui", x.uiHits)
	apiRep := replica(t, "api", nil)
	m, err := tlsmgr.New(tlsmgr.Config{Dir: t.TempDir(), Hosts: []string{"gw.test"}, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	x.m = m
	cfg := Config{
		UIDefault: uiRep.URL, APIDefault: apiRep.URL, AdminToken: adminTok, TLS: m, TLSToken: tlsTok,
		HealthInterval: 30 * time.Millisecond, StatePoll: 15 * time.Millisecond, Logger: log.New(x.logs, "", 0),
	}
	if mut != nil {
		mut(&cfg)
	}
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	x.g = g
	var ctx context.Context
	ctx, x.cancel = context.WithCancel(context.Background())
	x.finished = make(chan struct{})
	go func() {
		x.serveErr = g.Serve(ctx, "127.0.0.1:0", "127.0.0.1:0", "127.0.0.1:0")
		close(x.finished)
	}()
	t.Cleanup(func() { x.stop(t) })
	waitFor(t, "the listeners", func() bool {
		ui, api, admin := g.Addrs()
		return ui != "" && api != "" && admin != ""
	})
	x.ui, x.api, x.admin = g.Addrs()
	return x
}

// stop ends the gateway and waits for Serve to return; it can be called more than once.
func (x *tlsGW) stop(t *testing.T) {
	t.Helper()
	x.cancel()
	select {
	case <-x.finished:
	case <-time.After(15 * time.Second):
		t.Error("Serve did not return after the context ended")
	}
}

// client trusts exactly the certificate the gateway currently serves (it does not follow redirects).
func (x *tlsGW) client(serverName string) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(x.m.CertificatePEM())
	return &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: serverName}, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func plainClient() *http.Client {
	return &http.Client{
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (x *tlsGW) servedFingerprint(t *testing.T, addr string) string {
	t.Helper()
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	return tlsmgr.Fingerprint(c.ConnectionState().PeerCertificates[0].Raw)
}

func body(t *testing.T, resp *http.Response, err error) (int, string, http.Header) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestHTTPSServesTheUIAndAPIListenersAndRoutesAsBefore(t *testing.T) {
	x := startTLSGateway(t, nil)
	c := x.client("gw.test")

	resp, err := c.Get("https://" + x.ui + "/settings")
	code, b, h := body(t, resp, err)
	if code != 200 || !strings.HasPrefix(b, "ui GET /settings") {
		t.Fatalf("UI over HTTPS: %d %q", code, b)
	}
	if h.Get("X-Seen-Proto") != "https" {
		t.Fatalf("the upstream must be told the client used https (cookies become Secure), saw %q", h.Get("X-Seen-Proto"))
	}
	if resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 || resp.ProtoMajor != 1 {
		t.Fatalf("TLS 1.2+ and HTTP/1.1 expected: %+v proto %d", resp.TLS, resp.ProtoMajor)
	}

	resp, err = c.Get("https://" + x.ui + "/api/v1/system/capabilities")
	if _, b, _ = body(t, resp, err); !strings.HasPrefix(b, "api GET /api/v1/system/capabilities") {
		t.Fatalf("/api/v1 must reach the control plane over HTTPS, got %q", b)
	}
	resp, err = c.Get("https://" + x.api + "/anything")
	if _, b, _ = body(t, resp, err); !strings.HasPrefix(b, "api GET /anything") {
		t.Fatalf("the API listener always goes to the control plane, got %q", b)
	}
	resp, err = c.Get("https://" + x.ui + "/_qs/healthz")
	if code, b, _ = body(t, resp, err); code != 200 || !strings.Contains(b, "ok") {
		t.Fatalf("health over HTTPS: %d %q", code, b)
	}
}

// A browser gets HTTP/2: all requests of a page share one TLS connection (the certificate is checked once), parallel
// requests and request bodies go through, and an HTTP/1.1 client is still served.
func TestHTTPSServesHTTP2OverOneConnection(t *testing.T) {
	x := startTLSGateway(t, nil)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(x.m.CertificatePEM())
	var dials atomic.Int64
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: pool, ServerName: "gw.test"},
		ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials.Add(1)
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
		},
	}
	defer tr.CloseIdleConnections()
	c := &http.Client{Timeout: 10 * time.Second, Transport: tr}
	resp, err := c.Get("https://" + x.ui + "/warmup")
	if code, _, _ := body(t, resp, err); code != 200 || resp.ProtoMajor != 2 {
		t.Fatalf("HTTP/2 expected: %d proto %d", code, resp.ProtoMajor)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			path := fmt.Sprintf("/api/v1/x%d", i)
			resp, err := c.Post("https://"+x.ui+path, "application/json", strings.NewReader(`{"n":1}`))
			if err != nil {
				errs <- err
				return
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || resp.ProtoMajor != 2 || !strings.HasPrefix(string(b), "api POST "+path) {
				errs <- fmt.Errorf("%s: %d proto %d %q", path, resp.StatusCode, resp.ProtoMajor, b)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("all requests must share one connection, dialled %d", n)
	}
	h1 := x.client("gw.test")
	resp, err = h1.Get("https://" + x.ui + "/settings")
	if code, _, _ := body(t, resp, err); code != 200 || resp.ProtoMajor != 1 {
		t.Fatalf("HTTP/1.1 client: %d proto %d", code, resp.ProtoMajor)
	}
}

func TestPlainHTTPIsRedirectedToHTTPSOnTheSamePort(t *testing.T) {
	x := startTLSGateway(t, nil)
	pc := plainClient()
	for _, addr := range []string{x.ui, x.api} {
		resp, err := pc.Get("http://" + addr + "/settings?tab=tls&x=%C3%BC")
		code, _, h := body(t, resp, err)
		if code != http.StatusTemporaryRedirect {
			t.Fatalf("%s: plain GET must be redirected, got %d", addr, code)
		}
		if want := "https://" + addr + "/settings?tab=tls&x=%C3%BC"; h.Get("Location") != want {
			t.Fatalf("Location %q, want %q", h.Get("Location"), want)
		}
		if h.Get("Cache-Control") != "no-store" {
			t.Fatalf("a redirect that may be reverted must not be cached: %q", h.Get("Cache-Control"))
		}
	}
	before := x.uiHits.Load()
	resp, err := pc.Post("http://"+x.ui+"/api/v1/auth/login", "application/json", strings.NewReader(`{"u":1}`))
	if code, _, h := body(t, resp, err); code != http.StatusTemporaryRedirect || !strings.HasPrefix(h.Get("Location"), "https://") {
		t.Fatalf("a plain POST is redirected with the method kept (307), got %d %q", code, h.Get("Location"))
	}
	if x.uiHits.Load() != before {
		t.Fatalf("a redirected request must never reach an upstream")
	}
	// the probe stays plain: load balancers and the container health check do not speak TLS
	resp, err = pc.Get("http://" + x.ui + "/_qs/healthz")
	if code, b, _ := body(t, resp, err); code != 200 || !strings.Contains(b, "ok") {
		t.Fatalf("plain health probe: %d %q", code, b)
	}
	// but nothing else is served in the clear, including the public status
	resp, err = pc.Get("http://" + x.ui + "/_qs/status")
	if code, _, _ := body(t, resp, err); code != http.StatusTemporaryRedirect {
		t.Fatalf("/_qs/status in the clear: %d", code)
	}
}

func TestATrustedProxyMayStillUsePlainHTTP(t *testing.T) {
	_, loopback, _ := net.ParseCIDR("127.0.0.0/8")
	x := startTLSGateway(t, func(c *Config) { c.TrustedProxies = []*net.IPNet{loopback} })
	req, _ := http.NewRequest(http.MethodGet, "http://"+x.ui+"/settings", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := plainClient().Do(req)
	code, b, h := body(t, resp, err)
	if code != 200 || !strings.HasPrefix(b, "ui GET /settings") || h.Get("X-Seen-Proto") != "https" {
		t.Fatalf("a trusted proxy terminates TLS itself and forwards in plain text: %d %q proto=%q", code, b, h.Get("X-Seen-Proto"))
	}
}

func TestOldTLSVersionsAndOddConnectionsAreHandled(t *testing.T) {
	old := tlsmgr.SniffTimeout
	tlsmgr.SniffTimeout = 300 * time.Millisecond
	t.Cleanup(func() { tlsmgr.SniffTimeout = old })
	x := startTLSGateway(t, nil)

	if c, err := tls.Dial("tcp", x.ui, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS11}); err == nil { //nolint:gosec
		c.Close()
		t.Fatal("TLS 1.1 must be refused")
	}

	// a client that connects and stays silent is dropped once the gateway can no longer wait to classify it
	silent, err := net.Dial("tcp", x.ui)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	_ = silent.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	if _, err := silent.Read(make([]byte, 1)); err == nil || time.Since(start) > 4*time.Second {
		t.Fatalf("a silent connection must be closed (err=%v after %s)", err, time.Since(start))
	}

	// junk that is not TLS is plain HTTP as far as the gateway is concerned: a clean 400, not a hang
	junk, err := net.Dial("tcp", x.ui)
	if err != nil {
		t.Fatal(err)
	}
	defer junk.Close()
	_, _ = io.WriteString(junk, "NOT-HTTP\r\n\r\n")
	_ = junk.SetReadDeadline(time.Now().Add(5 * time.Second))
	if line, _ := io.ReadAll(junk); !strings.HasPrefix(string(line), "HTTP/1.1 400") {
		t.Fatalf("junk must get a 400, got %q", line)
	}

	// a TLS record header followed by garbage fails the handshake and closes
	bad, err := net.Dial("tcp", x.ui)
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	_, _ = bad.Write([]byte{0x16, 0x03, 0x01, 0x00, 0x05, 'a', 'b', 'c', 'd', 'e'})
	_ = bad.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, bad); err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatal("a broken handshake must be closed by the gateway, not left hanging")
		}
	}

	// and the gateway still serves normal clients afterwards
	resp, err := x.client("gw.test").Get("https://" + x.ui + "/settings")
	if code, _, _ := body(t, resp, err); code != 200 {
		t.Fatalf("after the odd connections: %d", code)
	}
	if strings.Contains(x.logs.String(), "EOF") {
		t.Fatalf("handshake noise (EOF) must not be logged:\n%s", x.logs.String())
	}
}

func TestANewCertificateIsServedToNewConnectionsAtOnce(t *testing.T) {
	x := startTLSGateway(t, nil)
	before := x.servedFingerprint(t, x.ui)
	info, err := x.m.Regenerate([]string{"gw.test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{x.ui, x.api} {
		if got := x.servedFingerprint(t, addr); got != info.Fingerprint || got == before {
			t.Fatalf("%s must serve the new certificate immediately", addr)
		}
	}
	// the (plain) admin listener is not TLS
	if _, err := tls.Dial("tcp", x.admin, &tls.Config{InsecureSkipVerify: true}); err == nil { //nolint:gosec
		t.Fatal("the admin listener is internal and plain")
	}
}

// ---- management endpoints ----

func (x *tlsGW) admReq(t *testing.T, method, path, token string, payload any) (int, map[string]any, http.Header) {
	t.Helper()
	var rd io.Reader
	switch v := payload.(type) {
	case nil:
	case string:
		rd = strings.NewReader(v)
	default:
		b, _ := json.Marshal(v)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://"+x.admin+path, rd)
	if token != "" {
		req.Header.Set("X-Internal-Token", token)
	}
	resp, err := plainClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{"_raw": string(raw)}
	}
	return resp.StatusCode, out, resp.Header
}

func TestManagementEndpointsNeedTheirOwnToken(t *testing.T) {
	x := startTLSGateway(t, nil)
	for _, path := range []string{"/tls", "/tls/certificate"} {
		if code, _, _ := x.admReq(t, "GET", path, "", nil); code != 401 {
			t.Fatalf("%s without a token: %d", path, code)
		}
		if code, _, _ := x.admReq(t, "GET", path, "wrong", nil); code != 401 {
			t.Fatalf("%s with a wrong token: %d", path, code)
		}
		// the updater's token opens /state but never the certificate
		if code, _, _ := x.admReq(t, "GET", path, adminTok, nil); code != 401 {
			t.Fatalf("%s with the updater's admin token: %d", path, code)
		}
		if code, _, _ := x.admReq(t, "GET", path, tlsTok, nil); code != 200 {
			t.Fatalf("%s with the TLS token: %d", path, code)
		}
	}
	if code, _, _ := x.admReq(t, "GET", "/state", tlsTok, nil); code != 401 {
		t.Fatalf("the TLS token must not open /state: %d", code)
	}
	if code, _, _ := x.admReq(t, "GET", "/state", adminTok, nil); code != 200 {
		t.Fatalf("/state with the admin token: %d", code)
	}
	// authentication comes before method checks, so an unauthenticated caller learns nothing about the routes
	if code, _, _ := x.admReq(t, "PUT", "/tls/apply", "", nil); code != 401 {
		t.Fatalf("PUT without a token: %d", code)
	}
	code, _, h := x.admReq(t, "GET", "/tls/apply", tlsTok, nil)
	if code != 405 || h.Get("Allow") != "POST" {
		t.Fatalf("wrong method: %d allow=%q", code, h.Get("Allow"))
	}
	if code, _, h = x.admReq(t, "PUT", "/tls/csr", tlsTok, nil); code != 405 || h.Get("Allow") != "DELETE, POST" {
		t.Fatalf("csr methods: %d allow=%q", code, h.Get("Allow"))
	}
}

func TestManagementDisabledWithoutAToken(t *testing.T) {
	x := startTLSGateway(t, func(c *Config) { c.TLSToken = "" })
	if code, out, _ := x.admReq(t, "GET", "/tls", tlsTok, nil); code != 503 || out["error"] != "tls_management_disabled" {
		t.Fatalf("%d %v", code, out)
	}
	// HTTPS itself still works
	resp, err := x.client("gw.test").Get("https://" + x.ui + "/settings")
	if code, _, _ := body(t, resp, err); code != 200 {
		t.Fatalf("%d", code)
	}
}

func TestManagementReportsDisabledTLS(t *testing.T) {
	x := startTLSGateway(t, func(c *Config) { c.TLS = nil })
	code, out, _ := x.admReq(t, "GET", "/tls", tlsTok, nil)
	if code != 200 || out["enabled"] != false {
		t.Fatalf("%d %v", code, out)
	}
	for _, p := range []string{"/tls/apply", "/tls/validate", "/tls/regenerate", "/tls/rollback", "/tls/csr"} {
		if code, out, _ := x.admReq(t, "POST", p, tlsTok, `{}`); code != 409 || out["error"] != "tls_disabled" {
			t.Fatalf("%s with TLS off: %d %v", p, code, out)
		}
	}
	// the public listeners stay plain: no redirect, no certificate
	resp, err := plainClient().Get("http://" + x.ui + "/settings")
	if code, b, _ := body(t, resp, err); code != 200 || !strings.HasPrefix(b, "ui GET /settings") {
		t.Fatalf("plain access with TLS off: %d %q", code, b)
	}
	if c, err := tls.Dial("tcp", x.ui, &tls.Config{InsecureSkipVerify: true}); err == nil { //nolint:gosec
		c.Close()
		t.Fatal("no TLS expected when it is switched off")
	}
}

// customerChain builds a root, an intermediate and a server certificate for the given names the way a customer's CA would.
func customerChain(t *testing.T, dns []string, ips []net.IP, notAfter time.Time) (chainPEM, keyPEM string, root *x509.Certificate) {
	t.Helper()
	mk := func(tpl, parent *x509.Certificate, pub any, signer *ecdsa.PrivateKey) (*x509.Certificate, []byte) {
		der, err := x509.CreateCertificate(rand.Reader, tpl, parent, pub, signer)
		if err != nil {
			t.Fatal(err)
		}
		c, _ := x509.ParseCertificate(der)
		return c, der
	}
	rk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rootTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Customer Root"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(5 * 365 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	root, _ = mk(rootTpl, rootTpl, &rk.PublicKey, rk)
	ik, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	interTpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Customer Issuing CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(3 * 365 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	_, interDER := mk(interTpl, root, &ik.PublicKey, rk)
	interCert, _ := x509.ParseCertificate(interDER)
	lk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTpl := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: dns[0]}, NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, DNSNames: dns, IPAddresses: ips}
	_, leafDER := mk(leafTpl, interCert, &lk.PublicKey, ik)
	kd, _ := x509.MarshalPKCS8PrivateKey(lk)
	var cp bytes.Buffer
	_ = pem.Encode(&cp, &pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	_ = pem.Encode(&cp, &pem.Block{Type: "CERTIFICATE", Bytes: interDER})
	return cp.String(), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd})), root
}

func TestManagementLifecycle(t *testing.T) {
	x := startTLSGateway(t, nil)
	orig := x.servedFingerprint(t, x.ui)

	// status, with a host coverage question
	code, out, _ := x.admReq(t, "GET", "/tls?host=gw.test&host=elsewhere.example", tlsTok, nil)
	st, _ := out["status"].(map[string]any)
	cov, _ := out["coverage"].(map[string]any)
	if code != 200 || out["enabled"] != true || st == nil || cov["gw.test"] != true || cov["elsewhere.example"] != false {
		t.Fatalf("status: %d %v", code, out)
	}
	if active := st["active"].(map[string]any); active["fingerprint_sha256"] != orig || active["source"] != "self-signed" {
		t.Fatalf("active: %v", active)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatal("the status must never carry key material")
	}

	chain, key, root := customerChain(t, []string{"qubesight.corp.example"}, []net.IP{net.ParseIP("127.0.0.1")}, time.Now().Add(300*24*time.Hour))

	// validate does not change anything and explains
	code, out, _ = x.admReq(t, "POST", "/tls/validate", tlsTok, map[string]any{"certificate": chain, "private_key": key, "hosts": []string{"gw.test"}})
	if code != 200 || out["ok"] != true {
		t.Fatalf("validate: %d %v", code, out)
	}
	if !findingCodes(out)["host_not_covered"] {
		t.Fatalf("a host the certificate does not cover is a warning: %v", out["findings"])
	}
	if x.servedFingerprint(t, x.ui) != orig {
		t.Fatal("validate must not change the served certificate")
	}

	// a bad apply is refused (422) and nothing changes
	code, out, _ = x.admReq(t, "POST", "/tls/apply", tlsTok, map[string]any{"certificate": chain, "private_key": "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----"})
	if code != 422 || out["ok"] != false || x.servedFingerprint(t, x.ui) != orig {
		t.Fatalf("bad apply: %d %v", code, out)
	}

	// a good apply: served at once on both public listeners, the chain verifies against the customer's root
	code, out, _ = x.admReq(t, "POST", "/tls/apply", tlsTok, map[string]any{"certificate": chain, "private_key": key, "hosts": []string{"qubesight.corp.example"}})
	if code != 200 || out["ok"] != true {
		t.Fatalf("apply: %d %v", code, out)
	}
	sc, _ := out["self_check"].(map[string]any)
	if sc == nil || sc["ok"] != true || sc["skipped"] == true {
		t.Fatalf("the gateway must confirm that it now serves the certificate: %v", out["self_check"])
	}
	info := out["info"].(map[string]any)
	for _, addr := range []string{x.ui, x.api} {
		if x.servedFingerprint(t, addr) != info["fingerprint_sha256"] {
			t.Fatalf("%s does not serve the applied certificate", addr)
		}
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	vc, err := tls.Dial("tcp", x.ui, &tls.Config{RootCAs: roots, ServerName: "qubesight.corp.example"})
	if err != nil {
		t.Fatalf("a browser that trusts the customer's CA must accept the chain: %v", err)
	}
	vc.Close()

	// the public certificate can be downloaded; the key never can
	code, out, h := x.admReq(t, "GET", "/tls/certificate", tlsTok, nil)
	raw, _ := out["_raw"].(string)
	if code != 200 || !strings.HasPrefix(raw, "-----BEGIN CERTIFICATE-----") || strings.Contains(raw, "PRIVATE") || h.Get("Content-Type") != "application/x-pem-file" {
		t.Fatalf("download: %d %q", code, h.Get("Content-Type"))
	}

	// rollback returns to the generated certificate, and a second rollback goes forward again
	code, out, _ = x.admReq(t, "POST", "/tls/rollback", tlsTok, nil)
	if code != 200 || x.servedFingerprint(t, x.ui) != orig {
		t.Fatalf("rollback: %d %v", code, out)
	}
	if code, _, _ = x.admReq(t, "POST", "/tls/rollback", tlsTok, nil); code != 200 || x.servedFingerprint(t, x.ui) != info["fingerprint_sha256"] {
		t.Fatalf("second rollback: %d", code)
	}

	// regenerate for new names
	code, out, _ = x.admReq(t, "POST", "/tls/regenerate", tlsTok, map[string]any{"hosts": []string{"new.example", "192.0.2.50"}})
	ri, _ := out["info"].(map[string]any)
	if code != 200 || ri == nil || !containsAny(ri["dns_names"], "new.example") || !containsAny(ri["ip_addresses"], "192.0.2.50") {
		t.Fatalf("regenerate: %d %v", code, out)
	}
	if x.m.Covers("gw.test") {
		t.Fatal("the configured host is only the default when none are given")
	}

	// CSR create / discard
	code, out, _ = x.admReq(t, "POST", "/tls/csr", tlsTok, map[string]any{"common_name": "qubesight.corp.example", "hosts": []string{"qubesight.corp.example"}, "key_type": "ecdsa-p256"})
	csr, _ := out["csr"].(map[string]any)
	if code != 200 || csr == nil || !strings.HasPrefix(csr["csr_pem"].(string), "-----BEGIN CERTIFICATE REQUEST-----") {
		t.Fatalf("csr: %d %v", code, out)
	}
	if _, o, _ := x.admReq(t, "GET", "/tls", tlsTok, nil); o["status"].(map[string]any)["pending_csr"] == nil {
		t.Fatal("the pending request is reported")
	}
	if code, _, _ = x.admReq(t, "DELETE", "/tls/csr", tlsTok, nil); code != 200 {
		t.Fatalf("discard: %d", code)
	}
	if _, o, _ := x.admReq(t, "GET", "/tls", tlsTok, nil); o["status"].(map[string]any)["pending_csr"] != nil {
		t.Fatal("the request must be gone")
	}
	if code, out, _ = x.admReq(t, "POST", "/tls/csr", tlsTok, map[string]any{"hosts": []string{}}); code != 400 || out["error"] != "csr_failed" {
		t.Fatalf("a request without names: %d %v", code, out)
	}
	if code, out, _ = x.admReq(t, "POST", "/tls/rollback", tlsTok, nil); code != 200 {
		t.Fatalf("rollback after regenerate: %d %v", code, out)
	}
}

func findingCodes(report map[string]any) map[string]bool {
	out := map[string]bool{}
	fs, _ := report["findings"].([]any)
	for _, f := range fs {
		if m, ok := f.(map[string]any); ok {
			out[fmt.Sprint(m["code"])] = true
		}
	}
	return out
}

func containsAny(v any, want string) bool {
	list, _ := v.([]any)
	for _, e := range list {
		if e == want {
			return true
		}
	}
	return false
}

func TestRollbackWithNothingToRollBackTo(t *testing.T) {
	x := startTLSGateway(t, nil)
	if code, out, _ := x.admReq(t, "POST", "/tls/rollback", tlsTok, nil); code != 409 || out["error"] != "no_previous" {
		t.Fatalf("%d %v", code, out)
	}
}

func TestManagementRequestsAreBoundedAndStrict(t *testing.T) {
	x := startTLSGateway(t, nil)
	big := `{"certificate":"` + strings.Repeat("A", 2<<20) + `"}`
	if code, out, _ := x.admReq(t, "POST", "/tls/apply", tlsTok, big); code != 413 || out["error"] != "too_large" {
		t.Fatalf("oversized body: %d %v", code, out)
	}
	// a misspelt field must not silently drop the private key
	if code, out, _ := x.admReq(t, "POST", "/tls/apply", tlsTok, `{"certificate":"x","privatekey":"y"}`); code != 400 || out["error"] != "bad_request" {
		t.Fatalf("unknown field: %d %v", code, out)
	}
	if code, _, _ := x.admReq(t, "POST", "/tls/apply", tlsTok, `{not json`); code != 400 {
		t.Fatalf("malformed JSON: %d", code)
	}
	if code, _, _ := x.admReq(t, "POST", "/tls/apply", tlsTok, `{}`); code != 422 {
		t.Fatalf("an empty apply is a validation failure: %d", code)
	}
}

func TestKeyMaterialNeverReachesTheLog(t *testing.T) {
	x := startTLSGateway(t, nil)
	chain, key, _ := customerChain(t, []string{"qubesight.corp.example"}, []net.IP{net.ParseIP("127.0.0.1")}, time.Now().Add(300*24*time.Hour))
	if code, _, _ := x.admReq(t, "POST", "/tls/apply", tlsTok, map[string]any{"certificate": chain, "private_key": key}); code != 200 {
		t.Fatalf("apply: %d", code)
	}
	otherChain, _, _ := customerChain(t, []string{"other.example"}, nil, time.Now().Add(300*24*time.Hour))
	_, _, _ = x.admReq(t, "POST", "/tls/apply", tlsTok, map[string]any{"certificate": otherChain, "private_key": key}) // key mismatch
	logs := x.logs.String()
	block, _ := pem.Decode([]byte(key))
	for _, secret := range []string{"PRIVATE KEY", key, string(block.Bytes), tlsTok, adminTok} {
		if strings.Contains(logs, secret) {
			t.Fatalf("a secret leaked into the log:\n%s", logs)
		}
	}
	if !strings.Contains(logs, "GUI certificate replaced") {
		t.Fatalf("the change itself must be logged:\n%s", logs)
	}
}

func TestShutdownStopsTheTLSListeners(t *testing.T) {
	x := startTLSGateway(t, nil)
	resp, err := x.client("gw.test").Get("https://" + x.ui + "/settings")
	if code, _, _ := body(t, resp, err); code != 200 {
		t.Fatalf("%d", code)
	}
	start := time.Now()
	x.stop(t)
	if x.serveErr != nil {
		t.Fatalf("Serve: %v", x.serveErr)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("shutdown took %s although nothing was in flight", took)
	}
	if c, err := net.DialTimeout("tcp", x.ui, 500*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("the listener must be closed")
	}
}
