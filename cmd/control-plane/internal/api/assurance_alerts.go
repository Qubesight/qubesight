// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
)

// Alarm engine: rules (data activity, authentication, source silence, platform health) are evaluated periodically;
// matches are turned into deduplicated alarms and passed to the notification channels through a persistent queue.
// Event rules work in ClickHouse with a received_at cursor (only newly arrived rows), state rules (silence, health)
// are re-evaluated every round and the alarm resolves automatically when the condition is fixed.

// Alarm kategorileri.
const (
	AlertCatData      = "data_activity"
	AlertCatAuth      = "authentication"
	AlertCatSource    = "source_health"
	AlertCatPlatform  = "platform"
	AlertCatIntegrity = "integrity"
	AlertCatPolicy    = "policy"
)

// alertCategoryLabel is the readable name of the category code shown in e-mail/syslog (TR, EN); the raw code ("data_activity") was not readable. An unknown
// code returns as it is. The same names as the UI's assurance.alerts.category dictionary.
func alertCategoryLabel(code string) (string, string) {
	switch code {
	case AlertCatData:
		return "Veri hareketi", "Data activity"
	case AlertCatAuth:
		return "Kimlik doğrulama", "Authentication"
	case AlertCatSource:
		return "Kaynak sağlığı", "Source health"
	case AlertCatPlatform:
		return "Platform", "Platform"
	case AlertCatIntegrity:
		return "Bütünlük", "Integrity"
	case AlertCatPolicy:
		return "Politika", "Policy"
	case "backup":
		return "Yedekleme", "Backup"
	case AlertCatReport:
		return "Rapor alarmı", "Report alert"
	}
	return code, code
}

