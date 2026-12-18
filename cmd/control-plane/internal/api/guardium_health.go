// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	bufferUsageReportName       = "Buff Usage Monitor"
	bufferUsageSampleInterval   = 10 * time.Minute
	bufferUsageHistoryDefault   = 120
	bufferUsageHistoryMaximum   = 720
	guardiumHealthCMDeadline    = 3 * time.Minute
	guardiumBufferCMDeadline    = 7 * time.Minute
	guardiumHealthCMConcurrency = 3
)

// bufferUsageColumns is the durable report contract. The raw response is kept
// as well, so a newer Guardium release can add a column without losing it.
var bufferUsageColumns = []string{
	"Timestamp", "% CPU Sniffer", "% Mem Sniffer", "% CPU Mysql", "% Mem Mysql",
	"Mem Sniffer", "Time Sniffer", "Free Buffer Space", "Analyzer Rate", "Logger Rate",
	"Analyzer Queue Length", "Analyzer Total", "Logger Queue Length", "Logger Total",
	"Session Queue Length", "Session Total", "Handler Data", "Extra Info", "Eth0 Received",
	"Eth0 Sent", "Logger Dbs Monitored", "Logger Packets Ignored By Rule", "Logger Session Count",
	"Mysql Disk Usage", "Mysql Is Up", "Promiscuous Received", "Sniffer Connections Ended",
	"Sniffer Connections Used", "SPD", "Sniffer Packets Ignored", "System Cpu Load",
	"System Memory Usage", "System Root Disk Usage", "System Uptime", "System Var Disk Usage",
	"Sessions Normal", "Session Timeout", "Session Ignored", "Session Direct Closed",
	"Session Guessed", "SNO", "TID", "Open FDs", "DB Open FDs", "Di rate",
	"Di queue length", "Di total", "Flat Log Requests", "Analyzer Queue Drops", "Priority Queue Drops",
	"Session Not Opened (string)", "Sniffer Process ID",
}

type guardiumHealthRESTCall func(context.Context, string, string, string, string, []byte) ([]byte, int, error)
type guardiumHealthSSHCommand func(string, string, string, string) (string, error)

type GuardiumHealthToggle struct {
	State string `json:"state"` // enabled | disabled | unknown
	Known bool   `json:"known"`
	Value bool   `json:"value"`
}

type GuardiumHealthCollector struct {
	CMIP          string               `json:"cm_ip"`
	CollectorHost string               `json:"collector_host"`
	CollectorIP   string               `json:"collector_ip,omitempty"`
	Status        string               `json:"status"` // online | offline | unknown
	EngineStatus  int                  `json:"engine_status,omitempty"`
	EngineConfig  json.RawMessage      `json:"engine_config,omitempty"`
	LogRecords    GuardiumHealthToggle `json:"log_records"`
	InspectData   GuardiumHealthToggle `json:"inspect_data"`
	Error         string               `json:"error,omitempty"`
	SampleStatus  string               `json:"sample_status,omitempty"` // fresh | stale | unknown
	LastSampleAt  *time.Time           `json:"last_sample_at,omitempty"`
}

type GuardiumHealthManagedUnit struct {
	CMIP     string `json:"cm_ip"`
	Host     string `json:"host"`
	IP       string `json:"ip"`
	Status   string `json:"status"`
	UnitType string `json:"unit_type"`
	Version  string `json:"version"`
}

type GuardiumAlerterHealth struct {
	CMIP           string          `json:"cm_ip"`
	Host           string          `json:"host"`
	IP             string          `json:"ip,omitempty"`
	UnitType       string          `json:"unit_type,omitempty"`
	SettingsStatus int             `json:"settings_status,omitempty"`
	Settings       json.RawMessage `json:"settings,omitempty"`
	SMTPStatus     int             `json:"smtp_status,omitempty"`
	SMTP           json.RawMessage `json:"smtp,omitempty"`
	SNMPStatus     int             `json:"snmp_status,omitempty"`
	SNMP           json.RawMessage `json:"snmp,omitempty"`
	RuntimeStatus  int             `json:"runtime_status,omitempty"`
	Runtime        json.RawMessage `json:"runtime,omitempty"`
	Status         string          `json:"status"` // healthy | error | unknown
	Error          string          `json:"error,omitempty"`
}

type GuardiumBufferUsageHistory struct {
	CollectedAt   time.Time         `json:"collected_at"`
	ReportTime    *time.Time        `json:"report_time,omitempty"`
	ReportAt      string            `json:"report_at,omitempty"`
	CMIP          string            `json:"cm_ip"`
	CollectorHost string            `json:"collector_host"`
	Status        string            `json:"status"`
	Error         string            `json:"error,omitempty"`
	Fields        map[string]string `json:"fields"`
}

