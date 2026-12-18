// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Guardium instant health: every 5 minutes the device, agent (S-TAP / Universal Connector) and GIM client states are read from the Guardium online reports.
// This file contains the pure logic (parsing report rows, state rules, state transitions);
// the database and the scheduler are in guardium_health_reports_run.go.
//
// Sources (all Guardium REST /restAPI/online_report):
//
//	Managed Units          CM            unit state, Last Ping, version, patch, installed policy
//	S-TAP Status Monitor   CM + units    S-TAP / UC state, Last Response Received, version, KTAP/TEE
//	S-TAP Events           CM + units    S-TAP events (warnings, connection drops)
//	GIM Clients Status     CM            GIM client and module states
//	GIM Installed Modules  CM            client IP and module version difference (is there an update)
//	GIM Events List        CM            GIM events
//
// States: up (healthy), degraded (working but needs attention), down (not working), unknown (no data: the parent device could not
// be reached), removed (no longer in Guardium). "unknown" is deliberately separate from "down": when the collector cannot be reached, no false "passive"
// alarm is produced for the agents under it.

const (
	guardiumHealthReportInterval    = 5 * time.Minute
	guardiumHealthReportRunTimeout  = 4 * time.Minute
	guardiumHealthReportCallTimeout = 40 * time.Second
	guardiumHealthReportFetchSize   = 2000
	guardiumHealthEventLookback     = 6 * time.Hour
	guardiumHealthPollInterval      = 15 * time.Second
	guardiumHealthMinSpacing        = 90 * time.Second
	// Even if a device looks "online", it needs attention if the CM has received no ping from it for this long.
	guardiumUnitPingStale = 20 * time.Minute
	// Even if an S-TAP looks "Active", it needs attention if the collector has received no response from it for this long.
	guardiumAgentResponseStale = 10 * time.Minute
)

// Entity kinds.
const (
	healthKindUnit = "unit"
	healthKindStap = "stap"
	healthKindGIM  = "gim"
)

// Durumlar.
const (
	healthStateUp       = "up"
	healthStateDown     = "down"
	healthStateDegraded = "degraded"
	healthStateUnknown  = "unknown"
	healthStateRemoved  = "removed"
)

// Roller.
const (
	healthRoleCM        = "central_manager"
	healthRoleCollector = "collector"
	healthRoleAggr      = "aggregator"
	healthRoleAppNode   = "app_node"
	healthRoleUnit      = "unit"
	healthRoleStap      = "stap"
	healthRoleUC        = "universal_connector"
	healthRoleGIM       = "gim_client"
)

// Reason codes (the UI localises them).
const (
	reasonOK                = "ok"
	reasonOffline           = "offline"
	reasonPingStale         = "ping_stale"
	reasonInactive          = "inactive"
	reasonEnginesPartial    = "engines_partial"
	reasonResponseStale     = "response_stale"
	reasonModuleFailed      = "module_failed"
	reasonModulePending     = "module_pending"
	reasonUnreachable       = "unreachable"
	reasonAuthFailed        = "auth_failed"
	reasonReportFailed      = "report_failed"
	reasonParentUnreachable = "parent_unreachable"
	reasonRemoved           = "removed"
	// reasonTLSUntrusted: the unit is working (online in the CM's Managed Units report) but QubeSight's REST call does not trust the unit's certificate
	// (Guardium certificate verification is in "ca" mode, the unit presents a new/self-signed certificate). The certificate's SHA-256 fingerprint is in the detail.
	reasonTLSUntrusted = "tls_untrusted"
	// reasonParentTLSUntrusted: the agent's collector could not be reached with REST because of certificate trust; the agent's state could not be read (the agent may be
	// working). "parent_unreachable" was misleading: the collector is reachable, only its certificate is not trusted.
	reasonParentTLSUntrusted = "parent_tls_untrusted"
)

// Event sources and severities.
const (
	healthEventTransition = "transition"
	healthEventStap       = "stap_event"
	healthEventGIM        = "gim_event"
	// healthEventAction: an action taken from QubeSight (e.g. agent deletion); its message is "agent_deleted|<user>|<collector>".
	healthEventAction = "user_action"

	healthSevInfo     = "info"
	healthSevWarning  = "warning"
	healthSevCritical = "critical"
)

