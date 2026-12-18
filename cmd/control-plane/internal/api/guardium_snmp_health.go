// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gosnmp/gosnmp"
)

const guardiumSNMPCommunity = "guardiumsnmp"

type GuardiumSNMPInterface struct {
	Index      string  `json:"index"`
	Name       string  `json:"name"`
	InOctets   float64 `json:"in_octets"`
	OutOctets  float64 `json:"out_octets"`
	RxBytesSec float64 `json:"rx_bytes_per_second"`
	TxBytesSec float64 `json:"tx_bytes_per_second"`
}

type GuardiumSNMPSample struct {
	CollectedAt time.Time               `json:"collected_at"`
	CMIP        string                  `json:"cm_ip"`
	Host        string                  `json:"host"`
	IP          string                  `json:"ip"`
	UnitType    string                  `json:"unit_type"`
	Status      string                  `json:"status"`
	Error       string                  `json:"error,omitempty"`
	Metrics     map[string]float64      `json:"metrics"`
	Details     map[string]string       `json:"details,omitempty"`
	Interfaces  []GuardiumSNMPInterface `json:"interfaces,omitempty"`
}

type guardiumSNMPCounters struct {
	At        time.Time
	CPUUser   uint64
	CPUNice   uint64
	CPUSystem uint64
	CPUIdle   uint64
	IfIn      map[string]uint64
	IfOut     map[string]uint64
}

type guardiumSNMPTarget struct {
	CMIP, Host, IP, UnitType string
	Token                    string
	Community                string
	V3                       *guardiumSNMPv3Config
	ProfileCommunity         string
	ProfileV3                *guardiumSNMPv3Config
	ConfigError              string
}

