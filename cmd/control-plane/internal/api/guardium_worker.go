// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ensureHealthColumns idempotently adds to the guardium_mu_health table the columns
// that the code writes but that are absent in old init.sql installations (cm_ip, unit_type, mu_ip).
// Since ALTER is not expensive it runs once per process.
var ensureHealthColumnsOnce sync.Once

func (gm *GuardiumManager) ensureHealthColumns() {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	ensureHealthColumnsOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = gm.Repo.Conn.Exec(ctx, `
			ALTER TABLE guardium_mu_health
				ADD COLUMN IF NOT EXISTS cm_ip String DEFAULT '',
				ADD COLUMN IF NOT EXISTS unit_type String DEFAULT '',
				ADD COLUMN IF NOT EXISTS mu_ip String DEFAULT '',
				ADD COLUMN IF NOT EXISTS parent_collector_host String DEFAULT ''`)
		_ = gm.Repo.Conn.Exec(ctx, `
			ALTER TABLE guardium_stap_health
				ADD COLUMN IF NOT EXISTS cm_ip String DEFAULT ''`)
	})
}

// StartGuardiumHealthWorker starts the worker-owned schedules. Device/S-TAP
// collection continues every minute; Buff Usage Monitor is intentionally read
// only once per ten minutes and never from an HTTP request. The report-based
// health round (units, S-TAP/UC agents, GIM clients, S-TAP and GIM events,
// state transitions) runs every five minutes and on "check now" requests.
func (gm *GuardiumManager) StartGuardiumHealthWorker() {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	gm.ensureHealthColumns()
	ctx := gm.BaseContext()

	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		gm.checkHealth()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				gm.checkHealth()
			}
		}
	}()

	go func() {
		ticker := time.NewTicker(bufferUsageSampleInterval)
		defer ticker.Stop()
		// Catch up after worker downtime, including the first two-month import.
		gm.collectBufferUsage()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				gm.collectBufferUsage()
			}
		}
	}()

	gm.startGuardiumHealthReportsLoop()
	gm.startGuardiumSessionPullLoop()
}

func (gm *GuardiumManager) beginHealthRun() bool {
	gm.healthRunMu.Lock()
	defer gm.healthRunMu.Unlock()
	if gm.healthRunning {
		return false
	}
	gm.healthRunning = true
	return true
}

func (gm *GuardiumManager) endHealthRun() {
	gm.healthRunMu.Lock()
	gm.healthRunning = false
	gm.healthRunMu.Unlock()
}

func parseStapHosts(data []byte) []string {
	// list_staps returns either an array of rows or an object wrapping rows,
	// depending on the appliance release. Keep the parser schema tolerant while
	// preserving only host identifiers in the durable health table.
	var hosts []string
	var decoded interface{}
	if json.Unmarshal(data, &decoded) == nil {
		var walk func(interface{})
		walk = func(value interface{}) {
			switch item := value.(type) {
			case []interface{}:
				for _, child := range item {
					walk(child)
				}
			case map[string]interface{}:
				for key, raw := range item {
					keyNorm := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(key), "_", " "), "-", " "))
					if keyNorm == "stap host" || keyNorm == "host" || keyNorm == "hostname" {
						if host, ok := raw.(string); ok && strings.TrimSpace(host) != "" {
							hosts = append(hosts, strings.TrimSpace(host))
						}
					}
				}
				for _, child := range item {
					walk(child)
				}
			}
		}
		walk(decoded)
	}
	if len(hosts) > 0 {
		return uniqueStapHosts(hosts)
	}

	// Text responses exist on older Guardium releases.
	text := string(data)
	var msgObj map[string]interface{}
	if err := json.Unmarshal(data, &msgObj); err == nil {
		if message, ok := msgObj["Message"].(string); ok {
			text = message
		}
	}
	re := regexp.MustCompile(`(?i)stap host\s*=\s*([^\s\\]+)`)
	for _, match := range re.FindAllStringSubmatch(text, -1) {
		if len(match) > 1 {
			hosts = append(hosts, match[1])
		}
	}
	return uniqueStapHosts(hosts)
}