type GuardiumHealthResponse struct {
	Collectors            []GuardiumHealthCollector    `json:"collectors"`
	ManagedUnits          []GuardiumHealthManagedUnit  `json:"managed_units"`
	Alerters              []GuardiumAlerterHealth      `json:"alerters"`
	BufferUsageHistory    []GuardiumBufferUsageHistory `json:"buffer_usage_history"`
	CollectedAt           time.Time                    `json:"collected_at"`
	SampleIntervalMinutes int                          `json:"sample_interval_minutes"`
}

type guardiumCollectorTarget struct {
	Host   string
	IP     string
	Status string
}

type guardiumApplianceHealthTarget struct {
	host, address, unitType string
}

type engineConfigUpdateRequest struct {
	CMIP        string `json:"cm_ip"`
	Enable      *bool  `json:"enable"`
	LogRecords  *bool  `json:"log_records"`
	InspectData *bool  `json:"inspect_data"`
	CLIUsername string `json:"cli_username,omitempty"`
	CLIPassword string `json:"cli_password,omitempty"`
}

type engineConfigUpdateResult struct {
	CollectorHost string `json:"collector_host"`
	CollectorIP   string `json:"collector_ip,omitempty"`
	Status        string `json:"status"`
	RestartStatus string `json:"restart_status,omitempty"`
	Error         string `json:"error,omitempty"`
}

// GuardiumHealthHandler returns collector engine settings, independent alerter
// settings/status, and persisted Buffer Usage Monitor samples. It intentionally
// does not inspect or infer anything from S-TAP health.
func (gm *GuardiumManager) GuardiumHealthHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET gerekli", "GET required"))
		return
	}
	limit := parseHealthHistoryLimit(r.URL.Query().Get("history_limit"))
	response, refreshedAt := gm.cachedGuardiumHealthSnapshot()
	manualRefresh := r.URL.Query().Get("refresh") == "1"
	if manualRefresh || response == nil {
		refresh := gm.refreshGuardiumHealthSnapshot
		if manualRefresh {
			refresh = gm.forceRefreshGuardiumHealthSnapshot
		}
		if err := refresh(r.Context()); err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("Guardium sağlık verisi okunamadı: ", "Guardium health data could not be read: ", err))
			return
		}
		response, refreshedAt = gm.cachedGuardiumHealthSnapshot()
	} else if time.Since(refreshedAt) >= guardiumHealthSnapshotInterval {
		go func() {
			if err := gm.refreshGuardiumHealthSnapshot(gm.BaseContext()); err != nil {
				log.Printf("[guardium-health] snapshot refresh failed: %v", err)
			}
		}()
	}
	if response == nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, L("Guardium sağlık snapshot'ı henüz hazır değil", "Guardium health snapshot is not ready yet"))
		return
	}
	// Buffer Usage samples are read fresh on every request (2.0.100): the snapshot is built every 10 minutes; a device that started reporting later
	// (a newly added App node) showed as "Unknown" until the next snapshot. The snapshot in the cache is not modified (a copy).
	out := *response
	if fresh := gm.listBufferUsageHistory(r.Context(), limit); len(fresh) > 0 {
		out.BufferUsageHistory = fresh
		out.Collectors = append([]GuardiumHealthCollector(nil), response.Collectors...)
		applyBufferSampleFreshness(out.Collectors, fresh, time.Now().UTC())
	} else {
		out.BufferUsageHistory = recentBufferUsageHistory(response.BufferUsageHistory, limit)
	}
	response = &out
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func recentBufferUsageHistory(samples []GuardiumBufferUsageHistory, limit int) []GuardiumBufferUsageHistory {
	if limit >= 0 && len(samples) > limit {
		return samples[len(samples)-limit:]
	}
	return samples
}

