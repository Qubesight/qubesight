// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// The CM -> collector tree endpoint. No new API call is made to the Guardium side
// per device; the tree is combined from existing sources:
//
//	CM list           -> guardium_cm_settings (PostgreSQL)
//	Collector + health -> guardium_mu_health (the health worker writes every 60 s)
//	Log volume        -> the global_db_activity_logs source column (live:/backfill:<ip>)
//	Archive files     -> guardium_restore_files (device, parsed from the file name)
//
// The archive environment is tied to the CM record (guardium_restore_envs.linked_cm); all the
// collectors use the same archive server.

import (
	"context"
	"encoding/json"
	"github.com/qubesight/control-plane/internal/db"
	"net/http"
	"strings"
	"time"
)

type DevicesArchiveEnv struct {
	EnvID               string    `json:"env_id"`
	Name                string    `json:"name"`
	SourceType          string    `json:"source_type"`
	ArchiveHost         string    `json:"archive_host"`
	AutoRestoreEnabled  bool      `json:"auto_restore_enabled"`
	AutoRestoreHour     int       `json:"auto_restore_hour"`
	LastAutoRestoreDate time.Time `json:"last_auto_restore_date"`
}

type DevicesGIM struct {
	Host   string `json:"host"`
	IP     string `json:"ip"`
	Status string `json:"status"`
	// State: stable code derived from Status for the UI to localise: up | down | unknown (guardiumStatusState).
	State               string    `json:"state"`
	UnitType            string    `json:"unit_type"`
	Version             string    `json:"version"`
	ParentCollectorHost string    `json:"parent_collector_host,omitempty"`
	LastHealthAt        time.Time `json:"last_health_at"`
}

type DevicesSTAP struct {
	Host          string `json:"host"`
	CollectorHost string `json:"collector_host"`
	Status        string `json:"status"` // Active | Inactive | unknown
	// State: stable code derived from Status for the UI to localise: up | down | unknown (guardiumStatusState).
	State        string    `json:"state"`
	Version      string    `json:"version"`
	OSType       string    `json:"os_type"`
	LastHealthAt time.Time `json:"last_health_at"`
	// Engines: the databases monitored by the S-TAP (from the S-TAP Status Monitor rows of the Guardium health round; the same as the Agents list).
	Engines []DevicesEngine `json:"engines,omitempty"`
}

// DevicesEngine: an S-TAP inspection engine (database type, instance, port, state).
type DevicesEngine struct {
	DBType   string `json:"db_type"`
	Instance string `json:"instance,omitempty"`
	Port     string `json:"port,omitempty"`
	Status   string `json:"status,omitempty"`
	Active   bool   `json:"active"`
	// State: stable code derived from Status for the UI to localise: up | down | unknown (guardiumStatusState).
	State string `json:"state"`
}

type DevicesManagedUnit struct {
	Host   string `json:"host"`
	IP     string `json:"ip"`
	Status string `json:"status"`
	// State: stable code derived from Status for the UI to localise: up | down | unknown (guardiumStatusState).
	State        string    `json:"state"`
	UnitType     string    `json:"unit_type"`
	Version      string    `json:"version"`
	LastHealthAt time.Time `json:"last_health_at"`
}

type DevicesAggregator struct {
	Host   string `json:"host"`
	IP     string `json:"ip"`
	Status string `json:"status"`
	// State: stable code derived from Status for the UI to localise: up | down | unknown (guardiumStatusState).
	State        string    `json:"state"`
	UnitType     string    `json:"unit_type"`
	Version      string    `json:"version"`
	LastHealthAt time.Time `json:"last_health_at"`
}

type DevicesCollector struct {
	Host   string `json:"host"`
	IP     string `json:"ip"`
	Status string `json:"status"` // Online | Offline | unknown
	// State: stable code derived from Status for the UI to localise: up | down | unknown (guardiumStatusState).
	State                string        `json:"state"`
	UnitType             string        `json:"unit_type"`
	Version              string        `json:"version"`
	ParentAggregatorHost string        `json:"parent_aggregator_host,omitempty"`
	LastHealthAt         time.Time     `json:"last_health_at"`
	LogVolume            uint64        `json:"log_volume"`
	ArchiveFiles         uint64        `json:"archive_files"`
	ArchiveDone          uint64        `json:"archive_done"`
	GIMs                 []DevicesGIM  `json:"gims"`
	STAPs                []DevicesSTAP `json:"staps"`
}

type ArchiveDeviceSummary struct {
	Device string `json:"device"`
	Files  uint64 `json:"files"`
	Done   uint64 `json:"done"`
}

