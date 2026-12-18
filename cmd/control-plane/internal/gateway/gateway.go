// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package gateway is QubeSight's front door: the only container that publishes the UI and API ports. It forwards
// "/api/v1/..." to the control plane and everything else to the UI, and it can move traffic from one replica to another
// without dropping a request. That is what lets the in-app updater replace the control plane and the UI while people
// keep working: a new replica is started next to the old one, the gateway is told to prefer it (keeping the old one as a
// fallback), and the old replica is only stopped after its in-flight requests have finished.
//
// The gateway is intentionally small and changes rarely. It has no Docker access and holds no credential other than its
// own admin token (GATEWAY_ADMIN_TOKEN, known to the updater only): it faces the internet, so it must not carry anything
// that opens another service.
package gateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qubesight/control-plane/internal/gwstate"
	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// Config configures a Gateway. Zero values pick the documented defaults.
type Config struct {
	// DNS-mode upstreams (compose service names).
	UIDefault  string // default http://ui:3000
	APIDefault string // default http://control-plane:8080
	// StateFile is the updater-written upstreams document (optional).
	StateFile string
	// UpdaterURL serves the coarse public progress shown on the maintenance page (optional).
	UpdaterURL string
	// AdminToken protects the admin listener (/state). Empty disables the admin handler.
	AdminToken string
	// TLS, when set, makes the UI and API listeners serve HTTPS with its certificate (replaceable at run time) and
	// redirect plain HTTP to it. Nil keeps them plain, for a deployment that terminates TLS in front of the gateway.
	TLS *tlsmgr.Manager
	// TLSToken protects the certificate management endpoints (/tls...) on the admin listener, separately from AdminToken.
	// Empty disables them.
	TLSToken string

	// TrustedProxies are the networks of reverse proxies / TLS terminators in front of the gateway. Forwarding headers
	// (X-Forwarded-For, X-Forwarded-Proto) are only honoured when the connection comes from one of them; from anybody else
	// they are replaced by the real peer address, so a client cannot choose the address the audit trail records.
	TrustedProxies []*net.IPNet
	// MaxConns bounds concurrent client connections per public listener (default 1024; negative disables). The
	// gateway is the only public entry point and must not be exhaustible by idle connections.
	MaxConns int
	// BodyIdleTimeout ends a request whose body stops arriving (default 60s; negative disables). It is an idle time, not
	// a total duration: a multi-gigabyte upload that keeps flowing is unaffected, a stalled one cannot hold memory forever.
	BodyIdleTimeout time.Duration

	HealthInterval time.Duration // default 2s
	StatePoll      time.Duration // default 500ms
	Logger         *log.Logger
	// Transport overrides the upstream transport (tests).
	Transport http.RoundTripper
}

type target struct {
	url      *url.URL
	raw      string
	healthy  atomic.Bool
	fails    atomic.Int32
	inflight atomic.Int64
}

// newTarget creates an upstream. The DNS-mode defaults start healthy (the gateway may come up before its probes ran and
// must serve what is there); a replica pinned by the updater starts unhealthy and only counts as healthy once the
// gateway's own probe reached it. That is what makes "the gateway sees the new replica healthy" a real check, and it
// keeps traffic on the previous replica until the new one has been proven reachable from here.
func newTarget(raw string, healthy bool) (*target, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	t := &target{url: u, raw: strings.TrimRight(raw, "/")}
	t.healthy.Store(healthy)
	return t, nil
}

func (t *target) markFailed() {
	t.fails.Store(2)
	t.healthy.Store(false)
}

// pool is one logical service (UI or control plane) with its preferred and fallback replica.
type pool struct {
	name        string
	defaultURL  string
	healthPath  string
	mu          sync.RWMutex
	primary     *target
	fallback    *target
	known       map[string]*target
	pinnedState bool
}

func newPool(name, defaultURL, healthPath string) (*pool, error) {
	p := &pool{name: name, defaultURL: defaultURL, healthPath: healthPath, known: map[string]*target{}}
	if err := p.set(defaultURL, "", false); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *pool) lookup(raw string, optimistic bool) (*target, error) {
	raw = strings.TrimRight(raw, "/")
	if t, ok := p.known[raw]; ok {
		return t, nil
	}
	t, err := newTarget(raw, optimistic)
	if err != nil {
		return nil, err
	}
	p.known[raw] = t
	return t, nil
}

