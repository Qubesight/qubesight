// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// The report-based Guardium health collector: the database schema, the report call, the round layout and the scheduler.
// The logic (parsing, state rules, transitions) is in guardium_health_reports.go.

var healthReportDDL = []string{
	`CREATE TABLE IF NOT EXISTS guardium_health_state (
		ts DateTime64(3, 'UTC'), cm_ip String, kind LowCardinality(String), entity_key String, name String, role LowCardinality(String),
		parent_key String, state LowCardinality(String), reason String, detail String, version String,
		last_seen DateTime64(3, 'UTC'), since DateTime64(3, 'UTC'), first_seen DateTime64(3, 'UTC'),
		last_up DateTime64(3, 'UTC'), last_down DateTime64(3, 'UTC'), attrs String
	) ENGINE = MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (cm_ip, kind, entity_key, ts)
	TTL toDateTime(ts) + INTERVAL 120 DAY`,
	`CREATE TABLE IF NOT EXISTS guardium_health_events (
		ts DateTime64(3, 'UTC'), cm_ip String, kind LowCardinality(String), entity_key String, name String, source LowCardinality(String),
		severity LowCardinality(String), from_state LowCardinality(String), to_state LowCardinality(String), message String, event_id String
	) ENGINE = MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (cm_ip, ts, event_id)
	TTL toDateTime(ts) + INTERVAL 365 DAY`,
	`CREATE TABLE IF NOT EXISTS guardium_health_runs (
		ts DateTime64(3, 'UTC'), cm_ip String, ok UInt8, duration_ms UInt32, units UInt16, agents UInt16, gim UInt16, events UInt16, error String
	) ENGINE = MergeTree PARTITION BY toYYYYMM(ts) ORDER BY (cm_ip, ts)
	TTL toDateTime(ts) + INTERVAL 60 DAY`,
	`CREATE TABLE IF NOT EXISTS guardium_health_refresh (
		requested_at DateTime64(3, 'UTC'), requested_by String
	) ENGINE = MergeTree ORDER BY requested_at
	TTL toDateTime(requested_at) + INTERVAL 7 DAY`,
}

func (gm *GuardiumManager) ensureHealthReportTables(ctx context.Context) error {
	gm.healthReportsSchemaMu.Lock()
	defer gm.healthReportsSchemaMu.Unlock()
	if gm.healthReportsSchemaReady {
		return nil
	}
	for _, ddl := range healthReportDDL {
		if err := gm.Repo.Conn.Exec(ctx, ddl); err != nil {
			return fmt.Errorf("Guardium sağlık tabloları oluşturulamadı: %w", err)
		}
	}
	gm.healthReportsSchemaReady = true
	return nil
}

func (gm *GuardiumManager) beginHealthReportsRun() bool {
	gm.healthReportsRunMu.Lock()
	defer gm.healthReportsRunMu.Unlock()
	if gm.healthReportsRunning {
		return false
	}
	gm.healthReportsRunning = true
	return true
}

func (gm *GuardiumManager) endHealthReportsRun() {
	gm.healthReportsRunMu.Lock()
	gm.healthReportsRunning = false
	gm.healthReportsRunMu.Unlock()
}

// ---- report call ----

var (
	healthReportLearnedMu sync.Mutex
	healthReportLearned   = map[string]map[string]string{}
)

func rememberHealthReportParam(report, key, value string) {
	healthReportLearnedMu.Lock()
	defer healthReportLearnedMu.Unlock()
	if healthReportLearned[report] == nil {
		healthReportLearned[report] = map[string]string{}
	}
	healthReportLearned[report][key] = value
}

func likeParams(names ...string) map[string]string {
	out := make(map[string]string, len(names))
	for _, name := range names {
		out[name] = "%"
	}
	return out
}

