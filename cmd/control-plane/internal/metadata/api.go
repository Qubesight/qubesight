// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"crypto/subtle"
	"encoding/json"
	"github.com/qubesight/control-plane/internal/locerr"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Manager coordinates the HTTP handlers and the metadata repository access.
type Manager struct {
	Repo Repository
}

// NewManager creates a new Manager instance.
func NewManager(repo Repository) *Manager {
	return &Manager{Repo: repo}
}

// InternalAuthMiddleware authenticates requests coming from remote workers or internal processes.
func InternalAuthMiddleware(next http.HandlerFunc) http.HandlerFunc {
	// The token is read from the same sources as the token authentication middleware (an environment variable or INTERNAL_API_TOKEN_FILE); the internal endpoints must not return 503 just because it is
	// defined only in the file.
	expectedSecret := os.Getenv("INTERNAL_API_TOKEN")
	if expectedSecret == "" {
		expectedSecret = os.Getenv("WORKER_SHARED_SECRET")
	}
	if expectedSecret == "" {
		if f := os.Getenv("INTERNAL_API_TOKEN_FILE"); f != "" {
			if data, err := os.ReadFile(f); err == nil {
				expectedSecret = strings.TrimSpace(string(data))
			}
		}
	}
	if expectedSecret == "" {
		dir := os.Getenv("SECRETS_DIR")
		if dir == "" {
			dir = "./secrets"
		}
		if data, err := os.ReadFile(filepath.Join(dir, "internal_service_token")); err == nil {
			expectedSecret = strings.TrimSpace(string(data))
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if expectedSecret == "" {
			http.Error(w, "internal authentication is not configured", http.StatusServiceUnavailable)
			return
		}
		{
			token := r.Header.Get("X-Internal-Token")
			if token == "" {
				authHeader := r.Header.Get("Authorization")
				if strings.HasPrefix(authHeader, "Bearer ") {
					token = strings.TrimPrefix(authHeader, "Bearer ")
				}
			}
			if subtle.ConstantTimeCompare([]byte(token), []byte(expectedSecret)) != 1 {
				http.Error(w, `{"error":"unauthorized: invalid or missing internal token"}`, http.StatusUnauthorized)
				return
			}
		}
		next(w, r)
	}
}

// CheckpointHandler handles GET and POST /api/v1/internal/checkpoints requests.
func (m *Manager) CheckpointHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodPost:
		var cp Checkpoint
		if err := json.NewDecoder(r.Body).Decode(&cp); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "geçersiz JSON gövdesi: " + err.Error()})
			return
		}
		if cp.SourceID == "" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "source_id zorunludur"})
			return
		}

		if err := m.Repo.SaveCheckpoint(r.Context(), &cp); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": "checkpoint kaydedilemedi: " + err.Error()})
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "ok",
			"checkpoint": cp,
		})

	case http.MethodGet:
		sourceID := r.URL.Query().Get("source_id")
		stream := r.URL.Query().Get("stream")
		partition := r.URL.Query().Get("partition")

		if sourceID == "" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "source_id sorgu parametresi zorunludur"})
			return
		}

		cp, err := m.Repo.GetCheckpoint(r.Context(), sourceID, stream, partition)
		if err != nil {
			if err == ErrNotFound {
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"error": "checkpoint bulunamadı"})
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(cp)

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		json.NewEncoder(w).Encode(map[string]string{"error": "method not allowed"})
	}
}