func (p *pool) set(primary, fallback string, pinned bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pt, err := p.lookup(primary, !pinned)
	if err != nil {
		return err
	}
	var ft *target
	if fallback != "" && strings.TrimRight(fallback, "/") != strings.TrimRight(primary, "/") {
		if ft, err = p.lookup(fallback, !pinned); err != nil {
			return err
		}
	}
	p.primary, p.fallback, p.pinnedState = pt, ft, pinned
	return nil
}

// candidates returns the replicas to try, best first. Healthy ones come first; when nothing is healthy both are
// still returned so a recovering upstream is not starved of the request that would prove it is back.
func (p *pool) candidates() []*target {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var healthy, rest []*target
	for _, t := range []*target{p.primary, p.fallback} {
		if t == nil {
			continue
		}
		if t.healthy.Load() {
			healthy = append(healthy, t)
		} else {
			rest = append(rest, t)
		}
	}
	return append(healthy, rest...)
}

func (p *pool) activeTargets() []*target {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []*target
	for _, t := range []*target{p.primary, p.fallback} {
		if t != nil {
			out = append(out, t)
		}
	}
	return out
}

// Gateway routes requests and tracks replica health.
type Gateway struct {
	cfg  Config
	logf func(format string, args ...any)

	ui, cp *pool
	rt     http.RoundTripper

	generation atomic.Int64
	appliedAt  atomic.Int64 // unix nanos
	mode       atomic.Value // string

	// bound addresses of the listeners once Serve has opened them (host:port as the kernel assigned it)
	uiBound, apiBound, adminBound atomic.Value // string

	statusMu    sync.Mutex
	statusCache []byte
	statusAt    time.Time
}

// New builds a Gateway.
func New(cfg Config) (*Gateway, error) {
	if cfg.UIDefault == "" {
		cfg.UIDefault = "http://ui:3000"
	}
	if cfg.APIDefault == "" {
		cfg.APIDefault = "http://control-plane:8080"
	}
	if cfg.HealthInterval <= 0 {
		cfg.HealthInterval = 2 * time.Second
	}
	if cfg.StatePoll <= 0 {
		cfg.StatePoll = 500 * time.Millisecond
	}
	if cfg.MaxConns == 0 {
		cfg.MaxConns = 1024
	}
	if cfg.BodyIdleTimeout == 0 {
		cfg.BodyIdleTimeout = 60 * time.Second
	}
	g := &Gateway{cfg: cfg}
	if cfg.Logger != nil {
		g.logf = cfg.Logger.Printf
	} else {
		g.logf = log.Printf
	}
	var err error
	if g.ui, err = newPool(gwstate.ServiceUI, cfg.UIDefault, "/"); err != nil {
		return nil, fmt.Errorf("ui upstream: %w", err)
	}
	if g.cp, err = newPool(gwstate.ServiceCP, cfg.APIDefault, "/healthz"); err != nil {
		return nil, fmt.Errorf("api upstream: %w", err)
	}
	g.rt = cfg.Transport
	if g.rt == nil {
		g.rt = &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConnsPerHost:   64,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: time.Second,
			DisableCompression:    true, // forward bodies exactly as the client asked for them
		}
	}
	g.mode.Store(gwstate.ModeDNS)
	return g, nil
}

// ---- handlers ----