// healthReportParams gives the report's known mandatory filter parameters; those still missing are completed from the appliance's error message
// (and remembered for the lifetime of the process).
func healthReportParams(report string) map[string]string {
	var params map[string]string
	switch report {
	case "Managed Units":
		params = likeParams("hostLike")
	case "S-TAP Events":
		params = likeParams("hostLike", "eventTypeLike", "tapMessageLike")
	case "GIM Events List":
		params = likeParams("EVENT_DESCRIPTION_LIKE", "EVENT_GENERATOR_LIKE")
	case "GIM Installed Modules":
		params = likeParams("CLIENT_NAME_LIKE", "CLIENT_OS_LIKE", "CLIENT_OS_VENDOR_LIKE", "GIM_MODULE_VERSION_LIKE", "GIM_MODULE_NAME_LIKE",
			"IS_TRANSITIONAL_LIKE", "CLIENT_OS_VENDOR_VERSION_LIKE", "LATEST_VERSION_AVAILABLE_LIKE", "IS_LATEST_VERSION_INSTALLED_LIKE")
	case "GIM Clients Status":
		params = likeParams("CLIENT_NAME_LIKE", "MODULE_NAME_LIKE", "CLIENT_OS_LIKE", "TO_VERSION_LIKE", "STATE_LIKE", "REPORTS_TO_LIKE",
			"CLIENT_OS_VENDOR_LIKE", "IS_SCHEDULED_LIKE", "ACTIVE_CERTIFICATE_LIKE", "MAX_FIPS_VERSION_SUPPORTED_LIKE",
			"IS_USING_CONFIGURED_CERTIFICATE_LIKE", "MAX_COMM_PROTOCOL_VERSION_LIKE", "ACTIVE_CERTIFICATE_EXPIRATION_LIKE", "ACTIVE_CERTIFICATE_ALGORITHM_LIKE")
	default:
		params = map[string]string{}
	}
	healthReportLearnedMu.Lock()
	for key, value := range healthReportLearned[report] {
		if _, ok := params[key]; !ok {
			params[key] = value
		}
	}
	healthReportLearnedMu.Unlock()
	return params
}

func healthBodyMessage(data []byte) string {
	var object map[string]interface{}
	if json.Unmarshal(data, &object) == nil {
		if value := firstString(object, "ErrorMessage", "error", "message", "Message"); value != "" {
			return trimText(value, 300)
		}
	}
	return trimText(string(data), 300)
}

// runHealthReport runs an online report on an appliance. "No record" is an empty result. On a missing mandatory parameter error the
// parameter is completed with defaults and retried.
func (gm *GuardiumManager) runHealthReport(ctx context.Context, address, token, report string, from, to time.Time, loc *time.Location) ([]guardiumReportRow, error) {
	params := map[string]string{}
	for key, value := range bufferReportParameters(from, to, loc) {
		params[key] = value
	}
	for key, value := range healthReportParams(report) {
		params[key] = value
	}
	for attempt := 0; attempt < 4; attempt++ {
		body, _ := json.Marshal(map[string]interface{}{
			"reportName": report, "indexFrom": 1, "fetchSize": guardiumHealthReportFetchSize, "reportParameter": params,
		})
		callCtx, cancel := context.WithTimeout(ctx, guardiumHealthReportCallTimeout)
		data, status, err := gm.callHealthREST(callCtx, address, token, "/restAPI/online_report", http.MethodPost, body)
		cancel()
		if err != nil {
			return nil, &healthReportError{Message: trimText(err.Error(), 300), Network: true}
		}
		if status >= http.StatusBadRequest {
			return nil, &healthReportError{Status: status, Message: healthBodyMessage(data)}
		}
		rows, rerr := parseHealthReportRows(data)
		if rerr == nil {
			return rows, nil
		}
		if len(rerr.Missing) == 0 {
			return nil, rerr
		}
		for _, key := range rerr.Missing {
			if _, ok := params[key]; !ok {
				params[key] = defaultParamValue(key)
				rememberHealthReportParam(report, key, params[key])
			}
		}
	}
	return nil, &healthReportError{Message: "rapor parametreleri tamamlanamadı"}
}

func asReportError(err error) *healthReportError {
	if err == nil {
		return nil
	}
	if rerr, ok := err.(*healthReportError); ok {
		return rerr
	}
	return &healthReportError{Message: trimText(err.Error(), 300), Network: true}
}

// ---- tur ----

type healthReportTarget struct {
	Key, Name, Address string
}