// healthEntity, bir raporun o anki durum tespitidir.
type healthEntity struct {
	CMIP      string
	Kind      string
	Key       string
	Name      string
	Role      string
	ParentKey string
	State     string
	Reason    string
	Detail    string
	Version   string
	LastSeen  time.Time // the last ping/response the device reported; zero = unknown
	Attrs     map[string]any
}

func (e healthEntity) mapKey() string { return e.Kind + "|" + e.Key }

// healthScope says which report call an entity is verified by: if that call fails the entity becomes "unknown"; if it succeeds and
// the entity is not in the list it becomes "removed".
func healthScope(kind, cmIP, parentKey string) string {
	switch kind {
	case healthKindStap:
		return "stap@" + parentKey
	case healthKindGIM:
		return "gim@" + cmIP
	default:
		return "unit@" + cmIP
	}
}

func (e healthEntity) scope() string { return healthScope(e.Kind, e.CMIP, e.ParentKey) }

// healthPrev is an entity's previous state (the last row in the state table).
type healthPrev struct {
	Entity    healthEntity
	Since     time.Time
	FirstSeen time.Time
	LastUp    time.Time
	LastDown  time.Time
}

// healthStateRow is the row to be written to the table.
type healthStateRow struct {
	healthEntity
	TS        time.Time
	Since     time.Time
	FirstSeen time.Time
	LastUp    time.Time
	LastDown  time.Time
}

// healthEvent is an event on the timeline.
type healthEvent struct {
	TS        time.Time
	CMIP      string
	Kind      string
	Key       string
	Name      string
	Source    string
	Severity  string
	FromState string
	ToState   string
	Message   string
	EventID   string
}

func healthEventID(parts ...string) string {
	sum := sha1.Sum([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(sum[:10])
}

// ---- report rows ----

// guardiumReportRow is a report row (all values are text; the keys are looked up case-insensitively and insensitive to space/underscore).
type guardiumReportRow map[string]string

func normalizeReportKey(key string) string {
	key = strings.ToLower(strings.TrimSpace(key))
	key = strings.NewReplacer("_", "", " ", "", "-", "", "?", "", "(", "", ")", "").Replace(key)
	return key
}

func (r guardiumReportRow) get(names ...string) string {
	for _, name := range names {
		if value, ok := r[name]; ok {
			return strings.TrimSpace(value)
		}
	}
	want := make(map[string]bool, len(names))
	for _, name := range names {
		want[normalizeReportKey(name)] = true
	}
	for key, value := range r {
		if want[normalizeReportKey(key)] {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// healthReportError is the error Guardium gave to the report call.
type healthReportError struct {
	Status  int
	Code    string
	Message string
	Missing []string
	// Network: the request could not reach the appliance at all (connection/timeout).
	Network bool
}

func (e *healthReportError) Error() string {
	switch {
	case e.Status >= http.StatusBadRequest && e.Message == "":
		return fmt.Sprintf("Guardium HTTP %d", e.Status)
	case e.Code != "" && e.Message != "":
		return fmt.Sprintf("Guardium hatası (%s): %s", e.Code, e.Message)
	case e.Status >= http.StatusBadRequest:
		return fmt.Sprintf("Guardium HTTP %d: %s", e.Status, e.Message)
	}
	return e.Message
}

func (e *healthReportError) authFailure() bool {
	return e != nil && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden)
}

func reportNoRecords(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "no more records") || strings.Contains(lower, "no records") || strings.Contains(lower, "did not retrieve any records")
}

// parseHealthReportRows turns the online_report response into rows. "No record" is an empty result, not an error.
func parseHealthReportRows(data []byte) ([]guardiumReportRow, *healthReportError) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, nil
	}
	var array []map[string]interface{}
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &array); err != nil {
			return nil, &healthReportError{Message: "rapor yanıtı çözülemedi"}
		}
		return toReportRows(array), nil
	}
	var object map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &object); err != nil {
		return nil, &healthReportError{Message: "rapor yanıtı çözülemedi"}
	}
	code := strings.TrimSpace(firstString(object, "ErrorCode"))
	message := strings.TrimSpace(firstString(object, "ErrorMessage", "error", "Message", "message"))
	if code != "" && code != "0" {
		return nil, &healthReportError{Code: code, Message: message, Missing: parseMissingParameters(message)}
	}
	if message != "" && reportNoRecords(message) {
		return nil, nil
	}
	for _, key := range []string{"data", "rows", "result", "results"} {
		if list, ok := object[key].([]interface{}); ok {
			rows := make([]map[string]interface{}, 0, len(list))
			for _, item := range list {
				if row, ok := item.(map[string]interface{}); ok {
					rows = append(rows, row)
				}
			}
			return toReportRows(rows), nil
		}
	}
	if message != "" {
		return nil, &healthReportError{Message: message}
	}
	return nil, nil
}