// PublicHandler is the user-facing listener: /api/v1/* -> control plane, /_qs/* -> gateway endpoints, rest -> UI.
func (g *Gateway) PublicHandler() http.Handler {
	uiProxy := g.withBodyIdle(g.proxy(g.ui))
	apiProxy := g.withBodyIdle(g.proxy(g.cp))
	mux := http.NewServeMux()
	mux.HandleFunc("/_qs/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("/_qs/ready", g.handleReady)
	mux.HandleFunc("/_qs/status", g.handlePublicStatus)
	mux.Handle("/api/v1/", apiProxy)
	mux.Handle("/", uiProxy)
	return blockInternalAPI(mux)
}

// APIHandler is the management listener that always forwards to the control plane (what API_PORT used to expose).
func (g *Gateway) APIHandler() http.Handler { return blockInternalAPI(g.withBodyIdle(g.proxy(g.cp))) }

// isInternalAPIPath recognizes the service-to-service /api/v1/internal/* path. Case and forms such as "//", "/./" are also caught: the UI's
// /api/v1/:path* rewrite is case-insensitive, the same path could also reach the control-plane through the UI.
func isInternalAPIPath(p string) bool {
	clean := strings.ToLower(path.Clean("/" + p))
	return clean == "/api/v1/internal" || strings.HasPrefix(clean, "/api/v1/internal/")
}

// blockInternalAPI closes the service-to-service paths with 404 on the user-facing listeners (the UI and the management API). The worker and the scheduler connect to
// the control-plane directly (CONTROL_PLANE_URL=http://control-plane:8080); no component makes an internal call through the front door.
func blockInternalAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isInternalAPIPath(r.URL.Path) || (r.URL.RawPath != "" && isInternalAPIPath(r.URL.RawPath)) {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// AdminHandler exposes the routing state to the updater. It must only be reachable from the internal ops network.
func (g *Gateway) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
		if g.cfg.AdminToken == "" || !tokenOK(r, g.cfg.AdminToken) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Snapshot())
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	g.tlsRoutes(mux)
	return mux
}

func tokenOK(r *http.Request, want string) bool {
	got := r.Header.Get("X-Internal-Token")
	if got == "" {
		got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	return len(got) == len(want) && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// TargetState is one replica in the admin snapshot.
type TargetState struct {
	URL      string `json:"url"`
	Healthy  bool   `json:"healthy"`
	InFlight int64  `json:"inflight"`
}

// ServiceState is one logical service in the admin snapshot.
type ServiceState struct {
	Primary  TargetState  `json:"primary"`
	Fallback *TargetState `json:"fallback,omitempty"`
}

// Snapshot is the admin view of the routing table.
type Snapshot struct {
	Generation int64                   `json:"generation"`
	Mode       string                  `json:"mode"`
	AppliedAt  string                  `json:"applied_at,omitempty"`
	Services   map[string]ServiceState `json:"services"`
}

func (p *pool) snapshot() ServiceState {
	p.mu.RLock()
	defer p.mu.RUnlock()
	st := ServiceState{}
	if p.primary != nil {
		st.Primary = TargetState{URL: p.primary.raw, Healthy: p.primary.healthy.Load(), InFlight: p.primary.inflight.Load()}
	}
	if p.fallback != nil {
		st.Fallback = &TargetState{URL: p.fallback.raw, Healthy: p.fallback.healthy.Load(), InFlight: p.fallback.inflight.Load()}
	}
	return st
}

// Snapshot returns the current routing table.
func (g *Gateway) Snapshot() Snapshot {
	s := Snapshot{
		Generation: g.generation.Load(),
		Mode:       g.mode.Load().(string),
		Services:   map[string]ServiceState{gwstate.ServiceUI: g.ui.snapshot(), gwstate.ServiceCP: g.cp.snapshot()},
	}
	if at := g.appliedAt.Load(); at > 0 {
		s.AppliedAt = time.Unix(0, at).UTC().Format(time.RFC3339Nano)
	}
	return s
}

// ---- proxying ----

// maxReplayBody is the largest request body the gateway keeps in memory so it can be replayed on another replica.
const maxReplayBody = 64 << 10

type ctxKey struct{}

func (g *Gateway) proxy(p *pool) http.Handler {
	rp := &httputil.ReverseProxy{
		Rewrite:       g.rewrite,
		Transport:     &failoverTransport{g: g, p: p},
		FlushInterval: -1, // stream responses (SSE, exports) immediately
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// %q: the path is attacker-controlled and must not be able to forge log lines.
			g.logf("[gateway] %s upstream error for %s %q: %v", p.name, r.Method, r.URL.Path, err)
			g.unavailable(w, r)
		},
	}
	return rp
}

// rewrite builds the forwarding headers. Whatever the client claimed about itself is dropped: the control plane records
// the address it is given in its audit trail, so only the real peer (or, behind a configured trusted proxy, the client
// that proxy reports) may end up there.
func (g *Gateway) rewrite(pr *httputil.ProxyRequest) {
	peer, _, err := net.SplitHostPort(pr.In.RemoteAddr)
	if err != nil {
		peer = pr.In.RemoteAddr
	}
	inXFF := pr.In.Header.Values("X-Forwarded-For")
	inProto := pr.In.Header.Get("X-Forwarded-Proto")
	trusted := g.trusted(peer)
	for _, h := range []string{"Forwarded", "X-Real-Ip", "X-Forwarded-Port", "X-Forwarded-Server", "X-Original-Url", "X-Original-Uri", "X-Rewrite-Url"} {
		pr.Out.Header.Del(h)
	}
	pr.SetXForwarded() // X-Forwarded-For/-Host/-Proto from the real connection
	if trusted {
		pr.Out.Header.Set("X-Forwarded-For", g.clientBehindProxies(inXFF, peer))
		if inProto == "https" || inProto == "http" {
			pr.Out.Header.Set("X-Forwarded-Proto", inProto)
		}
	}
	// X-Real-IP is always ours too: the same single address as X-Forwarded-For, never what the client sent.
	if client := pr.Out.Header.Get("X-Forwarded-For"); client != "" {
		pr.Out.Header.Set("X-Real-Ip", client)
	}
}

func (g *Gateway) trusted(host string) bool {
	if len(g.cfg.TrustedProxies) == 0 {
		return false
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	for _, n := range g.cfg.TrustedProxies {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// clientBehindProxies walks the X-Forwarded-For chain from the right (the proxy nearest to us) and returns the first
// address that is not itself a trusted proxy: the last hop we cannot vouch for is the client. Anything the client wrote
// further left is never consulted, so it cannot be spoofed past an honest proxy.
func (g *Gateway) clientBehindProxies(xff []string, peer string) string {
	var chain []string
	for _, v := range xff {
		for _, tok := range strings.Split(v, ",") {
			if tok = strings.TrimSpace(tok); tok != "" {
				chain = append(chain, tok)
			}
		}
	}
	client := peer
	for i := len(chain) - 1; i >= 0; i-- {
		ip := net.ParseIP(chain[i])
		if ip == nil {
			break
		}
		client = ip.String()
		if !g.trusted(client) {
			break
		}
	}
	return client
}

// withBodyIdle ends a request whose body has stopped arriving. The deadline is re-armed on every read, so only a stall
// (not a slow but steady upload) trips it.
func (g *Gateway) withBodyIdle(next http.Handler) http.Handler {
	idle := g.cfg.BodyIdleTimeout
	if idle <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = &idleBody{ReadCloser: r.Body, rc: http.NewResponseController(w), idle: idle}
		}
		next.ServeHTTP(w, r)
	})
}

type idleBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	idle time.Duration
}

