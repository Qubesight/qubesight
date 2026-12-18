// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/patch"
	"github.com/qubesight/control-plane/internal/updatechannel"
)

// Server exposes the engine over HTTP. Everything below /v1 needs the shared internal token; /public/status and
// /healthz are unauthenticated and reveal nothing beyond coarse progress.
type Server struct {
	Eng       *Engine
	Token     string
	MaxUpload int64
	Log       *log.Logger
	// Uploads holds the node's upload slot and the resumable uploads; Handler opens it below the state directory when nil.
	Uploads *Uploads
	// LogLimits bounds the live log streams (logs.go); zero fields take DefaultLogLimits.
	LogLimits LogLimits

	logs logState
}

// APIError is the JSON error body.
type APIError struct {
	Code    string `json:"error"`
	Message string `json:"message"`
}

// infraAPIError is the error body of the infrastructure update: Turkish message plus the English text (the control plane shows the one that matches
// the interface language and logs the English one).
type infraAPIError struct {
	Code      string       `json:"error"`
	Message   string       `json:"message"`
	MessageEN string       `json:"message_en"`
	Blocks    []InfraBlock `json:"blocks,omitempty"`
}

// Handler builds the route table.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /public/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		respondJSON(w, http.StatusOK, s.Eng.PublicStatus())
	})

	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got := r.Header.Get("X-Internal-Token")
			if got == "" {
				got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			if s.Token == "" || len(got) != len(s.Token) || subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
				writeErr(w, http.StatusUnauthorized, "unauthorized", "a valid internal service token is required")
				return
			}
			h(w, r)
		}
	}

	mux.HandleFunc("GET /v1/state", auth(func(w http.ResponseWriter, r *http.Request) {
		respondJSON(w, http.StatusOK, s.Eng.State(r.Context()))
	}))

	if s.Uploads == nil {
		up, err := OpenUploads(s.Eng.Store.UploadsDir(), s.maxUpload())
		if err != nil && s.Log != nil {
			s.Log.Printf("[updater] the upload directory cannot be opened (%v): resumable uploads are kept in memory only", err)
		}
		if up == nil {
			up = &Uploads{Dir: s.Eng.Store.UploadsDir(), MaxSize: s.maxUpload(), items: map[string]*uploadEntry{}}
		}
		s.Uploads = up
	}
	if s.Uploads.MaxSize == 0 {
		s.Uploads.MaxSize = s.maxUpload()
	}

	mux.HandleFunc("POST /v1/patches", auth(s.handleUpload))
	mux.HandleFunc("GET /v1/uploads", auth(func(w http.ResponseWriter, r *http.Request) {
		respondJSON(w, http.StatusOK, map[string]any{"uploads": s.Uploads.List(), "limits": s.Uploads.Limits()})
	}))
	mux.HandleFunc("POST /v1/uploads", auth(s.handleUploadCreate))
	mux.HandleFunc("GET /v1/uploads/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Uploads.Get(r.PathValue("id"))
		if err != nil {
			s.uploadError(w, v, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"upload": v})
	}))
	mux.HandleFunc("PUT /v1/uploads/{id}", auth(s.handleUploadChunk))
	mux.HandleFunc("POST /v1/uploads/{id}/complete", auth(s.handleUploadComplete))
	mux.HandleFunc("DELETE /v1/uploads/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.Uploads.Cancel(r.Context(), r.PathValue("id"))
		if err != nil {
			s.uploadError(w, v, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"status": "cancelled", "upload": v})
	}))
	mux.HandleFunc("GET /v1/patches", auth(func(w http.ResponseWriter, r *http.Request) {
		recs, err := s.Eng.Patches(r.Context())
		if err != nil {
			s.internal(w, err)
			return
		}
		if recs == nil {
			recs = []*PatchRecord{}
		}
		respondJSON(w, http.StatusOK, recs)
	}))
	mux.HandleFunc("GET /v1/patches/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		rec, err := s.Eng.Patch(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, "not_found", "no such staged patch")
			return
		}
		respondJSON(w, http.StatusOK, rec)
	}))
	mux.HandleFunc("DELETE /v1/patches/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if cur := s.Eng.Current(); cur != nil && !cur.Terminal() && cur.PatchID == id {
			writeErr(w, http.StatusConflict, "busy", "the patch is being applied")
			return
		}
		if _, err := s.Eng.Store.LoadPatchRecord(id); err != nil {
			writeErr(w, http.StatusNotFound, "not_found", "no such staged patch")
			return
		}
		if err := s.Eng.Store.DeletePatch(id); err != nil {
			s.internal(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	}))

	mux.HandleFunc("POST /v1/patches/{id}/source-switch", auth(func(w http.ResponseWriter, r *http.Request) {
		rec, err := s.Eng.MarkSourceSwitch(r.Context(), r.PathValue("id"))
		if err != nil {
			s.mapError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, rec)
	}))
	mux.HandleFunc("POST /v1/runs", auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PatchID         string   `json:"patch_id"`
			Operator        string   `json:"operator"`
			AcceptUnhealthy []string `json:"accept_unhealthy,omitempty"` // infrastructure services accepted as unhealthy (named confirmation)
			UnfinishedInfra []string `json:"unfinished_infra,omitempty"` // services the caller knows have a failed or unfinished infrastructure run (cluster)
		}
		if !decodeBody(w, r, &req) {
			return
		}
		run, err := s.Eng.StartWith(r.Context(), req.PatchID, cleanOperator(req.Operator), StartOptions{AcceptUnhealthy: req.AcceptUnhealthy, UnfinishedInfra: req.UnfinishedInfra})
		var cf *InfraConfirmError
		if errors.As(err, &cf) {
			respondJSON(w, http.StatusConflict, infraConfirmBody(cf))
			return
		}
		if err != nil {
			s.mapError(w, err)
			return
		}
		respondJSON(w, http.StatusAccepted, run)
	}))
	mux.HandleFunc("GET /v1/runs/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		run, err := s.Eng.GetRun(r.PathValue("id"))
		if err != nil {
			writeErr(w, http.StatusNotFound, "not_found", "no such run")
			return
		}
		resp := map[string]any{"run": run}
		if a := r.URL.Query().Get("after"); a != "" {
			after, _ := strconv.Atoi(a)
			evs, err := s.Eng.Store.Events(run.ID, after, 500)
			if err != nil {
				s.internal(w, err)
				return
			}
			resp["events"] = evs
		}
		respondJSON(w, http.StatusOK, resp)
	}))
	mux.HandleFunc("POST /v1/runs/{id}/abort", auth(func(w http.ResponseWriter, r *http.Request) {
		if err := s.Eng.Abort(r.PathValue("id")); err != nil {
			if errors.Is(err, ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not_found", "there is no active run with this id")
				return
			}
			writeErr(w, http.StatusConflict, "too_late", err.Error())
			return
		}
		respondJSON(w, http.StatusAccepted, map[string]string{"status": "abort_requested"})
	}))
	mux.HandleFunc("POST /v1/rollback", auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Operator string `json:"operator"`
		}
		if !decodeBody(w, r, &req) {
			return
		}
		run, err := s.Eng.Rollback(r.Context(), cleanOperator(req.Operator))
		if err != nil {
			s.mapError(w, err)
			return
		}
		respondJSON(w, http.StatusAccepted, run)
	}))
	// Update channel (docs/UPDATES.md): the control plane fetches the signed channel manifest from the internet (the updater has no
	// outbound network) and asks the updater to check the signature with ITS trust store - the same embedded release keys, trust
	// directory keys and revocation records that decide which patches are accepted.
	mux.HandleFunc("POST /v1/channel/verify", auth(s.handleChannelVerify))
	// Live logs of the product's services (logs.go): the control plane relays them to Operations -> Live Logs.
	mux.HandleFunc("GET /v1/logs", auth(s.handleLogTargets))
	mux.HandleFunc("GET /v1/logs/{service}", auth(s.handleLogStream))
	// "Update infrastructure" of a single server (infra.go).
	mux.HandleFunc("GET /v1/own-images", auth(s.handleOwnImages))
	// archives of the self-built images the control plane downloaded from the update channel (own_image_stage.go)
	mux.HandleFunc("POST /v1/infra/own-images/stage", auth(s.handleOwnImageStageBegin))
	mux.HandleFunc("PUT /v1/infra/own-images/stage", auth(s.handleOwnImageStageChunk))
	mux.HandleFunc("POST /v1/infra/own-images/stage/complete", auth(s.handleOwnImageStageComplete))
	mux.HandleFunc("DELETE /v1/infra/own-images/stage", auth(s.handleOwnImageStageCancel))
	mux.HandleFunc("GET /v1/infra", auth(func(w http.ResponseWriter, r *http.Request) {
		respondJSON(w, http.StatusOK, s.Eng.InfraState(r.Context()))
	}))
	mux.HandleFunc("POST /v1/infra/preview", auth(s.handleInfraPreview))
	mux.HandleFunc("POST /v1/infra/start", auth(s.handleInfraStart))
	// the control plane's part of the local MinIO step (infra_minio.go): it never starts anything by itself, it only drives the swap that the suite run prepared.
	mux.HandleFunc("GET /v1/infra/minio/run", auth(func(w http.ResponseWriter, r *http.Request) { respondJSON(w, http.StatusOK, s.Eng.MinioRun()) }))
	mux.HandleFunc("POST /v1/infra/minio/swap", auth(s.handleMinioCall("swap")))
	mux.HandleFunc("POST /v1/infra/minio/rollback", auth(s.handleMinioCall("rollback")))
	mux.HandleFunc("POST /v1/infra/minio/progress", auth(s.handleMinioCall("progress")))
	mux.HandleFunc("POST /v1/infra/minio/finish", auth(s.handleMinioCall("finish")))
	mux.HandleFunc("GET /v1/history", auth(func(w http.ResponseWriter, r *http.Request) {
		h, err := s.Eng.Store.History()
		if err != nil {
			s.internal(w, err)
			return
		}
		if h == nil {
			h = []HistoryEntry{}
		}
		respondJSON(w, http.StatusOK, h)
	}))
	return s.logged(mux)
}