// collectGuardiumSNMP runs from the independent one-minute SNMP scheduler.
// It tries v2c first, then configured credentials, against each appliance's
// own management address. Trap settings are never changed by polling.
func (gm *GuardiumManager) collectGuardiumSNMP(ctx context.Context) error {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return fmt.Errorf("ClickHouse bağlantısı yok")
	}
	if restoreHold(ctx, gm.getDB(), "Guardium SNMP sampling") {
		return nil
	}
	if !gm.snmpPollMu.TryLock() {
		return nil
	}
	defer gm.snmpPollMu.Unlock()
	releaseCluster, ok, lockErr := clusterTryLock(ctx, gm.getDB(), lockSNMPHealth)
	if lockErr != nil {
		return lockErr
	}
	if !ok {
		return nil
	}
	defer releaseCluster()
	if err := gm.ensureGuardiumSNMPHistoryTable(ctx); err != nil {
		return err
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil {
		return err
	}
	targets := make([]guardiumSNMPTarget, 0, len(settings)*4)
	cliByCM := make(map[string]guardiumSNMPCLICredentials, len(settings))
	for _, setting := range settings {
		if setting.Status != GuardiumStatusConnected || strings.TrimSpace(setting.CmIP) == "" || setting.APITokenEnc == "" {
			continue
		}
		token, err := decryptPassword(setting.APITokenEnc)
		if err != nil || token == "" {
			continue
		}
		if setting.CliPasswordEnc != "" {
			if password, decryptErr := decryptPassword(setting.CliPasswordEnc); decryptErr == nil {
				username := strings.TrimSpace(setting.CliUsername)
				if username == "" {
					username = "cli"
				}
				cliByCM[setting.CmIP] = guardiumSNMPCLICredentials{username: username, password: password}
			}
		}
		targets = append(targets, guardiumSNMPTarget{CMIP: setting.CmIP, Host: setting.CmIP, IP: setting.CmIP, UnitType: "Central Manager", Token: token})
		data, status, callErr := gm.callHealthREST(ctx, setting.CmIP, token, "/restAPI/managed_units?verbose=1", "GET", nil)
		if callErr != nil || status >= 400 {
			log.Printf("[guardium-snmp] %s could not read managed_units: HTTP %d %v", setting.CmIP, status, callErr)
			continue
		}
		seen := map[string]bool{strings.ToLower(setting.CmIP): true}
		for _, row := range parseManagedUnitRows(data) {
			host := managedUnitString(row, "Unit Host", "Host", "Name")
			ip := managedUnitString(row, "IP", "Unit IP")
			address := strings.TrimSpace(ip)
			if address == "" {
				address = strings.TrimSpace(host)
			}
			if address == "" || seen[strings.ToLower(address)] {
				continue
			}
			seen[strings.ToLower(address)] = true
			if net.ParseIP(address) == nil {
				if resolved, resolveErr := net.DefaultResolver.LookupIPAddr(ctx, address); resolveErr == nil && len(resolved) > 0 {
					address = resolved[0].IP.String()
				}
			}
			targets = append(targets, guardiumSNMPTarget{CMIP: setting.CmIP, Host: host, IP: address, UnitType: managedUnitString(row, "Type", "Unit Type"), Token: token})
		}
	}
	if len(targets) == 0 {
		return nil
	}
	profile, profileErr := gm.GetSMTPSettingsWithDecryptedPasswords(ctx)
	if profileErr != nil {
		log.Printf("[guardium-snmp] could not read the shared SNMP profile: %v", profileErr)
	}
	var profileV3 *guardiumSNMPv3Config
	profileCommunity := ""
	if profileErr == nil {
		if strings.EqualFold(profile.SnmpVersion, "v3") && profile.SnmpV3User != "" && profile.SnmpV3AuthPass != "" && profile.SnmpV3PrivPass != "" {
			profileV3 = &guardiumSNMPv3Config{
				Username: profile.SnmpV3User, AuthProto: profile.SnmpV3AuthProto, AuthPass: profile.SnmpV3AuthPass,
				PrivProto: profile.SnmpV3PrivProto, PrivPass: profile.SnmpV3PrivPass, State: "active",
			}
		} else if strings.EqualFold(profile.SnmpVersion, "v2c") {
			profileCommunity = strings.TrimSpace(profile.SnmpCommunity)
		}
	}
	for i := range targets {
		targets[i].ProfileCommunity = profileCommunity
		targets[i].ProfileV3 = profileV3
		v3, loadErr := gm.getGuardiumSNMPv3Config(ctx, targets[i].CMIP, targets[i].IP)
		if loadErr != nil {
			targets[i].ConfigError = "SNMPv3 kimlik bilgileri okunamadı"
			log.Printf("[guardium-snmp] %s could not read the v3 credentials: %v", targets[i].IP, loadErr)
		} else if v3 != nil && v3.State == "active" {
			targets[i].V3 = v3
		} else if v3 != nil && v3.State == "pending" {
			targets[i].ConfigError = "Cihaza özel SNMPv3 GET ayarı tamamlanmadı"
		}
		community, loadErr := gm.getGuardiumSNMPCommunity(ctx, targets[i].CMIP, targets[i].IP)
		if loadErr != nil {
			log.Printf("[guardium-snmp] %s could not read the community override: %v", targets[i].IP, loadErr)
			if targets[i].ConfigError == "" {
				targets[i].ConfigError = "SNMP community okunamadı"
			}
		} else {
			targets[i].Community = community
		}
	}
	results := make([]GuardiumSNMPSample, len(targets))
	sem := make(chan struct{}, 24)
	var wg sync.WaitGroup
	for i, target := range targets {
		i, target := i, target
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[i] = GuardiumSNMPSample{CollectedAt: time.Now().UTC(), CMIP: target.CMIP, Host: target.Host, IP: target.IP, UnitType: target.UnitType, Status: "unknown", Error: healthError(ctx.Err())}
				return
			}
			defer func() { <-sem }()
			results[i] = gm.pollGuardiumSNMPWithFallback(ctx, target)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	patchSem := make(chan struct{}, 12)
	for i := range results {
		i := i
		credentials := cliByCM[results[i].CMIP]
		if results[i].Status == "up" || !strings.Contains(strings.ToLower(results[i].Error), "timeout") || credentials.password == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case patchSem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-patchSem }()
			gm.annotateSNMPP230Timeout(ctx, &results[i], credentials, false)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	return gm.persistGuardiumSNMPSamples(ctx, results)
}