func (b *idleBody) Read(p []byte) (int, error) {
	_ = b.rc.SetReadDeadline(time.Now().Add(b.idle))
	return b.ReadCloser.Read(p)
}

// failoverTransport sends each request to the best replica and, when it cannot even connect, to the next one.
type failoverTransport struct {
	g *Gateway
	p *pool
}

func (t *failoverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cands := t.p.candidates()
	if len(cands) == 0 {
		return nil, errors.New("no upstream configured")
	}

	// A connection failure leaves the request body untouched, but http.Transport closes it, so a retry needs a
	// replayable copy. Only small bodies are buffered (what a client has not sent yet costs nothing, but what is buffered
	// sits in memory per connection); larger streams, uploads included, get a single attempt on the best replica.
	var replay []byte
	canRetry := req.Body == nil || req.Body == http.NoBody
	if !canRetry && req.ContentLength > 0 && req.ContentLength <= maxReplayBody {
		buf, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		replay, canRetry = buf, true
	}

	var lastErr error
	for i, c := range cands {
		out := req.Clone(req.Context())
		out.URL.Scheme, out.URL.Host = c.url.Scheme, c.url.Host
		if replay != nil {
			out.Body = io.NopCloser(bytes.NewReader(replay))
		}
		c.inflight.Add(1)
		resp, err := t.g.rt.RoundTrip(out)
		if err != nil {
			c.inflight.Add(-1)
			if isDialError(err) {
				c.markFailed()
				lastErr = err
				if canRetry && i < len(cands)-1 {
					continue
				}
			}
			return nil, err
		}
		resp.Body = trackBody(resp, c)
		return resp, nil
	}
	return nil, lastErr
}

