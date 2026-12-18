// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// auditModel writes a self-audit record for a request of the model endpoints (nil-safe).
func (a *Assurance) auditModel(r *http.Request, action, outcome, target string, details map[string]any) {
	if a == nil || a.Audit == nil {
		return
	}
	a.auditReq(r, AuditCatConfig, action, outcome, "assistant_model", target, details)
}

// auditModelSystem is the record of a change the system made itself (a model copied from a peer, an automatic fitness check).
func (a *Assurance) auditModelSystem(action, outcome, target string, details map[string]any) {
	if a == nil || a.Audit == nil {
		return
	}
	a.Audit.Enqueue(AuditEvent{Category: AuditCatConfig, Action: action, Outcome: outcome, Severity: "info", Actor: "system", ActorRole: "user", AuthMethod: "session",
		TargetType: "assistant_model", TargetID: target, Details: details})
}

func modelDetails(m *ModelManifest) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return map[string]any{"name": m.Name, "file_name": m.FileName, "size": m.Size, "sha256": m.SHA256, "source": m.Source}
}

// registerAssistantModelRoutes registers the model supply endpoints (2.0.141). Every one is admin only and behind the same capability gate as the assistant card.
func (a *Assurance) registerAssistantModelRoutes(mux *http.ServeMux, analytics func(http.HandlerFunc) http.HandlerFunc) {
	s := a.Assistant
	mux.HandleFunc("GET /api/v1/analysis/assistant/model/uploads", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		lim, list, err := s.uploadList()
		if err != nil {
			writeModelErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"limits": lim, "uploads": list})
	}))
	mux.HandleFunc("POST /api/v1/analysis/assistant/model/uploads", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var req ModelUploadRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
			modelError(w, http.StatusBadRequest, "bad_request", L("geçersiz JSON gövdesi", "invalid JSON body"), nil)
			return
		}
		// An assistant service with the old start script would never load the file: refuse before any byte is sent (assistant_wrapper.go).
		if err := s.requireCurrentDefinition(r.Context()); err != nil {
			a.auditModel(r, "assistant_model_upload_begin", "failure", "", map[string]any{"filename": req.Filename, "size": req.Size, "reason": "assistant_update_required"})
			writeModelErr(w, err)
			return
		}
		v, resumed, err := s.uploadCreate(req, u.Username)
		details := map[string]any{"filename": req.Filename, "size": req.Size, "expected_sha256": req.ExpectedSHA256, "upload_id": v.ID, "resumed": resumed, "received": v.Received}
		if err != nil {
			var ue *modelUploadErr
			if errors.As(err, &ue) {
				details["reason"] = ue.code
			}
			a.auditModel(r, "assistant_model_upload_begin", "failure", v.ID, details)
			writeModelErr(w, err)
			return
		}
		a.auditModel(r, "assistant_model_upload_begin", "success", v.ID, details)
		status := http.StatusCreated
		if resumed {
			status = http.StatusOK
		}
		writeJSON(w, status, map[string]any{"upload": v, "resumed": resumed, "limits": s.up.limits()})
	}))
	mux.HandleFunc("GET /api/v1/analysis/assistant/model/uploads/{upload}", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		v, err := s.uploadGet(r.PathValue("upload"))
		if err != nil {
			writeModelErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"upload": v, "received": v.Received})
	}))
	mux.HandleFunc("PUT /api/v1/analysis/assistant/model/uploads/{upload}", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		id, off := r.PathValue("upload"), r.URL.Query().Get("offset")
		if !modelUploadIDRe.MatchString(id) {
			modelError(w, http.StatusBadRequest, "bad_id", L("geçersiz yükleme kimliği", "invalid upload id"), nil)
			return
		}
		if !offsetRe.MatchString(off) {
			modelError(w, http.StatusBadRequest, "bad_request", L("geçersiz ofset", "invalid offset"), nil)
			return
		}
		offset, _ := strconv.ParseInt(off, 10, 64)
		if r.ContentLength <= 0 {
			modelError(w, http.StatusLengthRequired, "length_required", L("parça Content-Length ile gönderilmeli", "a chunk must carry a Content-Length"), nil)
			return
		}
		if r.ContentLength > s.up.chunkLimit() {
			modelError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", L("parça çok büyük", "the chunk is too large"), map[string]any{"chunk_max_bytes": s.up.chunkLimit()})
			return
		}
		chunkSHA := strings.TrimSpace(r.Header.Get("X-Chunk-SHA256"))
		if chunkSHA != "" && !isHex64(chunkSHA) {
			modelError(w, http.StatusBadRequest, "bad_request", L("X-Chunk-SHA256 64 onaltılık karakter olmalı", "X-Chunk-SHA256 must be 64 hexadecimal characters"), nil)
			return
		}
		auth.SuppressRequestAudit(r) // a chunk gets no record of its own: the begin, the end and the cancel are audited
		body := newPatchIdleBody(w, r.Body)
		v, err := s.uploadChunk(r.Context(), id, offset, r.ContentLength, body, http.NewResponseController(w), chunkSHA)
		if err != nil {
			writeModelErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"upload": v, "received": v.Received})
	}))
	mux.HandleFunc("POST /api/v1/analysis/assistant/model/uploads/{upload}/complete", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		id := r.PathValue("upload")
		// Hashing a model of many gigabytes can outlast the server's write timeout.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(3 * time.Hour))
		done := func(m *ModelManifest, v ModelUploadView, err error) {
			details := modelDetails(m)
			details["upload_id"], details["filename"], details["bytes"] = id, v.Filename, v.Received
			if err != nil {
				var ue *modelUploadErr
				if errors.As(err, &ue) {
					details["reason"] = ue.code
				}
				a.auditModel(r, "assistant_model_uploaded", "failure", id, details)
				return
			}
			a.auditModel(r, "assistant_model_uploaded", "success", m.Name, details)
		}
		m, v, err := s.uploadComplete(r.Context(), id, u.Username, done)
		if err != nil {
			writeModelErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"upload": v, "model": m, "check": "scheduled"})
	}))
	mux.HandleFunc("DELETE /api/v1/analysis/assistant/model/uploads/{upload}", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		id := r.PathValue("upload")
		v, err := s.uploadCancel(id)
		details := map[string]any{"filename": v.Filename, "started_by": v.StartedBy, "received": v.Received}
		if err != nil {
			var ue *modelUploadErr
			if errors.As(err, &ue) {
				details["reason"] = ue.code
			}
			a.auditModel(r, "assistant_model_upload_cancel", "failure", id, details)
			writeModelErr(w, err)
			return
		}
		a.auditModel(r, "assistant_model_upload_cancel", "success", id, details)
		writeJSON(w, http.StatusOK, map[string]any{"upload": v})
	}))

	mux.HandleFunc("GET /api/v1/analysis/assistant/model/incoming", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		if !s.localDir() {
			writeModelErr(w, noVolumeErr(s))
			return
		}
		ready, err := s.readyModels()
		if err != nil {
			writeModelErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ready)
	}))
	mux.HandleFunc("POST /api/v1/analysis/assistant/model/incoming/activate", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in struct {
			Name string `json:"name"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		if !s.localDir() {
			writeModelErr(w, noVolumeErr(s))
			return
		}
		name := strings.TrimSpace(in.Name)
		if err := s.requireCurrentDefinition(r.Context()); err != nil {
			a.auditModel(r, "assistant_model_activated", "failure", in.Name, map[string]any{"file": in.Name, "reason": "assistant_update_required"})
			writeModelErr(w, err)
			return
		}
		// The verification of a large file takes minutes: the work runs in the background (not on this request's context) and the status reports it.
		done := func(m *ModelManifest, err error) {
			details := modelDetails(m)
			details["file"] = name
			if err != nil {
				details["reason"] = err.Error()
				a.auditModel(r, "assistant_model_activated", "failure", name, details)
				return
			}
			a.auditModel(r, "assistant_model_activated", "success", m.Name, details)
		}
		v, err := s.startIncomingActivation(name, u.Username, done)
		if err != nil {
			a.auditModel(r, "assistant_model_activated", "failure", in.Name, map[string]any{"file": in.Name, "reason": err.Error()})
			writeModelErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "activation": v})
	}))

	mux.HandleFunc("DELETE /api/v1/analysis/assistant/model/incoming", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if !s.localDir() {
			writeModelErr(w, noVolumeErr(s))
			return
		}
		res, err := s.removeIncoming(name)
		if err != nil {
			a.auditModel(r, "assistant_model_incoming_deleted", "failure", name, map[string]any{"file": name, "reason": err.Error()})
			writeModelErr(w, err)
			return
		}
		a.auditModel(r, "assistant_model_incoming_deleted", "success", res.Name, map[string]any{"file": res.Name, "size": res.Size})
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "file": res})
	}))

	mux.HandleFunc("DELETE /api/v1/analysis/assistant/model", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		m, _ := s.model()
		if err := s.requireCurrentDefinition(r.Context()); err != nil {
			a.auditModel(r, "assistant_model_deleted", "failure", m.Name, map[string]any{"reason": "assistant_update_required"})
			writeModelErr(w, err)
			return
		}
		// The active model is never deleted (2.0.141): replace it by another model first; the replaced model returns to the ready list and is deleted there.
		if _, have := s.model(); have {
			a.auditModel(r, "assistant_model_deleted", "failure", m.Name, map[string]any{"reason": errCodeNoDeleteActive})
			writeModelErr(w, errActiveDelete())
			return
		}
		if err := s.deleteModel(r.Context()); err != nil {
			status := http.StatusInternalServerError
			code := "internal"
			if errors.Is(err, errModelNone) {
				status, code = http.StatusNotFound, "no_model"
			}
			a.auditModel(r, "assistant_model_deleted", "failure", m.Name, map[string]any{"reason": err.Error()})
			modelError(w, status, code, locOfErr(err), nil)
			return
		}
		a.auditModel(r, "assistant_model_deleted", "success", m.Name, modelDetails(&m))
		writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
	}))

	// Deactivate: the local model is turned off; the file stays in the ready list (it is deleted there like any other). In a cluster the other nodes follow.
	mux.HandleFunc("POST /api/v1/analysis/assistant/model/deactivate", analytics(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
			return
		}
		m, _ := s.model()
		if err := s.requireCurrentDefinition(r.Context()); err != nil {
			a.auditModel(r, "assistant_model_deactivated", "failure", m.Name, map[string]any{"reason": "assistant_update_required"})
			writeModelErr(w, err)
			return
		}
		prev, err := s.deactivateModel(r.Context(), true)
		if err != nil {
			status, code := http.StatusInternalServerError, "internal"
			if errors.Is(err, errModelNone) {
				status, code = http.StatusNotFound, "no_model"
			}
			a.auditModel(r, "assistant_model_deactivated", "failure", m.Name, map[string]any{"reason": err.Error()})
			modelError(w, status, code, locOfErr(err), nil)
			return
		}
		a.auditModel(r, "assistant_model_deactivated", "success", prev.Name, modelDetails(&prev))
		writeJSON(w, http.StatusOK, map[string]any{"deactivated": true})
	}))

	mux.HandleFunc("POST /api/v1/analysis/assistant/model/check", analytics(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		m, have := s.model()
		if !have {
			modelError(w, http.StatusConflict, "no_model", L("bu düğümde etkin model yok", "this node has no active model"), nil)
			return
		}
		// The check talks to the running server: against an old-script service it would test the earlier model and report it as the new one.
		if err := s.requireCurrentDefinition(r.Context()); err != nil {
			writeModelErr(w, err)
			return
		}
		started := s.startModelCheck(u.Username)
		a.auditModel(r, "assistant_model_check", "success", m.Name, map[string]any{"started": started})
		writeJSON(w, http.StatusAccepted, map[string]any{"started": started, "check": s.modelCheck(r.Context())})
	}))
}