// GuardiumEngineConfigHandler changes only the two requested inspection-engine
// switches. Targets are rediscovered from the CM immediately before the update;
// callers cannot provide arbitrary target hosts.
func (gm *GuardiumManager) GuardiumEngineConfigHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("POST gerekli", "POST required"))
		return
	}
	_, role := getActorAndRole(r)
	if !strings.EqualFold(role, "admin") {
		writeJSONErrorLoc(w, http.StatusForbidden, L("Inspection Engine ayarı için yönetici yetkisi gerekli", "Administrator permission is required for the Inspection Engine setting"))
		return
	}

	var req engineConfigUpdateRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, locPrefix("Geçersiz istek gövdesi: ", "Invalid request body: ", err))
		return
	}
	req.CMIP = strings.TrimSpace(req.CMIP)
	if req.CMIP == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("cm_ip zorunludur", "cm_ip is required"))
		return
	}
	if req.Enable != nil {
		req.LogRecords = req.Enable
		req.InspectData = req.Enable
	}
	if req.LogRecords == nil || req.InspectData == nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("enable veya log_records ve inspect_data alanları zorunludur", "enable or the log_records and inspect_data fields are required"))
		return
	}

	// A restart is intentionally serial across every managed collector and can
	// take longer than a normal read request. The server's write timeout is set
	// to cover this administrative route as well.
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Minute)
	defer cancel()
	setting, err := gm.getHealthSettings(ctx, req.CMIP)
	if err != nil || setting == nil || setting.Status != GuardiumStatusConnected || setting.APITokenEnc == "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("Bağlı Guardium Central Manager bulunamadı", "No connected Guardium Central Manager found"))
		return
	}
	token, err := decryptPassword(setting.APITokenEnc)
	if err != nil || token == "" {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L("Guardium API token çözülemedi", "Guardium API token could not be decrypted"))
		return
	}
	cliUsername := strings.TrimSpace(req.CLIUsername)
	if cliUsername == "" {
		cliUsername = strings.TrimSpace(setting.CliUsername)
	}
	cliPassword := req.CLIPassword
	if cliPassword == "" && setting.CliPasswordEnc != "" {
		// A decrypt failure is handled exactly as a missing saved password. It
		// must not cause the client to lose the option of supplying one only for
		// this action.
		cliPassword, _ = decryptPassword(setting.CliPasswordEnc)
	}
	if cliUsername == "" || cliPassword == "" {
		writeEngineConfigCLIPasswordRequired(w, cliUsername)
		return
	}
	targets, err := gm.discoverCollectorTargets(ctx, setting.CmIP, token)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, L("Kolektör listesi alınamadı: "+healthError(err), "Collector list could not be retrieved: "+healthError(err)))
		return
	}
	if len(targets) == 0 {
		writeJSONErrorLoc(w, http.StatusConflict, L("Güncellenecek çevrimiçi kolektör bulunamadı", "No online collector found to update"))
		return
	}

	// IBM maps grdapi update_engine_config to this REST endpoint. Apply the
	// requested values to all managed collectors first, then restart each
	// reachable collector one by one through its Guardium CLI.
	payload, _ := json.Marshal(map[string]interface{}{
		"logRecords":      *req.LogRecords,
		"inspectData":     *req.InspectData,
		"api_target_host": "all_managed",
	})
	// Turning off monitoring at its source (logRecords/inspectData=false) is recorded with high severity.
	auditSeverity := ""
	if !*req.LogRecords || !*req.InspectData {
		auditSeverity = "high"
	}
	auditDetails := map[string]any{"cm_ip": setting.CmIP, "log_records": *req.LogRecords, "inspect_data": *req.InspectData, "collectors": len(targets)}
	data, updateStatus, updateErr := gm.callHealthREST(ctx, setting.CmIP, token, "/restAPI/engine_config", http.MethodPut, payload)
	if updateErr != nil || updateStatus >= http.StatusBadRequest {
		message := healthError(updateErr)
		if message == "" {
			message = healthResponseError(updateStatus, data)
		}
		auditDetails["error"] = message
		auditGuardiumHealthChange(r, "guardium_engine_config", "failure", auditSeverity, http.StatusBadGateway, "guardium_cm", setting.CmIP, auditDetails)
		writeJSONErrorLoc(w, http.StatusBadGateway, L("Inspection Engine ayarı uygulanamadı: "+message, "Inspection Engine setting could not be applied: "+message))
		return
	}

	results := make([]engineConfigUpdateResult, 0, len(targets))
	for _, target := range targets {
		result := engineConfigUpdateResult{CollectorHost: target.Host, CollectorIP: target.IP}
		if !strings.EqualFold(target.Status, "online") {
			result.Status = "skipped"
			result.RestartStatus = "skipped_offline"
			result.Error = "Kolektör çevrimiçi değil"
			results = append(results, result)
			continue
		}
		sshHost := target.IP
		if strings.TrimSpace(sshHost) == "" {
			sshHost = target.Host
		}
		_, restartErr := gm.callHealthSSH(sshHost, cliUsername, cliPassword, "restart inspection-core")
		if restartErr != nil {
			result.Status = "restart_failed"
			result.RestartStatus = "failed"
			result.Error = healthError(restartErr)
		} else {
			result.Status = "updated_and_restarted"
			result.RestartStatus = "restarted"
		}
		results = append(results, result)
	}

	failed := 0
	for _, result := range results {
		if result.Status != "updated_and_restarted" {
			failed++
		}
	}
	status := "success"
	if failed > 0 && failed < len(results) {
		status = "partial_failure"
	}
	if failed == len(results) {
		status = "failed"
	}
	auditResults := make([]map[string]any, 0, len(results))
	for _, result := range results {
		auditResults = append(auditResults, map[string]any{"collector_host": result.CollectorHost, "collector_ip": result.CollectorIP,
			"status": result.Status, "restart_status": result.RestartStatus, "error": result.Error})
	}
	auditDetails["status"], auditDetails["results"] = status, auditResults
	auditOutcome := "success"
	if status != "success" {
		auditOutcome = "failure"
	}
	auditGuardiumHealthChange(r, "guardium_engine_config", auditOutcome, auditSeverity, http.StatusOK, "guardium_cm", setting.CmIP, auditDetails)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":                  status,
		"cm_ip":                   setting.CmIP,
		"results":                 results,
		"restart_required":        false,
		"restart_instruction":     "restart inspection-core komutu çevrimiçi kolektörlerde CLI üzerinden sırayla çalıştırıldı.",
		"configured_log_records":  *req.LogRecords,
		"configured_inspect_data": *req.InspectData,
	})
}