func isDialError(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

type trackedBody struct {
	io.ReadCloser
	t    *target
	once sync.Once
}

func (b *trackedBody) Close() error {
	b.once.Do(func() { b.t.inflight.Add(-1) })
	return b.ReadCloser.Close()
}

// trackedUpgrade keeps the Write side of upgraded (101) connections so WebSocket proxying keeps working.
type trackedUpgrade struct {
	io.ReadWriteCloser
	t    *target
	once sync.Once
}

func (b *trackedUpgrade) Close() error {
	b.once.Do(func() { b.t.inflight.Add(-1) })
	return b.ReadWriteCloser.Close()
}

func trackBody(resp *http.Response, t *target) io.ReadCloser {
	if resp.StatusCode == http.StatusSwitchingProtocols {
		if rwc, ok := resp.Body.(io.ReadWriteCloser); ok {
			return &trackedUpgrade{ReadWriteCloser: rwc, t: t}
		}
	}
	return &trackedBody{ReadCloser: resp.Body, t: t}
}

// ---- maintenance page and public status ----

func (g *Gateway) unavailable(w http.ResponseWriter, r *http.Request) {
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, maintenancePage)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "5")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":"upstream_unavailable","message":"Servis kısa süreliğine kullanılamıyor / Service temporarily unavailable"}`)
}

// handlePublicStatus relays the updater's coarse progress (no versions, no hostnames) so a browser can keep showing
// "updating" even when the API itself is between replicas.
func (g *Gateway) handlePublicStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	g.statusMu.Lock()
	defer g.statusMu.Unlock()
	if time.Since(g.statusAt) > time.Second {
		g.statusCache = g.fetchStatus(r.Context())
		g.statusAt = time.Now()
	}
	_, _ = w.Write(g.statusCache)
}

func (g *Gateway) fetchStatus(ctx context.Context) []byte {
	unknown := []byte(`{"state":"unknown"}`)
	if g.cfg.UpdaterURL == "" {
		return unknown
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(g.cfg.UpdaterURL, "/")+"/public/status", nil)
	if err != nil {
		return unknown
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return unknown
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err != nil || resp.StatusCode != http.StatusOK || !json.Valid(body) {
		return unknown
	}
	return body
}

// ---- background: state file and health ----

// Run watches the state file and probes replicas until ctx ends.
func (g *Gateway) Run(ctx context.Context) {
	g.reloadState()
	go g.watchState(ctx)
	g.healthLoop(ctx)
}

func (g *Gateway) watchState(ctx context.Context) {
	if g.cfg.StateFile == "" {
		return
	}
	t := time.NewTicker(g.cfg.StatePoll)
	defer t.Stop()
	var lastMod time.Time
	var lastSize int64 = -1
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			info, err := os.Stat(g.cfg.StateFile)
			if err != nil {
				if os.IsNotExist(err) && g.generation.Load() != 0 {
					// File removed: fall back to DNS mode.
					g.applyDNS(0)
					lastSize = -1
				}
				continue
			}
			if info.ModTime().Equal(lastMod) && info.Size() == lastSize {
				continue
			}
			lastMod, lastSize = info.ModTime(), info.Size()
			g.reloadState()
		}
	}
}

func (g *Gateway) applyDNS(gen int64) {
	if err := g.ui.set(g.cfg.UIDefault, "", false); err != nil {
		g.logf("[gateway] ui default: %v", err)
	}
	if err := g.cp.set(g.cfg.APIDefault, "", false); err != nil {
		g.logf("[gateway] api default: %v", err)
	}
	g.mode.Store(gwstate.ModeDNS)
	g.generation.Store(gen)
	g.appliedAt.Store(time.Now().UnixNano())
}

func (g *Gateway) reloadState() {
	if g.cfg.StateFile == "" {
		return
	}
	f, err := gwstate.Read(g.cfg.StateFile)
	if err != nil {
		// Keep the last good routing table; a half-written or invalid file must never blackhole traffic.
		g.logf("[gateway] state file ignored: %v", err)
		return
	}
	if f.Generation == g.generation.Load() && f.Mode == g.mode.Load().(string) {
		return
	}
	if f.Mode != gwstate.ModePinned {
		g.applyDNS(f.Generation)
		g.logf("[gateway] routing: dns mode (generation %d)", f.Generation)
		return
	}
	for name, p := range map[string]*pool{gwstate.ServiceUI: g.ui, gwstate.ServiceCP: g.cp} {
		u, ok := f.Services[name]
		if !ok {
			def := g.cfg.UIDefault
			if name == gwstate.ServiceCP {
				def = g.cfg.APIDefault
			}
			u = gwstate.Upstream{Primary: def}
		}
		if err := p.set(u.Primary, u.Fallback, true); err != nil {
			g.logf("[gateway] %s upstream %q rejected: %v", name, u.Primary, err)
			return
		}
	}
	g.mode.Store(gwstate.ModePinned)
	g.generation.Store(f.Generation)
	g.appliedAt.Store(time.Now().UnixNano())
	g.logf("[gateway] routing: pinned (generation %d)", f.Generation)
}