// pollGuardiumSNMPWithFallback is used only by scheduled health collection.
// Explicit device setup calls pollGuardiumSNMPTarget directly so a v2c answer
// cannot accidentally validate incorrect SNMPv3 credentials.
func (gm *GuardiumManager) pollGuardiumSNMPWithFallback(ctx context.Context, target guardiumSNMPTarget) GuardiumSNMPSample {
	type attempt struct {
		label     string
		community string
		v3        *guardiumSNMPv3Config
	}
	attempts := []attempt{{label: "v2c varsayılan", community: guardiumSNMPCommunity}}
	addCommunity := func(label, community string) {
		community = strings.TrimSpace(community)
		if community == "" {
			return
		}
		for _, existing := range attempts {
			if existing.v3 == nil && existing.community == community {
				return
			}
		}
		attempts = append(attempts, attempt{label: label, community: community})
	}
	addV3 := func(label string, config *guardiumSNMPv3Config) {
		if config == nil {
			return
		}
		for _, existing := range attempts {
			if existing.v3 != nil && *existing.v3 == *config {
				return
			}
		}
		attempts = append(attempts, attempt{label: label, v3: config})
	}
	addCommunity("v2c cihaz", target.Community)
	addCommunity("v2c ortak profil", target.ProfileCommunity)
	addV3("v3 cihaz", target.V3)
	addV3("v3 ortak profil", target.ProfileV3)

	errors := make([]string, 0, len(attempts)+1)
	var last GuardiumSNMPSample
	for _, candidate := range attempts {
		if err := ctx.Err(); err != nil {
			break
		}
		current := target
		current.ConfigError = ""
		current.Community = candidate.community
		current.V3 = candidate.v3
		if gm.snmpTargetPoll != nil {
			last = gm.snmpTargetPoll(ctx, current)
		} else {
			last = gm.pollGuardiumSNMPTarget(ctx, current)
		}
		if last.Status == "up" {
			if last.Details == nil {
				last.Details = map[string]string{}
			}
			last.Details["snmp_source"] = candidate.label
			return last
		}
		if last.Error != "" {
			errors = append(errors, candidate.label+": "+last.Error)
		}
	}
	if target.ConfigError != "" {
		errors = append(errors, target.ConfigError)
	}
	if last.CollectedAt.IsZero() {
		last = GuardiumSNMPSample{CollectedAt: time.Now().UTC(), CMIP: target.CMIP, Host: target.Host, IP: target.IP, UnitType: target.UnitType, Metrics: map[string]float64{}}
	}
	last.Status = "down"
	if len(errors) > 0 {
		last.Error = strings.Join(errors, "; ")
	} else if ctx.Err() != nil {
		last.Error = healthError(ctx.Err())
	}
	return last
}

func (gm *GuardiumManager) ensureGuardiumSNMPHistoryTable(ctx context.Context) error {
	gm.snmpSchemaMu.Lock()
	defer gm.snmpSchemaMu.Unlock()
	if gm.snmpSchemaReady {
		return nil
	}
	if err := gm.Repo.Conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS guardium_snmp_health_history (
			collected_at DateTime64(3),
			cm_ip String,
			host String,
			ip String,
			unit_type LowCardinality(String) DEFAULT '',
			status LowCardinality(String) DEFAULT 'unknown',
			error String DEFAULT '',
			metrics_json String DEFAULT '{}',
			details_json String DEFAULT '{}',
			interfaces_json String DEFAULT '[]'
		) ENGINE = MergeTree()
		PARTITION BY toYYYYMM(collected_at)
		ORDER BY (cm_ip, ip, collected_at)`); err != nil {
		return fmt.Errorf("guardium_snmp_health_history tablosu oluşturulamadı: %w", err)
	}
	var createTableQuery string
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT create_table_query FROM system.tables WHERE database = currentDatabase() AND name = 'guardium_snmp_health_history'`).Scan(&createTableQuery); err != nil {
		return fmt.Errorf("Guardium SNMP geçmişinin saklama ayarı okunamadı: %w", err)
	}
	if strings.Contains(strings.ToUpper(createTableQuery), "TTL COLLECTED_AT") {
		if err := gm.Repo.Conn.Exec(ctx, `ALTER TABLE guardium_snmp_health_history REMOVE TTL`); err != nil {
			return fmt.Errorf("Guardium SNMP geçmişinin 90 günlük silme kuralı kaldırılamadı: %w", err)
		}
	}
	// The per-device SNMP community and v3 credentials are in PostgreSQL (034_guardium_restore_envs_snmp.sql).
	gm.snmpSchemaReady = true
	return nil
}

