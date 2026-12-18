// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/gwstate"
)

// replica is a fake UI/API replica that identifies itself in every response.
func replica(t *testing.T, name string, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if r.URL.Path == "/healthz" {
			_, _ = io.WriteString(w, "ok")
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Replica", name)
		w.Header().Set("X-Seen-XFF", r.Header.Get("X-Forwarded-For"))
		w.Header().Set("X-Seen-Proto", r.Header.Get("X-Forwarded-Proto"))
		w.Header().Set("X-Seen-Real-Ip", r.Header.Get("X-Real-Ip"))
		w.Header().Set("X-Seen-Port", r.Header.Get("X-Forwarded-Port"))
		w.Header().Set("X-Seen-Orig-Url", r.Header.Get("X-Original-Url"))
		w.Header().Set("X-Seen-Forwarded", r.Header.Get("Forwarded"))
		_, _ = fmt.Fprintf(w, "%s %s %s body=%s", name, r.Method, r.URL.Path, string(body))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newGW(t *testing.T, ui, api string, stateFile, updaterURL string) (*Gateway, *httptest.Server, context.CancelFunc) {
	t.Helper()
	return newGWCfg(t, Config{UIDefault: ui, APIDefault: api, StateFile: stateFile, UpdaterURL: updaterURL})
}

func newGWCfg(t *testing.T, cfg Config) (*Gateway, *httptest.Server, context.CancelFunc) {
	t.Helper()
	cfg.AdminToken = "tok-123"
	cfg.HealthInterval, cfg.StatePoll = 30*time.Millisecond, 15*time.Millisecond
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go g.Run(ctx)
	srv := httptest.NewServer(g.PublicHandler())
	t.Cleanup(func() { cancel(); srv.Close() })
	return g, srv, cancel
}

func get(t *testing.T, url string, hdr ...string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestRouting_APIvsUI(t *testing.T) {
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	_, srv, _ := newGW(t, ui.URL, api.URL, "", "")
	if _, body, _ := get(t, srv.URL+"/api/v1/system/capabilities"); !strings.HasPrefix(body, "api GET /api/v1/system/capabilities") {
		t.Fatalf("/api/v1 must reach the control plane, got %q", body)
	}
	if _, body, _ := get(t, srv.URL+"/settings"); !strings.HasPrefix(body, "ui GET /settings") {
		t.Fatalf("pages must reach the UI, got %q", body)
	}
	// a non-v1 /api path is not the control plane's; it stays with the UI
	if _, body, _ := get(t, srv.URL+"/api/not-v1"); !strings.HasPrefix(body, "ui ") {
		t.Fatalf("non-v1 /api paths belong to the UI, got %q", body)
	}
	if code, body, _ := get(t, srv.URL+"/_qs/healthz"); code != 200 || !strings.Contains(body, "ok") {
		t.Fatalf("gateway health endpoint: %d %q", code, body)
	}
}

func TestForwardedForCannotBeSpoofed(t *testing.T) {
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	_, srv, _ := newGW(t, ui.URL, api.URL, "", "")
	_, _, h := get(t, srv.URL+"/api/v1/x", "X-Forwarded-For", "6.6.6.6")
	if seen := h.Get("X-Seen-XFF"); seen == "" || strings.Contains(seen, "6.6.6.6") {
		t.Fatalf("client-supplied X-Forwarded-For must be replaced by the real peer, upstream saw %q", seen)
	}
}

func TestPinnedSwitchAndFailover(t *testing.T) {
	ui := replica(t, "ui", nil)
	oldCP, newCP := replica(t, "cp-old", nil), replica(t, "cp-new", nil)
	state := filepath.Join(t.TempDir(), "upstreams.json")
	g, srv, _ := newGW(t, ui.URL, oldCP.URL, state, "")

	if _, body, _ := get(t, srv.URL+"/api/v1/a"); !strings.HasPrefix(body, "cp-old") {
		t.Fatalf("DNS-mode default must serve the old replica, got %q", body)
	}

	// switch: new replica primary, old one fallback
	f, err := gwstate.Write(state, gwstate.File{Mode: gwstate.ModePinned, Services: map[string]gwstate.Upstream{
		gwstate.ServiceCP: {Primary: newCP.URL, Fallback: oldCP.URL},
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "generation applied", func() bool { return g.Snapshot().Generation == f.Generation })
	// a pinned replica counts as healthy only after the gateway's own probe reached it; until then the previous one serves
	waitFor(t, "new primary probed healthy", func() bool {
		st := g.Snapshot().Services[gwstate.ServiceCP]
		return st.Primary.URL == newCP.URL && st.Primary.Healthy
	})
	for i := 0; i < 5; i++ {
		if _, body, _ := get(t, srv.URL+"/api/v1/b"); !strings.HasPrefix(body, "cp-new") {
			t.Fatalf("after the switch traffic must go to the new replica, got %q", body)
		}
	}
	snap := g.Snapshot()
	if snap.Mode != gwstate.ModePinned || snap.Services[gwstate.ServiceCP].Primary.URL != newCP.URL || snap.Services[gwstate.ServiceCP].Fallback == nil {
		t.Fatalf("snapshot does not reflect the pinned routing: %+v", snap)
	}

	// the new replica dies: GET and small POST requests must transparently reach the fallback
	newCP.Close()
	if code, body, _ := get(t, srv.URL+"/api/v1/c"); code != 200 || !strings.HasPrefix(body, "cp-old") {
		t.Fatalf("GET must fail over to the previous replica, got %d %q", code, body)
	}
	resp, err := http.Post(srv.URL+"/api/v1/d", "application/json", strings.NewReader(`{"k":"v"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "cp-old POST /api/v1/d body={\"k\":\"v\"}") {
		t.Fatalf("POST body must survive the failover intact, got %d %q", resp.StatusCode, b)
	}
}

func TestInvalidStateFileKeepsLastGoodRouting(t *testing.T) {
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	state := filepath.Join(t.TempDir(), "upstreams.json")
	g, srv, _ := newGW(t, ui.URL, api.URL, state, "")
	other := replica(t, "other", nil)
	f, _ := gwstate.Write(state, gwstate.File{Mode: gwstate.ModePinned, Services: map[string]gwstate.Upstream{gwstate.ServiceCP: {Primary: other.URL}}})
	waitFor(t, "pinned", func() bool { return g.Snapshot().Generation == f.Generation })

	if err := os.WriteFile(state, []byte(`{"mode":"pinned","services":{"control-plane":{"primary":"file:///etc/passwd"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	if _, body, _ := get(t, srv.URL+"/api/v1/x"); !strings.HasPrefix(body, "other") {
		t.Fatalf("a malformed state file must not change routing, got %q", body)
	}
	// non-http schemes are refused at validation
	if _, err := gwstate.Write(state, gwstate.File{Mode: gwstate.ModePinned, Services: map[string]gwstate.Upstream{gwstate.ServiceCP: {Primary: "file:///etc/passwd"}}}); err == nil {
		t.Fatal("gwstate must refuse non-http upstreams")
	}
	// removing the file returns to DNS-mode defaults
	_ = os.Remove(state)
	waitFor(t, "dns mode", func() bool { return g.Snapshot().Mode == gwstate.ModeDNS })
	if _, body, _ := get(t, srv.URL+"/api/v1/x"); !strings.HasPrefix(body, "api") {
		t.Fatalf("without a state file traffic must return to the default upstream, got %q", body)
	}
}

func TestInFlightTrackingForDrain(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		<-release
		_, _ = io.WriteString(w, "done")
	}))
	defer slow.Close()
	ui := replica(t, "ui", nil)
	g, srv, _ := newGW(t, ui.URL, slow.URL, "", "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		get(t, srv.URL+"/api/v1/slow")
	}()
	waitFor(t, "in-flight request visible", func() bool { return g.Snapshot().Services[gwstate.ServiceCP].Primary.InFlight == 1 })
	close(release)
	<-done
	waitFor(t, "in-flight back to zero", func() bool { return g.Snapshot().Services[gwstate.ServiceCP].Primary.InFlight == 0 })
}

func TestUnavailablePages(t *testing.T) {
	_, srv, _ := newGW(t, "http://127.0.0.1:1", "http://127.0.0.1:1", "", "")
	code, body, h := get(t, srv.URL+"/settings", "Accept", "text/html,application/xhtml+xml")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "/_qs/status") || !strings.Contains(h.Get("Content-Type"), "text/html") {
		t.Fatalf("browsers need a self-refreshing maintenance page, got %d %q", code, body)
	}
	code, body, h = get(t, srv.URL+"/api/v1/x", "Accept", "application/json")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "upstream_unavailable") || !strings.Contains(h.Get("Content-Type"), "json") {
		t.Fatalf("API clients need a JSON 503, got %d %q", code, body)
	}
}

func TestPublicStatusRelay(t *testing.T) {
	upd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/public/status" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"state":"running","pct":42}`)
	}))
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	_, srv, _ := newGW(t, ui.URL, api.URL, "", upd.URL)
	code, body, _ := get(t, srv.URL+"/_qs/status")
	if code != 200 || !strings.Contains(body, `"pct":42`) {
		t.Fatalf("status relay failed: %d %q", code, body)
	}
	upd.Close()
	time.Sleep(1100 * time.Millisecond) // cache TTL
	if _, body, _ := get(t, srv.URL+"/_qs/status"); !strings.Contains(body, `"unknown"`) {
		t.Fatalf("an unreachable updater must degrade to unknown, got %q", body)
	}
}

func TestAdminStateRequiresToken(t *testing.T) {
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	g, _, _ := newGW(t, ui.URL, api.URL, "", "")
	admin := httptest.NewServer(g.AdminHandler())
	defer admin.Close()
	if code, _, _ := get(t, admin.URL+"/state"); code != http.StatusUnauthorized {
		t.Fatalf("admin state without token: %d", code)
	}
	if code, _, _ := get(t, admin.URL+"/state", "X-Internal-Token", "wrong-tok"); code != http.StatusUnauthorized {
		t.Fatalf("admin state with wrong token: %d", code)
	}
	code, body, _ := get(t, admin.URL+"/state", "X-Internal-Token", "tok-123")
	var snap Snapshot
	if code != 200 || json.Unmarshal([]byte(body), &snap) != nil || snap.Services[gwstate.ServiceCP].Primary.URL != api.URL {
		t.Fatalf("admin state with token: %d %q", code, body)
	}
}

func TestStreamingIsNotBuffered(t *testing.T) {
	gate := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-gate
		_, _ = io.WriteString(w, "data: second\n\n")
	}))
	defer up.Close()
	ui := replica(t, "ui", nil)
	_, srv, _ := newGW(t, ui.URL, up.URL, "", "")
	resp, err := http.Get(srv.URL + "/api/v1/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 64)
	resp.Body.(io.Reader).Read(buf) // blocks until the first event is delivered
	if !strings.Contains(string(buf), "first") {
		t.Fatalf("first SSE event must be forwarded before the response ends, got %q", string(buf))
	}
	close(gate)
}

