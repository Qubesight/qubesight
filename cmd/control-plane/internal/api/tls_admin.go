// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// GUI certificate management ("Settings -> GUI Certificate"): the control plane authenticates the operator, applies RBAC
// (administrators only), records every change in the self-audit trail (never with key material), and forwards the request
// to the gateway's management endpoint. On a single server the certificate and its private key live only in the gateway's
// own volume and the control plane relays an uploaded key once and keeps nothing. In an HA cluster the GUI certificate is
// one for the whole cluster: the active certificate is also kept in PostgreSQL (key encrypted with the server key) and every
// node's control plane installs it on its own gateway (tls_cluster.go).

const tlsBodyMax = 1 << 20

var tlsHostTokenRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,253}$`)

// gatewayTLSToken is the secret the gateway accepts for certificate management (GATEWAY_TLS_TOKEN or ..._FILE). It is
// separate from INTERNAL_API_TOKEN (which the worker also holds) and from the updater's GATEWAY_ADMIN_TOKEN.
func gatewayTLSToken() string {
	if t := strings.TrimSpace(os.Getenv("GATEWAY_TLS_TOKEN")); t != "" {
		return t
	}
	if f := os.Getenv("GATEWAY_TLS_TOKEN_FILE"); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

type tlsAdmin struct {
	a      *Assurance
	base   string
	token  string
	client *http.Client
	// audit records one change; replaceable in tests.
	audit func(r *http.Request, action, outcome, target string, details map[string]any)

	// Cluster certificate (tls_cluster.go). store/spec nil: single-server behaviour (no PostgreSQL, or tests).
	mu               sync.Mutex // queues certificate changes on this node's front door (administrator + sync)
	gw               guiGateway
	tlsClusterFields            // cluster certificate store and cluster definition reader (tls_cluster_ee.go); empty in the Community build
	ca               guiCAStore // the installation's root certificate (tls_productca.go); nil: old behaviour
	nodeName         string
	now              func() time.Time
}

func newTLSAdmin(a *Assurance) *tlsAdmin {
	t := &tlsAdmin{
		a:     a,
		base:  strings.TrimRight(strings.TrimSpace(os.Getenv("GATEWAY_TLS_URL")), "/"),
		token: gatewayTLSToken(),
		client: &http.Client{
			Timeout:   25 * time.Second,
			Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext, MaxIdleConnsPerHost: 2, DisableCompression: true},
		},
	}
	t.audit = t.defaultAudit
	t.gw, t.now, t.nodeName = t, time.Now, nodeNameFromEnv()
	if a != nil && a.GM != nil {
		gm := a.GM
		t.ca = pgGUICAStore{db: gm.getDB}
		t.initClusterStore(gm)
	}
	return t
}

// StartTLSAdmin installs the GUI certificate API and starts the cluster certificate sync (every node's control plane keeps its own
// gateway on the cluster-wide certificate; on a single server the loop does nothing). The API lives under /api/v1/admin/tls:
// everything below /api/v1/admin/ is administrator-only in auth.Decide as well; RequireRole is the second lock.
func (a *Assurance) StartTLSAdmin(ctx context.Context, mux *http.ServeMux, every time.Duration) {
	t := newTLSAdmin(a)
	t.register(mux)
	t.startSync(ctx, every)
}

func (t *tlsAdmin) register(mux *http.ServeMux) {
	admin := func(h http.HandlerFunc) http.Handler { return auth.RequireRole(auth.RoleAdmin)(h) }
	mux.Handle("GET /api/v1/admin/tls", admin(t.status))
	mux.Handle("GET /api/v1/admin/tls/certificate", admin(t.certificate))
	mux.Handle("POST /api/v1/admin/tls/validate", admin(t.validate))
	mux.Handle("POST /api/v1/admin/tls/apply", admin(t.apply))
	mux.Handle("POST /api/v1/admin/tls/regenerate", admin(t.regenerate))
	mux.Handle("POST /api/v1/admin/tls/rollback", admin(t.rollback))
	mux.Handle("POST /api/v1/admin/tls/csr", admin(t.createCSR))
	mux.Handle("DELETE /api/v1/admin/tls/csr", admin(t.discardCSR))
	mux.HandleFunc("GET /api/v1/tls/ca.crt", t.downloadCA) // unauthenticated (auth.IsPublicEndpoint): the root certificate is not secret
}

type tlsError struct {
	Code    string `json:"error"`
	Message string `json:"message"`
}

var errTLSRejected = errors.New("the gateway rejected the control plane's certificate-management token")

func (t *tlsAdmin) configured() bool { return t.base != "" && t.token != "" }

func (t *tlsAdmin) unavailable(w http.ResponseWriter, err error) {
	code, msg := "tls_gateway_unavailable", "ön kapıya ulaşılamıyor / the gateway is not reachable"
	switch {
	case !t.configured():
		code, msg = "tls_not_configured", "bu kurulumda sertifika yönetimi yapılandırılmamış (GATEWAY_TLS_TOKEN) / certificate management is not configured on this installation"
	case errors.Is(err, errTLSRejected):
		code, msg = "tls_service_rejected", "ön kapı yönetim belirtecini reddetti (GATEWAY_TLS_TOKEN iki serviste farklı) / the gateway rejected the management token"
	}
	// the cause (hostnames, sockets) stays in the logs, not in the response; a 503 (not 401) so the UI does not log the operator out
	writeJSON(w, http.StatusServiceUnavailable, tlsError{Code: code, Message: msg})
}

func (t *tlsAdmin) do(ctx context.Context, method, path string, payload []byte) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		body = strings.NewReader(string(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, t.base+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set(auth.HeaderInternalToken, t.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		log.Printf("[tls] the gateway rejected the control plane's management token (GATEWAY_TLS_TOKEN mismatch?)")
		return 0, nil, errTLSRejected
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, data, err
}

func relayJSON(w http.ResponseWriter, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// requestHost is the host name or address the administrator used to reach the UI (the gateway reports the client's Host
// header as X-Forwarded-Host). It only decides which names the certificate should be checked against, so a spoofed value
// can do no more than produce a warning; it is still reduced to plain host-name characters.
func requestHost(r *http.Request) string {
	h := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if h == "" {
		h = r.Host
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.Trim(strings.TrimSpace(h), "[]")
	if !tlsHostTokenRe.MatchString(h) {
		return ""
	}
	return h
}

func withHost(hosts []string, host string) []string {
	if host == "" {
		return hosts
	}
	for _, h := range hosts {
		if strings.EqualFold(strings.TrimSpace(h), host) {
			return hosts
		}
	}
	return append(append([]string{}, hosts...), host)
}

// readBody reads a bounded JSON request; unknown fields are refused so a misspelt field cannot silently drop the key.
func readTLSBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, tlsBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, http.StatusRequestEntityTooLarge, tlsError{Code: "too_large", Message: "istek çok büyük / request too large"})
			return false
		}
		writeJSON(w, http.StatusBadRequest, tlsError{Code: "bad_request", Message: "geçersiz istek gövdesi / invalid request body"})
		return false
	}
	return true
}

func (t *tlsAdmin) defaultAudit(r *http.Request, action, outcome, target string, details map[string]any) {
	if t.a == nil || t.a.Audit == nil {
		return
	}
	if details == nil {
		details = map[string]any{}
	}
	details["operator"] = operatorOf(r)
	t.a.auditReq(r, AuditCatSystem, action, outcome, "gui_certificate", target, details)
}

// ---- read ----

func (t *tlsAdmin) status(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	host := requestHost(r)
	out := map[string]any{"current_host": host}
	if !t.configured() {
		out["manageable"], out["reason"] = false, "not_configured"
		writeJSON(w, http.StatusOK, out)
		return
	}
	path := "/tls"
	if host != "" {
		path += "?host=" + url.QueryEscape(host)
	}
	status, data, err := t.do(r.Context(), http.MethodGet, path, nil)
	if err != nil || status != http.StatusOK {
		out["manageable"], out["reason"] = false, "gateway_unreachable"
		switch {
		case errors.Is(err, errTLSRejected):
			out["reason"] = "token_mismatch"
		case err == nil && status == http.StatusServiceUnavailable:
			// the gateway runs without GATEWAY_TLS_TOKEN: same cure as a missing token on this side
			var e tlsError
			if json.Unmarshal(data, &e) == nil && e.Code == "tls_management_disabled" {
				out["reason"] = "not_configured"
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var gw map[string]any
	if json.Unmarshal(data, &gw) != nil {
		out["manageable"], out["reason"] = false, "gateway_unreachable"
		writeJSON(w, http.StatusOK, out)
		return
	}
	out["manageable"] = true
	out["enabled"] = gw["enabled"]
	if st, ok := gw["status"]; ok {
		out["status"] = st
	}
	if cov, ok := gw["coverage"].(map[string]any); ok && host != "" {
		out["current_host_covered"] = cov[host]
	}
	var gs gwTLSState
	if json.Unmarshal(data, &gs) == nil && gs.Status != nil {
		if v := t.caView(r.Context(), &gs.Status.Active); v != nil {
			out["product_ca"] = v
		}
	}
	t.addClusterStatus(r.Context(), out, data)
	writeJSON(w, http.StatusOK, out)
}

func (t *tlsAdmin) certificate(w http.ResponseWriter, r *http.Request) {
	if !t.configured() {
		t.unavailable(w, nil)
		return
	}
	status, data, err := t.do(r.Context(), http.MethodGet, "/tls/certificate", nil)
	if err != nil {
		t.unavailable(w, err)
		return
	}
	if status != http.StatusOK {
		relayJSON(w, status, data)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="qubesight-gui-certificate.pem"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

// ---- changes ----

type tlsCertBody struct {
	Certificate string   `json:"certificate"`
	PrivateKey  string   `json:"private_key"`
	Hosts       []string `json:"hosts"`
}

type tlsHostsBody struct {
	Hosts []string `json:"hosts"`
}

type tlsCSRBody struct {
	CommonName string   `json:"common_name"`
	Hosts      []string `json:"hosts"`
	KeyType    string   `json:"key_type"`
}

// forward sends a prepared payload to the gateway and relays the answer. It returns the status and body so the caller can
// audit the outcome.
func (t *tlsAdmin) forward(w http.ResponseWriter, r *http.Request, method, path string, v any) (int, []byte, bool) {
	if !t.configured() {
		t.unavailable(w, nil)
		return 0, nil, false
	}
	var payload []byte
	if v != nil {
		payload, _ = json.Marshal(v)
	}
	status, data, err := t.do(r.Context(), method, path, payload)
	if err != nil {
		t.unavailable(w, err)
		return 0, nil, false
	}
	return status, data, true
}

func (t *tlsAdmin) validate(w http.ResponseWriter, r *http.Request) {
	var body tlsCertBody
	if !readTLSBody(w, r, &body) {
		return
	}
	body.Hosts = withHost(body.Hosts, requestHost(r))
	fromCSR := false
	if strings.TrimSpace(body.PrivateKey) == "" {
		if cl, err := t.clusterMode(r.Context()); err == nil && cl != nil {
			if k, _ := t.clusterCSRKey(r.Context(), body.Certificate); k != "" {
				body.PrivateKey, fromCSR = k, true
			}
		}
	}
	if status, data, ok := t.forward(w, r, http.MethodPost, "/tls/validate", body); ok {
		if fromCSR && status == http.StatusOK {
			data = withPendingKeyFinding(data)
		}
		relayJSON(w, status, data)
	}
}

// infoDetails extracts what is worth recording about a certificate (never key material, never the PEM).
func infoDetails(info map[string]any) map[string]any {
	d := map[string]any{}
	for _, k := range []string{"source", "common_name", "issuer_common_name", "not_before", "not_after", "key_type", "self_signed", "dns_names", "ip_addresses", "serial"} {
		if v, ok := info[k]; ok {
			d[k] = v
		}
	}
	return d
}

func errorCodes(report map[string]any) []string {
	var out []string
	fs, _ := report["findings"].([]any)
	for _, f := range fs {
		if m, ok := f.(map[string]any); ok && m["level"] == "error" {
			if c, ok := m["code"].(string); ok {
				out = append(out, c)
			}
		}
	}
	return out
}

func (t *tlsAdmin) apply(w http.ResponseWriter, r *http.Request) {
	var body tlsCertBody
	if !readTLSBody(w, r, &body) {
		return
	}
	keySource := "uploaded"
	if strings.TrimSpace(body.PrivateKey) == "" {
		keySource = "pending_csr"
	}
	body.Hosts = withHost(body.Hosts, requestHost(r))
	cl, err := t.clusterMode(r.Context())
	if err != nil {
		t.clusterUnavailable(w, r, "gui_certificate_apply")
		return
	}
	// In a cluster the pending request is in PostgreSQL: whichever node the signed certificate is uploaded to, the key comes from there.
	csrPEM := ""
	if cl != nil && keySource == "pending_csr" {
		body.PrivateKey, csrPEM = t.clusterCSRKey(r.Context(), body.Certificate)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	status, data, ok := t.forward(w, r, http.MethodPost, "/tls/apply", body)
	if !ok {
		t.audit(r, "gui_certificate_apply", "failure", "", map[string]any{"reason": "gateway_unavailable", "key_source": keySource})
		return
	}
	var resp struct {
		OK     bool           `json:"ok"`
		Info   map[string]any `json:"info"`
		Report map[string]any `json:"report"`
	}
	_ = json.Unmarshal(data, &resp)
	details := map[string]any{"key_source": keySource}
	target := ""
	if status == http.StatusOK && resp.OK {
		for k, v := range infoDetails(resp.Info) {
			details[k] = v
		}
		target, _ = resp.Info["fingerprint_sha256"].(string)
		if cl != nil {
			data = t.applyAsCluster(r, cl, csrPEM, target, details, data)
		}
		t.audit(r, "gui_certificate_apply", "success", target, details)
	} else {
		details["errors"] = errorCodes(resp.Report)
		t.audit(r, "gui_certificate_apply", "failure", "", details)
	}
	relayJSON(w, status, data)
}

func (t *tlsAdmin) regenerate(w http.ResponseWriter, r *http.Request) {
	var body tlsHostsBody
	if !readTLSBody(w, r, &body) {
		return
	}
	body.Hosts = withHost(body.Hosts, requestHost(r))
	cl, err := t.clusterMode(r.Context())
	if err != nil {
		t.clusterUnavailable(w, r, "gui_certificate_regenerate")
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cl != nil {
		if !t.configured() {
			t.unavailable(w, nil)
			return
		}
		t.regenerateCluster(w, r, cl, body.Hosts)
		return
	}
	// Single server: the new certificate is issued from the installation's root (the root the browser trusts does not change).
	if t.configured() && t.regenerateProduct(w, r, body.Hosts) {
		return
	}
	status, data, ok := t.forward(w, r, http.MethodPost, "/tls/regenerate", body)
	if !ok {
		t.audit(r, "gui_certificate_regenerate", "failure", "", map[string]any{"reason": "gateway_unavailable"})
		return
	}
	t.auditResult(r, "gui_certificate_regenerate", status, data)
	relayJSON(w, status, data)
}

func (t *tlsAdmin) rollback(w http.ResponseWriter, r *http.Request) {
	cl, err := t.clusterMode(r.Context())
	if err != nil {
		t.clusterUnavailable(w, r, "gui_certificate_rollback")
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if cl != nil {
		if !t.configured() {
			t.unavailable(w, nil)
			return
		}
		t.rollbackCluster(w, r, cl)
		return
	}
	status, data, ok := t.forward(w, r, http.MethodPost, "/tls/rollback", nil)
	if !ok {
		t.audit(r, "gui_certificate_rollback", "failure", "", map[string]any{"reason": "gateway_unavailable"})
		return
	}
	t.auditResult(r, "gui_certificate_rollback", status, data)
	relayJSON(w, status, data)
}

// clusterUnavailable: the cluster definition could not be read (PostgreSQL is unreachable). In a cluster, changing the certificate on this node only would split the nodes.
func (t *tlsAdmin) clusterUnavailable(w http.ResponseWriter, r *http.Request, action string) {
	t.audit(r, action, "failure", "", map[string]any{"reason": "cluster_state_unavailable"})
	writeJSON(w, http.StatusServiceUnavailable, tlsError{Code: "tls_cluster_unavailable", Message: "küme durumu okunamadı (PostgreSQL) / the cluster state could not be read"})
}

// auditResult records regenerate/rollback, which answer {"ok":true,"info":{...}} or {"error":"..."}.
func (t *tlsAdmin) auditResult(r *http.Request, action string, status int, data []byte) {
	var resp struct {
		OK    bool           `json:"ok"`
		Info  map[string]any `json:"info"`
		Error string         `json:"error"`
	}
	_ = json.Unmarshal(data, &resp)
	if status == http.StatusOK && resp.OK {
		target, _ := resp.Info["fingerprint_sha256"].(string)
		t.audit(r, action, "success", target, infoDetails(resp.Info))
		return
	}
	t.audit(r, action, "failure", "", map[string]any{"reason": resp.Error})
}

func (t *tlsAdmin) createCSR(w http.ResponseWriter, r *http.Request) {
	var body tlsCSRBody
	if !readTLSBody(w, r, &body) {
		return
	}
	cl, err := t.clusterMode(r.Context())
	if err != nil {
		t.clusterUnavailable(w, r, "gui_certificate_csr_create")
		return
	}
	if cl != nil {
		if !t.configured() {
			t.unavailable(w, nil)
			return
		}
		t.createClusterCSR(w, r, cl, body)
		return
	}
	if len(body.Hosts) == 0 {
		body.Hosts = withHost(nil, requestHost(r))
	}
	status, data, ok := t.forward(w, r, http.MethodPost, "/tls/csr", body)
	if !ok {
		t.audit(r, "gui_certificate_csr_create", "failure", "", map[string]any{"reason": "gateway_unavailable"})
		return
	}
	outcome := "success"
	details := map[string]any{"key_type": body.KeyType, "hosts": body.Hosts, "common_name": body.CommonName}
	if status != http.StatusOK {
		var e tlsError
		_ = json.Unmarshal(data, &e)
		outcome, details["reason"] = "failure", e.Code
	}
	t.audit(r, "gui_certificate_csr_create", outcome, "", details)
	relayJSON(w, status, data)
}

func (t *tlsAdmin) discardCSR(w http.ResponseWriter, r *http.Request) {
	cl, err := t.clusterMode(r.Context())
	if err != nil {
		t.clusterUnavailable(w, r, "gui_certificate_csr_discard")
		return
	}
	if cl != nil {
		if !t.configured() {
			t.unavailable(w, nil)
			return
		}
		t.discardClusterCSR(w, r)
		return
	}
	status, data, ok := t.forward(w, r, http.MethodDelete, "/tls/csr", nil)
	if !ok {
		return
	}
	outcome := "success"
	if status != http.StatusOK {
		outcome = "failure"
	}
	t.audit(r, "gui_certificate_csr_discard", outcome, "", nil)
	relayJSON(w, status, data)
}
