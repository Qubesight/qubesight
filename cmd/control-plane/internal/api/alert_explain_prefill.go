// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Preparing the alarm explanation in the background in advance (2.0.139, assurance chain B). The explanation computed by the "Explain with AI" button is computed in the background when a new alarm of the selected
// type/severity opens and is stored PERSISTENTLY; when the alarm window opens it is shown immediately and
// marked "prepared automatically - <time> - <model>".
//
// Rules (decided by the release owner):
//   - OFF by default. When on, the default engine is the embedded LOCAL model (no data leaves the installation); an external provider is used only if the administrator
//     selects an "enabled large model", and then the data policy/masking is THE SAME as in the click path (explainAlertWith).
//   - Limits: at most N preparations per hour (in a cluster, counted from the stored records), if the number waiting in the local queue exceeds the threshold the round is skipped,
//     if the alarm's event count grows noticeably (percentage threshold) the stored explanation is considered stale and recomputed.
//   - In a cluster a single node prepares (lockExplainPrefill); local inference is at background priority and is cut when a user request arrives.
//   - Store: NO migration; 'alert_explain/<alarm>/<language>' keys inside system_settings (a prefixed record layout like audit_heartbeat/...). The stored
//     text is cleaned by agentScrub (smart policy: e-mail and valid TC ID numbers are tokenised). Records older than 30 days and beyond 5000 are deleted.
//   - The note of the alarm-triggered `alert_triage` agent (alert_ai_notes) stays separate; the UI shows the two separately. There is a SINGLE
//     stored explanation per alarm per language (the one computed by a click is written to the same key).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/notify"
)

const (
	explainPrefillSettingKey = "alert_explain_prefill"
	explainStorePrefix       = "alert_explain/"
	explainStoreMaxRows      = 5000
	explainStoreMaxAge       = 30 * 24 * time.Hour
	explainPrefillTick       = 20 * time.Second
	explainPrefillPerTick    = 3
	explainPrefillFailWait   = 10 * time.Minute
	explainStaleMinDelta     = 5 // not considered stale unless the event count grows at least this much

	lockExplainPrefill int64 = 0x5153455850461313 // "QSEXPF": prefill is single in the cluster
)

// explainPrefillSettings: Settings > Assistant > "Background preparation" (only the administrator changes it).
type explainPrefillSettings struct {
	Enabled     bool       `json:"enabled"`
	Engine      string     `json:"engine"`       // local (default) | active (enabled large model; Enterprise; if none, local)
	Kinds       []string   `json:"kinds"`        // empty = person activity kinds (activityKinds)
	MinSeverity string     `json:"min_severity"` // low | medium | high | critical
	MaxPerHour  int        `json:"max_per_hour"` // at most this many preparations per hour in the cluster
	MaxQueue    int        `json:"max_queue"`    // if MORE than this are waiting in the local queue the round is skipped
	RegrowPct   int        `json:"regrow_pct"`   // if the event count grows by this percentage it is recomputed
	Langs       []string   `json:"langs"`        // empty = notification language
	UpdatedBy   string     `json:"updated_by,omitempty"`
	UpdatedAt   *time.Time `json:"updated_at,omitempty"`
}

func defaultExplainPrefill() explainPrefillSettings {
	return explainPrefillSettings{Engine: "local", MinSeverity: "medium", MaxPerHour: 12, MaxQueue: 2, RegrowPct: 50}
}

