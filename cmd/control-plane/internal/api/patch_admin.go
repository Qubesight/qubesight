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
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Patch management ("Yama Yönetimi"): the control plane authenticates the operator, applies RBAC (administrators only),
// records every action in the self-audit trail, and forwards the request to the updater service, which is the only
// component that can touch the Docker daemon. Uploads are streamed straight through so a multi-hundred-megabyte package
// never sits in the control plane's memory.

var (
	patchIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	runIDRe   = regexp.MustCompile(`^r-[0-9]{14}-[0-9a-f]{4}$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	cursorRe  = regexp.MustCompile(`^[0-9]{1,9}$`)
)

const patchUploadMaxDuration = 90 * time.Minute

// updaterToken is the secret the updater accepts from the control plane (UPDATER_API_TOKEN or ..._FILE). It is separate
// from the stack-wide INTERNAL_API_TOKEN that the worker, the SNMP receiver and the public gateway also hold.
func updaterToken() string {
	if t := strings.TrimSpace(os.Getenv("UPDATER_API_TOKEN")); t != "" {
		return t
	}
	if f := os.Getenv("UPDATER_API_TOKEN_FILE"); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

type patchAdmin struct {
	a        *Assurance
	base     string
	token    string
	client   *http.Client
	maxBytes int64
	// No upload lock here: the single upload slot is held by the updater of the node that applies the patch
	// (internal/updater/uploads.go). A lock in this process stayed taken while a dead request was left open.
}

// RegisterPatchRoutes installs the administrator-only patch management API under /api/v1/admin/patches.
// (Everything below /api/v1/admin/ is administrator-only in auth.Decide as well; RequireRole is the second lock.)
func (a *Assurance) RegisterPatchRoutes(mux *http.ServeMux) {
	p := &patchAdmin{
		a:        a,
		base:     strings.TrimRight(strings.TrimSpace(os.Getenv("UPDATER_URL")), "/"),
		token:    updaterToken(),
		maxBytes: 8 << 30,
		client: &http.Client{Transport: &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
			ResponseHeaderTimeout: 30 * time.Minute,
			MaxIdleConnsPerHost:   4,
			DisableCompression:    true,
		}},
	}
	if v := parseInt64(os.Getenv("PATCH_MAX_UPLOAD_BYTES")); v > 0 {
		p.maxBytes = v
	}
	a.patchProxy = p
	// If the update service is not on this node (a node installed with the wizard in a cluster) the requests are forwarded to the source node (patch_cluster_proxy.go).
	admin := func(h http.HandlerFunc) http.Handler { return auth.RequireRole(auth.RoleAdmin)(p.patchViaSource(h)) }
	mux.Handle("GET /api/v1/admin/patches/status", admin(p.status))
	mux.Handle("GET /api/v1/admin/patches", admin(p.list))
	mux.Handle("GET /api/v1/admin/patches/history", admin(p.history))
	mux.Handle("POST /api/v1/admin/patches/upload", admin(p.upload))
	mux.Handle("GET /api/v1/admin/patches/uploads", admin(p.uploadList))
	mux.Handle("POST /api/v1/admin/patches/uploads", admin(p.uploadCreate))
	mux.Handle("GET /api/v1/admin/patches/uploads/{upload}", admin(p.uploadStatus))
	mux.Handle("PUT /api/v1/admin/patches/uploads/{upload}", admin(p.uploadChunk))
	mux.Handle("POST /api/v1/admin/patches/uploads/{upload}/complete", admin(p.uploadComplete))
	mux.Handle("DELETE /api/v1/admin/patches/uploads/{upload}", admin(p.uploadCancel))
	mux.Handle("GET /api/v1/admin/patches/runs/{run}", admin(p.run))
	mux.Handle("POST /api/v1/admin/patches/runs/{run}/abort", admin(p.abort))
	mux.Handle("POST /api/v1/admin/patches/rollback", admin(p.rollback))
	mux.Handle("GET /api/v1/admin/patches/{id}", admin(p.get))
	mux.Handle("DELETE /api/v1/admin/patches/{id}", admin(p.remove))
	mux.Handle("POST /api/v1/admin/patches/{id}/start", admin(p.start))
	a.registerChannelRoutes(mux, p, admin)
	a.registerInfraUpdateRoutes(mux, p, admin)
}

func parseInt64(s string) int64 {
	var n int64
	for _, c := range strings.TrimSpace(s) {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int64(c-'0')
		if n > 1<<50 {
			return 0
		}
	}
	return n
}

func operatorOf(r *http.Request) string {
	if u, ok := auth.UserFromContext(r.Context()); ok && u != nil {
		return u.Username
	}
	return "unknown"
}

type updaterError struct {
	Code    string `json:"error"`
	Message string `json:"message"`
}

func (p *patchAdmin) unavailable(w http.ResponseWriter, err error) {
	code, msg := "updater_unavailable", "güncelleme servisine ulaşılamıyor / the update service is not reachable"
	if p.base == "" {
		code, msg = "updater_not_configured", "bu kurulumda güncelleme servisi yok / this installation has no update service"
	}
	_ = err // the cause (hostnames, sockets) stays in the logs, not in the response
	writeJSON(w, http.StatusServiceUnavailable, updaterError{Code: code, Message: msg})
}

// do sends a request to the updater and returns status and (bounded) body.
func (p *patchAdmin) do(ctx context.Context, method, path string, body io.Reader, contentLength int64, hdr map[string]string) (int, []byte, error) {
	if p.base == "" {
		return 0, nil, errors.New("UPDATER_URL is not set")
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, body)
	if err != nil {
		return 0, nil, err
	}
	if body != nil && contentLength >= 0 {
		req.ContentLength = contentLength
	}
	req.Header.Set(auth.HeaderInternalToken, p.token)
	if body != nil && hdr["Content-Type"] == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// A configuration fault (UPDATER_API_TOKEN differs between the control plane and the updater), not an expired
		// session: relaying the 401 would make the UI log the administrator out.
		log.Printf("[patch] the update service rejected the control plane's service token (UPDATER_API_TOKEN mismatch?)")
		return 0, nil, errUpdaterRejected
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, data, err
}

var errUpdaterRejected = errors.New("the update service rejected the control plane's service token")

// updaterErrTR: Turkish of the update service's fixed error messages (the service writes English; when the UI is in Turkish "message" is Turkish,
// "message_en" carries the original text). A message not in the table (variable): a Turkish introduction + the original English text in quotes.
var updaterErrTR = map[string]string{
	"no such staged patch":                                   "böyle bir hazırlanmış yama yok",
	"no such run":                                            "böyle bir çalıştırma yok",
	"there is no active run with this id":                    "bu kimlikle etkin bir çalıştırma yok",
	"the patch is being applied":                             "yama şu anda uygulanıyor",
	"the Docker daemon is not reachable":                     "Docker hizmetine ulaşılamıyor",
	"logs can be streamed only for the product's services":   "günlükler yalnız ürünün hizmetleri için akıtılabilir",
	"this updater cannot stream logs":                        "bu güncelleme servisi günlük akıtamaz",
	"tail must be a non-negative integer":                    "tail negatif olmayan bir tam sayı olmalı",
	"too many log streams are open":                          "çok fazla günlük akışı açık",
	"a valid internal service token is required":             "geçerli bir dahili servis anahtarı gerekli",
	"the package exceeds the upload limit":                   "paket yükleme sınırını aşıyor",
	"offset must be a non-negative integer":                  "offset negatif olmayan bir tam sayı olmalı",
	"the package of this upload is no longer staged":         "bu yüklemenin paketi artık hazırlanmış durumda değil",
	"an internal error occurred; see the update service log": "bir iç hata oluştu; güncelleme servisi günlüğüne bakın",
	"invalid JSON body":                                      "geçersiz JSON gövdesi",
}

// updaterErrDyn: fixed messages with variable parts (version, service list): pattern -> Turkish text ($1, $2 are the captures).
var updaterErrDyn = []struct {
	re *regexp.Regexp
	tr string
}{
	{regexp.MustCompile(`^rollback to (.+) is not possible: the images of (.+) are no longer on this host$`),
		"$1 sürümüne geri dönülemez: $2 imajları bu sunucuda artık yok (imaj temizliğinde silinmiş)"},
}

// splitBilingualUpdaterMessage: an older update service may send both languages in one message "Turkish / English" (the rollback refusal before 2.0.140):
// the Turkish left part becomes message, the English right part message_en (no Turkish enters message_en).
func splitBilingualUpdaterMessage(msg string) (tr, en string, ok bool) {
	i := strings.LastIndex(msg, " / ")
	if i <= 0 {
		return "", "", false
	}
	l, r := strings.TrimSpace(msg[:i]), strings.TrimSpace(msg[i+3:])
	if l == "" || r == "" || !textLooksTurkish(l) || textLooksTurkish(r) {
		return "", "", false
	}
	return l, r, true
}

// localizeUpdaterError: adds message_en to the update service's error body ({"error","message"}) and translates message to Turkish.
func localizeUpdaterError(data []byte) []byte {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return data
	}
	msg, _ := m["message"].(string)
	if msg == "" {
		return data
	}
	if _, has := m["message_en"]; has {
		return data
	}
	tr, ok := updaterErrTR[msg]
	if !ok {
		for _, d := range updaterErrDyn {
			if d.re.MatchString(msg) {
				tr, ok = d.re.ReplaceAllString(msg, d.tr), true
				break
			}
		}
	}
	if !ok {
		if l, r, both := splitBilingualUpdaterMessage(msg); both {
			m["message"], m["message_en"] = l, r
			out, err := json.Marshal(m)
			if err != nil {
				return data
			}
			return out
		}
		tr = "güncelleme servisi hatası (İngilizce): " + msg
	}
	m["message_en"], m["message"] = msg, tr
	out, err := json.Marshal(m)
	if err != nil {
		return data
	}
	return out
}

func (p *patchAdmin) relay(w http.ResponseWriter, status int, data []byte) {
	if status >= 400 {
		data = localizeUpdaterError(data)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func (p *patchAdmin) simpleGet(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, data, err := p.do(r.Context(), http.MethodGet, path, nil, -1, nil)
		if err != nil {
			p.unavailable(w, err)
			return
		}
		p.relay(w, status, data)
	}
}

func (p *patchAdmin) status(w http.ResponseWriter, r *http.Request) { p.simpleGet("/v1/state")(w, r) }
func (p *patchAdmin) list(w http.ResponseWriter, r *http.Request)   { p.simpleGet("/v1/patches")(w, r) }
func (p *patchAdmin) history(w http.ResponseWriter, r *http.Request) {
	p.simpleGet("/v1/history")(w, r)
}

func (p *patchAdmin) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !patchIDRe.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: "geçersiz yama kimliği"})
		return
	}
	p.simpleGet("/v1/patches/"+id)(w, r)
}

func (p *patchAdmin) run(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("run")
	if !runIDRe.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: "geçersiz çalıştırma kimliği"})
		return
	}
	path := "/v1/runs/" + id
	if after := r.URL.Query().Get("after"); after != "" {
		if !cursorRe.MatchString(after) {
			writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: "geçersiz imleç"})
			return
		}
		path += "?after=" + url.QueryEscape(after)
	}
	p.simpleGet(path)(w, r)
}

func (p *patchAdmin) audit(r *http.Request, action, outcome, patchID string, details map[string]any) {
	if p.a == nil {
		return
	}
	if details == nil {
		details = map[string]any{}
	}
	details["operator"] = operatorOf(r)
	p.a.auditReq(r, AuditCatSystem, action, outcome, "patch", patchID, details)
}

// ---- upload ----

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	return n, err
}

func (p *patchAdmin) upload(w http.ResponseWriter, r *http.Request) {
	if p.base == "" {
		p.unavailable(w, nil)
		return
	}
	want := strings.TrimSpace(r.URL.Query().Get("sha256"))
	if want != "" && !sha256Re.MatchString(want) {
		writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: "SHA-256 değeri 64 onaltılık karakter olmalı"})
		return
	}
	// The updater holds the node's single upload slot (it answers 409 upload_busy while another upload flows).
	// A package can take far longer to arrive than the server's 30-second read limit allows: instead of one long
	// deadline, every read re-arms an idle deadline, so a slow upload is never cut and a stalled one ends within a minute
	// (and with it the slot).
	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Now().Add(patchUploadMaxDuration + 5*time.Minute)); err != nil {
		log.Printf("[patch] the upload write deadline cannot be extended: %v", err)
	}

	filename := r.Header.Get("X-Patch-Filename")
	if len(filename) > 200 {
		filename = filename[:200]
	}
	idle := newPatchIdleBody(w, http.MaxBytesReader(w, r.Body, p.maxBytes))
	body := &countingReader{r: idle}
	status, data, err := p.do(r.Context(), http.MethodPost, "/v1/patches", body, r.ContentLength, map[string]string{
		"Content-Type": "application/octet-stream", "X-Patch-Filename": filename, "X-Operator": operatorOf(r), "X-Expected-SHA256": want,
	})
	if err != nil && idle.err != nil {
		p.audit(r, "patch_upload", "failure", "", map[string]any{"filename": filename, "bytes": body.n, "reason": "client_stopped"})
		idle.clientFailed(w)
		return
	}
	if err != nil {
		p.audit(r, "patch_upload", "failure", "", map[string]any{"filename": filename, "bytes": body.n, "reason": "updater_unavailable"})
		p.unavailable(w, err)
		return
	}
	details := map[string]any{"filename": filename, "bytes": body.n, "expected_sha256": strings.ToLower(want)}
	if status == http.StatusCreated {
		var rec struct {
			ID           string `json:"id"`
			Compatible   bool   `json:"compatible"`
			Verification struct {
				PackageSHA256 string `json:"package_sha256"`
				SignerKeyID   string `json:"signer_key_id"`
				Manifest      struct {
					Version string `json:"version"`
				} `json:"manifest"`
			} `json:"verification"`
		}
		_ = json.Unmarshal(data, &rec)
		details["sha256"], details["signer_key"], details["version"], details["compatible"] = rec.Verification.PackageSHA256, rec.Verification.SignerKeyID, rec.Verification.Manifest.Version, rec.Compatible
		p.audit(r, "patch_upload", "success", rec.ID, details)
	} else {
		var e updaterError
		_ = json.Unmarshal(data, &e)
		details["reason"] = e.Code
		p.audit(r, "patch_upload", "failure", "", details)
	}
	p.relay(w, status, data)
}

// ---- actions ----

func (p *patchAdmin) start(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !patchIDRe.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: "geçersiz yama kimliği"})
		return
	}
	// Optional body: the administrator's explicit acceptance of an unhealthy infrastructure service whose "Update infrastructure" run is failed or unfinished.
	var in struct {
		AcceptUnhealthy []string `json:"accept_unhealthy"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
	}
	accept := []string{}
	for _, s := range in.AcceptUnhealthy {
		if s == "clickhouse" || s == "redpanda" || s == "metadata-db" {
			accept = append(accept, s)
		}
	}
	payload, _ := json.Marshal(map[string]any{"patch_id": id, "operator": operatorOf(r), "accept_unhealthy": accept, "unfinished_infra": p.a.infraClusterUnfinished(r.Context())})
	status, data, err := p.do(r.Context(), http.MethodPost, "/v1/runs", strings.NewReader(string(payload)), int64(len(payload)), nil)
	if err != nil {
		p.audit(r, "patch_start", "failure", id, map[string]any{"reason": "updater_unavailable"})
		p.unavailable(w, err)
		return
	}
	outcome, details := "success", map[string]any{}
	if len(accept) > 0 {
		details["accept_unhealthy"] = accept // the administrator's explicit confirmation is part of the audit record
	}
	if status != http.StatusAccepted {
		var e updaterError
		_ = json.Unmarshal(data, &e)
		outcome, details["reason"] = "failure", e.Code
	} else {
		var run struct {
			ID      string `json:"id"`
			To      string `json:"to_version"`
			FromVer string `json:"from_version"`
		}
		_ = json.Unmarshal(data, &run)
		details["run_id"], details["from"], details["to"] = run.ID, run.FromVer, run.To
	}
	p.audit(r, "patch_start", outcome, id, details)
	p.relay(w, status, data)
}