func (s *Server) maxUpload() int64 {
	if s.MaxUpload > 0 {
		return s.MaxUpload
	}
	return s.Eng.Cfg.Limits.MaxPackageBytes
}

func (s *Server) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		// Polling and every accepted chunk would drown the log; a refused chunk is logged.
		quiet := (r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/v1/runs") || strings.HasPrefix(r.URL.Path, "/v1/uploads"))) ||
			(r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/logs") && rec.status < 400) ||
			(r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/uploads/") && rec.status < 400)
		if s.Log != nil && r.URL.Path != "/healthz" && r.URL.Path != "/public/status" && !quiet {
			// %q: the path is chosen by the caller and must not be able to forge log lines
			s.Log.Printf("[updater] %s %q -> %d (%s)", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

// Unwrap lets handlers reach the connection through http.ResponseController (the upload idle deadline needs it).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// handleUpload stages a package streamed in the request body. The package is verified while it is read; nothing
// reaches the staging area unless the signature and every digest check out.
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	max := s.maxUpload()
	// Refuse early when the announced size cannot fit (staging needs the package size plus the extracted copy's headroom).
	if r.ContentLength > 0 {
		if free, err := freeBytes(s.Eng.Store.Dir); err == nil && uint64(r.ContentLength)+uint64(r.ContentLength)/5 > free {
			writeErr(w, http.StatusInsufficientStorage, "disk_full", fmt.Sprintf("not enough free space for a %d MiB package (%d MiB free)", r.ContentLength>>20, free>>20))
			return
		}
	}
	// The single-request upload takes the node's upload slot like a chunked one: it is refused while another upload
	// flows, shows up in GET /v1/uploads, can be cancelled, and ends when no byte arrives for the idle timeout.
	filename, operator := r.Header.Get("X-Patch-Filename"), cleanOperator(r.Header.Get("X-Operator"))
	tr, end, err := s.Uploads.BeginStream(filename, operator, r.ContentLength, r.Body, http.NewResponseController(w))
	if err != nil {
		s.uploadError(w, UploadView{}, err)
		return
	}
	defer end()
	body := http.MaxBytesReader(w, io.NopCloser(tr), max)
	rec, err := s.Eng.Stage(r.Context(), body, filename, operator, strings.TrimSpace(r.Header.Get("X-Expected-SHA256")))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the package exceeds the upload limit")
			return
		}
		if cause := tr.cause(); cause != nil {
			s.uploadError(w, UploadView{}, cause)
			return
		}
		s.mapError(w, err)
		return
	}
	respondJSON(w, http.StatusCreated, rec)
}

func (s *Server) mapError(w http.ResponseWriter, err error) {
	status, code, msg := classifyError(err)
	if status == http.StatusInternalServerError && s.Log != nil {
		s.Log.Printf("[updater] internal error: %v", err)
	}
	writeErr(w, status, code, msg)
}

// classifyError maps an engine error to the HTTP status and the machine-readable code the UI translates.
func classifyError(err error) (int, string, string) {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return http.StatusInsufficientStorage, "disk_full", "the disk is full"
	case errors.Is(err, ErrBusy):
		return http.StatusConflict, "busy", err.Error()
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, "not_found", err.Error()
	case errors.Is(err, patch.ErrTooLarge):
		return http.StatusRequestEntityTooLarge, "too_large", err.Error()
	case errors.Is(err, patch.ErrUntrusted):
		return http.StatusUnprocessableEntity, "untrusted_signer", err.Error()
	case errors.Is(err, patch.ErrBadSignature):
		return http.StatusUnprocessableEntity, "bad_signature", err.Error()
	case errors.Is(err, patch.ErrUnsigned):
		return http.StatusUnprocessableEntity, "unsigned", err.Error()
	case errors.Is(err, patch.ErrDigestMismatch):
		return http.StatusUnprocessableEntity, "digest_mismatch", err.Error()
	case errors.Is(err, patch.ErrPackageMismatch):
		return http.StatusUnprocessableEntity, "package_hash_mismatch", err.Error()
	case errors.Is(err, patch.ErrFormat):
		return http.StatusUnprocessableEntity, "malformed", err.Error()
	case errors.Is(err, ErrRollbackImagesMissing):
		return http.StatusConflict, "rollback_images_missing", err.Error()
	case errors.Is(err, patch.ErrIncompatible):
		return http.StatusConflict, "incompatible", err.Error()
	default:
		return http.StatusInternalServerError, "internal", redact(err.Error())
	}
}

// ---- resumable uploads (uploads.go) ----

// uploadErrBody is an APIError that also names the upload concerned and, for an offset error, where it stands.
type uploadErrBody struct {
	APIError
	Upload   *UploadView `json:"upload,omitempty"`
	Received *int64      `json:"received,omitempty"`
}

// uploadError answers a failed upload call. Errors of the transfer itself (idle, cancelled, a newer request took over,
// the client vanished) are checked first: the package reader wraps them, and they must not read as a malformed package.
func (s *Server) uploadError(w http.ResponseWriter, v UploadView, err error) {
	body := uploadErrBody{}
	if v.ID != "" {
		body.Upload = &v
	}
	status := http.StatusConflict
	var (
		busy   *BusyError
		off    *OffsetError
		failed *FailedError
		bad    *BadRequestError
		mbe    *http.MaxBytesError
	)
	switch {
	case errors.As(err, &busy):
		body.APIError = APIError{"upload_busy", busy.Error()}
		body.Upload = &busy.Upload
	case errors.As(err, &off):
		code := "upload_offset"
		if off.Incomplete {
			code = "upload_incomplete"
		}
		body.APIError, body.Received = APIError{code, off.Error()}, &off.Received
	case errors.Is(err, ErrUploadIdle):
		status, body.APIError = http.StatusRequestTimeout, APIError{"upload_idle", err.Error()}
	case errors.Is(err, ErrUploadCancelled):
		body.APIError = APIError{"upload_cancelled", err.Error()}
	case errors.Is(err, ErrUploadPreempted):
		body.APIError = APIError{"upload_preempted", err.Error()}
	case errors.Is(err, ErrUploadInterrupted):
		status, body.APIError = http.StatusBadRequest, APIError{"upload_interrupted", err.Error()}
	case errors.Is(err, ErrUploadConflict):
		body.APIError = APIError{"upload_conflict", err.Error()}
	case errors.Is(err, ErrUploadVerifying):
		body.APIError = APIError{"upload_verifying", err.Error()}
	case errors.Is(err, ErrUploadClosed):
		body.APIError = APIError{"upload_closed", err.Error()}
	case errors.Is(err, ErrUploadHead):
		status, body.APIError = http.StatusUnprocessableEntity, APIError{"upload_head_mismatch", err.Error()}
	case errors.Is(err, ErrUploadChunkHash):
		status, body.APIError = http.StatusUnprocessableEntity, APIError{"upload_chunk_hash", err.Error()}
	case errors.Is(err, ErrLengthRequired):
		status, body.APIError = http.StatusLengthRequired, APIError{"length_required", err.Error()}
	case errors.As(err, &bad):
		status, body.APIError = http.StatusBadRequest, APIError{"bad_request", bad.Msg}
	case errors.As(err, &failed):
		status, body.APIError = failed.Status, APIError{failed.Code, failed.Message}
	case errors.As(err, &mbe):
		status, body.APIError = http.StatusRequestEntityTooLarge, APIError{"too_large", "the package exceeds the upload limit"}
	default:
		var code, msg string
		status, code, msg = classifyError(err)
		if status == http.StatusInternalServerError {
			if s.Log != nil {
				s.Log.Printf("[updater] upload: internal error: %v", redact(err.Error()))
			}
			msg = "an internal error occurred; see the update service log"
		}
		body.APIError = APIError{code, msg}
	}
	respondJSON(w, status, body)
}

func (s *Server) handleUploadCreate(w http.ResponseWriter, r *http.Request) {
	var req UploadRequest
	if !decodeBody(w, r, &req) {
		return
	}
	v, resumed, err := s.Uploads.Create(req)
	if err != nil {
		s.uploadError(w, v, err)
		return
	}
	status := http.StatusCreated
	if resumed {
		status = http.StatusOK
	}
	respondJSON(w, status, map[string]any{"upload": v, "resumed": resumed, "limits": s.Uploads.Limits()})
}

func (s *Server) handleUploadChunk(w http.ResponseWriter, r *http.Request) {
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeErr(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
		return
	}
	v, err := s.Uploads.Append(r.Context(), r.PathValue("id"), offset, r.ContentLength, r.Body, http.NewResponseController(w), r.Header.Get("X-Chunk-SHA256"))
	if err != nil {
		s.uploadError(w, v, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"upload": v})
}

func (s *Server) handleUploadComplete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Operator string `json:"operator"`
	}
	if r.ContentLength != 0 && !decodeBody(w, r, &req) {
		return
	}
	v, rec, err := s.Uploads.Complete(r.Context(), r.PathValue("id"), cleanOperator(req.Operator), s.Eng.Stage)
	if err != nil {
		s.uploadError(w, v, err)
		return
	}
	if rec == nil { // finished earlier: answer with the staged patch it produced
		var perr error
		if rec, perr = s.Eng.Patch(r.Context(), v.PatchID); perr != nil {
			writeErr(w, http.StatusNotFound, "not_found", "the package of this upload is no longer staged")
			return
		}
	}
	respondJSON(w, http.StatusCreated, map[string]any{"upload": v, "patch": rec})
}