// normalize: brings the fields within limits; for an invalid value returns a bilingual error (used only in PUT; silently corrected on read).
func (p *explainPrefillSettings) normalize() *Loc {
	var bad *Loc
	fail := func(tr, en string) {
		if bad == nil {
			l := L(tr, en)
			bad = &l
		}
	}
	p.Engine = strings.TrimSpace(p.Engine)
	if p.Engine == "" {
		p.Engine = "local"
	}
	if p.Engine != "local" && p.Engine != "active" {
		fail("motor 'local' ya da 'active' olmalı", "engine must be 'local' or 'active'")
		p.Engine = "local"
	}
	if p.MinSeverity == "" {
		p.MinSeverity = "medium"
	}
	if severityRank(p.MinSeverity) == 0 {
		fail("geçersiz önem düzeyi (low, medium, high, critical)", "invalid severity (low, medium, high, critical)")
		p.MinSeverity = "medium"
	}
	if p.MaxPerHour < 1 || p.MaxPerHour > 120 {
		fail("saatlik sınır 1–120 olmalı", "the hourly cap must be 1–120")
		p.MaxPerHour = min(max(p.MaxPerHour, 1), 120)
	}
	if p.MaxQueue < 0 || p.MaxQueue > localQueueMax {
		fail(fmt.Sprintf("kuyruk eşiği 0–%d olmalı", localQueueMax), fmt.Sprintf("the queue threshold must be 0–%d", localQueueMax))
		p.MaxQueue = min(max(p.MaxQueue, 0), localQueueMax)
	}
	if p.RegrowPct < 10 || p.RegrowPct > 1000 {
		fail("yeniden hesaplama eşiği %10–%1000 olmalı", "the recompute threshold must be 10–1000 %")
		p.RegrowPct = min(max(p.RegrowPct, 10), 1000)
	}
	kinds := p.Kinds[:0:0]
	for _, k := range p.Kinds {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, ok := explainTemplates[k]; !ok {
			fail("bilinmeyen alarm türü: "+trunc(k, 40), "unknown alert kind: "+trunc(k, 40))
			continue
		}
		kinds = append(kinds, k)
	}
	p.Kinds = kinds
	langs := p.Langs[:0:0]
	for _, l := range p.Langs {
		switch l {
		case "tr", "en":
			if !containsStr(langs, l) {
				langs = append(langs, l)
			}
		default:
			fail("dil 'tr' ya da 'en' olmalı", "language must be 'tr' or 'en'")
		}
	}
	p.Langs = langs
	return bad
}

// matches: whether the alarm enters prefill with this setting (not a test alarm, a closed alarm, or outside the severity/type).
func (p explainPrefillSettings) matches(kind, severity string) bool {
	if severityRank(severity) < severityRank(p.MinSeverity) {
		return false
	}
	if len(p.Kinds) == 0 {
		return activityKinds[kind]
	}
	return containsStr(p.Kinds, kind)
}

// stale: whether the stored explanation (based on the basis event count) is stale relative to the alarm's current event count.
func explainStale(basis, now int64, pct int) bool {
	if now <= basis {
		return false
	}
	grow := basis * int64(pct) / 100
	if grow < explainStaleMinDelta {
		grow = explainStaleMinDelta
	}
	return now-basis >= grow
}

type explainPrefillService struct {
	a       *Assurance
	mu      sync.Mutex
	started bool
	running bool
	failed  map[string]time.Time // alarm|language -> not retried until this time (the model fell back to rule-based)
	wake    chan struct{}
	last    explainPrefillStatus
}

// explainPrefillStatus: the summary of the last round (in the GET response; in memory per node).
type explainPrefillStatus struct {
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
	Prepared  int        `json:"prepared_last_run"`
	Skipped   string     `json:"skipped,omitempty"` // "" | cap | queue | no_assistant | disabled
	Error     string     `json:"error,omitempty"`
}

func newExplainPrefill(a *Assurance) *explainPrefillService {
	return &explainPrefillService{a: a, failed: map[string]time.Time{}, wake: make(chan struct{}, 1)}
}

func (s *explainPrefillService) db() *sql.DB {
	if s == nil || s.a == nil || s.a.GM == nil {
		return nil
	}
	return s.a.pg()
}

// Settings: the saved setting (if none, the default, OFF).
func (s *explainPrefillService) Settings(ctx context.Context) explainPrefillSettings {
	out := defaultExplainPrefill()
	db := s.db()
	if db == nil {
		return out
	}
	var raw []byte
	var at time.Time
	if err := db.QueryRowContext(ctx, `SELECT value, updated_at FROM system_settings WHERE key = $1`, explainPrefillSettingKey).Scan(&raw, &at); err != nil {
		return out
	}
	if json.Unmarshal(raw, &out) != nil {
		return defaultExplainPrefill()
	}
	_ = out.normalize()
	at = at.UTC()
	out.UpdatedAt = &at
	return out
}

func (s *explainPrefillService) save(ctx context.Context, p explainPrefillSettings, by string) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	p.UpdatedBy, p.UpdatedAt = by, nil
	raw, _ := json.Marshal(p)
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, explainPrefillSettingKey, string(raw))
	return err
}

// langs: the languages to prepare (the notification language if the setting is empty).
func (s *explainPrefillService) langs(ctx context.Context, p explainPrefillSettings) []string {
	if len(p.Langs) > 0 {
		return p.Langs
	}
	if s.a != nil && s.a.Notify != nil && s.a.Notify.language(ctx) == notify.LangEN {
		return []string{"en"}
	}
	return []string{"tr"}
}

// ---- persistent store ----