// AlertRule is an alarm rule.
type AlertRule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// NameEN / DescriptionEN are the English name and description of a built-in rule (read-only; empty for rules created by the user).
	NameEN        string         `json:"name_en,omitempty"`
	DescriptionEN string         `json:"description_en,omitempty"`
	Category      string         `json:"category"`
	Kind          string         `json:"kind"`
	Params        map[string]any `json:"params"`
	Severity      string         `json:"severity"`
	Enabled       bool           `json:"enabled"`
	BuiltIn       bool           `json:"built_in"`
	ChannelIDs    []string       `json:"channel_ids"`
	// MailRecipients are the addresses to which mail goes, through the outgoing e-mail server in Settings > General, when the rule fires (and when the alarm resolves).
	MailRecipients []string `json:"mail_recipients"`
	// MailRecipientCount is only the count, for roles (analyst/DBA) that cannot see the recipient addresses.
	MailRecipientCount int        `json:"mail_recipient_count"`
	DedupeMinutes      int        `json:"dedupe_minutes"`
	RenotifyMinutes    int        `json:"renotify_minutes"`
	MaxAlertsPerCycle  int        `json:"max_alerts_per_cycle"`
	Regulations        []string   `json:"regulations"`
	EnabledAt          *time.Time `json:"enabled_at"`
	CreatedBy          string     `json:"created_by"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	State              *RuleState `json:"state,omitempty"`
}

// RuleState is the running state of a rule.
type RuleState struct {
	Watermark      int64      `json:"watermark"`
	LastRunAt      *time.Time `json:"last_run_at"`
	LastOK         *bool      `json:"last_ok"`
	LastError      string     `json:"last_error"`
	LastMatches    int        `json:"last_matches"`
	TotalMatches   int64      `json:"total_matches"`
	TotalAlerts    int64      `json:"total_alerts"`
	LastAlertAt    *time.Time `json:"last_alert_at"`
	LastDurationMS int        `json:"last_duration_ms"`
}

// Alert is a generated alarm.
type Alert struct {
	ID             int64          `json:"id"`
	RuleID         string         `json:"rule_id"`
	RuleName       string         `json:"rule_name"`
	RuleNameEN     string         `json:"rule_name_en"` // English name of a built-in rule (empty for a custom rule)
	Category       string         `json:"category"`
	Fingerprint    string         `json:"fingerprint"`
	Severity       string         `json:"severity"`
	Title          string         `json:"title"`
	TitleEN        string         `json:"title_en"` // if empty the UI shows the Turkish title
	Summary        string         `json:"summary"`
	SummaryEN      string         `json:"summary_en"`
	Evidence       map[string]any `json:"evidence"`
	EventCount     int64          `json:"event_count"`
	Status         string         `json:"status"`
	FirstSeen      time.Time      `json:"first_seen"`
	LastSeen       time.Time      `json:"last_seen"`
	AckBy          string         `json:"ack_by"`
	AckAt          *time.Time     `json:"ack_at"`
	AckNote        string         `json:"ack_note"`
	ResolvedBy     string         `json:"resolved_by"`
	ResolvedAt     *time.Time     `json:"resolved_at"`
	Resolution     string         `json:"resolution"`
	LastNotifiedAt *time.Time     `json:"last_notified_at"`
	NotifyCount    int            `json:"notify_count"`
	Test           bool           `json:"test"`
}

// Match is a single finding that a rule evaluation found.
type Match struct {
	Fingerprint string
	Title       string
	Summary     string
	// TitleEN / SummaryEN are the English of the title and summary (shown when the UI language is English; if empty the Turkish is used).
	TitleEN   string
	SummaryEN string
	Severity  string // if empty the rule's severity
	Count     int64
	// OpenCount is the value written as event_count when the alarm is opened for the FIRST time (Count if 0). For incrementally counting rules (login_burst) Count is only this round's
	// new attempts; for a fingerprint that crosses the alarm threshold in this round the opening count must be the total in the evidence (N1).
	OpenCount int64
	Evidence  map[string]any
	Fields    []notify.Field
	RawSQL    string
	// Actions are the suggested actions to attach to the notification (the links are produced at send time; see IgnoreService.resolveActions).
	Actions []notify.Action
	// Silent: the alert is shown in the list but nothing is sent (no mail/chat, no new-alert hook, no "resolved" message). For states that
	// are information, not a fault (2.0.140: an install-directory report that has not arrived yet). Kept in the evidence ("silent": true)
	// so the resolve path, which only has the stored alert, honours it too.
	Silent bool
}

// alertIsSilent: the stored alert was raised as a silent state (Match.Silent).
func alertIsSilent(ev map[string]any) bool {
	b, _ := ev["silent"].(bool)
	return b
}

// evalResult is the output of a rule round.
type evalResult struct {
	Matches []Match
	// Stateful: if true the list is "all the problems valid right now"; open alarms not in the list are resolved.
	Stateful bool
	// Keep: fingerprints the rule could not judge this round (their data was unknown or stale); a stateful round does not resolve open alerts
	// with these, so a gap in the evaluator's view never closes or flaps an alert.
	Keep []string
	// NewWatermark: the cursor to advance for event rules (0 = unchanged).
	NewWatermark int64
	// Skip: not evaluated this round (e.g. the report rule's interval has not elapsed); the state, open alarms and the cursor stay as they are.
	Skip bool
}

type evalContext struct {
	Rule  AlertRule
	State RuleState
	Now   time.Time
	// The (lo, hi] received_at range for event rules (ms).
	Lo, Hi int64
	// DryRun: evaluation without side effects (backtest / dry run): no suggestion is opened, no cache is written.
	DryRun bool
}

type evaluator func(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error)

// AlertEngine evaluates the rules and manages the alarms.
type AlertEngine struct {
	gm     *GuardiumManager
	notify *NotifyService
	audit  *AuditService
	sens   *SensitiveService

	assurance *Assurance

	// PublicURL is the link base in notifications (QUBESIGHT_PUBLIC_URL).
	PublicURL string
	// PublicURLFn: the run-time resolver of the link base. The public address in the settings (Assurance Center) first, otherwise PublicURL (environment variable);
	// the same resolver as the person ticket mails (2.0.124 lab: the report alarm mail had no "Open report" because only the environment variable was read).
	PublicURLFn func(ctx context.Context) string

	// onNewAlert: called when a new (non-trial) alarm is added (2.0.139: alarm-triggered job agents). Absent if nil.
	onNewAlert func(ctx context.Context, rule AlertRule, a Alert)

	kinds map[string]evaluator
	// resolveReportFn / reportRunFn: the report resolution and the run of the "report" kind (replaced in tests; nil = the real report handler).
	resolveReportFn func(ctx context.Context, name string) (alertReportSpec, error)
	reportRunFn     alertReportRunner
	mu              sync.Mutex
	// SafetyLagMS is the cursor lag, to wait for rows still being written to the raw table.
	SafetyLagMS int64
}

// NewAlertEngine, motoru kurar.
func NewAlertEngine(gm *GuardiumManager, ns *NotifyService, au *AuditService, sens *SensitiveService) *AlertEngine {
	e := &AlertEngine{gm: gm, notify: ns, audit: au, sens: sens, PublicURL: strings.TrimRight(os.Getenv("QUBESIGHT_PUBLIC_URL"), "/"), SafetyLagMS: 15000}
	e.kinds = alertKinds()
	return e
}

func (e *AlertEngine) pg() *sql.DB { return e.gm.getDB() }

var errAlertNoDB = errors.New("alarm motoru için PostgreSQL gerekli")

// ---- kural CRUD ----

const ruleColumns = `id, name, description, category, kind, params, severity, enabled, built_in, channel_ids, dedupe_minutes, renotify_minutes,
	max_alerts_per_cycle, regulations, enabled_at, created_by, created_at, updated_at, mail_recipients`

func scanRule(sc interface{ Scan(...any) error }) (AlertRule, error) {
	var r AlertRule
	var params, chans, regs, rcpts []byte
	var enabledAt sql.NullTime
	if err := sc.Scan(&r.ID, &r.Name, &r.Description, &r.Category, &r.Kind, &params, &r.Severity, &r.Enabled, &r.BuiltIn, &chans, &r.DedupeMinutes, &r.RenotifyMinutes,
		&r.MaxAlertsPerCycle, &regs, &enabledAt, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt, &rcpts); err != nil {
		return r, err
	}
	_ = json.Unmarshal(rcpts, &r.MailRecipients)
	if r.MailRecipients == nil {
		r.MailRecipients = []string{}
	}
	r.MailRecipientCount = len(r.MailRecipients)
	r.Params = map[string]any{}
	_ = json.Unmarshal(params, &r.Params)
	_ = json.Unmarshal(chans, &r.ChannelIDs)
	_ = json.Unmarshal(regs, &r.Regulations)
	if r.ChannelIDs == nil {
		r.ChannelIDs = []string{}
	}
	if r.Regulations == nil {
		r.Regulations = []string{}
	}
	if enabledAt.Valid {
		t := enabledAt.Time.UTC()
		r.EnabledAt = &t
	}
	r.CreatedAt, r.UpdatedAt = r.CreatedAt.UTC(), r.UpdatedAt.UTC()
	localizeRule(&r)
	return r, nil
}

// ListRules returns the rules (with their states).
func (e *AlertEngine) ListRules(ctx context.Context) ([]AlertRule, error) {
	db := e.pg()
	if db == nil {
		return nil, errAlertNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT `+ruleColumns+` FROM alert_rules ORDER BY category, name`)
	if err != nil {
		return nil, err
	}
	var out []AlertRule
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	rows.Close()
	states, _ := e.loadStates(ctx)
	for i := range out {
		if st, ok := states[out[i].ID]; ok {
			s := st
			out[i].State = &s
		}
	}
	return out, nil
}