type healthReadResult struct {
	Entities []healthEntity
	Events   []healthEvent
	OKScopes map[string]bool
	// ScopeReasons: the known reason a scope could not be read (e.g. the collector's certificate is not trusted); written to the carried agents.
	ScopeReasons map[string]string
	Warnings     []string
	CMError      error
}

var healthCMNameCache sync.Map // CM IP -> healthCMName

type healthCMName struct {
	name string
	at   time.Time
}

// healthCMHostName reads the CM's real host name: the Host Name column of the "Unit Utilization Distribution" report gives the row specific to this CM.
// The name in the settings is used only if it is the automatic "CM-<ip>"; the result is kept for an hour (it returns empty if there is no report/it cannot be read).
func (gm *GuardiumManager) healthCMHostName(ctx context.Context, cmIP, token string, from, to time.Time, loc *time.Location, units []healthEntity) string {
	if cached, ok := healthCMNameCache.Load(cmIP); ok {
		if entry := cached.(healthCMName); time.Since(entry.at) < time.Hour {
			return entry.name
		}
	}
	known := map[string]bool{}
	for _, unit := range units {
		known[strings.ToLower(unit.Name)] = true
		known[strings.ToLower(unit.Key)] = true
	}
	name := ""
	if rows, err := gm.runHealthReport(ctx, cmIP, token, "Unit Utilization Distribution", from, to, loc); err == nil {
		for _, row := range rows {
			if host := row.get("Host Name"); host != "" && !known[strings.ToLower(host)] {
				name = host
				break
			}
		}
	}
	healthCMNameCache.Store(cmIP, healthCMName{name: name, at: time.Now()})
	return name
}