func explainStoreKey(alertID int64, lang string) string {
	return explainStorePrefix + strconv.FormatInt(alertID, 10) + "/" + lang
}

// explainStore: writes the explanation persistently (text fields are cleaned with agentScrub; the person field is never stored).
func (a *Assurance) explainStore(ctx context.Context, al Alert, lang string, v alertExplanation) {
	db := a.pg()
	if db == nil || v.Mode != "ai" {
		return
	}
	v.Person, v.Cached, v.Note = nil, false, nil
	v.Basis = al.EventCount
	v.Summary = agentScrub(v.Summary, dataSmart)
	v.WhyItMatters = agentScrub(v.WhyItMatters, dataSmart)
	steps := make([]string, len(v.NextSteps))
	for i, st := range v.NextSteps {
		steps[i] = agentScrub(st, dataSmart)
	}
	v.NextSteps = steps
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := db.ExecContext(cctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, explainStoreKey(al.ID, lang), string(raw)); err != nil {
		log.Printf("[explain] could not store the explanation (alert %d): %v", al.ID, err)
	}
}

// explainLoad: the stored explanation (ok=false if none).
func (a *Assurance) explainLoad(ctx context.Context, alertID int64, lang string) (alertExplanation, bool) {
	db := a.pg()
	if db == nil {
		return alertExplanation{}, false
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, explainStoreKey(alertID, lang)).Scan(&raw); err != nil {
		return alertExplanation{}, false
	}
	var v alertExplanation
	if json.Unmarshal(raw, &v) != nil || v.AlertID != alertID {
		return alertExplanation{}, false
	}
	return v, true
}

// explainLookup: first node memory, then the persistent store (if not stale). If a persistent record is found it is also put in memory.
func (a *Assurance) explainLookup(ctx context.Context, al Alert, lang string) (alertExplanation, bool) {
	key := alertExplainKey(al, lang)
	if v, hit := alertExplainGet(key); hit {
		return v, true
	}
	v, ok := a.explainLoad(ctx, al.ID, lang)
	if !ok {
		return alertExplanation{}, false
	}
	pct := defaultExplainPrefill().RegrowPct
	if a.ExplainPrefill != nil {
		pct = a.ExplainPrefill.Settings(ctx).RegrowPct
	}
	if explainStale(v.Basis, al.EventCount, pct) {
		return alertExplanation{}, false
	}
	v.Cached = true
	return v, true
}