func (e *AlertEngine) loadStates(ctx context.Context) (map[string]RuleState, error) {
	db := e.pg()
	rows, err := db.QueryContext(ctx, `SELECT rule_id, watermark, last_run_at, last_ok, last_error, last_matches, total_matches, total_alerts, last_alert_at, last_duration_ms FROM alert_rule_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]RuleState{}
	for rows.Next() {
		var id string
		var st RuleState
		var lr, la sql.NullTime
		var lok sql.NullBool
		if err := rows.Scan(&id, &st.Watermark, &lr, &lok, &st.LastError, &st.LastMatches, &st.TotalMatches, &st.TotalAlerts, &la, &st.LastDurationMS); err != nil {
			return nil, err
		}
		if lr.Valid {
			t := lr.Time.UTC()
			st.LastRunAt = &t
		}
		if la.Valid {
			t := la.Time.UTC()
			st.LastAlertAt = &t
		}
		if lok.Valid {
			v := lok.Bool
			st.LastOK = &v
		}
		out[id] = st
	}
	return out, rows.Err()
}

// GetRule returns a single rule.
func (e *AlertEngine) GetRule(ctx context.Context, id string) (AlertRule, error) {
	db := e.pg()
	if db == nil {
		return AlertRule{}, errAlertNoDB
	}
	return scanRule(db.QueryRowContext(ctx, `SELECT `+ruleColumns+` FROM alert_rules WHERE id = $1`, id))
}

// RuleInput is the rule create/update request.
type RuleInput struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Category    string         `json:"category"`
	Kind        string         `json:"kind"`
	Params      map[string]any `json:"params"`
	Severity    string         `json:"severity"`
	Enabled     *bool          `json:"enabled"`
	ChannelIDs  []string       `json:"channel_ids"`
	// MailRecipients: nil = unchanged; an empty list = remove the recipients.
	MailRecipients    []string `json:"mail_recipients"`
	DedupeMinutes     int      `json:"dedupe_minutes"`
	RenotifyMinutes   int      `json:"renotify_minutes"`
	MaxAlertsPerCycle int      `json:"max_alerts_per_cycle"`
	Regulations       []string `json:"regulations"`
}

func validSeverity(s string) bool {
	switch s {
	case "info", "low", "medium", "high", "critical":
		return true
	}
	return false
}

// SaveRule creates (if the id is empty) or updates the rule. The kind of built-in rules cannot be changed.
func (e *AlertEngine) SaveRule(ctx context.Context, id string, in RuleInput, actor string) (AlertRule, error) {
	db := e.pg()
	if db == nil {
		return AlertRule{}, errAlertNoDB
	}
	var cur AlertRule
	creating := id == ""
	if !creating {
		var err error
		if cur, err = e.GetRule(ctx, id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return AlertRule{}, errL("kural bulunamadı", "rule not found")
			}
			return AlertRule{}, fmt.Errorf("kural bulunamadı: %w", err)
		}
	} else {
		cur = AlertRule{ID: "rule-" + strings.ReplaceAll(newShortID(), "-", ""), Severity: "high", Enabled: true, DedupeMinutes: 60, RenotifyMinutes: 240, MaxAlertsPerCycle: 20, CreatedBy: actor, Params: map[string]any{}}
		cur.Kind = in.Kind
	}
	if !creating && in.Kind != "" && in.Kind != cur.Kind {
		return AlertRule{}, errors.New("kural türü değiştirilemez")
	}
	if _, ok := e.kinds[cur.Kind]; !ok {
		return AlertRule{}, fmt.Errorf("bilinmeyen kural türü: %q", cur.Kind)
	}
	if in.Name != "" {
		cur.Name = strings.TrimSpace(in.Name)
	}
	if cur.Name == "" {
		return AlertRule{}, errors.New("kural adı zorunlu")
	}
	if in.Description != "" || creating {
		cur.Description = in.Description
	}
	if in.Category != "" {
		cur.Category = in.Category
	}
	if cur.Category == "" {
		cur.Category = AlertCatData
	}
	if in.Params != nil {
		cur.Params = in.Params
	}
	if in.Severity != "" {
		if !validSeverity(in.Severity) {
			return AlertRule{}, errors.New("severity info|low|medium|high|critical olmalı")
		}
		cur.Severity = in.Severity
	}
	if in.ChannelIDs != nil {
		cur.ChannelIDs = in.ChannelIDs
	}
	if in.MailRecipients != nil {
		rcpts, err := normalizeMailRecipients(in.MailRecipients)
		if err != nil {
			return AlertRule{}, err
		}
		cur.MailRecipients = rcpts
	}
	if cur.MailRecipients == nil {
		cur.MailRecipients = []string{}
	}
	if in.DedupeMinutes > 0 {
		cur.DedupeMinutes = in.DedupeMinutes
	}
	if in.RenotifyMinutes > 0 {
		cur.RenotifyMinutes = in.RenotifyMinutes
	}
	if in.MaxAlertsPerCycle > 0 {
		cur.MaxAlertsPerCycle = in.MaxAlertsPerCycle
	}
	if in.Regulations != nil {
		cur.Regulations = in.Regulations
	}
	wasEnabled := cur.Enabled
	if in.Enabled != nil {
		cur.Enabled = *in.Enabled
	}
	if err := validateRuleParams(cur); err != nil {
		return AlertRule{}, err
	}
	if err := validateCatalogParams(cur); err != nil {
		return AlertRule{}, err
	}
	if cur.Kind == "report" {
		if err := e.validateReportRule(ctx, cur); err != nil {
			return AlertRule{}, err
		}
	}
	params := jsonOrEmpty(cur.Params, "{}")
	chans := jsonOrEmpty(cur.ChannelIDs, "[]")
	regs := jsonOrEmpty(cur.Regulations, "[]")
	rcpts := jsonOrEmpty(cur.MailRecipients, "[]")
	if creating {
		_, err := db.ExecContext(ctx, `INSERT INTO alert_rules (id, name, description, category, kind, params, severity, enabled, built_in, channel_ids, dedupe_minutes,
			renotify_minutes, max_alerts_per_cycle, regulations, enabled_at, created_by, mail_recipients) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,FALSE,$9,$10,$11,$12,$13,CASE WHEN $8 THEN NOW() END,$14,$15)`,
			cur.ID, cur.Name, cur.Description, cur.Category, cur.Kind, string(params), cur.Severity, cur.Enabled, string(chans), cur.DedupeMinutes, cur.RenotifyMinutes,
			cur.MaxAlertsPerCycle, string(regs), actor, string(rcpts))
		if err != nil {
			if strings.Contains(err.Error(), "alert_rules_name_key") {
				return AlertRule{}, errors.New("bu adla bir kural zaten var")
			}
			return AlertRule{}, err
		}
	} else {
		resetWM := cur.Enabled && !wasEnabled
		_, err := db.ExecContext(ctx, `UPDATE alert_rules SET name=$2, description=$3, category=$4, params=$5, severity=$6, enabled=$7, channel_ids=$8, dedupe_minutes=$9,
			renotify_minutes=$10, max_alerts_per_cycle=$11, regulations=$12, enabled_at = CASE WHEN $13 THEN NOW() ELSE enabled_at END, mail_recipients=$14, updated_at=NOW() WHERE id=$1`,
			cur.ID, cur.Name, cur.Description, cur.Category, string(params), cur.Severity, cur.Enabled, string(chans), cur.DedupeMinutes, cur.RenotifyMinutes, cur.MaxAlertsPerCycle, string(regs), resetWM,
			string(rcpts))
		if err != nil {
			return AlertRule{}, err
		}
		if resetWM {
			// A re-enabled rule evaluates the events from now on, not the past.
			_, _ = db.ExecContext(ctx, `DELETE FROM alert_rule_state WHERE rule_id = $1`, cur.ID)
		}
	}
	return e.GetRule(ctx, cur.ID)
}

func newShortID() string {
	return strings.ReplaceAll(sha256hex([]byte(time.Now().String() + strconv.Itoa(os.Getpid())))[:12], "-", "")
}

// DeleteRule deletes a custom rule (built-in rules cannot be deleted, only disabled).
func (e *AlertEngine) DeleteRule(ctx context.Context, id string) error {
	db := e.pg()
	if db == nil {
		return errAlertNoDB
	}
	res, err := db.ExecContext(ctx, `DELETE FROM alert_rules WHERE id = $1 AND built_in = FALSE`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ---- alarm management ----

const alertColumns = `id, rule_id, rule_name, category, fingerprint, severity, title, summary, evidence, event_count, status, first_seen, last_seen,
	ack_by, ack_at, ack_note, resolved_by, resolved_at, resolution, last_notified_at, notify_count, test, title_en, summary_en`

func scanAlert(sc interface{ Scan(...any) error }) (Alert, error) {
	var a Alert
	var ev []byte
	var ackAt, resAt, notAt sql.NullTime
	if err := sc.Scan(&a.ID, &a.RuleID, &a.RuleName, &a.Category, &a.Fingerprint, &a.Severity, &a.Title, &a.Summary, &ev, &a.EventCount, &a.Status, &a.FirstSeen, &a.LastSeen,
		&a.AckBy, &ackAt, &a.AckNote, &a.ResolvedBy, &resAt, &a.Resolution, &notAt, &a.NotifyCount, &a.Test, &a.TitleEN, &a.SummaryEN); err != nil {
		return a, err
	}
	localizeAlert(&a)
	a.Evidence = map[string]any{}
	_ = json.Unmarshal(ev, &a.Evidence)
	a.FirstSeen, a.LastSeen = a.FirstSeen.UTC(), a.LastSeen.UTC()
	for _, p := range []struct {
		n sql.NullTime
		t **time.Time
	}{{ackAt, &a.AckAt}, {resAt, &a.ResolvedAt}, {notAt, &a.LastNotifiedAt}} {
		if p.n.Valid {
			t := p.n.Time.UTC()
			*p.t = &t
		}
	}
	return a, nil
}

// AlertFilter is the alarm listing filter.
type AlertFilter struct {
	Status      []string
	Severities  []string
	RuleID      string
	Category    string
	Q           string
	IncludeTest bool
	// From/To: the period in which the alarm is active intersects the window (last_seen >= From, first_seen <= To); if empty that end is not filtered.
	From, To time.Time
	// RaisedFrom/RaisedTo: the moment the alarm WAS BORN (first_seen) is in the range [RaisedFrom, RaisedTo); the same window as the compliance report's alarm count.
	RaisedFrom, RaisedTo time.Time
	// ResolvedHours > 0: only those resolved in the last N hours (resolved_at > NOW() - N hours); the same definition as the "Resolved (24 h)" tile.
	ResolvedHours int
	Limit         int
	Offset        int
}

// ListAlerts returns the alarms and the total count.
func (e *AlertEngine) ListAlerts(ctx context.Context, f AlertFilter) ([]Alert, int64, error) {
	db := e.pg()
	if db == nil {
		return nil, 0, errAlertNoDB
	}
	var conds []string
	var args []any
	inList := func(col string, vals []string) {
		if len(vals) == 0 {
			return
		}
		ph := make([]string, len(vals))
		for i, v := range vals {
			args = append(args, v)
			ph[i] = "$" + strconv.Itoa(len(args))
		}
		conds = append(conds, col+" IN ("+strings.Join(ph, ",")+")")
	}
	inList("status", f.Status)
	inList("severity", f.Severities)
	if f.RuleID != "" {
		args = append(args, f.RuleID)
		conds = append(conds, "rule_id = $"+strconv.Itoa(len(args)))
	}
	if f.Category != "" {
		// Several comma-separated categories ("policy,data_activity"): the compliance report link carries the category set.
		cats := strings.Split(f.Category, ",")
		inCats := make([]string, 0, len(cats))
		for _, c := range cats {
			if c = strings.TrimSpace(c); c != "" {
				args = append(args, c)
				inCats = append(inCats, "$"+strconv.Itoa(len(args)))
			}
		}
		if len(inCats) > 0 {
			conds = append(conds, "category IN ("+strings.Join(inCats, ",")+")")
		}
	}
	if !f.IncludeTest {
		conds = append(conds, "test = FALSE")
	}
	if !f.From.IsZero() {
		args = append(args, f.From.UTC())
		conds = append(conds, "last_seen >= $"+strconv.Itoa(len(args)))
	}
	if !f.To.IsZero() {
		args = append(args, f.To.UTC())
		conds = append(conds, "first_seen <= $"+strconv.Itoa(len(args)))
	}
	if !f.RaisedFrom.IsZero() {
		args = append(args, f.RaisedFrom.UTC())
		conds = append(conds, "first_seen >= $"+strconv.Itoa(len(args)))
	}
	if !f.RaisedTo.IsZero() {
		args = append(args, f.RaisedTo.UTC())
		conds = append(conds, "first_seen < $"+strconv.Itoa(len(args)))
	}
	if f.ResolvedHours > 0 {
		f.ResolvedHours = min(f.ResolvedHours, 24*366)
		args = append(args, f.ResolvedHours)
		conds = append(conds, "resolved_at > NOW() - make_interval(hours => $"+strconv.Itoa(len(args))+"::int)")
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		args = append(args, "%"+strings.ReplaceAll(strings.ReplaceAll(q, "%", `\%`), "_", `\_`)+"%")
		p := "$" + strconv.Itoa(len(args))
		conds = append(conds, "(title ILIKE "+p+" OR title_en ILIKE "+p+" OR summary ILIKE "+p+" OR summary_en ILIKE "+p+" OR rule_name ILIKE "+p+" OR evidence::text ILIKE "+p+")")
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM alerts"+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT %s FROM alerts%s ORDER BY CASE status WHEN 'open' THEN 0 WHEN 'acknowledged' THEN 1 ELSE 2 END,
		CASE severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 WHEN 'low' THEN 3 WHEN 'info' THEN 4 ELSE 5 END, last_seen DESC, id DESC LIMIT %d OFFSET %d`, alertColumns, where, f.Limit, f.Offset), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Alert{}
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// GetAlert returns a single alarm.
func (e *AlertEngine) GetAlert(ctx context.Context, id int64) (Alert, error) {
	db := e.pg()
	if db == nil {
		return Alert{}, errAlertNoDB
	}
	return scanAlert(db.QueryRowContext(ctx, `SELECT `+alertColumns+` FROM alerts WHERE id = $1`, id))
}