// readHealthEntities reads the reports of a CM and the units it manages.
func (gm *GuardiumManager) readHealthEntities(ctx context.Context, s GuardiumFullSettings, token string, loc *time.Location, now time.Time) healthReadResult {
	result := healthReadResult{OKScopes: map[string]bool{}, ScopeReasons: map[string]string{}}
	cmName := strings.TrimSpace(s.Name)
	if cmName == "" {
		cmName = s.CmIP
	}
	cm := healthEntity{
		CMIP: s.CmIP, Kind: healthKindUnit, Key: s.CmIP, Name: cmName, Role: healthRoleCM,
		Attrs: map[string]any{"ip": s.CmIP, "host": cmName, "unit_type": "Central Manager"},
	}
	from := now.Add(-24 * time.Hour)
	unitRows, err := gm.runHealthReport(ctx, s.CmIP, token, "Managed Units", from, now, loc)
	if err != nil {
		rerr := asReportError(err)
		switch {
		case rerr.authFailure():
			cm.State, cm.Reason = healthStateDegraded, reasonAuthFailed
		case rerr.Network || rerr.Status >= http.StatusInternalServerError:
			cm.State, cm.Reason = healthStateDown, reasonUnreachable
		default:
			cm.State, cm.Reason = healthStateDegraded, reasonReportFailed
		}
		cm.Detail = trimText(rerr.Error(), 200)
		result.Entities = []healthEntity{cm}
		result.CMError = err
		return result
	}
	cm.State, cm.Reason = healthStateUp, reasonOK
	cm.LastSeen = now
	units := unitEntitiesFromManagedUnits(s.CmIP, unitRows, loc, now)
	if generic := strings.TrimSpace(s.Name); generic == "" || generic == "CM-"+s.CmIP {
		if host := gm.healthCMHostName(ctx, s.CmIP, token, from, now, loc, units); host != "" {
			cmName = host
			cm.Name = host
			cm.Attrs["host"] = host
		}
	}
	result.Entities = append(result.Entities, cm)
	result.Entities = append(result.Entities, units...)
	result.OKScopes[healthScope(healthKindUnit, s.CmIP, "")] = true

	collectors := map[string]string{strings.ToLower(s.CmIP): s.CmIP, strings.ToLower(cmName): s.CmIP}
	targets := []healthReportTarget{{Key: s.CmIP, Name: cmName, Address: s.CmIP}}
	for _, unit := range units {
		collectors[strings.ToLower(unit.Key)] = unit.Key
		collectors[strings.ToLower(unit.Name)] = unit.Key
		if host, _ := unit.Attrs["host"].(string); host != "" {
			collectors[strings.ToLower(host)] = unit.Key
		}
		if unit.State == healthStateDown {
			continue // the REST call to an offline unit times out: its agents stay "unknown"
		}
		targets = append(targets, healthReportTarget{Key: unit.Key, Name: unit.Name, Address: unit.Key})
	}

	// S-TAP state and events for each target; several targets are read at the same time.
	type targetOutput struct {
		agents   []healthEntity
		events   []healthEvent
		statusOK bool
		warnings []string
		tlsErr   string // the REST call failed because it does not trust the unit's certificate (x509)
	}
	outputs := make([]targetOutput, len(targets))
	sem := make(chan struct{}, guardiumHealthCMConcurrency)
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Add(1)
		go func(i int, target healthReportTarget) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out := &outputs[i]
			rows, err := gm.runHealthReport(ctx, target.Address, token, "S-TAP Status Monitor", from, now, loc)
			if err != nil {
				out.warnings = append(out.warnings, fmt.Sprintf("%s S-TAP durumu: %s", target.Name, healthError(err)))
				if isGuardiumTLSTrustError(err) {
					out.tlsErr = healthError(err)
				}
			} else {
				out.statusOK = true
				out.agents = stapEntitiesFromStatus(s.CmIP, target.Key, target.Name, rows, loc, now)
			}
			evRows, err := gm.runHealthReport(ctx, target.Address, token, "S-TAP Events", now.Add(-guardiumHealthEventLookback), now, loc)
			if err != nil {
				out.warnings = append(out.warnings, fmt.Sprintf("%s S-TAP olayları: %s", target.Name, healthError(err)))
			} else {
				out.events = stapEventsFromReport(s.CmIP, target.Key, evRows, loc, now)
			}
		}(i, target)
	}
	wg.Wait()
	for i, target := range targets {
		if outputs[i].statusOK {
			result.OKScopes[healthScope(healthKindStap, s.CmIP, target.Key)] = true
		}
		if outputs[i].tlsErr != "" {
			// The unit is online but its certificate is not trusted: the unit becomes "degraded / tls_untrusted" (with the fingerprint), the agents under it are carried
			// as "state could not be read: certificate not trusted", not as "cannot reach the collector".
			result.ScopeReasons[healthScope(healthKindStap, s.CmIP, target.Key)] = reasonParentTLSUntrusted
			fp := guardiumPeerFingerprint(ctx, target.Address)
			for j := range result.Entities {
				u := &result.Entities[j]
				if u.Kind != healthKindUnit || u.Key != target.Key || u.State == healthStateDown {
					continue
				}
				u.State, u.Reason = healthStateDegraded, reasonTLSUntrusted
				u.Detail = trimText("SHA-256 "+fp, 200)
				if fp == "" {
					u.Detail = trimText(outputs[i].tlsErr, 200)
				}
				if u.Attrs == nil {
					u.Attrs = map[string]any{}
				}
				u.Attrs["tls_sha256"] = fp
			}
		}
		result.Entities = append(result.Entities, outputs[i].agents...)
		result.Events = append(result.Events, outputs[i].events...)
		result.Warnings = append(result.Warnings, outputs[i].warnings...)
	}

	// GIM is kept only on the CM.
	gimStatus, statusErr := gm.runHealthReport(ctx, s.CmIP, token, "GIM Clients Status", from, now, loc)
	if statusErr != nil {
		result.Warnings = append(result.Warnings, "GIM istemci durumu: "+healthError(statusErr))
		return result
	}
	gimModules, modulesErr := gm.runHealthReport(ctx, s.CmIP, token, "GIM Installed Modules", from, now, loc)
	if modulesErr != nil {
		result.Warnings = append(result.Warnings, "GIM modül sürümleri: "+healthError(modulesErr))
	}
	result.OKScopes[healthScope(healthKindGIM, s.CmIP, "")] = true
	result.Entities = append(result.Entities, gimEntities(s.CmIP, gimStatus, gimModules, collectors, loc)...)
	if gimEvents, err := gm.runHealthReport(ctx, s.CmIP, token, "GIM Events List", now.Add(-guardiumHealthEventLookback), now, loc); err != nil {
		result.Warnings = append(result.Warnings, "GIM olayları: "+healthError(err))
	} else {
		result.Events = append(result.Events, gimEventsFromReport(s.CmIP, gimEvents, loc, now)...)
	}
	return result
}