// internal answers an unexpected failure: the cause (file paths, command output) goes to the updater's log, the caller
// gets a stable message.
func (s *Server) internal(w http.ResponseWriter, err error) {
	if s.Log != nil {
		s.Log.Printf("[updater] internal error: %v", redact(err.Error()))
	}
	writeErr(w, http.StatusInternalServerError, "internal", "an internal error occurred; see the update service log")
}

func cleanOperator(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		if b.Len() >= 80 {
			break
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// infraBodyMax is the largest Update-infrastructure request the updater reads. The control plane sends the release's own files with it
// (docker-compose.yml alone is ~50 KB, plus the ClickHouse settings and the Kafka script): at the 64 KiB of the other routes the body was cut
// off mid-document and every preview and start answered "invalid JSON body".
const infraBodyMax = 1 << 20

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeBodyMax(w, r, v, 64<<10)
}

func decodeBodyMax(w http.ResponseWriter, r *http.Request, v any, max int64) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, max))
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

func respondJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	respondJSON(w, status, APIError{Code: code, Message: msg})
}

// secretFromEnv resolves a secret from NAME or, when that is empty, from the file named by NAME_FILE.
func secretFromEnv(name string) string {
	if t := strings.TrimSpace(os.Getenv(name)); t != "" {
		return t
	}
	if f := os.Getenv(name + "_FILE"); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// TokenFromEnv resolves the token the control plane must present to the updater (UPDATER_API_TOKEN or ..._FILE). It is
// deliberately NOT the stack-wide INTERNAL_API_TOKEN: the worker, the SNMP receiver and the public gateway hold that one,
// and none of them may be able to drive the component that has the Docker socket.
func TokenFromEnv() string { return secretFromEnv("UPDATER_API_TOKEN") }

// GatewayTokenFromEnv resolves the token the updater presents to the gateway's admin listener (GATEWAY_ADMIN_TOKEN or
// ..._FILE). Only the updater and the gateway know it.
func GatewayTokenFromEnv() string { return secretFromEnv("GATEWAY_ADMIN_TOKEN") }

// handleChannelVerify checks a channel manifest signature against the updater's trust store. The body carries the exact manifest
// bytes and the detached signature document (both base64); nothing is parsed before the signature verifies.
func (s *Server) handleChannelVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Manifest  []byte `json:"manifest"`
		Signature []byte `json:"signature"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 2*updatechannel.MaxManifestBytes))
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	k, err := updatechannel.VerifyWith(s.Eng.trust(), req.Manifest, req.Signature)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, updatechannel.Code(err), err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"key_id": k.ID, "key_name": k.Name})
}

func (s *Server) handleInfraPreview(w http.ResponseWriter, r *http.Request) {
	var req InfraRequest
	if !decodeBodyMax(w, r, &req, infraBodyMax) {
		return
	}
	v, err := s.Eng.InfraPreview(r.Context(), req)
	if err != nil {
		s.infraError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, v)
}

func (s *Server) handleInfraStart(w http.ResponseWriter, r *http.Request) {
	var req InfraRequest
	if !decodeBodyMax(w, r, &req, infraBodyMax) {
		return
	}
	req.Operator = cleanOperator(req.Operator)
	run, err := s.Eng.InfraStart(r.Context(), req)
	if err != nil {
		s.infraError(w, err)
		return
	}
	respondJSON(w, http.StatusAccepted, run)
}

// minioCallBody is the body of the control plane's calls of the local MinIO step.
type minioCallBody struct {
	RunID   string `json:"run_id"`
	Key     string `json:"key,omitempty"`     // progress: the step
	State   string `json:"state,omitempty"`   // progress: running | done | failed | skipped
	Outcome string `json:"outcome,omitempty"` // finish: committed | rolled_back | unverified | failed
	TR      string `json:"tr,omitempty"`
	EN      string `json:"en,omitempty"`
}

func (s *Server) handleMinioCall(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b minioCallBody
		if !decodeBody(w, r, &b) {
			return
		}
		var err error
		switch kind {
		case "swap":
			err = s.Eng.MinioSwap(b.RunID)
		case "rollback":
			err = s.Eng.MinioRollback(b.RunID)
		case "progress":
			err = s.Eng.MinioProgress(b.RunID, b.Key, b.State, b.TR, b.EN)
		case "finish":
			err = s.Eng.MinioFinish(b.RunID, b.Outcome, b.TR, b.EN)
		}
		switch {
		case err == nil:
			respondJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
		case errors.Is(err, ErrMinioState):
			respondJSON(w, http.StatusConflict, infraAPIError{Code: "minio_state", Message: "MinIO değişimi bu çağrıyı kabul eden durumda değil", MessageEN: "The MinIO swap is not in a state that accepts this call"})
		default:
			s.mapError(w, err)
		}
	}
}

// infraConfirmBody is the answer that asks for the administrator's confirmation: the code, the services, the confirmation keys and the text of each in both languages.
func infraConfirmBody(e *InfraConfirmError) infraAPIError {
	b := infraAPIError{Code: "confirm_required", Message: "Onay gerekli", MessageEN: "Confirmation required"}
	for _, svc := range e.Services {
		t := infraupg.UnhealthyPatchConfirmText(svc)
		b.Blocks = append(b.Blocks, InfraBlock{Code: "confirm", Detail: infraConfirmKey(svc), Reason: t.TR, ReasonEN: t.EN})
	}
	return b
}

// infraError maps the errors of the infrastructure action; the refusal carries every reason in both languages.
func (s *Server) infraError(w http.ResponseWriter, err error) {
	var ref *InfraRefusal
	switch {
	case errors.As(err, &ref):
		respondJSON(w, http.StatusUnprocessableEntity, infraAPIError{Code: "refused", Message: "Güncelleme başlatılamadı; nedenler listede", MessageEN: "The update cannot start; the reasons are listed", Blocks: ref.Blocks})
	case errors.Is(err, ErrInfraChanged):
		respondJSON(w, http.StatusConflict, infraAPIError{Code: "changed", Message: "Önizlemeden sonra durum değişti; önizlemeyi yenileyin", MessageEN: "The state changed after the preview; refresh the preview"})
	case errors.Is(err, ErrInfraAutoContinue):
		respondJSON(w, http.StatusConflict, infraAPIError{Code: "auto_continue",
			Message:   "Güncelleme servisi yarım kalan Redpanda işini şu an kendiliğinden sürdürüyor (Kafka portu iş bitene dek kapalı). Bitmesini bekleyin; ilerleme bu ekranda görünür.",
			MessageEN: "The update service is continuing the interrupted Redpanda job by itself right now (the Kafka port stays closed until it ends). Wait for it to finish; its progress is shown on this screen."})
	case errors.Is(err, ErrInfraService):
		writeErr(w, http.StatusBadRequest, "service", err.Error())
	case errors.Is(err, ErrInfraNoConfig):
		writeErr(w, http.StatusBadRequest, "config", err.Error())
	default:
		s.mapError(w, err)
	}
}
