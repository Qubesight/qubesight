// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"strconv"

	"fmt"
	"net"
	"net/http"
	"net/http/httputil"

	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/locerr"
)

// In a cluster the update service runs only on the source node (the first node installed with the install script); the nodes installed with the wizard do not have it. When the UI
// is opened from the virtual IP the request goes to the node that holds the virtual IP at that moment: if that node has no update service the Patch Management requests are forwarded to the source
// node's front door. Since the session is in the shared PostgreSQL the source node recognises the same cookie and checks authorization itself. The connection is verified with the cluster's root
// certificate (gui_ca); if there is no root it is not forwarded.

// patchViaSource forwards the request to the source node if the update service is not on this node and the cluster's source node is another server; otherwise h runs.
func (p *patchAdmin) patchViaSource(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p.base != "" || r.Header.Get(patchForwardedHeader) != "" {
			h(w, r)
			return
		}
		target, rootCAs, err := p.sourceNodeTarget(r.Context())
		if err != nil || target == nil {
			h(w, r) // no cluster or the source is this node: "there is no update service in this installation"
			return
		}
		// So that a forwarded upload is not caught by this node's 30 s read limit: every read of the body resets the idle time (60 s);
		// a flowing upload is not cut, a stalled upload drops in one minute. The upload lock is held not here but in the source node's update service.
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = newPatchIdleBody(w, r.Body)
		}
		if r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/complete") || r.URL.Path == "/api/v1/admin/patches/upload") {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(patchUploadMaxDuration + 5*time.Minute))
		}
		// The parts do not each write an audit record (the source node does not either); a request with an invalid format is recorded here even if forwarded.
		if r.Method == http.MethodPut && uploadIDRe.MatchString(strings.TrimPrefix(r.URL.Path, "/api/v1/admin/patches/uploads/")) && offsetRe.MatchString(r.URL.Query().Get("offset")) {
			p.quiet(r)
		}
		proxy := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(target)
				pr.Out.Host = target.Host
				pr.Out.Header.Set(patchForwardedHeader, "1") // loop protection: the source node does not forward again
			},
			Transport: &http.Transport{
				DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				TLSClientConfig:       &tls.Config{RootCAs: rootCAs, ServerName: target.Hostname(), MinVersion: tls.VersionTLS12},
				ResponseHeaderTimeout: 30 * time.Minute,
				DisableCompression:    true,
			},
			FlushInterval: -1,
			ModifyResponse: func(resp *http.Response) error {
				return sourceUnavailableAnswer(resp, target.Host)
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				writeJSON(w, http.StatusServiceUnavailable, updaterError{Code: "updater_unavailable",
					Message: fmt.Sprintf("güncelleme servisi kümenin kaynak düğümünde (%s); oraya ulaşılamadı: %v", target.Host, err)})
			},
		}
		proxy.ServeHTTP(w, r)
	}
}

const patchForwardedHeader = "X-Qubesight-Patch-Forwarded"

// sourceUnavailableAnswer: the source node's front door accepts the connection but its control plane is down, so its gateway answers 503 {"error":"upstream_unavailable"}
// (2.0.141 AWS test: node 1's control plane did not start). Relayed unchanged the administrator saw a bare English-looking "upstream_unavailable" from the node he opened. The body is
// replaced by a clear bilingual text that names the source node; any other 503 is passed on as it is.
func sourceUnavailableAnswer(resp *http.Response, host string) error {
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(resp.Header.Get("Content-Type"), "json") || resp.Body == nil {
		return nil
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if err != nil || !bytes.Contains(head, []byte(`"upstream_unavailable"`)) {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
		return err
	}
	_ = resp.Body.Close()
	tr := fmt.Sprintf("Güncelleme ve altyapı işleri kümenin kaynak düğümünde (%s) yönetilir; o düğümün denetim düzlemi şu an yanıt vermiyor. Düğümün durumuna bakın (docker compose ps / logs control-plane): denetim düzlemi başlayınca bu ekran yeniden açılır.", host)
	en := fmt.Sprintf("Updates and infrastructure jobs are handled on the cluster's source node (%s); that node's control plane does not answer right now. Check the node (docker compose ps / logs control-plane): this screen opens again as soon as its control plane is up.", host)
	body, _ := json.Marshal(map[string]any{"status": "failed", "code": "source_node_unavailable", "error": tr, "detail": tr, "error_en": en, "detail_en": en})
	locerr.Audit(http.StatusServiceUnavailable, body)
	resp.Body = io.NopCloser(bytes.NewReader(append(body, '\n')))
	resp.ContentLength = int64(len(body) + 1)
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)+1))
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Del("Content-Encoding")
	return nil
}