func writeEngineConfigCLIPasswordRequired(w http.ResponseWriter, cliUsername string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":                "cli_password_required",
		"error":                 "Kolektörlerde restart inspection-core çalıştırmak için CLI parolası gerekli",
		"error_en":              "The CLI password is required to run restart inspection-core on the collectors",
		"requires_cli_password": true,
		"cli_username":          cliUsername,
	})
}

func (gm *GuardiumManager) guardiumHealthSnapshot(ctx context.Context, historyLimit int) (GuardiumHealthResponse, error) {
	response := GuardiumHealthResponse{
		Collectors:            []GuardiumHealthCollector{},
		ManagedUnits:          []GuardiumHealthManagedUnit{},
		Alerters:              []GuardiumAlerterHealth{},
		BufferUsageHistory:    []GuardiumBufferUsageHistory{},
		CollectedAt:           time.Now().UTC(),
		SampleIntervalMinutes: int(bufferUsageSampleInterval / time.Minute),
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		return response, err
	}

	type cmHealthResult struct {
		collectors   []GuardiumHealthCollector
		managedUnits []GuardiumHealthManagedUnit
		alerters     []GuardiumAlerterHealth
	}
	resultCh := make(chan cmHealthResult, len(settings))
	sem := make(chan struct{}, guardiumHealthCMConcurrency)
	var wg sync.WaitGroup
	for _, setting := range settings {
		if setting.Status != GuardiumStatusConnected || strings.TrimSpace(setting.CmIP) == "" || setting.APITokenEnc == "" {
			continue
		}
		setting := setting
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			cmCtx, cancel := context.WithTimeout(ctx, guardiumHealthCMDeadline)
			defer cancel()
			collectors, alerters, managedUnits := gm.collectCMHealthDetailed(cmCtx, setting)
			select {
			case resultCh <- cmHealthResult{collectors: collectors, managedUnits: managedUnits, alerters: alerters}:
			case <-ctx.Done():
			}
		}()
	}
	wg.Wait()
	close(resultCh)
	for result := range resultCh {
		response.Collectors = append(response.Collectors, result.collectors...)
		response.ManagedUnits = append(response.ManagedUnits, result.managedUnits...)
		response.Alerters = append(response.Alerters, result.alerters...)
	}

	if historyLimit > 0 {
		response.BufferUsageHistory = gm.listBufferUsageHistory(ctx, historyLimit)
		applyBufferSampleFreshness(response.Collectors, response.BufferUsageHistory, response.CollectedAt)
	}
	sort.Slice(response.Collectors, func(i, j int) bool {
		if response.Collectors[i].CMIP == response.Collectors[j].CMIP {
			return response.Collectors[i].CollectorHost < response.Collectors[j].CollectorHost
		}
		return response.Collectors[i].CMIP < response.Collectors[j].CMIP
	})
	sort.Slice(response.ManagedUnits, func(i, j int) bool {
		if response.ManagedUnits[i].CMIP == response.ManagedUnits[j].CMIP {
			return response.ManagedUnits[i].Host < response.ManagedUnits[j].Host
		}
		return response.ManagedUnits[i].CMIP < response.ManagedUnits[j].CMIP
	})
	sort.Slice(response.Alerters, func(i, j int) bool {
		if response.Alerters[i].CMIP == response.Alerters[j].CMIP {
			return response.Alerters[i].Host < response.Alerters[j].Host
		}
		return response.Alerters[i].CMIP < response.Alerters[j].CMIP
	})
	return response, nil
}