// Acknowledge acknowledges the alarm (with a note).
func (e *AlertEngine) Acknowledge(ctx context.Context, id int64, by, note string) error {
	res, err := e.pg().ExecContext(ctx, `UPDATE alerts SET status='acknowledged', ack_by=$2, ack_at=NOW(), ack_note=$3 WHERE id=$1 AND status='open'`, id, by, trunc(note, 500))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Resolve resolves the alarm manually and sends a resolved notification.
func (e *AlertEngine) Resolve(ctx context.Context, id int64, by, note string) error {
	a, err := e.GetAlert(ctx, id)
	if err != nil {
		return err
	}
	res, err := e.pg().ExecContext(ctx, `UPDATE alerts SET status='resolved', resolved_by=$2, resolved_at=NOW(), resolution='manual', ack_note = CASE WHEN $3 <> '' THEN $3 ELSE ack_note END
		WHERE id=$1 AND status IN ('open','acknowledged')`, id, by, trunc(note, 500))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	e.notifyResolved(ctx, a, "manual")
	return nil
}

// AlertStats is the alarm summary shown on the dashboard.
type AlertStats struct {
	Open         int64            `json:"open"`
	Acknowledged int64            `json:"acknowledged"`
	Resolved24h  int64            `json:"resolved_24h"`
	Total24h     int64            `json:"total_24h"`
	BySeverity   map[string]int64 `json:"open_by_severity"`
	ByCategory   map[string]int64 `json:"open_by_category"`
	RulesTotal   int64            `json:"rules_total"`
	RulesEnabled int64            `json:"rules_enabled"`
	RulesFailing int64            `json:"rules_failing"`
}

// Stats, alarm istatistiklerini hesaplar.
func (e *AlertEngine) Stats(ctx context.Context) (AlertStats, error) {
	st := AlertStats{BySeverity: map[string]int64{}, ByCategory: map[string]int64{}}
	db := e.pg()
	if db == nil {
		return st, errAlertNoDB
	}
	if err := db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE status='open' AND test=FALSE), count(*) FILTER (WHERE status='acknowledged' AND test=FALSE),
		count(*) FILTER (WHERE status='resolved' AND resolved_at > NOW() - interval '24 hours' AND test=FALSE),
		count(*) FILTER (WHERE first_seen > NOW() - interval '24 hours' AND test=FALSE) FROM alerts`).Scan(&st.Open, &st.Acknowledged, &st.Resolved24h, &st.Total24h); err != nil {
		return st, err
	}
	if rows, err := db.QueryContext(ctx, `SELECT severity, category, count(*) FROM alerts WHERE status IN ('open','acknowledged') AND test=FALSE GROUP BY severity, category`); err == nil {
		for rows.Next() {
			var sev, cat string
			var n int64
			if rows.Scan(&sev, &cat, &n) == nil {
				st.BySeverity[sev] += n
				st.ByCategory[cat] += n
			}
		}
		rows.Close()
	}
	_ = db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE enabled) FROM alert_rules`).Scan(&st.RulesTotal, &st.RulesEnabled)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM alert_rule_state s JOIN alert_rules r ON r.id = s.rule_id WHERE r.enabled AND s.last_ok = FALSE`).Scan(&st.RulesFailing)
	return st, nil
}

// ---- bildirim ----

// publicBase is the base of the notification links (no trailing "/"): the public address in the settings, otherwise QUBESIGHT_PUBLIC_URL.
func (e *AlertEngine) publicBase(ctx context.Context) string {
	if e.PublicURLFn != nil {
		if u := strings.TrimRight(strings.TrimSpace(e.PublicURLFn(ctx)), "/"); u != "" {
			return u
		}
	}
	return strings.TrimRight(strings.TrimSpace(e.PublicURL), "/")
}

func (e *AlertEngine) alertLink(ctx context.Context, id int64) string {
	base := e.publicBase(ctx)
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/assurance/alerts?tab=alerts&alert=%d", base, id)
}

func (e *AlertEngine) notifyAlert(ctx context.Context, rule AlertRule, a Alert, m Match, renotify bool) {
	if e.notify == nil || !ruleNotifies(rule) {
		return
	}
	title, titleEN := a.Title, a.TitleEN
	if titleEN == "" {
		titleEN = alertTitleENFallback(a.RuleID, a.Title)
	}
	if renotify {
		if titleEN == "" {
			titleEN = title // if there is no English the Turkish title, but the prefix is English
		}
		title, titleEN = "[Devam ediyor] "+title, "[Ongoing] "+titleEN
	}
	n := notify.Notification{Kind: "alert", Severity: a.Severity, Title: title, Summary: a.Summary, TitleEN: titleEN, SummaryEN: a.SummaryEN, Fields: m.Fields, Link: e.alertLink(ctx, a.ID),
		DedupKey: rule.ID + ":" + a.Fingerprint, Time: time.Now().UTC(), Test: a.Test, RuleID: rule.ID, AlertID: a.ID, RawSQL: m.RawSQL, MsgID: strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(rule.Kind)),
		Actions: m.Actions}
	catTR, catEN := alertCategoryLabel(rule.Category)
	n.Fields = append([]notify.Field{{Name: "Kural", Value: rule.Name, ValueEN: ruleNameEN(rule)}, {Name: "Kategori", Value: catTR, ValueEN: catEN}}, n.Fields...)
	if len(rule.Regulations) > 0 {
		n.Fields = append(n.Fields, notify.Field{Name: "Düzenleme", Value: strings.Join(rule.Regulations, ", "), ValueEN: regulationsEN(rule.Regulations)})
	}
	if _, err := e.notify.Dispatch(ctx, n, DispatchOptions{ChannelIDs: rule.ChannelIDs, Category: rule.Category, Recipients: rule.MailRecipients, MailIncludeSQL: pBool(rule.Params, "mail_include_sql", false)}); err != nil {
		log.Printf("[alerts] could not queue the notification (rule %s): %v", rule.ID, err)
		return
	}
	_, _ = e.pg().ExecContext(ctx, `UPDATE alerts SET last_notified_at = NOW(), notify_count = notify_count + 1 WHERE id = $1`, a.ID)
}

func (e *AlertEngine) notifyResolved(ctx context.Context, a Alert, how string) {
	if e.notify == nil || a.Test {
		return
	}
	rule, err := e.GetRule(ctx, a.RuleID)
	if err != nil {
		return
	}
	e.notifyResolvedRule(ctx, rule, a, how)
}

// notifyResolvedRule queues the resolved notification to the channels and recipients of the given rule. Alarms whose rule row is not in the DB (report
// alarms: the channels and recipients are in their own definition) supply the rule themselves.
func (e *AlertEngine) notifyResolvedRule(ctx context.Context, rule AlertRule, a Alert, how string) {
	if e.notify == nil || a.Test || !ruleNotifies(rule) || alertIsSilent(a.Evidence) {
		return
	}
	howEN := map[string]string{"manual": "manual", "otomatik: koşul düzeldi": "automatic: the condition cleared"}[how]
	if howEN == "" {
		howEN = how
	}
	titleEN := a.TitleEN
	if titleEN == "" {
		titleEN = alertTitleENFallback(a.RuleID, a.Title)
	}
	n := notify.Notification{Kind: "resolve", Severity: notify.SeverityInfo, Resolved: true, Title: a.Title, Summary: "Alarm çözüldü (" + how + ").",
		TitleEN: titleEN, SummaryEN: "Alert resolved (" + howEN + ").", Time: time.Now().UTC(),
		DedupKey: rule.ID + ":" + a.Fingerprint, RuleID: rule.ID, AlertID: a.ID, Link: e.alertLink(ctx, a.ID), MsgID: "ALERT_RESOLVED",
		Fields: []notify.Field{{Name: "Kural", Value: rule.Name, ValueEN: ruleNameEN(rule)}}}
	// The resolved notification goes to the channels that received the alarm, regardless of the alarm's original severity.
	opt := DispatchOptions{ChannelIDs: rule.ChannelIDs, Category: rule.Category, Recipients: rule.MailRecipients}
	n.Severity = a.Severity
	_, _ = e.notify.Dispatch(ctx, n, opt)
}

// openingCount: the event_count to write when the alarm is first opened (see OpenCount).
func (m Match) openingCount() int64 {
	if m.OpenCount > m.Count {
		return m.OpenCount
	}
	return m.Count
}

// raise turns a match into an alarm (updates the open alarm if there is one).
func (e *AlertEngine) raise(ctx context.Context, rule AlertRule, m Match, test bool) (Alert, bool, error) {
	db := e.pg()
	sev := m.Severity
	if sev == "" {
		sev = rule.Severity
	}
	if m.Silent {
		cp := map[string]any{}
		for k, v := range m.Evidence {
			cp[k] = v
		}
		cp["silent"] = true
		m.Evidence = cp
	}
	ev, _ := json.Marshal(m.Evidence)
	if m.Evidence == nil {
		ev = []byte("{}")
	}
	if m.Count < 1 {
		m.Count = 1
	}
	openCount := m.openingCount()
	var id int64
	var inserted bool
	var lastNotified sql.NullTime
	err := db.QueryRowContext(ctx, `INSERT INTO alerts (rule_id, rule_name, category, fingerprint, severity, title, summary, evidence, event_count, status, test, title_en, summary_en)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'open',$10,$11,$12)
		ON CONFLICT (rule_id, fingerprint) WHERE status IN ('open','acknowledged') DO UPDATE SET last_seen = NOW(), event_count = alerts.event_count + $13::bigint,
			evidence = EXCLUDED.evidence, summary = EXCLUDED.summary, severity = EXCLUDED.severity, title = EXCLUDED.title, title_en = EXCLUDED.title_en, summary_en = EXCLUDED.summary_en
		RETURNING id, (xmax = 0), last_notified_at`,
		rule.ID, rule.Name, rule.Category, trunc(m.Fingerprint, 240), sev, trunc(m.Title, 255), m.Summary, string(ev), openCount, test, trunc(m.TitleEN, 255), m.SummaryEN, m.Count).Scan(&id, &inserted, &lastNotified)
	if err != nil {
		return Alert{}, false, err
	}
	a, err := e.GetAlert(ctx, id)
	if err != nil {
		return a, inserted, err
	}
	if pid, ok := m.Evidence["proposal_id"].(string); ok && pid != "" && e.assurance != nil && e.assurance.Ignore != nil {
		e.assurance.Ignore.linkAlert(ctx, pid, a.ID) // attach the ignore suggestion to its alarm
	}
	renotify := false
	if !inserted && rule.RenotifyMinutes > 0 {
		if !lastNotified.Valid || time.Since(lastNotified.Time) > time.Duration(rule.RenotifyMinutes)*time.Minute {
			// Database and client clock difference: the comparison is made with the DB clock.
			var due bool
			_ = db.QueryRowContext(ctx, `SELECT last_notified_at IS NULL OR last_notified_at < NOW() - ($2::int * interval '1 minute') FROM alerts WHERE id = $1`, id, rule.RenotifyMinutes).Scan(&due)
			renotify = due
		}
	}
	if (inserted || renotify) && !m.Silent {
		e.notifyAlert(ctx, rule, a, m, renotify && !inserted)
	}
	if inserted && !test && !m.Silent && e.onNewAlert != nil {
		e.onNewAlert(ctx, rule, a)
	}
	return a, inserted, nil
}

// ---- tur ----

// RunOnce evaluates all enabled rules once.
func (e *AlertEngine) RunOnce(ctx context.Context) error {
	if !e.mu.TryLock() {
		return nil
	}
	defer e.mu.Unlock()
	// While disaster-restore data is arriving the rules are not evaluated with half the data (false "source silent", "different from the locked copy").
	if restoreHold(ctx, e.gm.getDB(), "alert evaluation") {
		return nil
	}
	// A single control-plane instance evaluates; a second instance running alongside skips this round.
	releaseCluster, ok, lockErr := clusterTryLock(ctx, e.pg(), lockAlertEngine)
	if lockErr != nil {
		return lockErr
	}
	if !ok {
		return nil
	}
	defer releaseCluster()
	rules, err := e.ListRules(ctx)
	if err != nil {
		return err
	}
	bound := e.gm.chNowMs(ctx) - e.SafetyLagMS
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		e.runRule(ctx, r, bound)
	}
	e.autoResolveStale(ctx)
	return nil
}

func (e *AlertEngine) runRule(ctx context.Context, r AlertRule, bound int64) {
	db := e.pg()
	st := RuleState{}
	if r.State != nil {
		st = *r.State
	}
	ev, ok := e.kinds[r.Kind]
	if !ok {
		return
	}
	started := time.Now()
	ec := evalContext{Rule: r, State: st, Now: time.Now().UTC(), Hi: bound}
	ec.Lo = st.Watermark
	if ec.Lo == 0 || ec.Lo > bound {
		ec.Lo = bound // on first run evaluate what comes from now on, not the past
	}
	res, err := ev(ctx, e, ec)
	dur := int(time.Since(started).Milliseconds())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[alerts] rule %s (%s) error: %v", r.ID, r.Kind, err)
		}
		if _, werr := db.ExecContext(ctx, `INSERT INTO alert_rule_state (rule_id, last_run_at, last_ok, last_error, last_duration_ms) VALUES ($1, NOW(), FALSE, $2, $3::int)
			ON CONFLICT (rule_id) DO UPDATE SET last_run_at = NOW(), last_ok = FALSE, last_error = $2, last_duration_ms = $3::int`, r.ID, trunc(err.Error(), 500), dur); werr != nil {
			log.Printf("[alerts] could not write the rule error (%s): %v", r.ID, werr)
		}
		return
	}
	if res.Skip {
		return
	}
	matches, truncated := selectCappedMatches(res.Matches, e.openFingerprints(ctx, r.ID), r.MaxAlertsPerCycle)
	var raised int64
	failing := failingFingerprints(res)
	for _, m := range matches {
		a, inserted, err := e.raise(ctx, r, m, false)
		if err != nil {
			log.Printf("[alerts] could not write the alert (rule %s): %v", r.ID, err)
			continue
		}
		if inserted {
			raised++
			_ = a
		}
	}
	if truncated == 0 {
		e.resolveStormAlert(ctx, r.ID) // the limit is no longer exceeded: the summary alarm closes by itself
	}
	if truncated > 0 {
		// Storm protection: the matches exceeding the limit are merged into a single summary alarm.
		_, _, _ = e.raise(ctx, r, Match{Fingerprint: "storm|" + r.ID, Title: fmt.Sprintf("%s: %d ek eşleşme bastırıldı", r.Name, truncated),
			Summary:   fmt.Sprintf("Tek turda %d eşleşme bulundu; ilk %d için alarm üretildi, kalan %d bastırıldı.", len(res.Matches), r.MaxAlertsPerCycle, truncated),
			TitleEN:   fmt.Sprintf("%s: %d additional matches suppressed", ruleNameEN(r), truncated),
			SummaryEN: fmt.Sprintf("%d matches were found in a single cycle; alerts were raised for the first %d and the remaining %d were suppressed.", len(res.Matches), r.MaxAlertsPerCycle, truncated),
			Count:     int64(truncated), Severity: "medium"}, false)
	}
	if res.Stateful {
		e.resolveCleared(ctx, r, failing)
	}
	wm := st.Watermark
	if res.NewWatermark > 0 {
		wm = res.NewWatermark
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO alert_rule_state (rule_id, watermark, last_run_at, last_ok, last_error, last_matches, total_matches, total_alerts, last_alert_at, last_duration_ms)
		VALUES ($1, $2::bigint, NOW(), TRUE, '', $3::int, $3::bigint, $4::bigint, CASE WHEN $4::bigint > 0 THEN NOW() END, $5::int)
		ON CONFLICT (rule_id) DO UPDATE SET watermark = $2::bigint, last_run_at = NOW(), last_ok = TRUE, last_error = '', last_matches = $3::int,
			total_matches = alert_rule_state.total_matches + $3::bigint, total_alerts = alert_rule_state.total_alerts + $4::bigint,
			last_alert_at = CASE WHEN $4::bigint > 0 THEN NOW() ELSE alert_rule_state.last_alert_at END, last_duration_ms = $5::int`,
		r.ID, wm, len(res.Matches), raised, dur); err != nil {
		log.Printf("[alerts] could not write the rule state (%s): %v", r.ID, err)
	}
}