type DevicesCM struct {
	CmIP            string                 `json:"cm_ip"`
	Name            string                 `json:"name"`
	Status          string                 `json:"status"`
	Aggregators     []DevicesAggregator    `json:"aggregators"`
	Collectors      []DevicesCollector     `json:"collectors"`
	GIMs            []DevicesGIM           `json:"gims"`
	OtherUnits      []DevicesManagedUnit   `json:"other_units"`
	UnassignedSTAPs []DevicesSTAP          `json:"unassigned_staps"`
	ArchiveEnv      *DevicesArchiveEnv     `json:"archive_env,omitempty"`
	UnmatchedAr     []ArchiveDeviceSummary `json:"unmatched_archive_devices"`
}

type DevicesResponse struct {
	CMs          []DevicesCM         `json:"cms"`
	UnlinkedEnvs []DevicesArchiveEnv `json:"unlinked_envs"`
}

// stapGoneAfter: an S-TAP that is this much older than the collector's newest S-TAP record counts as an S-TAP Guardium no longer reports (the collection is ~1 min).
const stapGoneAfter = 15 * time.Minute

// DevicesHandler returns the combined CM -> collector tree.
// GET /api/v1/guardium/devices
func (gm *GuardiumManager) DevicesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("GET gerekli", "GET required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	gm.ensureHealthColumns()

	resp := DevicesResponse{CMs: []DevicesCM{}, UnlinkedEnvs: []DevicesArchiveEnv{}}

	cmList, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	// Managed Units: the most current health record for each (cm_ip, mu_host).
	// GIMs are tied to the relevant collector if there is parent collector information
	// returned by Guardium; otherwise to the Central Manager cluster.
	type muRow struct {
		cmIP, host, ip, status, unitType, version, parentCollector string
		at                                                         time.Time
	}
	muByCM := map[string][]muRow{}
	if rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, mu_host,
		       argMax(mu_ip, timestamp), argMax(status, timestamp),
		       argMax(unit_type, timestamp), argMax(version, timestamp),
		       argMax(parent_collector_host, timestamp), max(timestamp)
		FROM guardium_mu_health
		WHERE cm_ip != ''
		GROUP BY cm_ip, mu_host`); err == nil {
		for rows.Next() {
			var m muRow
			if rows.Scan(&m.cmIP, &m.host, &m.ip, &m.status, &m.unitType, &m.version, &m.parentCollector, &m.at) == nil {
				muByCM[m.cmIP] = append(muByCM[m.cmIP], m)
			}
		}
		rows.Close()
	}

	// S-TAPs: the most current state for each CM/collector/S-TAP triple. An S-TAP Guardium no longer reports (deleted in Guardium or deleted from the Agents
	// list with "Delete agent") drops out of the list: if its last record is older than stapGoneAfter relative to the same collector's newest record. If the collector
	// cannot be reached at all, all its S-TAPs age together and remain visible (2.0.73 lab: two deleted couchbase UCs stayed on the integration map).
	type stapRow struct {
		cmIP, host, collectorHost, status, version, osType string
		at                                                 time.Time
	}
	var all []stapRow
	newest := map[string]time.Time{} // cm|collector -> newest record
	if rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, stap_host, collector_host,
		       argMax(status, timestamp), argMax(version, timestamp),
		       argMax(os_type, timestamp), max(timestamp)
		FROM guardium_stap_health
		WHERE cm_ip != ''
		GROUP BY cm_ip, stap_host, collector_host`); err == nil {
		for rows.Next() {
			var st stapRow
			if rows.Scan(&st.cmIP, &st.host, &st.collectorHost, &st.status, &st.version, &st.osType, &st.at) == nil {
				all = append(all, st)
				if k := st.cmIP + "|" + st.collectorHost; st.at.After(newest[k]) {
					newest[k] = st.at
				}
			}
		}
		rows.Close()
	}
	// Inspection engines: from the health round's latest state (cm|S-TAP name).
	enginesBy := map[string][]DevicesEngine{}
	cmSet := map[string]bool{}
	for _, st := range all {
		cmSet[st.cmIP] = true
	}
	if states, err := gm.latestHealthStates(ctx, cmSet); err == nil {
		for _, v := range states {
			if v.Kind != healthKindStap {
				continue
			}
			raw, _ := v.Attrs["engines"].([]interface{})
			for _, r := range raw {
				m, ok := r.(map[string]interface{})
				if !ok {
					continue
				}
				str := func(k string) string { s, _ := m[k].(string); return s }
				active, _ := m["active"].(bool)
				enginesBy[v.CMIP+"|"+strings.ToLower(v.Name)] = append(enginesBy[v.CMIP+"|"+strings.ToLower(v.Name)],
					DevicesEngine{DBType: str("db_type"), Instance: str("instance"), Port: str("port"), Status: str("status"), State: guardiumStatusState(str("status")), Active: active})
			}
		}
	}
	stapsByCM := map[string][]stapRow{}
	for _, st := range all {
		if newest[st.cmIP+"|"+st.collectorHost].Sub(st.at) > stapGoneAfter {
			continue
		}
		stapsByCM[st.cmIP] = append(stapsByCM[st.cmIP], st)
	}

	// Log hacmi: source kolonundan (live:<ip> / backfill:<ip>).
	volumeByIP := map[string]uint64{}
	if rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT source, count() FROM global_db_activity_logs
		WHERE startsWith(source, 'live:') OR startsWith(source, 'backfill:') AND NOT `+db.CWLHistorySourceSQL+`
		GROUP BY source`); err == nil {
		for rows.Next() {
			var src string
			var n uint64
			if rows.Scan(&src, &n) == nil {
				ip := src
				if i := strings.Index(src, ":"); i >= 0 {
					ip = src[i+1:]
				}
				volumeByIP[ip] += n
			}
		}
		rows.Close()
	}

	// Archive: file counts by device name.
	archiveByDevice := map[string]ArchiveDeviceSummary{}
	if rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT device, count(), countIf(status = 'done')
		FROM guardium_restore_files FINAL
		GROUP BY device`); err == nil {
		for rows.Next() {
			var d ArchiveDeviceSummary
			if rows.Scan(&d.Device, &d.Files, &d.Done) == nil && d.Device != "" {
				archiveByDevice[strings.ToLower(strings.TrimSpace(d.Device))] = d
			}
		}
		rows.Close()
	}

	// Archive environments: tied to CMs with linked_cm (detail: linkArchiveEnvs).
	knownCM := make([]string, 0, len(cmList))
	for _, s := range cmList {
		knownCM = append(knownCM, s.CmIP)
	}
	var envs []GuardiumRestoreEnvFull
	if list, err := gm.getRestoreEnvs(ctx); err == nil {
		envs = list
	}
	envByCM, unlinkedEnvs := linkArchiveEnvs(envs, knownCM)
	resp.UnlinkedEnvs = append(resp.UnlinkedEnvs, unlinkedEnvs...)

	for _, s := range cmList {
		cm := DevicesCM{
			CmIP:            s.CmIP,
			Name:            s.Name,
			Status:          s.Status,
			Aggregators:     []DevicesAggregator{},
			Collectors:      []DevicesCollector{},
			GIMs:            []DevicesGIM{},
			OtherUnits:      []DevicesManagedUnit{},
			UnassignedSTAPs: []DevicesSTAP{},
			UnmatchedAr:     []ArchiveDeviceSummary{},
		}

		matchedDevices := map[string]bool{}
		collectorIndex := map[string]int{}
		var gims []DevicesGIM
		for _, mu := range muByCM[s.CmIP] {
			if strings.Contains(strings.ToLower(mu.unitType), "aggregator") {
				cm.Aggregators = append(cm.Aggregators, DevicesAggregator{Host: mu.host, IP: mu.ip, Status: mu.status, State: guardiumStatusState(mu.status), UnitType: mu.unitType, Version: mu.version, LastHealthAt: mu.at})
			} else if strings.Contains(strings.ToLower(mu.unitType), "collector") {
				col := DevicesCollector{
					Host:                 mu.host,
					IP:                   mu.ip,
					Status:               mu.status,
					State:                guardiumStatusState(mu.status),
					UnitType:             mu.unitType,
					Version:              mu.version,
					ParentAggregatorHost: mu.parentCollector,
					LastHealthAt:         mu.at,
					GIMs:                 []DevicesGIM{},
					STAPs:                []DevicesSTAP{},
				}
				if mu.ip != "" {
					col.LogVolume = volumeByIP[mu.ip]
				}
				key := deviceKey(mu.host)
				if arc, ok := archiveByDevice[key]; ok {
					col.ArchiveFiles = arc.Files
					col.ArchiveDone = arc.Done
					matchedDevices[key] = true
				}
				collectorIndex[key] = len(cm.Collectors)
				if mu.ip != "" {
					collectorIndex[deviceKey(mu.ip)] = len(cm.Collectors)
				}
				cm.Collectors = append(cm.Collectors, col)
			} else if strings.Contains(strings.ToLower(mu.unitType), "gim") {
				gims = append(gims, DevicesGIM{Host: mu.host, IP: mu.ip, Status: mu.status, State: guardiumStatusState(mu.status), UnitType: mu.unitType, Version: mu.version, ParentCollectorHost: mu.parentCollector, LastHealthAt: mu.at})
			} else if mu.host != "" || mu.ip != "" {
				// Preserve appliance-managed nodes with vendor-specific types (for
				// example app-node) instead of silently dropping them from the map.
				cm.OtherUnits = append(cm.OtherUnits, DevicesManagedUnit{Host: mu.host, IP: mu.ip, Status: mu.status, State: guardiumStatusState(mu.status), UnitType: mu.unitType, Version: mu.version, LastHealthAt: mu.at})
			}
		}

		// If managed_units has not returned a collector yet: show the CM itself as a single collector,
		// as in live ingest. This way the S-TAPs are not left
		// ownerless on the map.
		if len(cm.Collectors) == 0 {
			collectorIndex[deviceKey(s.CmIP)] = 0
			cm.Collectors = append(cm.Collectors, DevicesCollector{
				Host: s.CmIP, IP: s.CmIP, Status: "unknown", State: guardiumStateUnknown, UnitType: "collector (CM fallback)",
				GIMs: []DevicesGIM{}, STAPs: []DevicesSTAP{},
			})
		}

		for _, gim := range gims {
			if index, ok := collectorIndex[deviceKey(gim.ParentCollectorHost)]; ok {
				cm.Collectors[index].GIMs = append(cm.Collectors[index].GIMs, gim)
			} else {
				cm.GIMs = append(cm.GIMs, gim)
			}
		}

		for _, stap := range stapsByCM[s.CmIP] {
			item := DevicesSTAP{Host: stap.host, CollectorHost: stap.collectorHost, Status: stap.status, State: guardiumStatusState(stap.status), Version: stap.version, OSType: stap.osType, LastHealthAt: stap.at,
				Engines: enginesBy[s.CmIP+"|"+strings.ToLower(stap.host)]}
			if index, ok := collectorIndex[deviceKey(stap.collectorHost)]; ok {
				cm.Collectors[index].STAPs = append(cm.Collectors[index].STAPs, item)
			} else {
				cm.UnassignedSTAPs = append(cm.UnassignedSTAPs, item)
			}
		}

		if env, ok := envByCM[s.CmIP]; ok {
			cm.ArchiveEnv = &env
			// Device names that do not match this CM's collectors - so that old
			// device/archive leftovers remain visible in the tree.
			if env.EnvID != "" {
				if rows, err := gm.Repo.Conn.Query(ctx, `
					SELECT device, count(), countIf(status = 'done')
					FROM guardium_restore_files FINAL
					WHERE env_id = ?
					GROUP BY device`, env.EnvID); err == nil {
					for rows.Next() {
						var d ArchiveDeviceSummary
						if rows.Scan(&d.Device, &d.Files, &d.Done) == nil && d.Device != "" {
							if !matchedDevices[strings.ToLower(strings.TrimSpace(d.Device))] {
								cm.UnmatchedAr = append(cm.UnmatchedAr, d)
							}
						}
					}
					rows.Close()
				}
			}
		}

		resp.CMs = append(resp.CMs, cm)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// Stable state codes of Guardium devices, agents and inspection engines. Status carries the appliance's own word (Active, Online, ...),
// which is not translated; State is what the UI maps to a localised label.
const (
	guardiumStateUp      = "up"
	guardiumStateDown    = "down"
	guardiumStateUnknown = "unknown"
)

// guardiumStatusState maps a Guardium status word (managed unit, S-TAP, inspection engine) to up | down | unknown.
func guardiumStatusState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "active", "online", "connected", "healthy", "up", "success", "ok":
		return guardiumStateUp
	case "inactive", "offline", "failed", "error", "down", "disabled", "disconnected":
		return guardiumStateDown
	}
	return guardiumStateUnknown
}

