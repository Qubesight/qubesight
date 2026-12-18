// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// Ingest policy engine: events from all integrations (raw-db-logs
// [live SNMP/SMTP], filebeat, eventhub) pass through the same flushBatch point in the worker;
// here a LOG/IGNORE decision is made with a Guardium-style ordered rule set.
// The first matching rule wins; if none matches the default is LOG (everything is written).
// Actions: LOG (write), IGNORE (do not write), DIRECT ("write directly": the event is written as it is, field by field, without SQL parsing and DB_ALERT rules; if put at the top of the rule list,
// events from Guardium are written without entering any later rule or analysis).
// Source: a policy managed in QubeSight or a copy transferred one-to-one
// from a Guardium policy. The policy, rules and group members are read from PostgreSQL (ingest_policies, ingest_policy_rules, qubesight_groups;
// all settings are in PostgreSQL).

type IngestCriteria struct {
	Field    string `json:"field"`
	Operator string `json:"operator"` // eq | neq | in_group | not_in_group
	Value    string `json:"value,omitempty"`
	Group    string `json:"group,omitempty"`
}

type IngestRule struct {
	Order       int              `json:"order"`
	Description string           `json:"description"`
	Action      string           `json:"action"` // LOG | IGNORE | DIRECT | SESSION_GATE
	Criteria    []IngestCriteria `json:"criteria"`
	// Mask: "masked recording" - the SQL values of the matching event are replaced with a placeholder before storage (sqlmask).
	Mask   bool             `json:"mask"`
	Params IngestRuleParams `json:"params"`
	// Resolved group members (filled at refresh; field->set)
	groupSets map[string]map[string]string // criteria index -> memberSet (lower)
	trigger   *regexp.Regexp
}

// IngestRuleParams are action-specific settings (ingest_policy_rules.params).
type IngestRuleParams struct {
	// Trigger: an extra trigger for SESSION_GATE (regular expression, case-insensitive). In addition to the built-in identity-switch commands (SET ROLE,
	// SET SESSION AUTHORIZATION, EXECUTE AS ...), an SQL that matches this also opens the session's recording.
	Trigger string `json:"trigger,omitempty"`
	// Tag: rule label. When the rule matches and the event is written (actions other than IGNORE) it is written to additional_info.qs_tag; the scope of SIEM forwarding
	// (Settings -> SIEM forwarding) and reports can filter by this label.
	Tag string `json:"tag,omitempty"`
}

type IngestPolicySnapshot struct {
	Name           string
	Source         string // qubesight | guardium
	GuardiumPolicy string
	Rules          []IngestRule
	LoadedAt       time.Time
}

// Counters accumulate independently of snapshot replacement (at package level).
var (
	ingEvaluated   uint64
	ingIgnored     uint64
	ingLogged      uint64
	ingDirect      uint64
	ingLastMatched atomic.Value // string
)

var ingestPolicyPtr atomic.Pointer[IngestPolicySnapshot]

// configDB gives the PostgreSQL connection the worker reads settings from (application role; the pool can be renewed, it is called on every read).
var configDB atomic.Pointer[func() *sql.DB]

// SetConfigDB gives the PostgreSQL connection provider the settings will be read from.
func SetConfigDB(db func() *sql.DB) { configDB.Store(&db) }

// ConfigDB is the settings database (nil if not connected).
func ConfigDB() *sql.DB {
	if f := configDB.Load(); f != nil && *f != nil {
		return (*f)()
	}
	return nil
}

// IngestPolicyStats: the worker REST /api/v1/worker/policy-stats response.
func IngestPolicyStats() map[string]interface{} {
	snap := ingestPolicyPtr.Load()
	if snap == nil {
		return map[string]interface{}{"active": false, "builtin": BuiltinIngestStats()}
	}
	lastMatched, _ := ingLastMatched.Load().(string)
	return map[string]interface{}{
		"active":          len(snap.Rules) > 0,
		"name":            snap.Name,
		"source":          snap.Source,
		"guardium_policy": snap.GuardiumPolicy,
		"rules":           len(snap.Rules),
		"evaluated":       atomic.LoadUint64(&ingEvaluated),
		"logged":          atomic.LoadUint64(&ingLogged),
		"direct":          atomic.LoadUint64(&ingDirect),
		"ignored":         atomic.LoadUint64(&ingIgnored),
		"last_matched":    lastMatched,
		"loaded_at":       snap.LoadedAt,
		"builtin":         BuiltinIngestStats(),
	}
}