func (g *Gateway) healthLoop(ctx context.Context) {
	g.probeAll(ctx)
	t := time.NewTicker(g.cfg.HealthInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.probeAll(ctx)
		}
	}
}

func (g *Gateway) probeAll(ctx context.Context) {
	var wg sync.WaitGroup
	for _, p := range []*pool{g.ui, g.cp} {
		for _, tg := range p.activeTargets() {
			wg.Add(1)
			go func(p *pool, tg *target) {
				defer wg.Done()
				g.probe(ctx, p, tg)
			}(p, tg)
		}
	}
	wg.Wait()
}

func (g *Gateway) probe(ctx context.Context, p *pool, t *target) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	u := *t.url
	u.Path = p.healthPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return
	}
	resp, err := g.rt.RoundTrip(req)
	ok := err == nil && resp.StatusCode < 500
	if resp != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
	}
	if ok {
		t.fails.Store(0)
		t.healthy.Store(true)
		return
	}
	if t.fails.Add(1) >= 2 {
		t.healthy.Store(false)
	}
}

// Addrs returns the addresses the listeners are bound to (empty until Serve has opened them). With a ":0" address in the
// configuration this is how a caller learns the port.
func (g *Gateway) Addrs() (ui, api, admin string) {
	ui, _ = g.uiBound.Load().(string)
	api, _ = g.apiBound.Load().(string)
	admin, _ = g.adminBound.Load().(string)
	return
}

// Serve runs the listeners until ctx is cancelled, then drains them. When a TLS manager is configured, the UI and API
// listeners serve HTTPS (and redirect plain HTTP); the admin listener stays plain because it is only reachable on the
// internal ops network.
func (g *Gateway) Serve(ctx context.Context, uiAddr, apiAddr, adminAddr string) error {
	servers := []*http.Server{}
	errc := make(chan error, 3)
	start := func(addr string, h http.Handler, limit int, public bool, bound *atomic.Value) error {
		if addr == "" {
			return nil
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return err
		}
		bound.Store(ln.Addr().String())
		ln = limitListener(ln, limit)
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 120 * time.Second}
		if public && g.cfg.TLS != nil {
			ln = tlsmgr.NewSniffListener(ln, g.cfg.TLS.TLSConfig())
			srv.Handler = g.requireTLS(h)
			srv.ErrorLog = tlsmgr.HTTPErrorLog(g.logf)
		}
		servers = append(servers, srv)
		go func() { errc <- srv.Serve(ln) }()
		return nil
	}
	if err := start(uiAddr, g.PublicHandler(), g.cfg.MaxConns, true, &g.uiBound); err != nil {
		return err
	}
	if err := start(apiAddr, g.APIHandler(), g.cfg.MaxConns, true, &g.apiBound); err != nil {
		return err
	}
	if g.cfg.AdminToken != "" || g.cfg.TLSToken != "" {
		if err := start(adminAddr, g.AdminHandler(), 0, false, &g.adminBound); err != nil {
			return err
		}
	}
	go g.Run(ctx)
	if g.cfg.TLS != nil {
		go g.cfg.TLS.Maintain(ctx, time.Hour)
	}
	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(shutdownCtx)
	}
	return nil
}

// ---- connection limit ----

// limitListener caps the number of simultaneously open connections: Accept waits for a free slot, so surplus clients
// queue in the kernel's backlog instead of each costing the process memory.
func limitListener(l net.Listener, n int) net.Listener {
	if n <= 0 {
		return l
	}
	return &limitedListener{Listener: l, sem: make(chan struct{}, n)}
}

type limitedListener struct {
	net.Listener
	sem chan struct{}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	l.sem <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitedConn{Conn: c, release: sync.OnceFunc(func() { <-l.sem })}, nil
}

type limitedConn struct {
	net.Conn
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}