func (gm *GuardiumManager) collectCMHealthDetailed(ctx context.Context, setting GuardiumFullSettings) ([]GuardiumHealthCollector, []GuardiumAlerterHealth, []GuardiumHealthManagedUnit) {
	alerters := []GuardiumAlerterHealth{}
	managedAppliances := []guardiumApplianceHealthTarget{}
	managedUnits := []GuardiumHealthManagedUnit{}
	token, err := decryptPassword(setting.APITokenEnc)
	if err != nil || token == "" {
		alerter := GuardiumAlerterHealth{CMIP: setting.CmIP, Host: setting.CmIP, Status: "unknown", Error: "Guardium API token çözülemedi"}
		return []GuardiumHealthCollector{{CMIP: setting.CmIP, CollectorHost: setting.CmIP, Status: "unknown", Error: alerter.Error}}, []GuardiumAlerterHealth{alerter}, managedUnits
	}

	// Each appliance is queried at its own address. Never ask the CM to proxy
	// alerter/engine health with api_target_host.
	alerters = append(alerters, gm.collectDeviceAlerterHealth(ctx, setting.CmIP, setting.CmIP, setting.CmIP, "Central Manager", token))

	muData, muStatus, muErr := gm.callHealthREST(ctx, setting.CmIP, token, "/restAPI/managed_units?verbose=1", http.MethodGet, nil)
	if muErr != nil {
		return []GuardiumHealthCollector{{CMIP: setting.CmIP, CollectorHost: setting.CmIP, Status: "unknown", Error: healthError(muErr)}}, alerters, managedUnits
	}
	if muStatus >= http.StatusBadRequest {
		targetErr := fmt.Errorf("managed_units HTTP %d: %s", muStatus, healthResponseError(muStatus, muData))
		return []GuardiumHealthCollector{{CMIP: setting.CmIP, CollectorHost: setting.CmIP, Status: "unknown", Error: healthError(targetErr)}}, alerters, managedUnits
	}
	seenUnits := map[string]bool{}
	for _, row := range parseManagedUnitRows(muData) {
		host := managedUnitString(row, "Unit Host", "Host", "Name")
		ip := managedUnitString(row, "IP", "Unit IP")
		if host == "" {
			host = ip
		}
		key := strings.ToLower(strings.TrimSpace(host))
		if key == "" || seenUnits[key] {
			continue
		}
		seenUnits[key] = true
		status := "offline"
		if managedUnitOnline(row) {
			status = "online"
		}
		managedUnits = append(managedUnits, GuardiumHealthManagedUnit{CMIP: setting.CmIP, Host: host, IP: ip, Status: status, UnitType: managedUnitString(row, "Type", "Unit Type"), Version: managedUnitString(row, "Version")})
		deviceAddress := ip
		if strings.TrimSpace(deviceAddress) == "" {
			deviceAddress = host
		}
		managedAppliances = append(managedAppliances, guardiumApplianceHealthTarget{host: host, address: deviceAddress, unitType: managedUnitString(row, "Type", "Unit Type")})
	}
	alerters = append(alerters, gm.collectManagedUnitAlerterHealth(ctx, setting.CmIP, token, managedAppliances)...)
	targets := parseManagedCollectors(muData)
	if len(targets) == 0 {
		targetErr := fmt.Errorf("managed_units yanıtında kolektör bulunamadı")
		return []GuardiumHealthCollector{{CMIP: setting.CmIP, CollectorHost: setting.CmIP, Status: "unknown", Error: healthError(targetErr)}}, alerters, managedUnits
	}
	collectors := make([]GuardiumHealthCollector, 0, len(targets))
	for _, target := range targets {
		deviceAddress := target.IP
		if strings.TrimSpace(deviceAddress) == "" {
			deviceAddress = target.Host
		}
		data, status, configErr := gm.callHealthREST(ctx, deviceAddress, token, "/restAPI/engine_config", http.MethodGet, nil)
		collector := GuardiumHealthCollector{
			CMIP:          setting.CmIP,
			CollectorHost: target.Host,
			CollectorIP:   target.IP,
			Status:        target.Status,
			EngineStatus:  status,
			EngineConfig:  safeJSON(data),
			LogRecords:    engineConfigToggle(data, "logRecords", "log_records"),
			InspectData:   engineConfigToggle(data, "inspectData", "inspect_data"),
			Error:         healthError(configErr),
			SampleStatus:  "unknown",
		}
		if collector.Status == "" {
			collector.Status = "unknown"
		}
		if collector.Error == "" && status >= http.StatusBadRequest {
			collector.Error = healthResponseError(status, data)
		}
		if collector.Error != "" {
			collector.Status = "unknown"
		}
		collectors = append(collectors, collector)
	}
	if len(collectors) == 0 {
		collectors = append(collectors, GuardiumHealthCollector{CMIP: setting.CmIP, CollectorHost: setting.CmIP, Status: "unknown", Error: "Kolektör bulunamadı"})
	}
	return collectors, alerters, managedUnits
}

