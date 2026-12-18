// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/qubesight/control-plane/internal/auth"
)

// Sensitive data discovery from the logs endpoints. Read: administrator, analyst, DBA, auditor. Run, reset and setting change: administrator only.

func (a *Assurance) logMine(w http.ResponseWriter) *LogMiner {
	if a.LogMine == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("loglardan keşif servisi etkin değil", "the log discovery service is not enabled"))
		return nil
	}
	return a.LogMine
}

func logMineErr(w http.ResponseWriter, err error) {
	var ve logMineValidationError
	switch {
	case errors.Is(err, errLogMineBusy):
		writeJSONErrorFrom(w, http.StatusConflict, err)
	case errors.Is(err, errLogMineNoDB):
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
	case errors.As(err, &ve):
		writeJSONErrorFrom(w, http.StatusBadRequest, ve)
	default:
		log.Printf("[sensitive-logmine] request failed: %v", err) // database error details do not go to the client
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("iç hata; ayrıntılar denetim düzlemi günlüğünde", "internal error; details are in the control-plane log"))
	}
}

func (a *Assurance) handleLogMineOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	m := a.logMine(w)
	if m == nil {
		return
	}
	sum, err := m.Summary(r.Context())
	if err != nil {
		logMineErr(w, err)
		return
	}
	runs, err := m.ListRuns(r.Context(), 8)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"summary": sum, "runs": runs})
}

func (a *Assurance) handleLogMineFindings(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	m := a.logMine(w)
	if m == nil {
		return
	}
	q := r.URL.Query()
	list, total, err := m.ListFindings(r.Context(), LogFindingFilter{Label: q.Get("label"), Level: q.Get("level"), How: q.Get("how"), Q: q.Get("q"),
		Limit: queryInt(r, "limit", 100), Offset: queryInt(r, "offset", 0)})
	if err != nil {
		logMineErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "findings": list})
}

func (a *Assurance) handleLogMineRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	m := a.logMine(w)
	if m == nil {
		return
	}
	runs, err := m.ListRuns(r.Context(), queryInt(r, "limit", 30))
	if err != nil {
		logMineErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (a *Assurance) handleLogMineRun(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	m := a.logMine(w)
	if m == nil {
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSONOptional(r, &body); err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz istek gövdesi", "invalid request body"))
			return
		}
	}
	runID, err := m.StartAsync(r.Context(), "manual", u.Username, body.Force)
	if err != nil {
		logMineErr(w, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "log_discovery_started", "success", "log_discovery", strconv.FormatInt(runID, 10), map[string]any{"trigger": "manual", "force": body.Force})
	writeJSON(w, http.StatusAccepted, map[string]any{"run_id": runID})
}

func (a *Assurance) handleLogMineSettingsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	m := a.logMine(w)
	if m == nil {
		return
	}
	writeJSON(w, http.StatusOK, m.Settings(r.Context()))
}

func (a *Assurance) handleLogMineSettingsSave(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	m := a.logMine(w)
	if m == nil {
		return
	}
	cfg := m.Settings(r.Context()) // fields not given stay at the current value
	if !decodeJSON(w, r, &cfg) {
		return
	}
	if err := m.SaveSettings(r.Context(), cfg); err != nil {
		logMineErr(w, err)
		return
	}
	a.auditReq(r, AuditCatSensitive, "log_discovery_settings_changed", "success", "log_discovery_settings", "", map[string]any{"enabled": cfg.Enabled, "interval_hours": cfg.IntervalHours,
		"window_days": cfg.WindowDays, "max_rows": cfg.MaxRows, "samples_per_object": cfg.SamplesPerObject, "max_objects": cfg.MaxObjects})
	writeJSON(w, http.StatusOK, cfg)
}