// QuarantineHandler handles GET and POST /api/v1/internal/quarantine requests.
func (m *Manager) QuarantineHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodPost:
		var req struct {
			SourceType  string `json:"source_type"`
			SourceID    string `json:"source_id"`
			RawPayload  string `json:"raw_payload"`
			ErrorDetail string `json:"error_detail"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "geçersiz JSON: " + err.Error()})
			return
		}
		if req.RawPayload == "" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "raw_payload boş olamaz"})
			return
		}

		q := NewQuarantinedEvent(req.SourceType, req.SourceID, req.RawPayload, req.ErrorDetail)
		if err := m.Repo.SaveQuarantine(r.Context(), q); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": "karantina kaydı oluşturulamadı: " + err.Error()})
			return
		}

		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "quarantined",
			"quarantine": q,
		})

	case http.MethodGet:
		limit := 50
		offset := 0
		if l := r.URL.Query().Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err == nil && n > 0 {
				limit = n
			}
		}
		if o := r.URL.Query().Get("offset"); o != "" {
			if n, err := strconv.Atoi(o); err == nil && n >= 0 {
				offset = n
			}
		}

		list, err := m.Repo.ListQuarantine(r.Context(), limit, offset)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"total": len(list),
			"items": list,
		})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		json.NewEncoder(w).Encode(map[string]string{"error": "method not allowed"})
	}
}

// AssetsHandler handles GET, POST, DELETE /api/v1/assets requests.
func (m *Manager) AssetsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		id := r.URL.Query().Get("id")
		if id != "" {
			a, err := m.Repo.GetAsset(r.Context(), id)
			if err != nil {
				if err == ErrNotFound {
					locerr.WriteError(w, http.StatusNotFound, "varlık bulunamadı", "asset not found")
					return
				}
				locerr.WriteError(w, http.StatusInternalServerError, err.Error(), err.Error())
				return
			}
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(a)
			return
		}

		filter := AssetFilter{
			SourceType:  r.URL.Query().Get("source_type"),
			SourceID:    r.URL.Query().Get("source_id"),
			Engine:      r.URL.Query().Get("engine"),
			Environment: r.URL.Query().Get("environment"),
			Status:      r.URL.Query().Get("status"),
			Search:      r.URL.Query().Get("search"),
		}
		if l := r.URL.Query().Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err == nil && n > 0 {
				filter.Limit = n
			}
		}
		if o := r.URL.Query().Get("offset"); o != "" {
			if n, err := strconv.Atoi(o); err == nil && n >= 0 {
				filter.Offset = n
			}
		}

		list, err := m.Repo.ListAssets(r.Context(), filter)
		if err != nil {
			locerr.WriteError(w, http.StatusInternalServerError, err.Error(), err.Error())
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"total": len(list),
			"items": list,
		})

	case http.MethodPost:
		var a Asset
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			locerr.WriteError(w, http.StatusBadRequest, "geçersiz JSON gövdesi: "+err.Error(), "invalid JSON body: "+err.Error())
			return
		}

		if a.Name == "" || a.Engine == "" || a.Host == "" {
			locerr.WriteError(w, http.StatusBadRequest, "name, engine ve host zorunlu alanlardır", "name, engine and host are required")
			return
		}
		if !IsValidSourceType(a.SourceType) {
			locerr.WriteError(w, http.StatusBadRequest, "geçersiz kaynak tipi; izin verilenler: kinesis, eventhub, filebeat, guardium_snmp, guardium_restore", "invalid source type; allowed: kinesis, eventhub, filebeat, guardium_snmp, guardium_restore")
			return
		}

		if a.ID != "" {
			// Update if already exists, otherwise register
			existing, err := m.Repo.GetAsset(r.Context(), a.ID)
			if err == nil && existing != nil {
				if err := m.Repo.UpdateAsset(r.Context(), &a); err != nil {
					locerr.WriteError(w, http.StatusInternalServerError, "varlık güncellenemedi: "+err.Error(), "the asset could not be updated: "+err.Error())
					return
				}
				w.WriteHeader(http.StatusOK)
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status": "updated",
					"asset":  a,
				})
				return
			}
		}

		if err := m.Repo.RegisterAsset(r.Context(), &a); err != nil {
			if err == ErrDuplicateKey {
				locerr.WriteError(w, http.StatusConflict, "bu ID ile bir varlık zaten kayıtlı", "an asset with this ID is already registered")
				return
			}
			locerr.WriteError(w, http.StatusInternalServerError, "varlık kaydedilemedi: "+err.Error(), "the asset could not be saved: "+err.Error())
			return
		}

		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status": "created",
			"asset":  a,
		})

	case http.MethodDelete:
		id := r.URL.Query().Get("id")
		if id == "" {
			var body struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			id = body.ID
		}
		if id == "" {
			locerr.WriteError(w, http.StatusBadRequest, "id zorunludur", "id is required")
			return
		}

		if err := m.Repo.DeleteAsset(r.Context(), id); err != nil {
			if err == ErrNotFound {
				locerr.WriteError(w, http.StatusNotFound, "varlık bulunamadı", "asset not found")
				return
			}
			locerr.WriteError(w, http.StatusInternalServerError, err.Error(), err.Error())
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]string{"status": "deleted", "id": id})

	default:
		locerr.WriteError(w, http.StatusMethodNotAllowed, "yöntem desteklenmiyor", "method not allowed")
	}
}
