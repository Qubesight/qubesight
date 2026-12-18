// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/tlsmgr"
)

// ---- HTTPS on the public listeners ----
//
// The UI and API ports speak TLS (1.2 and up, HTTP/1.1) with the certificate of a tlsmgr.Manager, which can be replaced
// at run time without a restart. A browser that still types "http://host:8080" is sent to https:// on the same port
// (tlsmgr.NewSniffListener tells the two apart by the first byte); plain-HTTP connections reach a handler that only answers
// the health probe and redirects everything else.

// requireTLS lets TLS requests through and answers plain HTTP with a redirect to https:// on the same port. Exceptions:
// the health probe (load balancers and the container health check do not speak TLS), and a configured trusted proxy,
// which terminates TLS itself and forwards in plain text (its X-Forwarded-Proto is honoured by rewrite).
func (g *Gateway) requireTLS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil || r.URL.Path == "/_qs/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if peer, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && g.trusted(peer) {
			next.ServeHTTP(w, r)
			return
		}
		tlsmgr.RedirectToHTTPS(w, r)
	})
}

// ---- certificate management (admin listener) ----

// maxTLSBody bounds a management request: a chain and a key are a few kilobytes.
const maxTLSBody = 1 << 20

type tlsStatusResponse struct {
	Enabled  bool            `json:"enabled"`
	Status   *tlsmgr.Status  `json:"status,omitempty"`
	Coverage map[string]bool `json:"coverage,omitempty"`
}

type tlsCertRequest struct {
	Certificate string   `json:"certificate"`
	PrivateKey  string   `json:"private_key"`
	Hosts       []string `json:"hosts"`
}

type tlsHostsRequest struct {
	Hosts []string `json:"hosts"`
}

type tlsCSRRequest struct {
	CommonName string   `json:"common_name"`
	Hosts      []string `json:"hosts"`
	KeyType    string   `json:"key_type"`
}