// loadHealthPrev reads the last state row of every entity that belongs to the CM.
func (gm *GuardiumManager) loadHealthPrev(ctx context.Context, cmIP string) (map[string]healthPrev, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `
		SELECT kind, entity_key, argMax(name, ts), argMax(role, ts), argMax(parent_key, ts), argMax(state, ts), argMax(reason, ts), argMax(detail, ts),
			argMax(version, ts), argMax(last_seen, ts), argMax(since, ts), argMax(first_seen, ts), argMax(last_up, ts), argMax(last_down, ts), argMax(attrs, ts)
		FROM guardium_health_state WHERE cm_ip = ? AND ts > now() - INTERVAL 14 DAY GROUP BY kind, entity_key`, cmIP)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	prev := map[string]healthPrev{}
	for rows.Next() {
		var p healthPrev
		var attrs string
		e := &p.Entity
		e.CMIP = cmIP
		if err := rows.Scan(&e.Kind, &e.Key, &e.Name, &e.Role, &e.ParentKey, &e.State, &e.Reason, &e.Detail, &e.Version, &e.LastSeen,
			&p.Since, &p.FirstSeen, &p.LastUp, &p.LastDown, &attrs); err != nil {
			return nil, err
		}
		if !knownTime(e.LastSeen) {
			e.LastSeen = time.Time{}
		}
		if attrs != "" {
			_ = json.Unmarshal([]byte(attrs), &e.Attrs)
		}
		prev[e.mapKey()] = p
	}
	return prev, rows.Err()
}

func (gm *GuardiumManager) storeHealthState(ctx context.Context, rows []healthStateRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_health_state
		(ts, cm_ip, kind, entity_key, name, role, parent_key, state, reason, detail, version, last_seen, since, first_seen, last_up, last_down, attrs)`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := batch.Append(r.TS, r.CMIP, r.Kind, r.Key, r.Name, r.Role, r.ParentKey, r.State, r.Reason, r.Detail, r.Version,
			chTime(r.LastSeen), chTime(r.Since), chTime(r.FirstSeen), chTime(r.LastUp), chTime(r.LastDown), healthEntityJSON(r.Attrs)); err != nil {
			_ = batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// storeHealthEvents writes the events. The events read from the appliance come again every round for the last 6 hours: those already written are skipped.
func (gm *GuardiumManager) storeHealthEvents(ctx context.Context, cmIP string, events []healthEvent, now time.Time) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	existing := map[string]bool{}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT event_id FROM guardium_health_events WHERE cm_ip = ? AND source != ? AND ts >= ?`,
		cmIP, healthEventTransition, now.Add(-guardiumHealthEventLookback-2*time.Hour))
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			existing[id] = true
		}
	}
	rows.Close()
	fresh := make([]healthEvent, 0, len(events))
	for _, ev := range events {
		if ev.Source != healthEventTransition {
			if existing[ev.EventID] {
				continue
			}
			existing[ev.EventID] = true
		}
		fresh = append(fresh, ev)
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_health_events
		(ts, cm_ip, kind, entity_key, name, source, severity, from_state, to_state, message, event_id)`)
	if err != nil {
		return 0, err
	}
	for _, ev := range fresh {
		if err := batch.Append(ev.TS.UTC(), ev.CMIP, ev.Kind, ev.Key, ev.Name, ev.Source, ev.Severity, ev.FromState, ev.ToState, ev.Message, ev.EventID); err != nil {
			_ = batch.Abort()
			return 0, err
		}
	}
	if err := batch.Send(); err != nil {
		return 0, err
	}
	return len(fresh), nil
}

func (gm *GuardiumManager) recordHealthRun(ctx context.Context, cmIP string, ok bool, took time.Duration, units, agents, gim, events int, errText string) {
	flag := uint8(0)
	if ok {
		flag = 1
	}
	// The time is written in milliseconds: a time.Time parameter is rounded to the second and two rounds in the same second could not be told apart.
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_health_runs (ts, cm_ip, ok, duration_ms, units, agents, gim, events, error) VALUES (fromUnixTimestamp64Milli(?, 'UTC'), ?, ?, ?, ?, ?, ?, ?, ?)`,
		time.Now().UTC().UnixMilli(), cmIP, flag, uint32(took.Milliseconds()), uint16(units), uint16(agents), uint16(gim), uint16(events), trimText(errText, 500)); err != nil {
		log.Printf("[guardium-health] could not write the round record (%s): %v", cmIP, err)
	}
}