func TestUploadBodiesAreStreamed(t *testing.T) {
	var got atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		n, _ := io.Copy(io.Discard, r.Body)
		got.Store(n)
		_, _ = io.WriteString(w, "ok")
	}))
	defer up.Close()
	ui := replica(t, "ui", nil)
	_, srv, _ := newGW(t, ui.URL, up.URL, "", "")
	payload := strings.NewReader(strings.Repeat("x", 5<<20))
	resp, err := http.Post(srv.URL+"/api/v1/upload", "application/octet-stream", payload)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("large upload failed: %v %v", err, resp)
	}
	resp.Body.Close()
	if got.Load() != 5<<20 {
		t.Fatalf("upstream received %d bytes, want %d", got.Load(), 5<<20)
	}
}

// ---- hardening ----

func TestPinnedReplicaIsHealthyOnlyAfterTheGatewayProbedIt(t *testing.T) {
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	state := filepath.Join(t.TempDir(), "upstreams.json")
	g, srv, _ := newGW(t, ui.URL, api.URL, state, "")

	// a replica nobody can reach must never be reported healthy by the gateway, however long it is pinned
	f, _ := gwstate.Write(state, gwstate.File{Mode: gwstate.ModePinned, Services: map[string]gwstate.Upstream{
		gwstate.ServiceCP: {Primary: "http://127.0.0.1:1", Fallback: api.URL},
	}})
	waitFor(t, "applied", func() bool { return g.Snapshot().Generation == f.Generation })
	if st := g.Snapshot().Services[gwstate.ServiceCP]; st.Primary.Healthy {
		t.Fatalf("an unprobed pinned primary must not count as healthy: %+v", st)
	}
	time.Sleep(150 * time.Millisecond) // several probe rounds
	if st := g.Snapshot().Services[gwstate.ServiceCP]; st.Primary.Healthy {
		t.Fatalf("an unreachable pinned primary must stay unhealthy: %+v", st)
	}
	// while it is unhealthy the previous replica serves: pinning cannot take the service down
	if _, body, _ := get(t, srv.URL+"/api/v1/x"); !strings.HasPrefix(body, "api") {
		t.Fatalf("traffic must stay on the healthy fallback, got %q", body)
	}
	// a reachable one turns healthy once probed
	good := replica(t, "good", nil)
	f2, _ := gwstate.Write(state, gwstate.File{Mode: gwstate.ModePinned, Services: map[string]gwstate.Upstream{gwstate.ServiceCP: {Primary: good.URL}}})
	waitFor(t, "applied", func() bool { return g.Snapshot().Generation == f2.Generation })
	waitFor(t, "probe marks the reachable replica healthy", func() bool { return g.Snapshot().Services[gwstate.ServiceCP].Primary.Healthy })
}