type selfCheck struct {
	OK      bool   `json:"ok"`
	Skipped bool   `json:"skipped,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, message string) {
	body := map[string]string{"error": code}
	if message != "" {
		body["message"] = message
	}
	writeJSON(w, status, body)
}

// tlsRoutes registers the management endpoints. They are protected by their own token (GATEWAY_TLS_TOKEN, known to the
// control plane): the updater's admin token must not be able to read or replace the certificate, and vice versa.
func (g *Gateway) tlsRoutes(mux *http.ServeMux) {
	// route authenticates first (so an unauthenticated caller learns nothing, not even which methods exist), then picks
	// the handler for the method.
	route := func(handlers map[string]http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if g.cfg.TLSToken == "" {
				writeErr(w, http.StatusServiceUnavailable, "tls_management_disabled", "")
				return
			}
			if !tokenOK(r, g.cfg.TLSToken) {
				writeErr(w, http.StatusUnauthorized, "unauthorized", "")
				return
			}
			h, ok := handlers[r.Method]
			if !ok {
				allow := make([]string, 0, len(handlers))
				for m := range handlers {
					allow = append(allow, m)
				}
				sort.Strings(allow)
				w.Header().Set("Allow", strings.Join(allow, ", "))
				writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "")
				return
			}
			h(w, r)
		}
	}
	// needTLS: everything except the status needs a manager (GATEWAY_TLS=off has none).
	needTLS := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if g.cfg.TLS == nil {
				writeErr(w, http.StatusConflict, "tls_disabled", "")
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("/tls", route(map[string]http.HandlerFunc{http.MethodGet: g.handleTLSStatus}))
	mux.HandleFunc("/tls/certificate", route(map[string]http.HandlerFunc{http.MethodGet: needTLS(g.handleTLSCertificate)}))
	mux.HandleFunc("/tls/validate", route(map[string]http.HandlerFunc{http.MethodPost: needTLS(g.handleTLSValidate)}))
	mux.HandleFunc("/tls/apply", route(map[string]http.HandlerFunc{http.MethodPost: needTLS(g.handleTLSApply)}))
	mux.HandleFunc("/tls/regenerate", route(map[string]http.HandlerFunc{http.MethodPost: needTLS(g.handleTLSRegenerate)}))
	mux.HandleFunc("/tls/rollback", route(map[string]http.HandlerFunc{http.MethodPost: needTLS(g.handleTLSRollback)}))
	// Cluster certificate (every node of an HA cluster serves the same GUI certificate): this node's control plane takes the active
	// certificate with its key (it keeps it in PostgreSQL, encrypted) and activates the cluster certificate with the source "cluster".
	mux.HandleFunc("/tls/export", route(map[string]http.HandlerFunc{http.MethodGet: needTLS(g.handleTLSExport)}))
	mux.HandleFunc("/tls/install", route(map[string]http.HandlerFunc{http.MethodPost: needTLS(g.handleTLSInstall)}))
	// DNS-only companion of a product-CA certificate (tlsmgr/dnsleaf.go): served to clients that send a DNS server name.
	mux.HandleFunc("/tls/dns-leaf", route(map[string]http.HandlerFunc{http.MethodPost: needTLS(g.handleTLSDNSLeaf)}))
	mux.HandleFunc("/tls/csr", route(map[string]http.HandlerFunc{
		http.MethodPost:   needTLS(g.handleTLSCreateCSR),
		http.MethodDelete: needTLS(g.handleTLSDiscardCSR),
	}))
}

// decodeJSON reads a bounded request body; unknown fields are refused so a typo cannot silently drop the private key.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTLSBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "")
			return false
		}
		writeErr(w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON for this endpoint")
		return false
	}
	return true
}

func (g *Gateway) handleTLSStatus(w http.ResponseWriter, r *http.Request) {
	if g.cfg.TLS == nil {
		writeJSON(w, http.StatusOK, tlsStatusResponse{Enabled: false})
		return
	}
	st := g.cfg.TLS.Status()
	resp := tlsStatusResponse{Enabled: true, Status: &st}
	if hosts := r.URL.Query()["host"]; len(hosts) > 0 {
		resp.Coverage = map[string]bool{}
		for i, h := range hosts {
			if i >= 20 {
				break
			}
			resp.Coverage[h] = g.cfg.TLS.Covers(h)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (g *Gateway) handleTLSCertificate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(g.cfg.TLS.CertificatePEM())
}

func (g *Gateway) handleTLSValidate(w http.ResponseWriter, r *http.Request) {
	var req tlsCertRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	writeJSON(w, http.StatusOK, g.cfg.TLS.Validate([]byte(req.Certificate), []byte(req.PrivateKey), req.Hosts))
}

func (g *Gateway) handleTLSApply(w http.ResponseWriter, r *http.Request) {
	var req tlsCertRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	info, rep, err := g.cfg.TLS.Apply([]byte(req.Certificate), []byte(req.PrivateKey), req.Hosts)
	switch {
	case errors.Is(err, tlsmgr.ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "report": rep})
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "apply_failed", "")
	default:
		g.logf("[gateway] GUI certificate replaced: %s (%s)", info.Fingerprint, info.Source)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "info": info, "report": rep, "self_check": g.checkServed(info.Fingerprint)})
	}
}

// tlsInstallRequest: the cluster certificate and its key (always both: there is no pending CSR on this path).
type tlsInstallRequest struct {
	Certificate string `json:"certificate"`
	PrivateKey  string `json:"private_key"`
}

// tlsDNSLeafRequest: the DNS-only companion chain (it shares the active certificate's key, so there is none here).
type tlsDNSLeafRequest struct {
	Certificate string `json:"certificate"`
}

func (g *Gateway) handleTLSDNSLeaf(w http.ResponseWriter, r *http.Request) {
	var req tlsDNSLeafRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	info, err := g.cfg.TLS.SetDNSCompanion([]byte(req.Certificate))
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "dns_leaf_rejected", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "info": info})
}

func (g *Gateway) handleTLSExport(w http.ResponseWriter, r *http.Request) {
	certPEM, keyPEM, info, err := g.cfg.TLS.Export()
	if err != nil {
		writeErr(w, http.StatusConflict, "no_certificate", "")
		return
	}
	g.logf("[gateway] the active GUI certificate %s was handed to the control plane (cluster certificate)", info.Fingerprint)
	writeJSON(w, http.StatusOK, map[string]any{"certificate": string(certPEM), "private_key": string(keyPEM), "info": info})
}

func (g *Gateway) handleTLSInstall(w http.ResponseWriter, r *http.Request) {
	var req tlsInstallRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	before := g.cfg.TLS.Status().Active.Fingerprint
	info, rep, err := g.cfg.TLS.Install([]byte(req.Certificate), []byte(req.PrivateKey))
	switch {
	case errors.Is(err, tlsmgr.ErrInvalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "report": rep})
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "install_failed", "")
	default:
		if before != info.Fingerprint {
			g.logf("[gateway] GUI certificate replaced by the cluster certificate: %s", info.Fingerprint)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "info": info, "report": rep, "self_check": g.checkServed(info.Fingerprint)})
	}
}

func (g *Gateway) handleTLSRegenerate(w http.ResponseWriter, r *http.Request) {
	var req tlsHostsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	info, err := g.cfg.TLS.Regenerate(req.Hosts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "generate_failed", err.Error())
		return
	}
	g.logf("[gateway] self-signed GUI certificate regenerated: %s", info.Fingerprint)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "info": info, "self_check": g.checkServed(info.Fingerprint)})
}

func (g *Gateway) handleTLSRollback(w http.ResponseWriter, r *http.Request) {
	info, err := g.cfg.TLS.Rollback()
	if errors.Is(err, tlsmgr.ErrNoPrevious) {
		writeErr(w, http.StatusConflict, "no_previous", "")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "rollback_failed", "")
		return
	}
	g.logf("[gateway] GUI certificate rolled back to %s (%s)", info.Fingerprint, info.Source)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "info": info, "self_check": g.checkServed(info.Fingerprint)})
}

func (g *Gateway) handleTLSCreateCSR(w http.ResponseWriter, r *http.Request) {
	var req tlsCSRRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	csr, err := g.cfg.TLS.CreateCSR(req.CommonName, req.Hosts, req.KeyType)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "csr_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "csr": csr})
}

func (g *Gateway) handleTLSDiscardCSR(w http.ResponseWriter, r *http.Request) {
	g.cfg.TLS.DiscardPending()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// checkServed connects to the gateway's own HTTPS listener and confirms that it presents the certificate that was just
// activated. It reports rather than rolls back: a transient failure (all connection slots busy) must not undo a valid
// certificate, and the administrator has a rollback button.
func (g *Gateway) checkServed(wantFingerprint string) selfCheck {
	addr, _ := g.uiBound.Load().(string)
	_, port, err := net.SplitHostPort(addr)
	if addr == "" || err != nil {
		return selfCheck{OK: true, Skipped: true}
	}
	d := &net.Dialer{Timeout: 3 * time.Second}
	// The loopback connection only looks at which certificate is presented; trust is not the question here.
	conn, err := tls.DialWithDialer(d, "tcp", net.JoinHostPort("127.0.0.1", port), &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec
	if err != nil {
		return selfCheck{Detail: "handshake_failed"}
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 || tlsmgr.Fingerprint(certs[0].Raw) != wantFingerprint {
		return selfCheck{Detail: "fingerprint_mismatch"}
	}
	return selfCheck{OK: true}
}