// parseManagedUnitRows accepts both the usual array response and nested
// Guardium response envelopes while preserving unit metadata for the topology.
func parseManagedUnitRows(data []byte) []map[string]interface{} {
	var decoded interface{}
	if json.Unmarshal(data, &decoded) != nil {
		return nil
	}
	var result []map[string]interface{}
	var walk func(interface{})
	walk = func(value interface{}) {
		switch item := value.(type) {
		case []interface{}:
			for _, child := range item {
				walk(child)
			}
		case map[string]interface{}:
			get := func(names ...string) interface{} {
				for key, value := range item {
					for _, name := range names {
						if strings.EqualFold(strings.ReplaceAll(key, "_", " "), name) {
							return value
						}
					}
				}
				return nil
			}
			host := get("Unit Host", "Host", "Name")
			typ := get("Type", "Unit Type")
			if (host != nil || get("IP", "Unit IP") != nil) && typ != nil {
				result = append(result, item)
			}
			for _, child := range item {
				walk(child)
			}
		}
	}
	walk(decoded)
	return result
}

func managedUnitString(mu map[string]interface{}, names ...string) string {
	for key, value := range mu {
		for _, name := range names {
			if strings.EqualFold(strings.ReplaceAll(key, "_", " "), name) {
				if s, ok := value.(string); ok {
					return strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}

func managedUnitOnline(mu map[string]interface{}) bool {
	for key, value := range mu {
		if strings.EqualFold(key, "online") || strings.EqualFold(key, "status") {
			if b, ok := value.(bool); ok {
				return b
			}
			if s, ok := value.(string); ok {
				return strings.EqualFold(s, "online") || strings.EqualFold(s, "up") || strings.EqualFold(s, "active")
			}
		}
	}
	return false
}

func uniqueStapHosts(hosts []string) []string {
	seen := make(map[string]bool, len(hosts))
	result := make([]string, 0, len(hosts))
	for _, host := range hosts {
		host = strings.TrimSpace(host)
		if host != "" && !seen[host] {
			seen[host] = true
			result = append(result, host)
		}
	}
	return result
}

func managedUnitParent(mu map[string]interface{}) string {
	for _, key := range []string{"Parent Aggregator", "Parent Aggregator Host", "Aggregator Host", "Aggregator Name", "Aggregator", "Parent Collector", "Parent Collector Host", "Collector Host", "Managed By", "Parent Host"} {
		if value, ok := mu[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// healthRESTTimeout is the duration of each device call, healthWriteTimeout of each health row write. The round context (healthRoundTimeout) is only
// an upper bound: previously the calls ran with their own 45 s Background context, the 60 s round context ran out halfway on a slow CM, and
// the INSERTs that followed were silently dropped with the expired context.
const (
	healthRESTTimeout  = 45 * time.Second
	healthWriteTimeout = 15 * time.Second
	healthRoundTimeout = 10 * time.Minute
)

func (gm *GuardiumManager) checkHealth() {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	base := gm.BaseContext()
	if restoreHold(base, gm.getDB(), "Guardium health check") || !gm.beginHealthRun() {
		return
	}
	defer gm.endHealthRun()
	ctx, cancel := context.WithTimeout(base, healthRoundTimeout)
	defer cancel()
	// In a cluster the worker of every node runs this round; let a single worker do it per round (so the same devices are not polled twice and two rows written).
	// If PostgreSQL cannot be reached the round is still done: a gap in health data is worse than a duplicate.
	if release, ok, lockErr := clusterTryLock(ctx, gm.getDB(), lockGuardiumHealth); lockErr == nil {
		if !ok {
			return
		}
		defer release()
	} else {
		log.Printf("[guardium-health] could not acquire the cluster lock, running the round anyway: %v", lockErr)
	}

	cmList, err := gm.getAllSettingsRows(ctx)
	if err != nil || len(cmList) == 0 {
		return
	}

	for _, s := range cmList {
		if s.CmIP == "" || s.APITokenEnc == "" || s.Status != GuardiumStatusConnected {
			continue
		}

		token, err := decryptPassword(s.APITokenEnc)
		if err != nil || token == "" {
			continue
		}
		cmIP := s.CmIP
		// The device calls are tied to the round context (they stop when the worker shuts down), each with its own timeout.
		callREST := func(endpoint string) ([]byte, int, error) {
			cctx, ccancel := context.WithTimeout(ctx, healthRESTTimeout)
			defer ccancel()
			return CallGuardiumRESTWithContext(cctx, cmIP, token, endpoint, "GET")
		}
		// The writes are each made with a fresh timeout and their errors are logged.
		writeHealth := func(table, query string, args ...any) {
			wctx, wcancel := context.WithTimeout(ctx, healthWriteTimeout)
			defer wcancel()
			if err := gm.Repo.Conn.Exec(wctx, query, args...); err != nil {
				log.Printf("[guardium-health] could not write the %s row (%s): %v", table, cmIP, err)
			}
		}

		// 1. Managed Units with verbose=1
		var collectors []string
		muData, _, err := callREST("/restAPI/managed_units?verbose=1")
		if err == nil && len(muData) > 0 {
			muList := parseManagedUnitRows(muData)
			if len(muList) > 0 {
				for _, mu := range muList {
					host := managedUnitString(mu, "Unit Host", "Host", "Name")
					if host == "" {
						host = managedUnitString(mu, "IP", "Unit IP")
					}
					if host == "" {
						continue
					}
					unitType := managedUnitString(mu, "Type", "Unit Type")
					version := managedUnitString(mu, "Version")
					muIP := managedUnitString(mu, "IP", "Unit IP")
					parentCollector := managedUnitParent(mu)
					online := managedUnitOnline(mu)

					status := "Offline"
					if online {
						status = "Online"
					}

					// Check if this unit is a Collector
					if strings.Contains(strings.ToLower(unitType), "collector") {
						collectors = append(collectors, host)
					}

					writeHealth("guardium_mu_health", `
						INSERT INTO guardium_mu_health (timestamp, cm_ip, mu_host, mu_ip, status, unit_type, version, parent_collector_host, raw_json)
						VALUES (now(), ?, ?, ?, ?, ?, ?, ?, ?)`, s.CmIP, host, muIP, status, unitType, version, parentCollector, string(muData))
				}
			}
		}

		// If no explicit collectors found, fallback to CM IP
		if len(collectors) == 0 && s.CmIP != "" {
			collectors = append(collectors, s.CmIP)
		}

		// 2. Iterate ONLY collectors to query STAPs
		for _, host := range collectors {
			targetHost := url.QueryEscape(host)
			// IBM Guardium publishes the list_staps API as /restAPI/stap.
			// /restAPI/list_staps is retained only for appliances exposing that alias.
			allEp := "/restAPI/stap?api_target_host=" + targetHost + "&onlyActive=0"
			allData, allStatus, allErr := callREST(allEp)
			if allErr != nil || allStatus == 404 {
				allData, _, _ = callREST("/restAPI/list_staps?api_target_host=" + targetHost + "&onlyActive=0")
			}
			allStaps := parseStapHosts(allData)

			// We tell the down/inactive nodes apart with the active list.
			activeEp := "/restAPI/stap?api_target_host=" + targetHost + "&onlyActive=1"
			activeData, activeStatus, activeErr := callREST(activeEp)
			if activeErr != nil || activeStatus == 404 {
				activeData, _, _ = callREST("/restAPI/list_staps?api_target_host=" + targetHost + "&onlyActive=1")
			}
			activeStaps := parseStapHosts(activeData)

			activeMap := make(map[string]bool)
			for _, a := range activeStaps {
				activeMap[a] = true
			}

			rawOutput := string(allData)
			if !strings.HasPrefix(rawOutput, "{") && !strings.HasPrefix(rawOutput, "[") {
				rawOutput = jsonText(map[string]interface{}{"Message": rawOutput})
			}

			for _, stapHost := range allStaps {
				status := "Inactive"
				if activeMap[stapHost] {
					status = "Active"
				}

				writeHealth("guardium_stap_health", `
					INSERT INTO guardium_stap_health (timestamp, cm_ip, stap_host, collector_host, status, version, os_type, ktap_status, raw_json)
					VALUES (now(), ?, ?, ?, ?, 'Unknown', 'Unknown', 'Unknown', ?)`,
					s.CmIP, stapHost, host, status, rawOutput)
			}
		}
	}
}