func TestForwardingHeadersAreSanitized(t *testing.T) {
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	_, srv, _ := newGW(t, ui.URL, api.URL, "", "")
	_, _, h := get(t, srv.URL+"/api/v1/x",
		"X-Forwarded-For", "6.6.6.6", "X-Forwarded-Proto", "https", "X-Real-Ip", "7.7.7.7", "X-Forwarded-Port", "443",
		"X-Original-Url", "/admin", "Forwarded", "for=8.8.8.8;proto=https")
	if h.Get("X-Seen-Xff") == "" || strings.Contains(h.Get("X-Seen-Xff"), "6.6.6.6") {
		t.Fatalf("X-Forwarded-For must be the real peer, upstream saw %q", h.Get("X-Seen-Xff"))
	}
	if h.Get("X-Seen-Proto") != "http" {
		t.Fatalf("an untrusted client cannot claim https, upstream saw %q", h.Get("X-Seen-Proto"))
	}
	// X-Real-IP is rewritten to the real peer (the same address as X-Forwarded-For), never the client's 7.7.7.7.
	if real := h.Get("X-Seen-Real-Ip"); real != h.Get("X-Seen-Xff") || real != "127.0.0.1" {
		t.Fatalf("X-Real-IP must be the real peer, upstream saw %q (xff %q)", real, h.Get("X-Seen-Xff"))
	}
	for _, name := range []string{"X-Seen-Port", "X-Seen-Orig-Url", "X-Seen-Forwarded"} {
		if v := h.Get(name); v != "" {
			t.Fatalf("a client-supplied header leaked through the gateway (%s = %q)", name, v)
		}
	}
}