// prune: deletes old and surplus records.
func (s *explainPrefillService) prune(ctx context.Context) {
	db := s.db()
	if db == nil {
		return
	}
	_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key LIKE 'alert_explain/%' AND updated_at < NOW() - make_interval(secs => $1)`,
		explainStoreMaxAge.Seconds())
	_, _ = db.ExecContext(ctx, `DELETE FROM system_settings WHERE key IN (SELECT key FROM system_settings WHERE key LIKE 'alert_explain/%'
		ORDER BY updated_at DESC OFFSET $1)`, explainStoreMaxRows)
}

// preparedLastHour: the number of background preparations done in the cluster in the last hour (the hourly limit is applied from here). The counter is the timestamps of the last hour
// under the system_settings key 'alert_explain_prefill_runs' (recomputations are also counted; the round is on a single node in the cluster).
func (s *explainPrefillService) preparedLastHour(ctx context.Context) (int, error) {
	ts, err := s.runStamps(ctx)
	return len(ts), err
}

const explainPrefillRunsKey = "alert_explain_prefill_runs"

func (s *explainPrefillService) runStamps(ctx context.Context) ([]time.Time, error) {
	var raw []byte
	err := s.db().QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, explainPrefillRunsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []time.Time
	_ = json.Unmarshal(raw, &all)
	cut := time.Now().Add(-time.Hour)
	out := all[:0]
	for _, t := range all {
		if t.After(cut) {
			out = append(out, t)
		}
	}
	return out, nil
}

// noteRun: adds a preparation (every attempt in which a model call is made) to the counter.
func (s *explainPrefillService) noteRun(ctx context.Context) {
	ts, err := s.runStamps(ctx)
	if err != nil {
		return
	}
	ts = append(ts, time.Now().UTC())
	if len(ts) > 200 {
		ts = ts[len(ts)-200:]
	}
	raw, _ := json.Marshal(ts)
	_, _ = s.db().ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, explainPrefillRunsKey, string(raw))
}

// ---- loop ----

// Start: a loop on every node; the round is given to a single node in the cluster.
func (s *explainPrefillService) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	go func() {
		t := time.NewTicker(explainPrefillTick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-s.wake:
			}
			if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
				log.Printf("[explain] prefill round: %v", err)
			}
		}
	}()
}

// onAlert: when a new alarm is added the loop is woken without waiting (the work is done in the loop; the alarm engine is not held up).
func (s *explainPrefillService) onAlert(_ context.Context, _ AlertRule, al Alert) {
	if s == nil || al.Test {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

type prefillCandidate struct {
	al   Alert
	kind string
}

// Tick: one round. If off it does nothing (no model call, no query).
func (s *explainPrefillService) Tick(ctx context.Context) error {
	db := s.db()
	if db == nil {
		return nil
	}
	p := s.Settings(ctx)
	if !p.Enabled {
		s.setLast(explainPrefillStatus{Skipped: "disabled"})
		return nil
	}
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()
	release, ok, err := clusterTryLock(ctx, db, lockExplainPrefill)
	if err != nil || !ok {
		return err
	}
	defer release()
	s.prune(ctx)
	st := explainPrefillStatus{}
	defer func() { s.setLast(st) }()
	if s.a.Assistant == nil {
		st.Skipped = "no_assistant"
		return nil
	}
	cands, err := s.candidates(ctx, p)
	if err != nil {
		st.Error = err.Error()
		return err
	}
	langs := s.langs(ctx, p)
	for _, c := range cands {
		for _, lang := range langs {
			if st.Prepared >= explainPrefillPerTick || ctx.Err() != nil {
				return nil
			}
			if v, ok := s.a.explainLoad(ctx, c.al.ID, lang); ok && !explainStale(v.Basis, c.al.EventCount, p.RegrowPct) {
				continue
			}
			fk := strconv.FormatInt(c.al.ID, 10) + "|" + lang
			s.mu.Lock()
			until, failed := s.failed[fk]
			s.mu.Unlock()
			if failed && time.Now().Before(until) {
				continue
			}
			n, err := s.preparedLastHour(ctx)
			if err != nil {
				st.Error = err.Error()
				return err
			}
			if n >= p.MaxPerHour {
				st.Skipped = "cap"
				return nil
			}
			if (p.Engine == "local" || !s.externalReady(ctx)) && s.a.Assistant.lq.waiting() > p.MaxQueue {
				st.Skipped = "queue" // local queue is long: no preparation this round (user jobs and other background jobs first)
				return nil
			}
			s.noteRun(ctx) // a failed attempt is counted too: a model call was made
			if s.prepare(ctx, c, lang, p) {
				st.Prepared++
			} else {
				s.mu.Lock()
				s.failed[fk] = time.Now().Add(explainPrefillFailWait)
				s.mu.Unlock()
			}
		}
	}
	return nil
}

func (s *explainPrefillService) externalReady(ctx context.Context) bool {
	act, prov := s.a.Assistant.activeLLM(ctx)
	return act != nil && prov != nil && enterpriseOn()
}

func (s *explainPrefillService) setLast(st explainPrefillStatus) {
	now := time.Now().UTC()
	st.LastRunAt = &now
	s.mu.Lock()
	s.last = st
	s.mu.Unlock()
}

// candidates: open alarms seen in the last 24 hours that are not test alarms and match the setting (newest first, at most 50).
func (s *explainPrefillService) candidates(ctx context.Context, p explainPrefillSettings) ([]prefillCandidate, error) {
	cols := "a." + strings.ReplaceAll(strings.Join(strings.Fields(alertColumns), " "), ", ", ", a.")
	rows, err := s.db().QueryContext(ctx, `SELECT `+cols+`, COALESCE(r.kind, '') FROM alerts a LEFT JOIN alert_rules r ON r.id = a.rule_id
		WHERE a.test = FALSE AND a.status = 'open' AND a.last_seen > NOW() - INTERVAL '24 hours' ORDER BY a.last_seen DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []prefillCandidate
	for rows.Next() {
		var ruleKind string
		al, err := scanAlert(scanTail{rows, &ruleKind})
		if err != nil {
			return nil, err
		}
		kind := alertKindOf(al, ruleKind)
		if p.matches(kind, al.Severity) {
			out = append(out, prefillCandidate{al: al, kind: kind})
		}
	}
	return out, rows.Err()
}

// scanTail: reads extra column(s) after the columns of scanAlert.
type scanTail struct {
	rows  *sql.Rows
	extra *string
}

func (t scanTail) Scan(dest ...any) error { return t.rows.Scan(append(dest, t.extra)...) }