func (gm *GuardiumManager) pollGuardiumSNMPTarget(ctx context.Context, target guardiumSNMPTarget) GuardiumSNMPSample {
	now := time.Now().UTC()
	sample := GuardiumSNMPSample{CollectedAt: now, CMIP: target.CMIP, Host: target.Host, IP: target.IP, UnitType: target.UnitType, Status: "unknown", Metrics: map[string]float64{}, Details: map[string]string{}}
	if target.ConfigError != "" {
		sample.Status = "down"
		sample.Error = target.ConfigError
		return sample
	}
	address := strings.TrimSpace(target.IP)
	if net.ParseIP(address) == nil {
		resolved, err := net.DefaultResolver.LookupIPAddr(ctx, address)
		if err != nil || len(resolved) == 0 {
			sample.Status = "down"
			sample.Error = "SNMP hedefi IP adresine çözümlenemedi"
			return sample
		}
		address = resolved[0].IP.String()
		sample.IP = address
	}
	community := strings.TrimSpace(target.Community)
	if community == "" {
		community = guardiumSNMPCommunity
	}
	client := &gosnmp.GoSNMP{
		Target: address, Port: 161, Community: community,
		Version: gosnmp.Version2c, Timeout: 1500 * time.Millisecond, Retries: 0,
		Context: ctx, MaxOids: gosnmp.MaxOids,
	}
	if target.V3 != nil {
		authProto, privProto, err := guardiumSNMPv3Protocols(target.V3)
		if err != nil {
			sample.Status = "down"
			sample.Error = err.Error()
			return sample
		}
		client.Version = gosnmp.Version3
		client.Community = ""
		client.SecurityModel = gosnmp.UserSecurityModel
		client.MsgFlags = gosnmp.AuthPriv
		client.SecurityParameters = &gosnmp.UsmSecurityParameters{
			UserName:                 target.V3.Username,
			AuthenticationProtocol:   authProto,
			AuthenticationPassphrase: target.V3.AuthPass,
			PrivacyProtocol:          privProto,
			PrivacyPassphrase:        target.V3.PrivPass,
		}
	}
	if err := client.Connect(); err != nil {
		sample.Status = "down"
		sample.Error = "SNMP bağlantısı kurulamadı: " + err.Error()
		return sample
	}
	defer client.Conn.Close()

	oids := []string{
		"1.3.6.1.4.1.2021.9.1.7.1", "1.3.6.1.4.1.2021.9.1.7.2", "1.3.6.1.4.1.2021.9.1.8.1", "1.3.6.1.4.1.2021.9.1.8.2",
		"1.3.6.1.2.1.25.2.3.1.4.1", "1.3.6.1.2.1.25.2.3.1.5.1", "1.3.6.1.2.1.25.2.3.1.6.1",
		"1.3.6.1.4.1.2021.8.1.101.1", "1.3.6.1.4.1.2021.8.1.101.2", "1.3.6.1.4.1.2021.8.1.101.3", "1.3.6.1.4.1.2021.8.1.101.4", "1.3.6.1.4.1.2021.8.1.101.5",
		"1.3.6.1.4.1.2021.8.1.101.7", "1.3.6.1.4.1.2021.8.1.101.8", "1.3.6.1.4.1.2021.8.1.101.9",
		"1.3.6.1.4.1.2021.11.50.0", "1.3.6.1.4.1.2021.11.51.0", "1.3.6.1.4.1.2021.11.52.0", "1.3.6.1.4.1.2021.11.53.0",
		"1.3.6.1.2.1.1.3.0",
	}
	packet, err := client.Get(oids)
	if err != nil {
		sample.Status = "down"
		sample.Error = "SNMP GET başarısız: " + err.Error()
		return sample
	}
	values := make(map[string]string, len(packet.Variables))
	for _, variable := range packet.Variables {
		values[strings.TrimPrefix(variable.Name, ".")] = snmpValueString(variable.Value)
	}
	getNumber := func(oid string) (float64, bool) {
		raw, ok := values[oid]
		if !ok || strings.TrimSpace(raw) == "-1" {
			return 0, false
		}
		value, parseErr := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		return value, parseErr == nil && !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0
	}
	add := func(name, oid string) {
		if value, ok := getNumber(oid); ok {
			sample.Metrics[name] = value
		}
	}
	add("root_disk_free_kb", "1.3.6.1.4.1.2021.9.1.7.1")
	add("var_disk_free_kb", "1.3.6.1.4.1.2021.9.1.7.2")
	add("root_disk_used_kb", "1.3.6.1.4.1.2021.9.1.8.1")
	add("var_disk_used_kb", "1.3.6.1.4.1.2021.9.1.8.2")
	add("memory_allocation_unit_bytes", "1.3.6.1.2.1.25.2.3.1.4.1")
	add("memory_total_units", "1.3.6.1.2.1.25.2.3.1.5.1")
	add("memory_used_units", "1.3.6.1.2.1.25.2.3.1.6.1")
	add("open_sessions", "1.3.6.1.4.1.2021.8.1.101.1")
	add("sniffer_requests", "1.3.6.1.4.1.2021.8.1.101.2")
	add("sniffer_memory_kb", "1.3.6.1.4.1.2021.8.1.101.5")
	add("cpu_raw_user", "1.3.6.1.4.1.2021.11.50.0")
	add("cpu_raw_nice", "1.3.6.1.4.1.2021.11.51.0")
	add("cpu_raw_system", "1.3.6.1.4.1.2021.11.52.0")
	add("cpu_raw_idle", "1.3.6.1.4.1.2021.11.53.0")
	if uptime, ok := getNumber("1.3.6.1.2.1.1.3.0"); ok {
		sample.Metrics["uptime_seconds"] = uptime / 100
	}
	for _, item := range []struct{ name, oid string }{
		{"sniffer_last_session", "1.3.6.1.4.1.2021.8.1.101.3"},
		{"sniffer_last_construct", "1.3.6.1.4.1.2021.8.1.101.4"},
		{"sniffer_eth1_packets", "1.3.6.1.4.1.2021.8.1.101.7"},
		{"sniffer_eth3_packets", "1.3.6.1.4.1.2021.8.1.101.8"},
		{"sniffer_eth5_packets", "1.3.6.1.4.1.2021.8.1.101.9"},
	} {
		if raw, ok := values[item.oid]; ok && strings.TrimSpace(raw) != "-1" && raw != "" {
			sample.Details[item.name] = raw
		}
	}
	if allocation, ok := sample.Metrics["memory_allocation_unit_bytes"]; ok && allocation > 0 {
		total := sample.Metrics["memory_total_units"] * allocation
		used := sample.Metrics["memory_used_units"] * allocation
		sample.Metrics["memory_total_bytes"] = total
		sample.Metrics["memory_used_bytes"] = used
		if total > 0 {
			sample.Metrics["memory_used_percent"] = used / total * 100
		}
	}
	for _, pair := range [][3]string{{"root_disk_used_percent", "root_disk_used_kb", "root_disk_free_kb"}, {"var_disk_used_percent", "var_disk_used_kb", "var_disk_free_kb"}} {
		used, hasUsed := sample.Metrics[pair[1]]
		free, hasFree := sample.Metrics[pair[2]]
		if hasUsed && hasFree && used+free > 0 {
			sample.Metrics[pair[0]] = used / (used + free) * 100
		}
	}
	current := guardiumSNMPCounters{At: now, IfIn: map[string]uint64{}, IfOut: map[string]uint64{}}
	current.CPUUser, _ = uint64Metric(sample.Metrics, "cpu_raw_user")
	current.CPUNice, _ = uint64Metric(sample.Metrics, "cpu_raw_nice")
	current.CPUSystem, _ = uint64Metric(sample.Metrics, "cpu_raw_system")
	current.CPUIdle, _ = uint64Metric(sample.Metrics, "cpu_raw_idle")
	interfaces := map[string]*GuardiumSNMPInterface{}
	walkColumn := func(root string, consume func(index, value string)) error {
		return client.BulkWalk(root, func(pdu gosnmp.SnmpPDU) error {
			name := strings.TrimPrefix(strings.TrimPrefix(pdu.Name, "."), root+".")
			if name == pdu.Name || name == "" {
				return nil
			}
			consume(name, snmpValueString(pdu.Value))
			return nil
		})
	}
	if err := walkColumn("1.3.6.1.2.1.31.1.1.1.1", func(index, value string) {
		if index != "" && value != "lo" {
			if interfaces[index] == nil {
				interfaces[index] = &GuardiumSNMPInterface{Index: index}
			}
			interfaces[index].Name = value
		}
	}); err != nil {
		sample.Details["interface_walk_error"] = err.Error()
	}
	if err := walkColumn("1.3.6.1.2.1.31.1.1.1.6", func(index, value string) {
		if number, parseErr := strconv.ParseUint(value, 10, 64); parseErr == nil {
			if interfaces[index] == nil {
				interfaces[index] = &GuardiumSNMPInterface{Index: index}
			}
			interfaces[index].InOctets = float64(number)
			current.IfIn[index] = number
		}
	}); err != nil {
		sample.Details["interface_in_walk_error"] = err.Error()
	}
	if err := walkColumn("1.3.6.1.2.1.31.1.1.1.10", func(index, value string) {
		if number, parseErr := strconv.ParseUint(value, 10, 64); parseErr == nil {
			if interfaces[index] == nil {
				interfaces[index] = &GuardiumSNMPInterface{Index: index}
			}
			interfaces[index].OutOctets = float64(number)
			current.IfOut[index] = number
		}
	}); err != nil {
		sample.Details["interface_out_walk_error"] = err.Error()
	}
	previous, hasPrevious := gm.updateGuardiumSNMPCounters(target, current)
	if hasPrevious {
		seconds := now.Sub(previous.At).Seconds()
		if seconds > 0 {
			allCPU := deltaCounter(current.CPUUser, previous.CPUUser) + deltaCounter(current.CPUNice, previous.CPUNice) + deltaCounter(current.CPUSystem, previous.CPUSystem) + deltaCounter(current.CPUIdle, previous.CPUIdle)
			busyCPU := deltaCounter(current.CPUUser, previous.CPUUser) + deltaCounter(current.CPUNice, previous.CPUNice) + deltaCounter(current.CPUSystem, previous.CPUSystem)
			if allCPU > 0 {
				sample.Metrics["cpu_used_percent"] = float64(busyCPU) / float64(allCPU) * 100
			}
			var inRate, outRate float64
			for index, currentValue := range current.IfIn {
				if nic := interfaces[index]; nic != nil && nic.Name == "lo" {
					continue
				}
				inRate += float64(deltaCounter(currentValue, previous.IfIn[index])) / seconds
			}
			for index, currentValue := range current.IfOut {
				if nic := interfaces[index]; nic != nil && nic.Name == "lo" {
					continue
				}
				outRate += float64(deltaCounter(currentValue, previous.IfOut[index])) / seconds
			}
			sample.Metrics["network_rx_bytes_per_second"] = inRate
			sample.Metrics["network_tx_bytes_per_second"] = outRate
			for index, item := range interfaces {
				if currentValue, ok := current.IfIn[index]; ok {
					item.RxBytesSec = float64(deltaCounter(currentValue, previous.IfIn[index])) / seconds
				}
				if currentValue, ok := current.IfOut[index]; ok {
					item.TxBytesSec = float64(deltaCounter(currentValue, previous.IfOut[index])) / seconds
				}
			}
		}
	}
	for _, item := range interfaces {
		if item.Name != "" && item.Name != "lo" {
			sample.Interfaces = append(sample.Interfaces, *item)
		}
	}
	if target.V3 != nil {
		sample.Details["snmp_version"] = "v3"
	} else {
		sample.Details["snmp_version"] = "v2c"
	}
	sample.Status = "up"
	return sample
}

