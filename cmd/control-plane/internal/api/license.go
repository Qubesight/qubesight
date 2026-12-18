// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/license"
)

type LicenseHandler struct {
	manager *license.LicenseManager
}

func NewLicenseHandler(mgr *license.LicenseManager) *LicenseHandler {
	return &LicenseHandler{manager: mgr}
}

// HandleGetLicense returns the current license status.
func (h *LicenseHandler) HandleGetLicense(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	status, err := h.manager.GetStatus(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

// HandleGetLicenseAudit returns the recent license audit log entries.
func (h *LicenseHandler) HandleGetLicenseAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	auditLogs, err := h.manager.GetAuditLogs(r.Context(), 50)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(auditLogs)
}

// HandleUploadLicense activates a new license token.
func (h *LicenseHandler) HandleUploadLicense(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	var rawToken string

	// Check content type
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "multipart/form-data") {
		_ = r.ParseMultipartForm(10 << 20) // 10MB limit
		file, _, err := r.FormFile("license")
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("'license' form alanında lisans dosyası zorunlu", "License file is required in the 'license' form field"))
			return
		}
		defer file.Close()
		content, err := io.ReadAll(file)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("lisans dosyası okunamadı", "Failed to read the licence file"))
			return
		}
		rawToken = strings.TrimSpace(string(content))
	} else {
		var req struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz JSON: { \"token\": \"...\" } bekleniyordu", "Invalid JSON: expected { \"token\": \"...\" }"))
			return
		}
		rawToken = strings.TrimSpace(req.Token)
	}

	if rawToken == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Lisans belirteci boş olamaz", "Licence token cannot be empty"))
		return
	}

	actor := licenseActor(r, "administrator")

	status, err := h.manager.UploadLicense(r.Context(), rawToken, actor)
	if err != nil {
		writeLicenseErr(w, http.StatusUnprocessableEntity, "license_activation_failed", err, nil)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

// HandleMarketplaceActivate links and activates a cloud marketplace subscription (AWS/Azure/GCP).
func (h *LicenseHandler) HandleMarketplaceActivate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	var req struct {
		Provider       string `json:"provider"`
		SubscriptionID string `json:"subscription_id"`
		PlanID         string `json:"plan_id"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz JSON: { \"provider\": \"...\", \"subscription_id\": \"...\", \"plan_id\": \"...\" } bekleniyordu", "Invalid JSON: expected { \"provider\": \"...\", \"subscription_id\": \"...\", \"plan_id\": \"...\" }"))
		return
	}

	req.Provider = strings.TrimSpace(req.Provider)
	req.SubscriptionID = strings.TrimSpace(req.SubscriptionID)
	req.PlanID = strings.TrimSpace(req.PlanID)

	if req.Provider == "" || req.SubscriptionID == "" || req.PlanID == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("provider, subscription_id ve plan_id alanları zorunlu", "provider, subscription_id, and plan_id are required fields"))
		return
	}

	actor := licenseActor(r, "marketplace-admin")

	status, err := h.manager.ActivateMarketplace(
		r.Context(),
		license.NormalizeProvider(req.Provider),
		req.SubscriptionID,
		req.PlanID,
		actor,
	)
	if err != nil {
		writeLicenseErr(w, http.StatusUnprocessableEntity, "marketplace_activation_failed", err, nil)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

// HandleMarketplaceRefresh immediately checks the cloud marketplace entitlement (AWS License Manager) and returns the current licence status. It exists
// only on marketplace installs (404 otherwise). It returns 200 even if the check fails: the result and the error are in the "marketplace" field; log
// ingest is not affected by any outcome.
func (h *LicenseHandler) HandleMarketplaceRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	if h.manager.MarketplaceStatus() == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "marketplace_not_configured",
			"message": "this installation is not running from a cloud marketplace listing", "message_en": "this installation is not running from a cloud marketplace listing",
			"message_tr": "bu kurulum bir bulut pazaryeri ilanından çalışmıyor"})
		return
	}
	_, _ = h.manager.RefreshMarketplace(r.Context())
	status, err := h.manager.GetStatus(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

// HandleGetMetering returns recent undelivered and current metering status.
func (h *LicenseHandler) HandleGetMetering(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	status, err := h.manager.GetStatus(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"provider":                     status.Provider,
		"offer_type":                   status.OfferType,
		"subscription_id":              status.SubscriptionID,
		"plan_id":                      status.PlanID,
		"current_monitored_databases":  status.CurrentMonitoredDatabases,
		"undelivered_metering_records": status.UndeliveredMeteringRecords,
	})
}

// HandleFlushMetering manually triggers an immediate outbox delivery sync to the marketplace provider.
func (h *LicenseHandler) HandleFlushMetering(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}

	delivered, err := h.manager.FlushMeteringOutbox(r.Context())
	if err != nil {
		writeLicenseErr(w, http.StatusBadGateway, "metering_flush_partial_failure", err, map[string]any{"delivered": delivered})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"delivered": delivered,
		"status":    "synced",
	})
}

// licenseActor is the person who performed the action in the licence audit record: the signed-in user. The header sent by the client (the old
// X-User-Email) is not used, so the record cannot be forged.
func licenseActor(r *http.Request, fallback string) string {
	if u, ok := auth.UserFromContext(r.Context()); ok && u != nil && u.Username != "" {
		return u.Username
	}
	return fallback
}