func toReportRows(rows []map[string]interface{}) []guardiumReportRow {
	out := make([]guardiumReportRow, 0, len(rows))
	for _, raw := range rows {
		row := make(guardiumReportRow, len(raw))
		for key, value := range raw {
			row[key] = stringifyBufferValue(value)
		}
		out = append(out, row)
	}
	return out
}

// parseHealthReportTime converts the report's local-time timestamp to UTC. ok=false for an empty, "N/A" or unparseable value.
func parseHealthReportTime(raw string, loc *time.Location) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "n/a") || strings.EqualFold(raw, "n_a") || raw == "0000-00-00 00:00:00" {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.UTC
	}
	for _, layout := range []string{"2006-01-02 15:04:05.999999", "2006-01-02 15:04:05", "2006-01-02T15:04:05", time.RFC3339Nano} {
		if parsed, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

func chTime(t time.Time) time.Time {
	if t.IsZero() || t.Unix() <= 0 {
		return time.Unix(0, 0).UTC()
	}
	return t.UTC()
}

func knownTime(t time.Time) bool { return !t.IsZero() && t.Unix() > 0 }

// ---- birimler (Managed Units) ----

func healthUnitRole(unitType string) string {
	lower := strings.ToLower(unitType)
	switch {
	case strings.Contains(lower, "collector"):
		return healthRoleCollector
	case strings.Contains(lower, "aggregator"):
		return healthRoleAggr
	case strings.Contains(lower, "app-node"), strings.Contains(lower, "app node"), strings.Contains(lower, "appnode"):
		return healthRoleAppNode
	case strings.Contains(lower, "central"), strings.Contains(lower, "manager"):
		return healthRoleCM
	}
	return healthRoleUnit
}

func reportFlagOnline(row guardiumReportRow) bool {
	switch strings.ToLower(row.get("Online")) {
	case "1", "true", "yes", "online":
		return true
	case "0", "false", "no", "offline", "-1":
		return false
	}
	switch strings.ToLower(row.get("Status")) {
	case "online", "up", "active":
		return true
	}
	return false
}

// unitEntitiesFromManagedUnits produces the device entities from the Managed Units rows.
func unitEntitiesFromManagedUnits(cmIP string, rows []guardiumReportRow, loc *time.Location, now time.Time) []healthEntity {
	out := make([]healthEntity, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		host := row.get("Host Name", "Unit Host", "Host")
		ip := row.get("Unit IP", "IP")
		if host == "" && ip == "" {
			continue // "Not a Manager" yer tutucusu
		}
		key := ip
		if key == "" {
			key = host
		}
		if seen[strings.ToLower(key)] {
			continue
		}
		seen[strings.ToLower(key)] = true
		name := host
		if name == "" {
			name = ip
		}
		unitType := row.get("Unit Type", "Type")
		role := healthUnitRole(unitType)
		if role == healthRoleCM {
			role = healthRoleUnit // the CM is not listed among the units it manages; this row may be another manager
		}
		lastPing, pingKnown := parseHealthReportTime(row.get("Last Ping"), loc)
		e := healthEntity{
			CMIP: cmIP, Kind: healthKindUnit, Key: key, Name: name, Role: role, ParentKey: cmIP, Version: row.get("Version"),
			Attrs: map[string]any{"ip": ip, "host": host, "unit_type": unitType, "patch": row.get("Last Patch"), "policy": row.get("Installed Policy"), "port": row.get("Port")},
		}
		if pingKnown {
			e.LastSeen = lastPing
		}
		switch {
		case !reportFlagOnline(row):
			e.State, e.Reason, e.Detail = healthStateDown, reasonOffline, row.get("Status")
		case pingKnown && now.Sub(lastPing) > guardiumUnitPingStale:
			e.State, e.Reason = healthStateDegraded, reasonPingStale
			e.Detail = fmt.Sprintf("%d dk", int(now.Sub(lastPing).Minutes()))
		default:
			e.State, e.Reason = healthStateUp, reasonOK
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// ---- S-TAP / Universal Connector ----

func stapRowActive(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "active", "up", "online", "connected":
		return true
	}
	return false
}

func stapAgentType(version string) string {
	if strings.Contains(strings.ToLower(version), "universal connector") {
		return healthRoleUC
	}
	return healthRoleStap
}

func yesNo(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "yes", "true", "1", "y":
		return true
	}
	return false
}

// stapEntitiesFromStatus collects a unit's S-TAP Status Monitor rows into one entity per S-TAP host. There can be several inspection engines
// (databases) on the same host: up if all are active, degraded if some are active, down if none is active.
func stapEntitiesFromStatus(cmIP, unitKey, unitName string, rows []guardiumReportRow, loc *time.Location, now time.Time) []healthEntity {
	type group struct {
		host, version      string
		engines            []map[string]any
		active, total      int
		lastSeen           time.Time
		ktap, tee, encrypt bool
	}
	groups := map[string]*group{}
	var order []string
	for _, row := range rows {
		host := row.get("S-TAP Host")
		if host == "" || strings.Contains(strings.ToLower(row.get("Instance Name")), "not an stap unit") {
			continue
		}
		g := groups[host]
		if g == nil {
			g = &group{host: host}
			groups[host] = g
			order = append(order, host)
		}
		if g.version == "" {
			g.version = row.get("S-TAP Version")
		}
		active := stapRowActive(row.get("Status"))
		g.total++
		if active {
			g.active++
		}
		last, known := parseHealthReportTime(row.get("Last Response Received"), loc)
		if known && last.After(g.lastSeen) {
			g.lastSeen = last
		}
		g.ktap = g.ktap || yesNo(row.get("KTAP"))
		g.tee = g.tee || yesNo(row.get("TEE"))
		g.encrypt = g.encrypt || strings.EqualFold(row.get("Encrypted?"), "Encrypted")
		// status is the appliance's word; state is the stable code the UI localises.
		engine := map[string]any{"db_type": row.get("DB Server Type"), "instance": row.get("Instance Name"), "status": row.get("Status"), "state": guardiumStatusState(row.get("Status")), "active": active}
		if port := row.get("DB Port Min"); port != "" {
			engine["port"] = port
		}
		if known {
			engine["last_response"] = last.UTC().Format(time.RFC3339)
		}
		g.engines = append(g.engines, engine)
	}
	out := make([]healthEntity, 0, len(order))
	for _, host := range order {
		g := groups[host]
		e := healthEntity{
			CMIP: cmIP, Kind: healthKindStap, Key: unitKey + "|" + host, Name: host, Role: stapAgentType(g.version), ParentKey: unitKey,
			Version: g.version, LastSeen: g.lastSeen,
			Attrs: map[string]any{"collector": unitName, "engines": g.engines, "ktap": g.ktap, "tee": g.tee, "encrypted": g.encrypt},
		}
		switch {
		case g.active == 0:
			e.State, e.Reason, e.Detail = healthStateDown, reasonInactive, "Inactive"
		case g.active < g.total:
			e.State, e.Reason = healthStateDegraded, reasonEnginesPartial
			e.Detail = fmt.Sprintf("%d/%d", g.active, g.total)
		case knownTime(g.lastSeen) && now.Sub(g.lastSeen) > guardiumAgentResponseStale:
			e.State, e.Reason = healthStateDegraded, reasonResponseStale
			e.Detail = fmt.Sprintf("%d dk", int(now.Sub(g.lastSeen).Minutes()))
		default:
			e.State, e.Reason = healthStateUp, reasonOK
		}
		out = append(out, e)
	}
	return out
}

// ---- GIM ----

// gimModuleClass classifies a GIM module state: ok, pending (in progress), failed.
func gimModuleClass(state string) string {
	upper := strings.ToUpper(strings.TrimSpace(state))
	switch {
	case upper == "" || upper == "N/A" || upper == "N_A":
		return "ok"
	case strings.Contains(upper, "FAIL"), strings.Contains(upper, "ERROR"), strings.Contains(upper, "CORRUPT"), strings.Contains(upper, "UNKNOWN"):
		return "failed"
	case strings.HasPrefix(upper, "PENDING"), strings.HasPrefix(upper, "IP"), strings.Contains(upper, "PROGRESS"), strings.Contains(upper, "UPDATING"), strings.Contains(upper, "REBOOT"):
		return "pending"
	}
	return "ok"
}

// gimEntities produces one entity per GIM client. modules is the "GIM Installed Modules" rows (client IP and version difference).
func gimEntities(cmIP string, status, modules []guardiumReportRow, collectors map[string]string, loc *time.Location) []healthEntity {
	type client struct {
		name, os, vendor, installed, reportsTo string
		mods                                   []map[string]any
		failed, pending                        int
		ip                                     string
		outdated                               []map[string]any
	}
	clients := map[string]*client{}
	var order []string
	for _, row := range status {
		name := row.get("GIM Client Name")
		if name == "" {
			continue
		}
		c := clients[name]
		if c == nil {
			c = &client{name: name, os: row.get("GIM Client OS"), vendor: row.get("GIM Client OS Vendor"), installed: row.get("GIM Client Install Date (UTC)")}
			clients[name] = c
			order = append(order, name)
		}
		state := row.get("GIM Module State")
		switch gimModuleClass(state) {
		case "failed":
			c.failed++
		case "pending":
			c.pending++
		}
		if to := row.get("GIM Module Reports To"); to != "" && !strings.EqualFold(to, "n/a") && !strings.EqualFold(to, "n_a") && c.reportsTo == "" {
			c.reportsTo = to
		}
		c.mods = append(c.mods, map[string]any{"name": row.get("GIM Module Name"), "state": state, "version": row.get("GIM Module Version"), "scheduled": yesNo(row.get("GIM Module Scheduled"))})
	}
	for _, row := range modules {
		c := clients[row.get("Client Name")]
		if c == nil {
			continue
		}
		if ip := row.get("Client IP"); ip != "" && c.ip == "" {
			c.ip = ip
		}
		if strings.EqualFold(row.get("Module Set with Latest Version"), "No") {
			c.outdated = append(c.outdated, map[string]any{"name": row.get("Module Name"), "current": row.get("Module Current Version"), "latest": row.get("Module Latest Available Version")})
		}
	}
	out := make([]healthEntity, 0, len(order))
	for _, name := range order {
		c := clients[name]
		parent := ""
		if c.reportsTo != "" {
			if key, ok := collectors[strings.ToLower(c.reportsTo)]; ok {
				parent = key
			}
		}
		sort.Slice(c.mods, func(i, j int) bool { return fmt.Sprint(c.mods[i]["name"]) < fmt.Sprint(c.mods[j]["name"]) })
		e := healthEntity{
			CMIP: cmIP, Kind: healthKindGIM, Key: name, Name: name, Role: healthRoleGIM, ParentKey: parent,
			Attrs: map[string]any{"os": c.os, "vendor": c.vendor, "installed_at": c.installed, "client_ip": c.ip, "reports_to": c.reportsTo, "modules": c.mods, "outdated": c.outdated},
		}
		for _, m := range c.mods {
			if m["name"] == "GIM" {
				e.Version = fmt.Sprint(m["version"])
			}
		}
		switch {
		case c.failed > 0:
			e.State, e.Reason, e.Detail = healthStateDown, reasonModuleFailed, fmt.Sprintf("%d", c.failed)
		case c.pending > 0:
			e.State, e.Reason, e.Detail = healthStateDegraded, reasonModulePending, fmt.Sprintf("%d", c.pending)
		default:
			e.State, e.Reason = healthStateUp, reasonOK
		}
		out = append(out, e)
	}
	return out
}

// ---- olaylar ----

func healthEventSeverity(text string) string {
	lower := strings.ToLower(text)
	for _, word := range []string{"critical", "fatal", "crash", "panic"} {
		if strings.Contains(lower, word) {
			return healthSevCritical
		}
	}
	// From the S-TAP event templates ("Cannot connect to the Guardium Server", "No Guardium Server is available", "Remote_server X is_not_available",
	// "Local host monitor driver not loaded" ...) and from general error words.
	for _, word := range []string{"error", "fail", "unable", "cannot", "can't", "lost", "down", "stopped", "disconnect", "not running", "not loaded", "not available", "is_not_available",
		"no guardium server", "exception", "overflow", "timeout", "refused", "denied", "warn"} {
		if strings.Contains(lower, word) {
			return healthSevWarning
		}
	}
	return healthSevInfo
}

func firstReportTime(row guardiumReportRow, loc *time.Location, names ...string) (time.Time, bool) {
	for _, name := range names {
		if parsed, ok := parseHealthReportTime(row.get(name), loc); ok {
			return parsed, true
		}
	}
	for key, value := range row {
		n := normalizeReportKey(key)
		if strings.Contains(n, "time") || strings.Contains(n, "date") {
			if parsed, ok := parseHealthReportTime(value, loc); ok {
				return parsed, true
			}
		}
	}
	return time.Time{}, false
}

func rowSummary(row guardiumReportRow, skip map[string]bool) string {
	keys := make([]string, 0, len(row))
	for key := range row {
		if !skip[normalizeReportKey(key)] && strings.TrimSpace(row[key]) != "" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+strings.TrimSpace(row[key]))
	}
	text := strings.Join(parts, "; ")
	if len(text) > 400 {
		text = text[:400]
	}
	return text
}

// stapEventsFromReport turns the S-TAP Events rows into events. Since the report columns can vary by version, the time, host, type and
// message columns are looked up flexibly.
func stapEventsFromReport(cmIP, unitKey string, rows []guardiumReportRow, loc *time.Location, now time.Time) []healthEvent {
	var out []healthEvent
	for _, row := range rows {
		ts, ok := firstReportTime(row, loc, "Timestamp", "Event Time", "Time", "Date", "Event Timestamp")
		if !ok {
			ts = now
		}
		host := row.get("S-TAP Host", "Tap Host", "Host", "Hostname")
		kind := row.get("Event Type", "Type")
		message := row.get("Tap Message", "Message", "Event Message", "Description")
		if message == "" {
			message = rowSummary(row, map[string]bool{"timestamp": true, "eventtime": true, "time": true, "date": true})
		}
		full := strings.TrimSpace(kind + " " + message)
		if kind != "" && message != "" {
			message = kind + ": " + message
		} else if kind != "" {
			message = kind
		}
		entity := host
		if entity != "" {
			entity = unitKey + "|" + host
		}
		out = append(out, healthEvent{
			TS: ts, CMIP: cmIP, Kind: healthKindStap, Key: entity, Name: host, Source: healthEventStap, Severity: healthEventSeverity(full),
			Message: trimText(message, 500), EventID: healthEventID(cmIP, healthEventStap, unitKey, host, ts.UTC().Format(time.RFC3339Nano), kind, message),
		})
	}
	return out
}

// gimEventsFromReport turns the GIM Events List rows into events.
func gimEventsFromReport(cmIP string, rows []guardiumReportRow, loc *time.Location, now time.Time) []healthEvent {
	var out []healthEvent
	for _, row := range rows {
		ts, ok := firstReportTime(row, loc, "Event Time", "Timestamp", "Time", "Date", "Event Date")
		if !ok {
			ts = now
		}
		client := row.get("Client Name", "GIM Client Name", "Event Client", "Client", "Host")
		generator := row.get("Event Generator", "Generator", "Type")
		if client == "" {
			client = generator // the GIM Events List has no client column: it is the name of the entity that produced the event (the client or the GIM server)
		}
		message := row.get("Event Description", "Description", "Message")
		if message == "" {
			message = rowSummary(row, map[string]bool{"eventtime": true, "timestamp": true, "time": true, "date": true})
		}
		full := strings.TrimSpace(generator + " " + message)
		if generator != "" && message != "" {
			message = generator + ": " + message
		}
		out = append(out, healthEvent{
			TS: ts, CMIP: cmIP, Kind: healthKindGIM, Key: client, Name: client, Source: healthEventGIM, Severity: healthEventSeverity(full),
			Message: trimText(message, 500), EventID: healthEventID(cmIP, healthEventGIM, client, ts.UTC().Format(time.RFC3339Nano), generator, message),
		})
	}
	return out
}

func trimText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

// ---- state transitions ----

func transitionSeverity(entity healthEntity, to string) string {
	switch to {
	case healthStateDown:
		if entity.Kind == healthKindUnit {
			return healthSevCritical
		}
		return healthSevWarning
	case healthStateDegraded:
		return healthSevWarning
	}
	return healthSevInfo
}

// carryForward carries an entity whose scope could not be verified in this round as "unknown" (the collector/device could not be reached).
func carryForward(p healthPrev) healthEntity {
	return carryForwardWith(p, "")
}

// carryForwardWith: if it is known why the scope could not be read (e.g. the collector's certificate is not trusted), that reason is written.
func carryForwardWith(p healthPrev, reason string) healthEntity {
	e := p.Entity
	if reason == "" {
		reason = reasonParentUnreachable
	}
	e.State, e.Reason, e.Detail = healthStateUnknown, reason, ""
	return e
}

// applyHealthTransitions compares the current entity list with the previous state and produces the rows to be written to the table and the timeline events.
// okScopes: the scopes read successfully in this round (healthScope). An entity that was in the previous list and is not now is carried as "removed" if its scope was read,
// as "unknown" if it could not be read.
func applyHealthTransitions(now time.Time, prev map[string]healthPrev, cur []healthEntity, okScopes map[string]bool) ([]healthStateRow, []healthEvent) {
	return applyHealthTransitionsWith(now, prev, cur, okScopes, nil)
}

// applyHealthTransitionsWith: scopeReasons is the reason a scope could not be read (scope -> reason code); it is written to the carried entities.
func applyHealthTransitionsWith(now time.Time, prev map[string]healthPrev, cur []healthEntity, okScopes map[string]bool, scopeReasons map[string]string) ([]healthStateRow, []healthEvent) {
	rows := make([]healthStateRow, 0, len(cur)+len(prev))
	var events []healthEvent
	present := make(map[string]bool, len(cur))
	for _, e := range cur {
		present[e.mapKey()] = true
	}
	apply := func(e healthEntity, p healthPrev, hasPrev bool) {
		row := healthStateRow{healthEntity: e, TS: now, Since: now, FirstSeen: now, LastUp: time.Unix(0, 0).UTC(), LastDown: time.Unix(0, 0).UTC()}
		if hasPrev && p.Entity.State != healthStateRemoved {
			row.FirstSeen, row.Since, row.LastUp, row.LastDown = p.FirstSeen, p.Since, p.LastUp, p.LastDown
		}
		changed := !hasPrev || p.Entity.State == healthStateRemoved || p.Entity.State != e.State
		if changed {
			row.Since = now
			if e.State == healthStateDown && knownTime(e.LastSeen) && !e.LastSeen.After(now) {
				row.Since = e.LastSeen // "since when" for a passive agent: the last response
			}
		}
		switch e.State {
		case healthStateUp:
			row.LastUp = now
		case healthStateDown:
			row.LastDown = now
			if knownTime(e.LastSeen) && e.LastSeen.After(row.LastUp) {
				row.LastUp = e.LastSeen
			}
		}
		rows = append(rows, row)
		if !changed {
			return
		}
		from := ""
		if hasPrev && p.Entity.State != healthStateRemoved {
			from = p.Entity.State
		}
		if e.State == healthStateUnknown {
			return // unknown because the parent device could not be reached: we do not produce a separate event (the parent device has its own event)
		}
		if (from == "" || from == healthStateUnknown) && e.State == healthStateUp {
			return // healthy at first observation or after being unknown: not an event (the parent device has its own transition)
		}
		severity := transitionSeverity(e, e.State)
		message := e.Reason
		events = append(events, healthEvent{
			TS: now, CMIP: e.CMIP, Kind: e.Kind, Key: e.Key, Name: e.Name, Source: healthEventTransition, Severity: severity, FromState: from, ToState: e.State,
			Message: message, EventID: healthEventID(e.CMIP, healthEventTransition, e.Kind, e.Key, from, e.State, now.UTC().Format(time.RFC3339)),
		})
	}
	for _, e := range cur {
		p, ok := prev[e.mapKey()]
		apply(e, p, ok)
	}
	keys := make([]string, 0, len(prev))
	for key := range prev {
		if !present[key] {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		p := prev[key]
		if p.Entity.State == healthStateRemoved {
			continue
		}
		var e healthEntity
		if okScopes[p.Entity.scope()] {
			e = p.Entity
			e.State, e.Reason, e.Detail = healthStateRemoved, reasonRemoved, ""
		} else {
			e = carryForwardWith(p, scopeReasons[p.Entity.scope()])
		}
		apply(e, p, true)
	}
	return rows, events
}

// healthEntityJSON turns the entity attributes into the text to be written to the table.
func healthEntityJSON(attrs map[string]any) string {
	if len(attrs) == 0 {
		return "{}"
	}
	data, err := json.Marshal(attrs)
	if err != nil {
		return "{}"
	}
	return string(data)
}