func guardiumSNMPv3Protocols(config *guardiumSNMPv3Config) (gosnmp.SnmpV3AuthProtocol, gosnmp.SnmpV3PrivProtocol, error) {
	auth := strings.ToUpper(strings.TrimSpace(config.AuthProto))
	priv := strings.ToUpper(strings.TrimSpace(config.PrivProto))
	if auth == "" {
		auth = "SHA"
	}
	if priv == "" {
		priv = "AES"
	}
	var authProtocol gosnmp.SnmpV3AuthProtocol
	var privProtocol gosnmp.SnmpV3PrivProtocol
	switch auth {
	case "SHA":
		authProtocol = gosnmp.SHA
	case "MD5":
		authProtocol = gosnmp.MD5
	default:
		return 0, 0, fmt.Errorf("desteklenmeyen SNMPv3 GET Auth protokolü: %s", auth)
	}
	switch priv {
	case "AES":
		privProtocol = gosnmp.AES
	case "DES":
		privProtocol = gosnmp.DES
	default:
		return 0, 0, fmt.Errorf("desteklenmeyen SNMPv3 GET Priv protokolü: %s", priv)
	}
	return authProtocol, privProtocol, nil
}

func (gm *GuardiumManager) updateGuardiumSNMPCounters(target guardiumSNMPTarget, counters guardiumSNMPCounters) (guardiumSNMPCounters, bool) {
	key := strings.ToLower(target.CMIP + ":" + target.IP)
	gm.snmpPreviousMu.Lock()
	defer gm.snmpPreviousMu.Unlock()
	if gm.snmpPrevious == nil {
		gm.snmpPrevious = map[string]guardiumSNMPCounters{}
	}
	previous, ok := gm.snmpPrevious[key]
	gm.snmpPrevious[key] = counters
	return previous, ok
}