func deviceKey(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// linkArchiveEnvs maps the archive environments to the CM they are tied to. If the linked CM is not registered (deleted) or more than one environment
// is tied to the same CM, the extras go to the "unlinked" list; so no environment drops out of the home page/health map counts.
func linkArchiveEnvs(envs []GuardiumRestoreEnvFull, knownCMs []string) (map[string]DevicesArchiveEnv, []DevicesArchiveEnv) {
	known := make(map[string]bool, len(knownCMs))
	for _, ip := range knownCMs {
		known[strings.TrimSpace(ip)] = true
	}
	byCM := map[string]DevicesArchiveEnv{}
	unlinked := []DevicesArchiveEnv{}
	for _, e := range envs {
		sum := DevicesArchiveEnv{
			EnvID:               e.EnvID,
			Name:                e.Name,
			SourceType:          e.SourceType,
			ArchiveHost:         e.ArchiveHost,
			AutoRestoreEnabled:  e.AutoRestoreEnabled,
			AutoRestoreHour:     e.AutoRestoreHour,
			LastAutoRestoreDate: e.LastAutoRestoreDate,
		}
		key := strings.TrimSpace(e.LinkedCM)
		if _, taken := byCM[key]; key == "" || !known[key] || taken {
			unlinked = append(unlinked, sum)
		} else {
			byCM[key] = sum
		}
	}
	return byCM, unlinked
}
