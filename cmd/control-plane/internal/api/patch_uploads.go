// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Resumable patch uploads (/api/v1/admin/patches/uploads): the browser sends the package in chunks that the updater
// appends to a partial file on its state volume, so leaving the page, a broken network or a closed tab no longer loses
// the upload, and selecting the same file again continues where it stopped. The upload slot ("another upload is
// running") lives in the updater of the node that applies the patch, never in this process: a control plane that only
// relays (patch_cluster_proxy.go) or restarts holds nothing. Each chunk's body has an idle limit instead of the old
// 90-minute read deadline: a client that stops sending is cut within a minute and the slot is free again.

var (
	uploadIDRe = regexp.MustCompile(`^u-[0-9]{14}-[0-9a-f]{8}$`)
	offsetRe   = regexp.MustCompile(`^[0-9]{1,15}$`)
)

// patchChunkMax bounds one chunk request (the UI sends 8 MiB); the updater enforces its own limit as well.
const patchChunkMax = 64 << 20

// patchBodyIdle ends an upload request whose body delivers no byte for this long (the gateway's limit is the same).
var patchBodyIdle = func() time.Duration {
	if v := parseInt64(os.Getenv("PATCH_UPLOAD_IDLE_SECONDS")); v > 0 {
		return time.Duration(v) * time.Second
	}
	return 60 * time.Second
}()

// patchIdleBody re-arms the connection's read deadline on every read: a slow but steady upload is never cut, a stalled
// one is cut after idle. It remembers why reading failed so the answer can say "the client stopped" rather than
// "the update service is not reachable".
type patchIdleBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	idle time.Duration
	err  error
}

func newPatchIdleBody(w http.ResponseWriter, body io.ReadCloser) *patchIdleBody {
	return &patchIdleBody{ReadCloser: body, rc: http.NewResponseController(w), idle: patchBodyIdle}
}

func (b *patchIdleBody) Read(p []byte) (int, error) {
	if b.idle > 0 {
		_ = b.rc.SetReadDeadline(time.Now().Add(b.idle))
	}
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF && b.err == nil {
		b.err = err
	}
	return n, err
}

// clientFailed answers a forwarded upload whose own body could not be read (the client stopped or vanished).
func (b *patchIdleBody) clientFailed(w http.ResponseWriter) bool {
	if b == nil || b.err == nil {
		return false
	}
	var mbe *http.MaxBytesError
	switch {
	case errors.As(b.err, &mbe):
		writeJSON(w, http.StatusRequestEntityTooLarge, updaterError{Code: "too_large", Message: "paket izin verilen en büyük boyutu aşıyor"})
	case errors.Is(b.err, os.ErrDeadlineExceeded):
		writeJSON(w, http.StatusRequestTimeout, updaterError{Code: "upload_idle", Message: "yükleme verisi gelmiyor; yükleme duraklatıldı, aynı dosya seçilince kaldığı yerden sürer"})
	default:
		writeJSON(w, http.StatusBadRequest, updaterError{Code: "upload_interrupted", Message: "yükleme verisi okunurken bağlantı kesildi"})
	}
	return true
}

// quiet: the request gets no self-audit record of its own (a chunk; the upload's start, end and cancel are audited). The
// mark lives on this request (set by the auth middleware), never on a client-supplied value such as X-Request-ID, so no
// other request can lose its record through it. Called only once the request has passed validation: a refused chunk is
// still audited by the generic hook.
func (p *patchAdmin) quiet(r *http.Request) {
	auth.SuppressRequestAudit(r)
}

func badPatchRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, updaterError{Code: "bad_request", Message: msg})
}

// uploadView is the part of the updater's upload record the audit trail keeps.
type uploadView struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	Received  int64  `json:"received"`
	StartedBy string `json:"started_by"`
	State     string `json:"state"`
}

// uploadsCall sends one request of the chunked upload API to the updater. An updater older than 2.0.4 has no /v1/uploads:
// its router answers a plain-text 404 ("404 page not found"), while a current updater answers an unknown upload with a JSON
// error. That case becomes 501 updater_outdated, so the UI knows to send the package through the single-request
// POST /api/v1/admin/patches/upload (which every updater understands) instead of failing with a bare "internal".
func (p *patchAdmin) uploadsCall(ctx context.Context, method, path string, body io.Reader, contentLength int64, hdr map[string]string) (int, []byte, error) {
	status, data, err := p.do(ctx, method, path, body, contentLength, hdr)
	if err != nil || status != http.StatusNotFound {
		return status, data, err
	}
	var e updaterError
	if json.Unmarshal(data, &e) == nil && e.Code != "" {
		return status, data, nil
	}
	out, _ := json.Marshal(updaterError{Code: "updater_outdated",
		Message: "güncelleme servisi parçalı yüklemeyi tanımıyor (2.0.4'ten eski); paket tek istekle gönderilmeli ve güncelleme servisi de güncellenmeli"})
	return http.StatusNotImplemented, out, nil
}