// failingFingerprints: the fingerprints a stateful round leaves open (current matches plus the ones it could not judge, evalResult.Keep).
func failingFingerprints(res evalResult) map[string]bool {
	failing := map[string]bool{}
	for _, m := range res.Matches {
		failing[trunc(m.Fingerprint, 240)] = true
	}
	for _, fp := range res.Keep {
		failing[trunc(fp, 240)] = true
	}
	return failing
}

// openFingerprints gives the fingerprints of the rule's open (open/acknowledged) real alarms.
func (e *AlertEngine) openFingerprints(ctx context.Context, ruleID string) map[string]bool {
	out := map[string]bool{}
	rows, err := e.pg().QueryContext(ctx, `SELECT fingerprint FROM alerts WHERE rule_id = $1 AND status IN ('open','acknowledged') AND test = FALSE`, ruleID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var fp string
		if rows.Scan(&fp) == nil {
			out[fp] = true
		}
	}
	return out
}

// resolveStormAlert closes the limit-exceeded summary alarm (storm|rule); called when the round limit is not exceeded.
func (e *AlertEngine) resolveStormAlert(ctx context.Context, ruleID string) {
	_, _ = e.pg().ExecContext(ctx, `UPDATE alerts SET status='resolved', resolved_at=NOW(), resolved_by='system', resolution='auto'
		WHERE rule_id = $1 AND fingerprint = $2 AND status IN ('open','acknowledged') AND test = FALSE`, ruleID, "storm|"+ruleID)
}