func TestTrustedProxyForwardingIsHonoured(t *testing.T) {
	ui, api := replica(t, "ui", nil), replica(t, "api", nil)
	_, loopbackNet, _ := net.ParseCIDR("127.0.0.0/8")
	_, proxyNet, _ := net.ParseCIDR("10.9.0.0/16")
	_, srv, _ := newGWCfg(t, Config{UIDefault: ui.URL, APIDefault: api.URL, TrustedProxies: []*net.IPNet{loopbackNet, proxyNet}})

	// The connection comes from a trusted proxy (127.0.0.1): the chain is read from the right, skipping trusted hops, so
	// what the client typed on the far left is ignored and the real client address survives for the audit trail.
	_, _, h := get(t, srv.URL+"/api/v1/x", "X-Forwarded-For", "6.6.6.6, 203.0.113.9, 10.9.1.1", "X-Forwarded-Proto", "https")
	if h.Get("X-Seen-Xff") != "203.0.113.9" || h.Get("X-Seen-Real-Ip") != "203.0.113.9" {
		t.Fatalf("expected the client behind the trusted proxies, upstream saw %q / X-Real-IP %q", h.Get("X-Seen-Xff"), h.Get("X-Seen-Real-Ip"))
	}
	if h.Get("X-Seen-Proto") != "https" {
		t.Fatalf("a trusted TLS terminator's X-Forwarded-Proto must be kept, upstream saw %q", h.Get("X-Seen-Proto"))
	}
	// junk in the chain stops the walk instead of being forwarded
	_, _, h = get(t, srv.URL+"/api/v1/x", "X-Forwarded-For", "evil, 203.0.113.9")
	if h.Get("X-Seen-Xff") != "203.0.113.9" {
		t.Fatalf("an unparseable entry must not be trusted, upstream saw %q", h.Get("X-Seen-Xff"))
	}
	// no header at all: the proxy itself is the client
	_, _, h = get(t, srv.URL+"/api/v1/x")
	if h.Get("X-Seen-Xff") != "127.0.0.1" {
		t.Fatalf("without a chain the peer is the client, upstream saw %q", h.Get("X-Seen-Xff"))
	}
	// protocol values other than http/https are never forwarded
	_, _, h = get(t, srv.URL+"/api/v1/x", "X-Forwarded-Proto", "javascript")
	if h.Get("X-Seen-Proto") != "http" {
		t.Fatalf("only http/https may be forwarded, upstream saw %q", h.Get("X-Seen-Proto"))
	}
}