func (p *patchAdmin) uploadsGet(w http.ResponseWriter, r *http.Request, path string) {
	status, data, err := p.uploadsCall(r.Context(), http.MethodGet, path, nil, -1, nil)
	if err != nil {
		p.unavailable(w, err)
		return
	}
	p.relay(w, status, data)
}

func (p *patchAdmin) uploadList(w http.ResponseWriter, r *http.Request) {
	p.uploadsGet(w, r, "/v1/uploads")
}

func (p *patchAdmin) uploadStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("upload")
	if !uploadIDRe.MatchString(id) {
		badPatchRequest(w, "geçersiz yükleme kimliği")
		return
	}
	p.uploadsGet(w, r, "/v1/uploads/"+id)
}

// uploadCreate starts a chunked upload or, for the same file (name, size, SHA-256 of its first bytes), returns the partial
// one so the client continues at its offset.
func (p *patchAdmin) uploadCreate(w http.ResponseWriter, r *http.Request) {
	if p.base == "" {
		p.unavailable(w, nil)
		return
	}
	var req struct {
		Filename   string `json:"filename"`
		Size       int64  `json:"size"`
		HeadSHA256 string `json:"head_sha256"`
		SHA256     string `json:"sha256"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		badPatchRequest(w, "geçersiz JSON gövdesi")
		return
	}
	req.Filename = strings.TrimSpace(req.Filename)
	if len(req.Filename) > 200 {
		req.Filename = req.Filename[:200]
	}
	req.Filename = strings.ToValidUTF8(req.Filename, "")
	req.SHA256 = strings.ToLower(strings.TrimSpace(req.SHA256))
	switch {
	case req.Filename == "":
		badPatchRequest(w, "dosya adı gerekli")
		return
	case req.Size <= 0:
		badPatchRequest(w, "dosya boyutu pozitif olmalı")
		return
	case req.Size > p.maxBytes:
		writeJSON(w, http.StatusRequestEntityTooLarge, updaterError{Code: "too_large", Message: "paket izin verilen en büyük boyutu aşıyor"})
		return
	case !sha256Re.MatchString(req.HeadSHA256):
		badPatchRequest(w, "head_sha256 64 onaltılık karakter olmalı")
		return
	case req.SHA256 != "" && !sha256Re.MatchString(req.SHA256):
		badPatchRequest(w, "SHA-256 değeri 64 onaltılık karakter olmalı")
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"filename": req.Filename, "size": req.Size, "head_sha256": strings.ToLower(req.HeadSHA256), "expected_sha256": req.SHA256, "operator": operatorOf(r),
	})
	details := map[string]any{"filename": req.Filename, "size": req.Size, "expected_sha256": req.SHA256}
	status, data, err := p.uploadsCall(r.Context(), http.MethodPost, "/v1/uploads", bytes.NewReader(payload), int64(len(payload)), nil)
	if err != nil {
		details["reason"] = "updater_unavailable"
		p.audit(r, "patch_upload_begin", "failure", "", details)
		p.unavailable(w, err)
		return
	}
	var resp struct {
		Upload  uploadView `json:"upload"`
		Resumed bool       `json:"resumed"`
		Error   string     `json:"error"`
	}
	_ = json.Unmarshal(data, &resp)
	details["upload_id"], details["resumed"], details["received"] = resp.Upload.ID, resp.Resumed, resp.Upload.Received
	outcome := "success"
	if status != http.StatusCreated && status != http.StatusOK {
		outcome, details["reason"] = "failure", resp.Error
		if resp.Error == "upload_busy" {
			details["held_by"] = resp.Upload.StartedBy
		}
	}
	p.audit(r, "patch_upload_begin", outcome, resp.Upload.ID, details)
	p.relay(w, status, data)
}

// uploadChunk forwards one chunk; it is not audited on its own.
func (p *patchAdmin) uploadChunk(w http.ResponseWriter, r *http.Request) {
	if p.base == "" {
		p.unavailable(w, nil)
		return
	}
	id, off := r.PathValue("upload"), r.URL.Query().Get("offset")
	if !uploadIDRe.MatchString(id) {
		badPatchRequest(w, "geçersiz yükleme kimliği")
		return
	}
	if !offsetRe.MatchString(off) {
		badPatchRequest(w, "geçersiz ofset")
		return
	}
	if r.ContentLength <= 0 {
		writeJSON(w, http.StatusLengthRequired, updaterError{Code: "length_required", Message: "parça Content-Length ile gönderilmeli"})
		return
	}
	if r.ContentLength > patchChunkMax {
		writeJSON(w, http.StatusRequestEntityTooLarge, updaterError{Code: "too_large", Message: "parça çok büyük"})
		return
	}
	chunkSHA := strings.TrimSpace(r.Header.Get("X-Chunk-SHA256"))
	if chunkSHA != "" && !sha256Re.MatchString(chunkSHA) {
		badPatchRequest(w, "X-Chunk-SHA256 64 onaltılık karakter olmalı")
		return
	}
	p.quiet(r)
	body := newPatchIdleBody(w, r.Body)
	hdr := map[string]string{"Content-Type": "application/octet-stream"}
	if chunkSHA != "" {
		hdr["X-Chunk-SHA256"] = chunkSHA
	}
	status, data, err := p.uploadsCall(r.Context(), http.MethodPut, "/v1/uploads/"+id+"?offset="+off, body, r.ContentLength, hdr)
	if err != nil {
		if body.clientFailed(w) {
			return
		}
		p.unavailable(w, err)
		return
	}
	p.relay(w, status, data)
}

// uploadComplete has the updater verify and stage the received package. Verification runs to its end and is audited
// even when the browser goes away meanwhile.
func (p *patchAdmin) uploadComplete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("upload")
	if !uploadIDRe.MatchString(id) {
		badPatchRequest(w, "geçersiz yükleme kimliği")
		return
	}
	// Verifying a multi-gigabyte package can outlast the server's write timeout (if this fails, that timeout applies).
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(patchUploadMaxDuration + 5*time.Minute))
	payload, _ := json.Marshal(map[string]string{"operator": operatorOf(r)})
	status, data, err := p.uploadsCall(context.WithoutCancel(r.Context()), http.MethodPost, "/v1/uploads/"+id+"/complete", bytes.NewReader(payload), int64(len(payload)), nil)
	if err != nil {
		p.audit(r, "patch_upload", "failure", "", map[string]any{"upload_id": id, "reason": "updater_unavailable"})
		p.unavailable(w, err)
		return
	}
	var resp struct {
		Upload uploadView `json:"upload"`
		Error  string     `json:"error"`
		Patch  struct {
			ID           string `json:"id"`
			Compatible   bool   `json:"compatible"`
			Verification struct {
				PackageSHA256 string `json:"package_sha256"`
				SignerKeyID   string `json:"signer_key_id"`
				Manifest      struct {
					Version string `json:"version"`
				} `json:"manifest"`
			} `json:"verification"`
		} `json:"patch"`
	}
	_ = json.Unmarshal(data, &resp)
	details := map[string]any{"upload_id": id, "filename": resp.Upload.Filename, "bytes": resp.Upload.Received, "started_by": resp.Upload.StartedBy}
	if status == http.StatusCreated {
		v := resp.Patch.Verification
		details["sha256"], details["signer_key"], details["version"], details["compatible"] = v.PackageSHA256, v.SignerKeyID, v.Manifest.Version, resp.Patch.Compatible
		p.audit(r, "patch_upload", "success", resp.Patch.ID, details)
	} else {
		details["reason"] = resp.Error
		p.audit(r, "patch_upload", "failure", "", details)
	}
	p.relay(w, status, data)
}

// uploadCancel stops an upload (also another administrator's) and deletes what it received.
func (p *patchAdmin) uploadCancel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("upload")
	if !uploadIDRe.MatchString(id) {
		badPatchRequest(w, "geçersiz yükleme kimliği")
		return
	}
	status, data, err := p.uploadsCall(r.Context(), http.MethodDelete, "/v1/uploads/"+id, nil, -1, nil)
	if err != nil {
		p.audit(r, "patch_upload_cancel", "failure", id, map[string]any{"reason": "updater_unavailable"})
		p.unavailable(w, err)
		return
	}
	var resp struct {
		Upload uploadView `json:"upload"`
		Error  string     `json:"error"`
	}
	_ = json.Unmarshal(data, &resp)
	details := map[string]any{"filename": resp.Upload.Filename, "kind": resp.Upload.Kind, "started_by": resp.Upload.StartedBy, "received": resp.Upload.Received}
	outcome := "success"
	if status >= 300 {
		outcome, details["reason"] = "failure", resp.Error
	}
	p.audit(r, "patch_upload_cancel", outcome, id, details)
	p.relay(w, status, data)
}