func (gm *GuardiumManager) collectManagedUnitAlerterHealth(ctx context.Context, cmIP, token string, devices []guardiumApplianceHealthTarget) []GuardiumAlerterHealth {
	results := make([]GuardiumAlerterHealth, len(devices))
	sem := make(chan struct{}, 24)
	var wg sync.WaitGroup
	for i, device := range devices {
		i, device := i, device
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[i] = GuardiumAlerterHealth{CMIP: cmIP, Host: device.host, IP: device.address, UnitType: device.unitType, Status: "unknown", Error: healthError(ctx.Err())}
				return
			}
			defer func() { <-sem }()
			deviceCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			results[i] = gm.collectDeviceAlerterHealth(deviceCtx, cmIP, device.host, device.address, device.unitType, token)
		}()
	}
	wg.Wait()
	return results
}

func (gm *GuardiumManager) collectDeviceAlerterHealth(ctx context.Context, cmIP, host, address, unitType, token string) GuardiumAlerterHealth {
	result := GuardiumAlerterHealth{CMIP: cmIP, Host: host, IP: address, UnitType: unitType, Status: "unknown"}
	if strings.TrimSpace(address) == "" {
		result.Error = "Guardium cihazının IP/host bilgisi yok"
		return result
	}
	settingsData, settingsStatus, settingsErr := gm.callHealthREST(ctx, address, token, "/restAPI/alerter_settings", http.MethodGet, nil)
	snmpData, snmpStatus, snmpErr := gm.callHealthREST(ctx, address, token, "/restAPI/alerter_snmp", http.MethodGet, nil)
	smtpData, smtpStatus, smtpErr := gm.callHealthREST(ctx, address, token, "/restAPI/alerter_smtp", http.MethodGet, nil)
	runtimeData, runtimeStatus, runtimeErr := gm.callHealthREST(ctx, address, token, "/restAPI/alerter", http.MethodGet, nil)
	result.SettingsStatus, result.SNMPStatus = settingsStatus, snmpStatus
	result.SMTPStatus, result.RuntimeStatus = smtpStatus, runtimeStatus
	if settingsStatus < http.StatusBadRequest {
		result.Settings = safeJSON(settingsData)
	}
	if snmpStatus < http.StatusBadRequest {
		result.SNMP = safeAlerterPayload(snmpData)
	}
	if smtpStatus < http.StatusBadRequest {
		result.SMTP = safeJSON(smtpData)
	}
	if runtimeStatus < http.StatusBadRequest {
		result.Runtime = safeJSON(runtimeData)
	}
	result.Error = firstHealthError(settingsErr, snmpErr, smtpErr, runtimeErr)
	if result.Error != "" {
		result.Status = "error"
		return result
	}
	if settingsStatus < http.StatusBadRequest && runtimeStatus < http.StatusBadRequest {
		result.Status = "healthy"
		return result
	}
	result.Error = fmt.Sprintf("Alerter REST yanıtları başarısız (Ayarlar %d, SNMP %d, SMTP %d, Çalışma %d)", settingsStatus, snmpStatus, smtpStatus, runtimeStatus)
	return result
}

func (gm *GuardiumManager) discoverCollectorTargets(ctx context.Context, cmIP, token string) ([]guardiumCollectorTarget, error) {
	data, status, err := gm.callHealthREST(ctx, cmIP, token, "/restAPI/managed_units?verbose=1", http.MethodGet, nil)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		return nil, fmt.Errorf("managed_units HTTP %d: %s", status, healthResponseError(status, data))
	}
	targets := parseManagedCollectors(data)
	if len(targets) == 0 {
		return nil, fmt.Errorf("managed_units yanıtında kolektör bulunamadı")
	}
	return targets, nil
}

func (gm *GuardiumManager) callHealthREST(ctx context.Context, cmIP, token, endpoint, method string, body []byte) ([]byte, int, error) {
	if gm.healthRESTCall != nil {
		return gm.healthRESTCall(ctx, cmIP, token, endpoint, method, body)
	}
	return CallGuardiumRESTWithBody(ctx, cmIP, token, endpoint, method, body)
}

func (gm *GuardiumManager) callHealthSSH(host, username, password, command string) (string, error) {
	if gm.healthSSHCommand != nil {
		return gm.healthSSHCommand(host, username, password, command)
	}
	return gm.ExecuteSSHCommand(host, username, password, command)
}