// prepare: computes and stores the explanation in the background for a single alarm/language. If the model is unavailable (rule-based result) it is not stored.
func (s *explainPrefillService) prepare(ctx context.Context, c prefillCandidate, lang string, p explainPrefillSettings) bool {
	rule, err := s.a.Alerts.GetRule(ctx, c.al.RuleID)
	if err != nil {
		rule = AlertRule{}
	}
	opts := explainOpts{background: true, localOnly: p.Engine != "active"}
	out, _ := s.a.explainAlertWith(ctx, c.al, rule, lang, "system:explain-prefill", opts)
	details := map[string]any{"alert_id": c.al.ID, "kind": c.kind, "lang": lang, "engine": p.Engine, "mode": out.Mode}
	if out.Model != nil {
		details["model_source"], details["model"] = out.Model.Source, out.Model.Model
	}
	outcome := "success"
	if out.Mode != "ai" {
		outcome = "failure"
	}
	s.a.auditEnqueue(AuditEvent{Category: AuditCatAccess, Action: "alert_explain_prefilled", Outcome: outcome, Severity: "info", Actor: "system",
		ActorRole: "system", AuthMethod: "system", TargetType: "alert", TargetID: strconv.FormatInt(c.al.ID, 10), Details: details})
	if out.Mode != "ai" {
		return false
	}
	out.Auto = true
	out.Basis = c.al.EventCount
	alertExplainPut(alertExplainKey(c.al, lang), out)
	s.a.explainStore(ctx, c.al, lang, out)
	return true
}

// ---- endpoints ----

type explainPrefillView struct {
	Settings       explainPrefillSettings `json:"settings"`
	Status         explainPrefillStatus   `json:"status"`
	PreparedHour   int                    `json:"prepared_last_hour"`
	ExternalActive bool                   `json:"external_active"`
	Kinds          []string               `json:"kinds"` // selectable alarm types
	DefaultKinds   []string               `json:"default_kinds"`
}

func (s *explainPrefillService) view(ctx context.Context) explainPrefillView {
	out := explainPrefillView{Settings: s.Settings(ctx)}
	s.mu.Lock()
	out.Status = s.last
	s.mu.Unlock()
	if s.db() != nil {
		out.PreparedHour, _ = s.preparedLastHour(ctx)
	}
	if s.a.Assistant != nil {
		out.ExternalActive = s.externalReady(ctx)
	}
	for k := range explainTemplates {
		out.Kinds = append(out.Kinds, k)
	}
	for k := range activityKinds {
		out.DefaultKinds = append(out.DefaultKinds, k)
	}
	sort.Strings(out.Kinds)
	sort.Strings(out.DefaultKinds)
	return out
}

// registerExplainPrefillRoutes: GET (readers) and PUT (administrator only) /api/v1/assurance/alerts/explain-prefill.
func (a *Assurance) registerExplainPrefillRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	s := a.ExplainPrefill
	mux.HandleFunc("GET /api/v1/assurance/alerts/explain-prefill", capabilities.RequireCapabilityFunc(reg, capabilities.CapAlerts, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
			return
		}
		writeJSON(w, http.StatusOK, s.view(r.Context()))
	}))
	mux.HandleFunc("PUT /api/v1/assurance/alerts/explain-prefill", capabilities.RequireCapabilityFunc(reg, capabilities.CapAlerts, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in explainPrefillSettings
		if !decodeJSON(w, r, &in) {
			return
		}
		if bad := in.normalize(); bad != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, *bad)
			return
		}
		if in.Engine == "active" && !enterpriseOn() {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("etkin büyük model Enterprise özelliğidir; yerel modeli seçin", "the large model is an Enterprise feature; choose the local model"))
			return
		}
		if err := s.save(r.Context(), in, u.Username); err != nil {
			if errors.Is(err, errNoDB) {
				writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
				return
			}
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		a.auditReq(r, AuditCatConfig, "alert_explain_prefill_changed", "success", "assistant_settings", "explain_prefill", map[string]any{
			"enabled": in.Enabled, "engine": in.Engine, "min_severity": in.MinSeverity, "kinds": in.Kinds, "max_per_hour": in.MaxPerHour,
			"max_queue": in.MaxQueue, "regrow_pct": in.RegrowPct, "langs": in.Langs})
		if in.Enabled {
			s.onAlert(r.Context(), AlertRule{}, Alert{})
		}
		writeJSON(w, http.StatusOK, s.view(r.Context()))
	}))
}