func severityRank(s string) int {
	switch s {
	case "critical":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	}
	return 0
}

func evidenceNumber(m Match, key string) float64 {
	switch v := m.Evidence[key].(type) {
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case float64:
		return v
	}
	return 0
}

// selectCappedMatches applies the per-round alarm limit fairly. Matches that already have an open alarm do not consume the limit (they only
// refresh the existing alarm); the limit applies only to matches that will open a NEW alarm. The new ones are selected in a certain order: the heartbeat-monitored "self-audit stopped"
// first, then severity, then the longest silence, then the event count, and finally a stable key (fingerprint). Those exceeding the limit are taken in later rounds
// (since open alarms no longer consume the limit the same matches do not clog the order). The returned number is the number of new matches suppressed in this round.
func selectCappedMatches(all []Match, open map[string]bool, max int) ([]Match, int) {
	if max <= 0 || len(all) <= max {
		return all, 0
	}
	var existing, fresh []Match
	for _, m := range all {
		if open[trunc(m.Fingerprint, 240)] {
			existing = append(existing, m)
		} else {
			fresh = append(fresh, m)
		}
	}
	if len(fresh) <= max {
		return all, 0
	}
	hb := func(m Match) bool { b, _ := m.Evidence["heartbeat"].(bool); return b }
	sort.SliceStable(fresh, func(i, j int) bool {
		a, b := fresh[i], fresh[j]
		if hb(a) != hb(b) {
			return hb(a)
		}
		if ra, rb := severityRank(a.Severity), severityRank(b.Severity); ra != rb {
			return ra > rb
		}
		if sa, sb := evidenceNumber(a, "silent_minutes"), evidenceNumber(b, "silent_minutes"); sa != sb {
			return sa > sb
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Fingerprint < b.Fingerprint
	})
	truncated := len(fresh) - max
	return append(existing, fresh[:max]...), truncated
}

// resolveCleared automatically resolves open alarms that are no longer valid in state rules.
func (e *AlertEngine) resolveCleared(ctx context.Context, r AlertRule, failing map[string]bool) {
	db := e.pg()
	rows, err := db.QueryContext(ctx, `SELECT `+alertColumns+` FROM alerts WHERE rule_id = $1 AND status IN ('open','acknowledged') AND test = FALSE`, r.ID)
	if err != nil {
		return
	}
	var open []Alert
	for rows.Next() {
		if a, err := scanAlert(rows); err == nil {
			open = append(open, a)
		}
	}
	rows.Close()
	for _, a := range open {
		if strings.HasPrefix(a.Fingerprint, "storm|") || failing[a.Fingerprint] {
			continue
		}
		if _, err := db.ExecContext(ctx, `UPDATE alerts SET status='resolved', resolved_at=NOW(), resolved_by='system', resolution='auto' WHERE id=$1 AND status IN ('open','acknowledged')`, a.ID); err == nil {
			e.notifyResolved(ctx, a, "otomatik: koşul düzeldi")
		}
	}
}

// autoResolveStale closes open alarms that have not repeated for a long time in event rules.
func (e *AlertEngine) autoResolveStale(ctx context.Context) {
	_, _ = e.pg().ExecContext(ctx, `UPDATE alerts a SET status='resolved', resolved_at=NOW(), resolved_by='system', resolution='timeout'
		FROM alert_rules r WHERE r.id = a.rule_id AND a.status IN ('open','acknowledged') AND a.test = FALSE
		AND COALESCE((r.params->>'auto_resolve_hours')::int, 72) > 0
		AND a.last_seen < NOW() - (COALESCE((r.params->>'auto_resolve_hours')::int, 72) * interval '1 hour')
		AND r.kind NOT IN ('source_silence','health_component','health_disk','health_rollup_lag','health_restore_failed','health_backup_overdue','health_backup_failed',
			'cold_tier','health_dr_drill','health_scan_failed','health_logmine_failed','health_notification','health_audit_write','health_default_credentials','health_no_channel','health_forwarding',
			'guardium_health','guardium_excessive','noise_burst','health_storage_lifecycle','health_update','health_license_end','health_masking','health_history_import','health_install_dir','health_login_heartbeat','report',
			'health_host_disk','health_host_memory','health_host_cpu','health_disk_forecast')`)
}

// Start starts the engine: the built-in rules are seeded and a round runs every 30 seconds.
func (e *AlertEngine) Start(ctx context.Context) {
	go func() {
		if err := e.SeedBuiltinRules(ctx); err != nil {
			log.Printf("[alerts] could not add the built-in rules: %v", err)
		}
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := e.RunOnce(ctx); err != nil && ctx.Err() == nil {
					log.Printf("[alerts] round error: %v", err)
				}
			}
		}
	}()
}

var _ = sha256.New
var _ = hex.EncodeToString