// StartIngestPolicyWatcher: loads the active policy every 30 s, resolves the group members
// from the PostgreSQL group catalog (qubesight_group_members) and replaces the snapshot.
func StartIngestPolicyWatcher(ctx context.Context, chConn ehConnIface) {
	go func() {
		refreshIngestPolicy(ctx, chConn)
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				refreshIngestPolicy(ctx, chConn)
			}
		}
	}()
}

func refreshIngestPolicy(ctx context.Context, chConn ehConnIface) {
	// DB_ALERT system rules are refreshed on the same beat too: the Event Hub/Kinesis lines cannot use the main worker's rule list.
	refreshSharedDBAlertRules(ctx, chConn)
	dbx := ConfigDB()
	refreshBuiltinIngestRules(ctx, dbx)
	{
		// Events that Vector could not write to Kafka and dropped (log loss) are written with the same counter (vectordrops.go).
		vctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		scrapeVectorLoss(vctx)
		cancel()
	}
	{
		fctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		flushDropCounters(fctx, dbx)
		cancel()
	}
	{
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		flushAuditHeartbeats(hctx, dbx)
		refreshLoginHeartbeatIPs(hctx, dbx)
		flushLoginHeartbeats(hctx, dbx)
		cancel()
	}
	{
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		refreshSessionSwitches(sctx, dbx)
		cancel()
	}
	if dbx == nil {
		log.Printf("[ingest-policy] the settings database is not connected: no policy is applied (everything is written)")
		ingestPolicyPtr.Store(&IngestPolicySnapshot{Name: "(ayar veritabanı yok — her şey yazılır)", Source: "none", LoadedAt: time.Now()})
		return
	}
	var id, name, source, gpName string
	err := dbx.QueryRowContext(ctx, `SELECT id, name, source, guardium_policy_name FROM ingest_policies WHERE enabled LIMIT 1`).Scan(&id, &name, &source, &gpName)
	if err != nil {
		if err != sql.ErrNoRows {
			log.Printf("[ingest-policy] could not read the active policy: %v", err)
			return // transient error: the previous policy stays in effect
		}
		// No active policy -> everything is written
		ingestPolicyPtr.Store(&IngestPolicySnapshot{Name: "(politikasız — her şey yazılır)", Source: "none", Rules: nil, LoadedAt: time.Now()})
		return
	}

	rules, err := loadIngestRules(ctx, dbx, id)
	if err != nil {
		log.Printf("[ingest-policy] rule loading error: %v", err)
		return
	}

	snap := &IngestPolicySnapshot{
		Name: name, Source: source, GuardiumPolicy: gpName, Rules: rules, LoadedAt: time.Now(),
	}
	// Resolve group members (QubeSight group catalog; group name = description, case-insensitive).
	// If a group cannot be read (query, row or stream error) the new policy is NOT LOADED and the previous stays in effect: an empty or incomplete set
	// would make the "not_in_group" rule match everyone (e.g. "ignore everyone except Admins" would ignore all events).
	for ri := range snap.Rules {
		r := &snap.Rules[ri]
		r.groupSets = map[string]map[string]string{}
		for _, c := range r.Criteria {
			if c.Group == "" {
				continue
			}
			gKey := strings.ToLower(strings.TrimSpace(c.Group))
			set, gErr := loadIngestGroupMembers(ctx, dbx, gKey)
			if gErr != nil {
				log.Printf("[ingest-policy] could not read the members of group '%s', the previous policy stays in effect: %v", c.Group, gErr)
				return
			}
			r.groupSets[gKey] = set
		}
	}
	ingestPolicyPtr.Store(snap)
	total := 0
	for _, r := range snap.Rules {
		total += len(r.Criteria)
	}
	log.Printf("[ingest-policy] active policy: '%s' (%s, %d rules, %d criteria)", name, source, len(rules), total)
}

