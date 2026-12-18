// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type bufferImportDeviceStatus struct {
	CMIP            string    `json:"cm_ip"`
	DeviceHost      string    `json:"device_host"`
	NextFrom        time.Time `json:"next_from"`
	Completed       bool      `json:"completed"`
	UpdatedAt       time.Time `json:"updated_at"`
	ProgressPercent int       `json:"progress_percent"`
}

type bufferImportEvent struct {
	EventAt    time.Time `json:"event_at"`
	CMIP       string    `json:"cm_ip"`
	DeviceHost string    `json:"device_host"`
	WindowFrom time.Time `json:"window_from"`
	WindowTo   time.Time `json:"window_to"`
	Rows       uint32    `json:"rows"`
	Status     string    `json:"status"`
	Detail     string    `json:"detail,omitempty"`
}

// ImportStatusHandler reads QubeSight's durable cursor and per-window log.
// It never queries an appliance, so Command Center can poll it safely.
func (gm *GuardiumManager) ImportStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		gm.restartBufferImport(w, r)
		return
	}
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET veya POST gerekli", "GET or POST required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := gm.ensureBufferUsageTables(ctx); err != nil {
		writeJSONErrorFrom(w, 503, err)
		return
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		writeJSONErrorLoc(w, 503, L("Guardium entegrasyonları okunamadı", "Guardium integrations could not be read"))
		return
	}
	connected := map[string]bool{}
	for _, setting := range settings {
		if setting.Status == GuardiumStatusConnected {
			connected[setting.CmIP] = true
		}
	}
	devices := []bufferImportDeviceStatus{}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT cm_ip, collector_host, next_from, completed, updated_at
		FROM guardium_buffer_usage_import_cursor FINAL ORDER BY cm_ip, collector_host`)
	if err != nil {
		writeJSONErrorLoc(w, 503, L("Buff Usage aktarım durumu okunamadı", "Buff Usage transfer status could not be read"))
		return
	}
	for rows.Next() {
		var item bufferImportDeviceStatus
		var completed uint8
		if err := rows.Scan(&item.CMIP, &item.DeviceHost, &item.NextFrom, &completed, &item.UpdatedAt); err != nil {
			continue
		}
		if !connected[item.CMIP] {
			continue
		}
		item.Completed = completed != 0
		if item.Completed {
			item.ProgressPercent = 100
		} else {
			start := time.Now().UTC().AddDate(0, -2, 0)
			span := time.Since(start)
			if span > 0 {
				pct := int(item.NextFrom.Sub(start) * 100 / span)
				if pct < 0 {
					pct = 0
				}
				if pct > 99 {
					pct = 99
				}
				item.ProgressPercent = pct
			}
		}
		devices = append(devices, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		writeJSONErrorLoc(w, 503, L("Buff Usage aktarım durumu tamamlanamadı", "Buff Usage transfer status could not be completed"))
		return
	}
	events := []bufferImportEvent{}
	eventRows, err := gm.Repo.Conn.Query(ctx, `SELECT event_at, cm_ip, device_host, window_from, window_to, rows, status, detail
		FROM guardium_buffer_usage_import_events ORDER BY event_at DESC LIMIT 150`)
	if err != nil {
		writeJSONErrorLoc(w, 503, L("Buff Usage işlem günlüğü okunamadı", "Buff Usage operation log could not be read"))
		return
	}
	for eventRows.Next() {
		var item bufferImportEvent
		if err := eventRows.Scan(&item.EventAt, &item.CMIP, &item.DeviceHost, &item.WindowFrom, &item.WindowTo, &item.Rows, &item.Status, &item.Detail); err != nil {
			continue
		}
		if connected[item.CMIP] {
			events = append(events, item)
		}
	}
	eventRows.Close()
	if err := eventRows.Err(); err != nil {
		writeJSONErrorLoc(w, 503, L("Buff Usage işlem günlüğü tamamlanamadı", "Buff Usage operation log could not be completed"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"devices": devices, "events": events})
}

// Operators can repair an existing integration without removing its settings.
// The cursor moves back two months; the sample table upserts repeated minutes.
func (gm *GuardiumManager) restartBufferImport(w http.ResponseWriter, r *http.Request) {
	_, role := getActorAndRole(r)
	if !strings.EqualFold(role, "admin") {
		writeJSONErrorLoc(w, http.StatusForbidden, L("Yönetici yetkisi gerekli", "Administrator permission required"))
		return
	}
	var req struct {
		CMIP       string `json:"cm_ip"`
		DeviceHost string `json:"device_host"`
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil || req.CMIP == "" || req.DeviceHost == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("cm_ip ve device_host gerekli", "cm_ip and device_host are required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := gm.ensureBufferUsageTables(ctx); err != nil {
		writeJSONErrorFrom(w, 503, err)
		return
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		writeJSONErrorLoc(w, 503, L("Guardium entegrasyonları okunamadı", "Guardium integrations could not be read"))
		return
	}
	valid := false
	for _, setting := range settings {
		if setting.CmIP != req.CMIP || setting.Status != GuardiumStatusConnected {
			continue
		}
		token, tokenErr := decryptPassword(setting.APITokenEnc)
		if tokenErr != nil {
			break
		}
		targets, discoverErr := gm.discoverBufferTargets(ctx, req.CMIP, token)
		if discoverErr != nil {
			writeJSONErrorLoc(w, 502, locPrefix("Cihazlar doğrulanamadı: ", "Devices could not be verified: ", discoverErr))
			return
		}
		for _, target := range targets {
			if target.Host == req.DeviceHost {
				valid = true
				break
			}
		}
		break
	}
	if !valid {
		writeJSONErrorLoc(w, 404, L("Entegrasyonda cihaz bulunamadı", "No device found in the integration"))
		return
	}
	from := time.Now().UTC().AddDate(0, -2, 0)
	auditGuardiumHealthChange(r, "guardium_buffer_import_restart", "success", "", http.StatusOK, "guardium_device", req.DeviceHost,
		map[string]any{"cm_ip": req.CMIP, "device_host": req.DeviceHost, "import_from": from.Format(time.RFC3339)})
	gm.recordBufferImportEvent(ctx, req.CMIP, req.DeviceHost, from, from, 0, "queued", "Aktif toplama bitince iki aylık geçmiş yeniden taranacak")
	go func(cmIP, host string, start time.Time) {
		bgCtx, bgCancel := context.WithTimeout(gm.BaseContext(), 12*time.Minute)
		defer bgCancel()
		release, leaseErr := gm.waitForBufferUsageLease(bgCtx)
		if leaseErr != nil {
			gm.recordBufferImportEvent(bgCtx, cmIP, host, start, start, 0, "error", leaseErr.Error())
			return
		}
		if saveErr := gm.saveBufferImportCursor(bgCtx, cmIP, host, start, false); saveErr != nil {
			gm.recordBufferImportEvent(bgCtx, cmIP, host, start, start, 0, "error", saveErr.Error())
			release()
			return
		}
		gm.recordBufferImportEvent(bgCtx, cmIP, host, start, start, 0, "queued", "İki aylık geçmiş aktarımı başladı")
		release()
		gm.collectBufferUsageForce()
	}(req.CMIP, req.DeviceHost, from)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "queued", "cm_ip": req.CMIP, "device_host": req.DeviceHost})
}