func (gm *GuardiumManager) getHealthSettings(ctx context.Context, cmIP string) (*GuardiumFullSettings, error) {
	if gm.healthSettingsLookup != nil {
		return gm.healthSettingsLookup(ctx, cmIP)
	}
	return gm.getFullSettingsRowByIP(ctx, cmIP)
}

func parseManagedCollectors(data []byte) []guardiumCollectorTarget {
	var decoded interface{}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil
	}
	seen := map[string]bool{}
	var targets []guardiumCollectorTarget
	var walk func(interface{})
	walk = func(value interface{}) {
		switch item := value.(type) {
		case []interface{}:
			for _, child := range item {
				walk(child)
			}
		case map[string]interface{}:
			unitType := firstString(item, "Type", "type", "Unit Type", "unit_type")
			if strings.Contains(strings.ToLower(unitType), "collector") {
				host := strings.TrimSpace(firstString(item, "Unit Host", "unit_host", "Host", "host", "Name", "name"))
				ip := strings.TrimSpace(firstString(item, "IP", "ip", "Unit IP", "unit_ip"))
				if host == "" {
					host = ip
				}
				if safeHealthTarget(host) && !seen[host] {
					status := "offline"
					if online, ok := item["online"].(bool); ok && online {
						status = "online"
					} else if online, ok := item["Online"].(bool); ok && online {
						status = "online"
					}
					seen[host] = true
					targets = append(targets, guardiumCollectorTarget{Host: host, IP: ip, Status: status})
				}
			}
			for _, child := range item {
				walk(child)
			}
		}
	}
	walk(decoded)
	sort.Slice(targets, func(i, j int) bool { return targets[i].Host < targets[j].Host })
	return targets
}

func firstString(values map[string]interface{}, keys ...string) string {
	for _, key := range keys {
		if value, ok := values[key]; ok {
			switch typed := value.(type) {
			case string:
				return typed
			case json.Number:
				return typed.String()
			}
		}
	}
	return ""
}

func safeHealthTarget(target string) bool {
	target = strings.TrimSpace(target)
	return target != "" && !strings.ContainsAny(target, "\r\n\x00")
}

func engineConfigToggle(data []byte, aliases ...string) GuardiumHealthToggle {
	value, ok := findJSONBoolean(data, aliases...)
	if ok {
		return healthToggle(value)
	}
	// Older Guardium releases return list_engine_config as a human-readable
	// Message instead of JSON fields. Keep the structured form first, then
	// recognize only the two explicit engine settings in that message.
	if value, ok := engineConfigMessageToggle(data, aliases...); ok {
		return healthToggle(value)
	}
	return GuardiumHealthToggle{State: "unknown"}
}

func healthToggle(value bool) GuardiumHealthToggle {
	if value {
		return GuardiumHealthToggle{State: "enabled", Known: true, Value: true}
	}
	return GuardiumHealthToggle{State: "disabled", Known: true, Value: false}
}

func engineConfigMessageToggle(data []byte, aliases ...string) (bool, bool) {
	aliasSet := map[string]bool{}
	for _, alias := range aliases {
		aliasSet[normalizedHealthKey(alias)] = true
	}
	message := strings.ToUpper(string(data))
	if aliasSet["logrecords"] {
		if strings.Contains(message, "LOG RECORDS AFFECTED ON") || strings.Contains(message, "LOG RECORDS ON") {
			return true, true
		}
		if strings.Contains(message, "LOG RECORDS AFFECTED OFF") || strings.Contains(message, "LOG RECORDS OFF") {
			return false, true
		}
	}
	if aliasSet["inspectdata"] {
		if strings.Contains(message, "INSPECT RETURNED DATA ON") || strings.Contains(message, "INSPECT DATA ON") {
			return true, true
		}
		if strings.Contains(message, "INSPECT RETURNED DATA OFF") || strings.Contains(message, "INSPECT DATA OFF") {
			return false, true
		}
	}
	return false, false
}

func findJSONBoolean(data []byte, aliases ...string) (bool, bool) {
	var decoded interface{}
	if json.Unmarshal(data, &decoded) != nil {
		return false, false
	}
	aliasSet := map[string]bool{}
	for _, alias := range aliases {
		aliasSet[normalizedHealthKey(alias)] = true
	}
	var walk func(interface{}) (bool, bool)
	walk = func(value interface{}) (bool, bool) {
		switch item := value.(type) {
		case map[string]interface{}:
			for key, child := range item {
				if aliasSet[normalizedHealthKey(key)] {
					if parsed, known := parseFlexibleBool(child); known {
						return parsed, true
					}
				}
			}
			for _, child := range item {
				if parsed, known := walk(child); known {
					return parsed, true
				}
			}
		case []interface{}:
			for _, child := range item {
				if parsed, known := walk(child); known {
					return parsed, true
				}
			}
		}
		return false, false
	}
	return walk(decoded)
}