func uint64Metric(metrics map[string]float64, key string) (uint64, bool) {
	value, ok := metrics[key]
	if !ok || value < 0 {
		return 0, false
	}
	return uint64(value), true
}

func deltaCounter(current, previous uint64) uint64 {
	if current >= previous {
		return current - previous
	}
	if previous > math.MaxUint32 || previous < math.MaxUint32-math.MaxUint32/16 || current > math.MaxUint32/16 {
		return current
	}
	return (math.MaxUint32 - previous) + current + 1
}

func snmpValueString(value any) string {
	switch typed := value.(type) {
	case []byte:
		return strings.TrimSpace(string(typed))
	case string:
		return strings.TrimSpace(typed)
	case uint64:
		return strconv.FormatUint(typed, 10)
	case uint32:
		return strconv.FormatUint(uint64(typed), 10)
	case uint:
		return strconv.FormatUint(uint64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int:
		return strconv.Itoa(typed)
	default:
		return strings.TrimSpace(fmt.Sprint(value))
	}
}

func (gm *GuardiumManager) persistGuardiumSNMPSamples(ctx context.Context, samples []GuardiumSNMPSample) error {
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_snmp_health_history (collected_at, cm_ip, host, ip, unit_type, status, error, metrics_json, details_json, interfaces_json)`)
	if err != nil {
		return err
	}
	for _, sample := range samples {
		metrics, _ := json.Marshal(sample.Metrics)
		details, _ := json.Marshal(sample.Details)
		interfaces, _ := json.Marshal(sample.Interfaces)
		if err := batch.Append(sample.CollectedAt, sample.CMIP, sample.Host, sample.IP, sample.UnitType, sample.Status, sample.Error, string(metrics), string(details), string(interfaces)); err != nil {
			_ = batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// GuardiumSNMPHistoryHandler serves the sampled history from ClickHouse only;
// changing the selected appliance never triggers an SNMP request.
func (gm *GuardiumManager) GuardiumSNMPHistoryHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		writeJSONErrorLoc(w, 405, L("GET gerekli", "GET required"))
		return
	}
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		writeJSONErrorLoc(w, 503, L("ClickHouse bağlantısı yok", "No ClickHouse connection"))
		return
	}
	readTimeout := 10 * time.Second
	if r.URL.Query().Get("view") == "series" {
		readTimeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), readTimeout)
	defer cancel()
	if err := gm.ensureGuardiumSNMPHistoryTable(ctx); err != nil {
		writeJSONErrorFrom(w, 503, err)
		return
	}
	settings, settingsErr := gm.getAllSettingsRows(ctx)
	if settingsErr != nil {
		writeJSONErrorLoc(w, 503, locPrefix("Guardium entegrasyon listesi okunamadı: ", "Guardium integration list could not be read: ", settingsErr))
		return
	}
	connectedCMs := map[string]bool{}
	for _, setting := range settings {
		if setting.Status == GuardiumStatusConnected {
			connectedCMs[strings.TrimSpace(setting.CmIP)] = true
		}
	}
	response := map[string]any{"devices": []GuardiumSNMPSample{}, "history": []GuardiumSNMPSample{}, "sample_interval_minutes": int(guardiumSNMPSampleInterval / time.Minute)}
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT cm_ip, host, argMax(ip, collected_at), argMax(unit_type, collected_at), argMax(status, collected_at), argMax(error, collected_at),
			argMax(metrics_json, collected_at), argMax(details_json, collected_at), argMax(interfaces_json, collected_at), max(collected_at)
		FROM guardium_snmp_health_history
		GROUP BY cm_ip, host ORDER BY cm_ip, host`)
	if err != nil {
		writeJSONErrorLoc(w, 500, locPrefix("SNMP cihaz özeti okunamadı: ", "SNMP device summary could not be read: ", err))
		return
	}
	devices := []GuardiumSNMPSample{}
	for rows.Next() {
		var item GuardiumSNMPSample
		var metricsJSON, detailsJSON, interfacesJSON string
		if rows.Scan(&item.CMIP, &item.Host, &item.IP, &item.UnitType, &item.Status, &item.Error, &metricsJSON, &detailsJSON, &interfacesJSON, &item.CollectedAt) != nil {
			continue
		}
		if !connectedCMs[item.CMIP] {
			continue
		}
		item.Metrics, item.Details, item.Interfaces = decodeSNMPSampleData(metricsJSON, detailsJSON, interfacesJSON)
		devices = append(devices, item)
	}
	rows.Close()
	response["devices"] = devices
	if r.URL.Query().Get("view") == "series" {
		gm.guardiumSNMPSeries(w, r, ctx, connectedCMs, devices)
		return
	}
	cmIP, host := strings.TrimSpace(r.URL.Query().Get("cm_ip")), strings.TrimSpace(r.URL.Query().Get("host"))
	if cmIP != "" && host != "" && connectedCMs[cmIP] {
		limit := 144
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if parsed, parseErr := strconv.Atoi(raw); parseErr == nil && parsed > 0 && parsed <= 1000 {
				limit = parsed
			}
		}
		historyRows, queryErr := gm.Repo.Conn.Query(ctx, `
			SELECT collected_at, cm_ip, host, ip, unit_type, status, error, metrics_json, details_json, interfaces_json
			FROM guardium_snmp_health_history WHERE cm_ip = ? AND host = ?
			ORDER BY collected_at DESC LIMIT ?`, cmIP, host, limit)
		if queryErr != nil {
			writeJSONErrorLoc(w, 500, locPrefix("SNMP zaman serisi okunamadı: ", "SNMP time series could not be read: ", queryErr))
			return
		}
		history := []GuardiumSNMPSample{}
		for historyRows.Next() {
			var item GuardiumSNMPSample
			var metricsJSON, detailsJSON, interfacesJSON string
			if historyRows.Scan(&item.CollectedAt, &item.CMIP, &item.Host, &item.IP, &item.UnitType, &item.Status, &item.Error, &metricsJSON, &detailsJSON, &interfacesJSON) != nil {
				continue
			}
			item.Metrics, item.Details, item.Interfaces = decodeSNMPSampleData(metricsJSON, detailsJSON, interfacesJSON)
			history = append(history, item)
		}
		historyRows.Close()
		for left, right := 0, len(history)-1; left < right; left, right = left+1, right-1 {
			history[left], history[right] = history[right], history[left]
		}
		response["history"] = history
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func decodeSNMPSampleData(metricsJSON, detailsJSON, interfacesJSON string) (map[string]float64, map[string]string, []GuardiumSNMPInterface) {
	metrics := map[string]float64{}
	details := map[string]string{}
	interfaces := []GuardiumSNMPInterface{}
	_ = json.Unmarshal([]byte(metricsJSON), &metrics)
	_ = json.Unmarshal([]byte(detailsJSON), &details)
	_ = json.Unmarshal([]byte(interfacesJSON), &interfaces)
	return metrics, details, interfaces
}