// loadIngestGroupMembers reads the members of the group (lowercase -> original); every read error is returned.
func loadIngestGroupMembers(ctx context.Context, dbx *sql.DB, gKey string) (map[string]string, error) {
	gRows, err := dbx.QueryContext(ctx, `SELECT m.member FROM qubesight_group_members m JOIN qubesight_groups g ON g.group_id = m.group_id
		WHERE lower(g.description) = $1`, gKey)
	if err != nil {
		return nil, err
	}
	defer gRows.Close()
	set := map[string]string{}
	for gRows.Next() {
		var member string
		if err := gRows.Scan(&member); err != nil {
			return nil, err
		}
		if member != "" {
			set[strings.ToLower(member)] = member
		}
	}
	if err := gRows.Err(); err != nil {
		return nil, err
	}
	return set, nil
}

// loadIngestRules reads the policy's rules. An unreadable row or an unparsable criteria payload returns an ERROR (the policy is not loaded):
// a rule whose criteria stay empty matches every event (catch-all) and a broken IGNORE rule would drop all logs.
func loadIngestRules(ctx context.Context, dbx *sql.DB, policyID string) ([]IngestRule, error) {
	rows, err := dbx.QueryContext(ctx, `SELECT rule_order, description, action, criteria, mask, params FROM ingest_policy_rules WHERE policy_id = $1 ORDER BY rule_order`, policyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := make([]IngestRule, 0)
	for rows.Next() {
		var r IngestRule
		var cj, pj []byte
		if err := rows.Scan(&r.Order, &r.Description, &r.Action, &cj, &r.Mask, &pj); err != nil {
			return nil, fmt.Errorf("kural satırı okunamadı: %w", err)
		}
		if t := strings.TrimSpace(string(cj)); t != "" && t != "null" {
			if err := json.Unmarshal(cj, &r.Criteria); err != nil {
				return nil, fmt.Errorf("kural #%d (%s) kriterleri çözümlenemedi: %w", r.Order, r.Description, err)
			}
		}
		if t := strings.TrimSpace(string(pj)); t != "" && t != "null" {
			if err := json.Unmarshal(pj, &r.Params); err != nil {
				return nil, fmt.Errorf("kural #%d (%s) ayarları çözümlenemedi: %w", r.Order, r.Description, err)
			}
		}
		if t := strings.TrimSpace(r.Params.Trigger); t != "" {
			re, err := regexp.Compile("(?is)" + t)
			if err != nil {
				return nil, fmt.Errorf("kural #%d (%s) tetik deseni geçersiz: %w", r.Order, r.Description, err)
			}
			r.trigger = re
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// IngestAction is the decision the policy gives for an event.
type IngestAction int

const (
	ActionLog    IngestAction = iota // write (default)
	ActionIgnore                     // yazma
	ActionDirect                     // write directly: SQL parsing and DB_ALERT rules are not applied
)

// EvaluateIngestAction: gives the decision of the first matching rule for the event (ActionLog if none matches). Returns: (decision, description of the matching rule)
func EvaluateIngestAction(raw *RawLog) (IngestAction, string) {
	act, desc, _ := evaluateIngest(raw)
	return act, desc
}

// evaluateIngest is the form of EvaluateIngestAction that also gives the counter label: the label is "<policy> #<order> <description>" (the Pipeline -> Flow
// "ingest policy ignored" row; empty if no rule matches). Session-conditional recording (SESSION_GATE) looks at the event's session state (raw.sess):
// IGNORE if there is no identity switch in the session, LOG if there is. The masked recording rule masks the event's SQL values here.
func evaluateIngest(raw *RawLog) (IngestAction, string, string) {
	snap := ingestPolicyPtr.Load()
	if snap == nil || len(snap.Rules) == 0 {
		return ActionLog, "", ""
	}
	atomic.AddUint64(&ingEvaluated, 1)
	for ri := range snap.Rules {
		r := &snap.Rules[ri]
		if !ruleMatches(*r, raw) {
			continue
		}
		ingLastMatched.Store(r.Description)
		label := strings.TrimSpace(fmt.Sprintf("%s #%d %s", snap.Name, r.Order, r.Description))
		act := ActionLog
		switch strings.ToUpper(strings.TrimSpace(r.Action)) {
		case "IGNORE":
			atomic.AddUint64(&ingIgnored, 1)
			return ActionIgnore, r.Description, label
		case "DIRECT":
			act = ActionDirect
		case "SESSION_GATE":
			if !raw.sess.switched && r.trigger != nil && r.trigger.MatchString(raw.SqlQuery) {
				raw.sess.openGate(time.Now().UTC())
			}
			if !raw.sess.switched {
				atomic.AddUint64(&ingIgnored, 1)
				return ActionIgnore, r.Description, label + " · kimlik değişmedi"
			}
			tags := map[string]string{"qs_session_gate": label}
			if raw.sess.role != "" {
				tags["qs_effective_user"] = raw.sess.role
			}
			raw.AdditionalInfo = mergeAdditionalInfo(raw.AdditionalInfo, tags, "")
		}
		if tag := strings.TrimSpace(r.Params.Tag); tag != "" {
			raw.AdditionalInfo = mergeAdditionalInfo(raw.AdditionalInfo, map[string]string{"qs_tag": tag}, "")
		}
		if r.Mask {
			maskRawLog(raw)
		}
		if act == ActionDirect {
			atomic.AddUint64(&ingDirect, 1)
		} else {
			atomic.AddUint64(&ingLogged, 1)
		}
		return act, r.Description, label
	}
	atomic.AddUint64(&ingLogged, 1)
	return ActionLog, "", "" // default: write
}

func ruleMatches(r IngestRule, raw *RawLog) bool {
	if len(r.Criteria) == 0 {
		return true // no criteria -> matches everything (Guardium catch-all)
	}
	fieldVal := func(field string) string {
		switch strings.ToLower(field) {
		case "db_user":
			return raw.DbUser
		case "db_name":
			return raw.DbName
		case "source_program":
			return raw.SourceProgram
		case "client_ip":
			return raw.ClientIp
		case "server_ip":
			return raw.ServerIp
		case "client_hostname":
			return raw.ClientHostname
		case "server_hostname":
			return raw.ServerHostname
		case "os_user":
			return raw.OsUser
		case "service_name":
			return raw.ServiceName
		case "server_type":
			return raw.ServerType
		case "objects":
			return raw.Objects
		case "verb":
			return raw.Verb
		case "product":
			return raw.Product
		case "vendor":
			return raw.Vendor
		case "request_type":
			return raw.RequestType
		case "log_source":
			return raw.LogSource
		case "source":
			return raw.Source
		}
		return ""
	}
	for _, c := range r.Criteria {
		switch strings.ToLower(c.Field) {
		case "command":
			// Command groups: the verb or the first word of the SQL matches a member
			cand := strings.ToUpper(strings.TrimSpace(raw.Verb))
			if cand == "" {
				f := strings.Fields(raw.SqlQuery)
				if len(f) > 0 {
					cand = strings.ToUpper(f[0])
				}
			}
			inSet := r.groupSets != nil && containsSet(r.groupSets[strings.ToLower(strings.TrimSpace(c.Group))], cand)
			switch strings.ToLower(c.Operator) {
			case "in_group":
				if !inSet {
					return false
				}
			case "not_in_group":
				if inSet {
					return false
				}
			case "neq":
				if strings.EqualFold(cand, c.Value) {
					return false
				}
			default: // eq
				if !strings.EqualFold(cand, c.Value) {
					return false
				}
			}
			continue
		}
		val := strings.TrimSpace(fieldVal(c.Field))
		switch strings.ToLower(c.Operator) {
		case "in_group":
			if !containsSet(r.groupSets[strings.ToLower(strings.TrimSpace(c.Group))], val) {
				return false
			}
		case "not_in_group":
			if containsSet(r.groupSets[strings.ToLower(strings.TrimSpace(c.Group))], val) {
				return false
			}
		case "neq":
			if strings.EqualFold(val, c.Value) {
				return false
			}
		case "contains":
			if !strings.Contains(strings.ToLower(val), strings.ToLower(c.Value)) {
				return false
			}
		default: // eq
			if !strings.EqualFold(val, c.Value) {
				return false
			}
		}
	}
	return true
}

func containsSet(set map[string]string, key string) bool {
	if len(set) == 0 {
		return false
	}
	_, ok := set[strings.ToLower(key)]
	return ok
}