// collectHealthReportsForCM is one full round for a single CM: read, compute the transitions, write.
func (gm *GuardiumManager) collectHealthReportsForCM(ctx context.Context, s GuardiumFullSettings, loc *time.Location) {
	started := time.Now().UTC()
	token, err := decryptPassword(s.APITokenEnc)
	if err != nil || token == "" {
		gm.recordHealthRun(ctx, s.CmIP, false, time.Since(started), 0, 0, 0, 0, "Guardium API token çözülemedi")
		return
	}
	prev, err := gm.loadHealthPrev(ctx, s.CmIP)
	if err != nil {
		gm.recordHealthRun(ctx, s.CmIP, false, time.Since(started), 0, 0, 0, 0, "önceki durum okunamadı: "+healthError(err))
		log.Printf("[guardium-health] %s could not read the previous state: %v", s.CmIP, err)
		return
	}
	read := gm.readHealthEntities(ctx, s, token, loc, started)
	rows, transitions := applyHealthTransitionsWith(started, prev, read.Entities, read.OKScopes, read.ScopeReasons)
	if err := gm.storeHealthState(ctx, rows); err != nil {
		gm.recordHealthRun(ctx, s.CmIP, false, time.Since(started), 0, 0, 0, 0, "durum yazılamadı: "+healthError(err))
		log.Printf("[guardium-health] %s could not write the state: %v", s.CmIP, err)
		return
	}
	stored, err := gm.storeHealthEvents(ctx, s.CmIP, append(transitions, read.Events...), started)
	if err != nil {
		log.Printf("[guardium-health] %s could not write the events: %v", s.CmIP, err)
	}
	units, agents, gim := 0, 0, 0
	for _, e := range read.Entities {
		switch e.Kind {
		case healthKindUnit:
			units++
		case healthKindStap:
			agents++
		case healthKindGIM:
			gim++
		}
	}
	detail := strings.Join(read.Warnings, " | ")
	if read.CMError != nil {
		detail = healthError(read.CMError)
		log.Printf("[guardium-health] %s could not read the CM report: %v", s.CmIP, read.CMError)
	}
	gm.recordHealthRun(ctx, s.CmIP, read.CMError == nil, time.Since(started), units, agents, gim, stored, detail)
}