func (p *patchAdmin) abort(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("run")
	if !runIDRe.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: "geçersiz çalıştırma kimliği"})
		return
	}
	status, data, err := p.do(r.Context(), http.MethodPost, "/v1/runs/"+id+"/abort", nil, -1, nil)
	if err != nil {
		p.unavailable(w, err)
		return
	}
	outcome := "success"
	if status >= 300 {
		outcome = "failure"
	}
	p.audit(r, "patch_abort", outcome, id, nil)
	p.relay(w, status, data)
}

func (p *patchAdmin) rollback(w http.ResponseWriter, r *http.Request) {
	payload, _ := json.Marshal(map[string]string{"operator": operatorOf(r)})
	status, data, err := p.do(r.Context(), http.MethodPost, "/v1/rollback", strings.NewReader(string(payload)), int64(len(payload)), nil)
	if err != nil {
		p.audit(r, "patch_rollback", "failure", "", map[string]any{"reason": "updater_unavailable"})
		p.unavailable(w, err)
		return
	}
	outcome := "success"
	if status != http.StatusAccepted {
		outcome = "failure"
	}
	p.audit(r, "patch_rollback", outcome, "", nil)
	p.relay(w, status, data)
}

func (p *patchAdmin) remove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !patchIDRe.MatchString(id) {
		writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: "geçersiz yama kimliği"})
		return
	}
	status, data, err := p.do(r.Context(), http.MethodDelete, "/v1/patches/"+id, nil, -1, nil)
	if err != nil {
		p.unavailable(w, err)
		return
	}
	outcome := "success"
	if status >= 300 {
		outcome = "failure"
	}
	p.audit(r, "patch_discard", outcome, id, nil)
	p.relay(w, status, data)
}