// A client that declares a body and then stops sending must not hold a connection and its buffer forever.
func TestStalledRequestBodyIsCutOff(t *testing.T) {
	var reached atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		reached.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer up.Close()
	ui := replica(t, "ui", nil)
	_, srv, _ := newGWCfg(t, Config{UIDefault: ui.URL, APIDefault: up.URL, BodyIdleTimeout: 250 * time.Millisecond})

	for _, declared := range []int{2000, 4 << 20} { // buffered (small) and streamed (large) bodies
		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(conn, "POST /api/v1/x HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\nContent-Type: application/octet-stream\r\n\r\nabc", declared)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		start := time.Now()
		buf := make([]byte, 1024)
		_, rerr := conn.Read(buf) // an error response or a closed connection - but it must arrive, not hang
		conn.Close()
		if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
			t.Fatalf("declared %d bytes, sent 3: the gateway kept waiting for %s", declared, time.Since(start))
		}
	}
}

func TestConnectionLimitQueuesSurplusClients(t *testing.T) {
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := limitListener(inner, 2)
	defer ln.Close()
	accepted := make(chan net.Conn, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	var clients []net.Conn
	for i := 0; i < 3; i++ {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
		defer c.Close()
	}
	var held []net.Conn
	for i := 0; i < 2; i++ {
		select {
		case c := <-accepted:
			held = append(held, c)
		case <-time.After(2 * time.Second):
			t.Fatal("the first two connections must be accepted")
		}
	}
	select {
	case <-accepted:
		t.Fatal("a third connection was accepted although the limit is 2")
	case <-time.After(200 * time.Millisecond):
	}
	_ = held[0].Close() // frees a slot
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("the queued connection must be accepted once a slot is free")
	}
	_ = clients
}