func parseFlexibleBool(value interface{}) (bool, bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case float64:
		if typed == 0 || typed == 1 {
			return typed == 1, true
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "1", "yes", "on", "enabled", "enable":
			return true, true
		case "false", "0", "no", "off", "disabled", "disable":
			return false, true
		}
	}
	return false, false
}

func normalizedHealthKey(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	replacer := strings.NewReplacer(" ", "", "_", "", "-", "", "%", "", ".", "")
	return replacer.Replace(value)
}

func safeJSON(data []byte) json.RawMessage {
	if len(data) == 0 {
		return nil
	}
	if json.Valid(data) {
		return append(json.RawMessage(nil), data...)
	}
	fallback, _ := json.Marshal(map[string]string{"raw": string(data)})
	return fallback
}

// Guardium's SNMP settings response can contain authentication and encryption
// secrets. Keep the useful health fields while ensuring those values never
// reach the browser or API response.
func safeAlerterPayload(data []byte) json.RawMessage {
	var payload any
	if json.Unmarshal(data, &payload) != nil {
		return safeJSON(data)
	}
	var redact func(any) any
	redact = func(value any) any {
		switch typed := value.(type) {
		case map[string]any:
			clean := make(map[string]any, len(typed))
			for key, child := range typed {
				normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "_", ""), " ", ""))
				if strings.Contains(normalized, "password") || strings.Contains(normalized, "secret") || strings.Contains(normalized, "credential") {
					clean[key] = "[redacted]"
					continue
				}
				if message, ok := child.(string); ok {
					var nested any
					if json.Unmarshal([]byte(message), &nested) == nil {
						if nestedMap, ok := nested.(map[string]any); ok {
							clean[key] = string(mustMarshal(redact(nestedMap)))
							continue
						}
					}
				}
				clean[key] = redact(child)
			}
			return clean
		case []any:
			clean := make([]any, len(typed))
			for i, child := range typed {
				clean[i] = redact(child)
			}
			return clean
		default:
			return value
		}
	}
	return mustMarshal(redact(payload))
}

func mustMarshal(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}

func parseHealthHistoryLimit(raw string) int {
	if strings.TrimSpace(raw) == "" {
		return bufferUsageHistoryDefault
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return bufferUsageHistoryDefault
	}
	if value > bufferUsageHistoryMaximum {
		return bufferUsageHistoryMaximum
	}
	return value
}

func healthError(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(err.Error())
}

func firstHealthError(errors ...error) string {
	for _, err := range errors {
		if err != nil {
			return healthError(err)
		}
	}
	return ""
}

func healthResponseError(status int, data []byte) string {
	if len(data) == 0 {
		return fmt.Sprintf("Guardium HTTP %d", status)
	}
	var message map[string]interface{}
	if json.Unmarshal(data, &message) == nil {
		if value := firstString(message, "ErrorMessage", "error", "message", "Message"); value != "" {
			return strings.TrimSpace(value)
		}
	}
	text := strings.TrimSpace(string(data))
	if len(text) > 500 {
		text = text[:500]
	}
	return fmt.Sprintf("Guardium HTTP %d: %s", status, text)
}

func applyBufferSampleFreshness(collectors []GuardiumHealthCollector, samples []GuardiumBufferUsageHistory, now time.Time) {
	latest := map[string]GuardiumBufferUsageHistory{}
	for _, sample := range samples {
		key := sample.CMIP + "\x00" + sample.CollectorHost
		if current, ok := latest[key]; !ok || sample.CollectedAt.After(current.CollectedAt) {
			latest[key] = sample
		}
	}
	for i := range collectors {
		key := collectors[i].CMIP + "\x00" + collectors[i].CollectorHost
		sample, ok := latest[key]
		if !ok && collectors[i].CollectorIP != "" {
			sample, ok = latest[collectors[i].CMIP+"\x00"+collectors[i].CollectorIP]
		}
		if !ok {
			collectors[i].SampleStatus = "unknown"
			continue
		}
		at := sample.CollectedAt
		collectors[i].LastSampleAt = &at
		if sample.Status != "success" || now.Sub(sample.CollectedAt) > 2*bufferUsageSampleInterval {
			collectors[i].SampleStatus = "stale"
		} else {
			collectors[i].SampleStatus = "fresh"
		}
	}
}