// healthReportsRecentlyRan returns true if another process recently made a successful round for the same CM (prevents repeating the same round
// when several workers run).
func (gm *GuardiumManager) healthReportsRecentlyRan(ctx context.Context, cmIP string) bool {
	var last time.Time
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT max(ts) FROM guardium_health_runs WHERE cm_ip = ? AND ok = 1`, cmIP).Scan(&last); err != nil {
		return false
	}
	return knownTime(last) && time.Since(last) < guardiumHealthMinSpacing
}

// collectGuardiumHealthReports runs a round for all connected CMs. force: if the user said "check now" it runs however recent the last round was.
func (gm *GuardiumManager) collectGuardiumHealthReports(parent context.Context, force bool) {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil || !gm.beginHealthReportsRun() {
		return
	}
	defer gm.endHealthReportsRun()
	ctx, cancel := context.WithTimeout(parent, guardiumHealthReportRunTimeout)
	defer cancel()
	// Several workers/replicas: the round runs on a single replica (the last-round-time check is meaningful under the lock).
	release, ok, lockErr := clusterTryLock(ctx, gm.getDB(), lockGuardiumReports)
	if lockErr != nil || !ok {
		return
	}
	defer release()
	if err := gm.ensureHealthReportTables(ctx); err != nil {
		log.Printf("[guardium-health] %v", err)
		return
	}
	settings, err := gm.getAllSettingsRows(ctx)
	if err != nil || len(settings) == 0 {
		return
	}
	loc, err := gm.bufferUsageLocation(ctx)
	if err != nil {
		loc = time.UTC
	}
	sort.SliceStable(settings, func(i, j int) bool { return settings[i].CmIP < settings[j].CmIP })
	for _, s := range settings {
		if s.CmIP == "" || s.APITokenEnc == "" || s.Status != GuardiumStatusConnected || ctx.Err() != nil {
			continue
		}
		if !force && gm.healthReportsRecentlyRan(ctx, s.CmIP) {
			continue
		}
		gm.collectHealthReportsForCM(ctx, s, loc)
	}
}

// ---- "check now" request ----

// requestGuardiumHealthRefresh asks the worker to run a round immediately at its next poll. Collection stays in a single process (the worker); the control-plane only
// writes the request.
func (gm *GuardiumManager) requestGuardiumHealthRefresh(ctx context.Context, actor string) (time.Time, error) {
	if err := gm.ensureHealthReportTables(ctx); err != nil {
		return time.Time{}, err
	}
	at := time.Now().UTC()
	if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO guardium_health_refresh (requested_at, requested_by) VALUES (?, ?)`, at, trimText(actor, 120)); err != nil {
		return time.Time{}, err
	}
	return at, nil
}

func (gm *GuardiumManager) latestGuardiumHealthRefresh(ctx context.Context) time.Time {
	var at time.Time
	if err := gm.Repo.Conn.QueryRow(ctx, `SELECT max(requested_at) FROM guardium_health_refresh`).Scan(&at); err != nil || !knownTime(at) {
		return time.Time{}
	}
	return at
}

// withHealthTimeout runs fn in a context bounded by the given duration.
func withHealthTimeout(parent context.Context, d time.Duration, fn func(context.Context)) {
	ctx, cancel := context.WithTimeout(parent, d)
	defer cancel()
	fn(ctx)
}

// startGuardiumHealthReportsLoop starts the loop that polls the 5-minute report round and the "check now" requests.
func (gm *GuardiumManager) startGuardiumHealthReportsLoop() {
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return
	}
	ctx := gm.BaseContext()
	go func() {
		var served time.Time
		withHealthTimeout(ctx, 15*time.Second, func(c context.Context) {
			if gm.ensureHealthReportTables(c) == nil {
				served = gm.latestGuardiumHealthRefresh(c)
			}
		})
		ticker := time.NewTicker(guardiumHealthPollInterval)
		defer ticker.Stop()
		var lastRun time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			var requested time.Time
			withHealthTimeout(ctx, 10*time.Second, func(c context.Context) {
				if gm.ensureHealthReportTables(c) == nil {
					requested = gm.latestGuardiumHealthRefresh(c)
				}
			})
			force := requested.After(served)
			if force {
				served = requested
			}
			// Disaster restore: the health tables are being rebuilt; a "check now" request waits for the data like the scheduled round.
			if restoreHold(ctx, gm.getDB(), "Guardium health reports") {
				continue
			}
			if force || time.Since(lastRun) >= guardiumHealthReportInterval {
				lastRun = time.Now()
				gm.collectGuardiumHealthReports(ctx, force)
			}
		}
	}()
}

// isGuardiumTLSTrustError: is the error from not trusting the Guardium unit's certificate (x509 / outside the trusted CA in "ca" mode)?
func isGuardiumTLSTrustError(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "not signed by the trusted ca") || strings.Contains(m, "x509:") || strings.Contains(m, "certificate signed by unknown authority")
}

// guardiumPeerFingerprint is the SHA-256 fingerprint of the certificate the unit presents (it reads only the chain; empty = could not be read).
func guardiumPeerFingerprint(ctx context.Context, address string) string {
	pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	certs, _, _, err := probeGuardiumPeer(pctx, net.JoinHostPort(address, "8443"))
	if err != nil || len(certs) == 0 {
		return ""
	}
	return certs[0].SHA256
}
