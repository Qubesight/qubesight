// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"sort"

	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Guardium ignore suggestions: HTTP endpoints.
//
//   - Session endpoints (/api/v1/guardium/ignore/...): the UI and the mobile app. The writing endpoints require ActionReinstallPolicy (admin; analyst/DBA only with an explicit permission).
//   - Public endpoints (/api/v1/actions/...): the single-use token in the mail link is the credential. The preview makes no change; a change is made only
//     by the POST of the button on the confirmation page (mail scanners open links in advance). If the setting is "login required" these endpoints return the state
//     "login_required" and the confirmation page performs the same operation through the session endpoints (/api/v1/guardium/ignore/token/...).

func writeIgnoreError(w http.ResponseWriter, e *ignoreError) {
	body := map[string]any{"error": e.Message, "code": e.Code, "transient": e.Transient}
	if e.MessageEN != "" && e.MessageEN != e.Message {
		body["error_en"] = e.MessageEN
	}
	writeJSON(w, e.Status, body)
}

// ignoreWriter is the permission check for the writing endpoints: the roles that can reinstall the policy.
func (a *Assurance) ignoreWriter(w http.ResponseWriter, r *http.Request) (*auth.User, bool) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
		return nil, false
	}
	if err := auth.NewAuthorizer().CanAccess(u, auth.ActionReinstallPolicy); err != nil {
		writeJSONErrorLoc(w, http.StatusForbidden, locPrefix("bu işlem için yetkiniz yok: ", "you are not authorized for this operation: ", err))
		return u, false
	}
	if probing(r) { // role matrix probe: permission present -> 204 without running the handler
		w.WriteHeader(http.StatusNoContent)
		return u, false
	}
	return u, true
}

func (a *Assurance) ignoreActorOf(r *http.Request, u *auth.User, via string) ignoreActor {
	if via != ignoreViaMobile {
		via = ignoreViaUI
	}
	return ignoreActor{Name: u.Username, Role: string(u.Role), Via: via, IP: auth.ClientIP(r), Agent: r.UserAgent()}
}

func ignoreIDParam(r *http.Request) string { return strings.TrimSpace(r.PathValue("id")) }

// ignoreReader is the identity check for the reading endpoints: the roles that are logged in and other than the account manager (the middleware makes the same decision; this is defence in depth).
func (a *Assurance) ignoreReader(w http.ResponseWriter, r *http.Request) bool {
	_, ok := requireRole(w, r, auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor)
	return ok
}

// ---- summary ----

type ignorePolicyOption struct {
	Name       string   `json:"name"`
	Installed  bool     `json:"installed"`
	Appliances []string `json:"appliances"`
}

func ignoreModeOptions(set IgnoreSettings, sessionPolicy bool) []map[string]any {
	out := make([]map[string]any, 0, len(ignoreModes))
	for _, m := range ignoreModes {
		action, ok := set.actionFor(m.Mode, sessionPolicy)
		if !ok {
			continue // a level that has no counterpart in a session-level policy is not offered
		}
		out = append(out, map[string]any{"mode": m.Mode, "label": m.Label, "default_action": m.DefaultAction, "action": action, "group": set.groupDescFor(m.Mode, sessionPolicy), "rule": set.ruleDesc(m.Mode)})
	}
	return out
}

// ignoreSessionPolicyCached: whether the policy is session-level according to the synchronised list (only for display; apply reads the level live from Guardium).
func (a *Assurance) ignoreSessionPolicyCached(ctx context.Context, policy string) bool {
	if a == nil || a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil || strings.TrimSpace(policy) == "" {
		return false
	}
	var level string
	_ = a.GM.Repo.Conn.QueryRow(ctx, `SELECT policy_level FROM guardium_policies FINAL WHERE policy_name = ? LIMIT 1`, policy).Scan(&level)
	return isSessionPolicyLevel(level)
}

func (a *Assurance) ignorePolicyOptions(ctx context.Context) []ignorePolicyOption {
	out := []ignorePolicyOption{}
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		return out
	}
	rows, err := a.GM.Repo.Conn.Query(ctx, `SELECT policy_name, is_installed, installed_appliances FROM guardium_policies FINAL ORDER BY is_installed DESC, policy_name LIMIT 500`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var o ignorePolicyOption
		var inst uint8
		if rows.Scan(&o.Name, &inst, &o.Appliances) == nil {
			o.Installed = inst == 1
			if o.Appliances == nil {
				o.Appliances = []string{}
			}
			out = append(out, o)
		}
	}
	return out
}

// ignoreDetectorStatus is the state of the "excessive activity" alarm rule.
func (a *Assurance) ignoreDetectorStatus(ctx context.Context) map[string]any {
	rule, err := a.Alerts.GetRule(ctx, "guardium-excessive-activity")
	if err != nil {
		return map[string]any{"exists": false}
	}
	return map[string]any{"exists": true, "id": rule.ID, "enabled": rule.Enabled, "channel_ids": rule.ChannelIDs, "params": rule.Params, "severity": rule.Severity}
}

func (a *Assurance) ignoreEmailChannels(ctx context.Context) int {
	chans, err := a.Notify.ListChannels(ctx)
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range chans {
		if c.Enabled && c.Type == ChanSMTP {
			n++
		}
	}
	// The rule's own e-mail recipients (with the server in Settings -> General) also receive the action-link mail.
	if rule, err := a.Alerts.GetRule(ctx, "guardium-excessive-activity"); err == nil && len(rule.MailRecipients) > 0 {
		if _, merr := a.Notify.generalSMTP(ctx); merr == nil {
			n++
		}
	}
	return n
}

// ---- suggestions ----

type ignoreManualRequest struct {
	Tuple IgnoreTuple `json:"tuple"`
	Mode  string      `json:"mode"`
	Via   string      `json:"via"`
}

type ignoreApplyBody struct {
	Mode string `json:"mode"`
	TTL  *int   `json:"ttl_days"`
	Note string `json:"note"`
	Ack  bool   `json:"acknowledge_review"`
	Via  string `json:"via"`
}

type ignoreDeclineBody struct {
	SnoozeDays int    `json:"snooze_days"`
	Note       string `json:"note"`
	Via        string `json:"via"`
}

func (a *Assurance) handleIgnoreProposalDecline(w http.ResponseWriter, r *http.Request) {
	u, ok := a.ignoreWriter(w, r)
	if !ok {
		return
	}
	var in ignoreDeclineBody
	if !decodeJSON(w, r, &in) {
		return
	}
	p, e := a.Ignore.Decline(r.Context(), ignoreIDParam(r), a.ignoreActorOf(r, u, in.Via), in.Note, in.SnoozeDays)
	if e != nil {
		writeIgnoreError(w, e)
		return
	}
	auth.SuppressRequestAudit(r) // guardium_ignore_declined (target guardium_ignore_proposal) is the record of this request
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p})
}

type ignoreLinkBody struct {
	Action string `json:"action"`
	Via    string `json:"via"`
}

// ---- ignore girdileri ----

type ignoreRevertBody struct {
	Note string `json:"note"`
	Via  string `json:"via"`
}

// ---- ayarlar ----

func (a *Assurance) handleIgnoreSettingsPut(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	// So that a partial update is safe: the request is decoded ON TOP of the existing settings (a field that is not sent is not reset to its default; e.g. {"enabled":false} only turns the switch off).
	before, err := a.Ignore.store.settings(r.Context())
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("mevcut ayarlar okunamadı: ", "current settings could not be read: ", err))
		return
	}
	in := before
	in.ActionNames = make(map[string]string, len(before.ActionNames))
	for k, v := range before.ActionNames {
		in.ActionNames[k] = v
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	set, err := in.validate()
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	// Group and rule names are independent of the policy: if the policy is changed while live ignores exist, rules tied to the same group arise in two policies and the rollback may leave one tied to an empty
	// group. The existing ignores must be rolled back first.
	if strings.TrimSpace(before.PolicyName) != "" && set.PolicyName != before.PolicyName {
		live, lerr := a.Ignore.store.rules(r.Context(), []string{ignoreRuleActive, ignoreRuleApplying, ignoreRuleRevertFailed}, 1)
		if lerr != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("etkin ignore kayıtları okunamadı: ", "active ignore records could not be read: ", lerr))
			return
		}
		if len(live) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "etkin (ya da geri alınamamış) ignore kayıtları varken politika değiştirilemez: önce hepsini geri alın",
				"error_en": "the policy cannot be changed while there are active (or not yet rolled back) ignore records: roll them all back first", "code": "policy_in_use", "transient": false})
			return
		}
	}
	if err := a.Ignore.store.saveSettings(r.Context(), set, u.Username); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("ayarlar kaydedilemedi: ", "settings could not be saved: ", err))
		return
	}
	a.auditReq(r, AuditCatConfig, "guardium_ignore_settings_changed", "success", "guardium_ignore_settings", "1", map[string]any{
		"enabled_before": before.Enabled, "enabled": set.Enabled, "policy": set.PolicyName, "changes": diffIgnoreSettings(before, set)})
	writeJSON(w, http.StatusOK, map[string]any{"settings": set})
}

// diffIgnoreSettings lists the changed settings as old -> new (for the audit record: who changed what).
func diffIgnoreSettings(before, after IgnoreSettings) map[string]any {
	toMap := func(v IgnoreSettings) map[string]any {
		raw, _ := json.Marshal(v)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	b, af := toMap(before), toMap(after)
	out := map[string]any{}
	keys := make([]string, 0, len(af))
	for k := range af {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !reflect.DeepEqual(b[k], af[k]) {
			out[k] = map[string]any{"from": b[k], "to": af[k]}
		}
	}
	return out
}

// ---- preflight and dry run ----

type ignoreDryRunBody struct {
	Params map[string]any `json:"params"`
	Limit  int            `json:"limit"`
}

// ---- action link (token) ----

type actionModeChoice struct {
	Mode   string `json:"mode"`
	Label  Loc    `json:"label"`
	Action string `json:"action"`
	Group  string `json:"group"`
	Rule   string `json:"rule"`
}

// publicTuple / publicProposalView / publicRuleView: the views the public (mail link) endpoints return. Only the fields the confirmation page shows; internal detail
// (the last error, the apply log, alarm/record ids, deciders, collector and appliance addresses) is not returned so that it does not leak to someone who obtains the token.
type publicTuple struct {
	DBUser        string `json:"db_user"`
	SourceProgram string `json:"source_program"`
	ClientIP      string `json:"client_ip"`
	ServerIP      string `json:"server_ip,omitempty"`
	ServiceName   string `json:"service_name,omitempty"`
}

type publicDisk struct {
	Host      string   `json:"host"`
	VarPct    *float64 `json:"var_percent,omitempty"`
	RootPct   *float64 `json:"root_percent,omitempty"`
	GrowthPts *float64 `json:"var_growth_points_24h,omitempty"`
}

type publicEvidence struct {
	WindowHours      int          `json:"window_hours,omitempty"`
	RecentEvents     float64      `json:"recent_events,omitempty"`
	RecentPerHour    float64      `json:"recent_per_hour,omitempty"`
	BaselineAvg      float64      `json:"baseline_avg_per_active_hour,omitempty"`
	BaselinePeak     float64      `json:"baseline_peak_per_hour,omitempty"`
	BaselineActiveHr float64      `json:"baseline_active_hours,omitempty"`
	Ratio            float64      `json:"ratio,omitempty"`
	SharePercent     float64      `json:"share_percent,omitempty"`
	NewTuple         bool         `json:"new_tuple,omitempty"`
	Disks            []publicDisk `json:"disks,omitempty"`
}

type publicProposalView struct {
	ID       string         `json:"id"`
	Status   string         `json:"status"`
	Mode     string         `json:"mode"`
	Tuple    publicTuple    `json:"tuple"`
	Evidence publicEvidence `json:"evidence"`
}

type publicRuleView struct {
	Status     string     `json:"status"`
	Mode       string     `json:"mode"`
	Member     string     `json:"member"`
	ActionName string     `json:"action_name"`
	PolicyName string     `json:"policy_name"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

func evidenceNum(e map[string]any, k string) float64 {
	switch v := e[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case uint64:
		return float64(v)
	}
	return 0
}

func publicProposalOf(p IgnoreProposal) *publicProposalView {
	n := p.Tuple.normalized()
	ev := publicEvidence{
		WindowHours: int(evidenceNum(p.Evidence, "window_hours")), RecentEvents: evidenceNum(p.Evidence, "recent_events"), RecentPerHour: evidenceNum(p.Evidence, "recent_per_hour"),
		BaselineAvg: evidenceNum(p.Evidence, "baseline_avg_per_active_hour"), BaselinePeak: evidenceNum(p.Evidence, "baseline_peak_per_hour"),
		BaselineActiveHr: evidenceNum(p.Evidence, "baseline_active_hours"), Ratio: evidenceNum(p.Evidence, "ratio"), SharePercent: evidenceNum(p.Evidence, "share_percent"),
	}
	ev.NewTuple, _ = p.Evidence["new_tuple"].(bool)
	// The disk information goes through a JSON round trip between versions: it is read as map[string]any inside []any.
	if raw, err := json.Marshal(p.Evidence["disks"]); err == nil {
		var disks []diskPoint
		if json.Unmarshal(raw, &disks) == nil {
			for _, d := range disks {
				ev.Disks = append(ev.Disks, publicDisk{Host: d.Host, VarPct: d.VarPct, RootPct: d.RootPct, GrowthPts: d.GrowthPts})
			}
		}
	}
	return &publicProposalView{ID: p.ID, Status: p.Status, Mode: p.Mode, Tuple: publicTuple{DBUser: n.DBUser, SourceProgram: n.SourceProgram, ClientIP: n.ClientIP, ServerIP: n.ServerIP, ServiceName: n.ServiceName}, Evidence: ev}
}

func publicRuleOf(r IgnoreRule) *publicRuleView {
	return &publicRuleView{Status: r.Status, Mode: r.Mode, Member: r.Member, ActionName: r.ActionName, PolicyName: r.PolicyName, ExpiresAt: r.ExpiresAt}
}

// tokenTTLChoices returns the ignore durations (days) selectable by the link and the default: an ignore that is PERMANENT (0) or longer than 90 days cannot be written with a mail link
// (a permanent ignore is given only by a logged-in user). If the default in the setting exceeds 90 or is permanent it is reduced to 90.
func tokenTTLChoices(set IgnoreSettings) (def int, choices []int) {
	def = set.DefaultTTLDays
	if def < 1 || def > 90 {
		def = 90
	}
	choices = []int{1, 7, 30, 90}
	found := false
	for _, c := range choices {
		if c == def {
			found = true
		}
	}
	if !found {
		choices = append(choices, def)
		sort.Ints(choices)
	}
	return def, choices
}

type actionPreview struct {
	State        string              `json:"state"` // ok | invalid | expired | used | revoked | decided | disabled | review_required | login_required
	Message      string              `json:"message,omitempty"`
	MessageEN    string              `json:"message_en,omitempty"`
	Action       string              `json:"action,omitempty"`
	Status       string              `json:"status,omitempty"` // state=decided: the suggestion's state
	Proposal     *publicProposalView `json:"proposal,omitempty"`
	Modes        []actionModeChoice  `json:"modes,omitempty"`
	DefaultMode  string              `json:"default_mode,omitempty"`
	DefaultTTL   int                 `json:"default_ttl_days"`
	TTLChoices   []int               `json:"ttl_choices,omitempty"`
	Policy       string              `json:"policy,omitempty"`
	ExpiresAt    *time.Time          `json:"expires_at,omitempty"`
	RequireLogin bool                `json:"require_login"`
	MemberSample string              `json:"member_example,omitempty"`
	// Targets (noise management): the targets selectable by this link (guardium, qubesight) and the suggested choice; the QubeSight side's per-minute limit.
	Targets        []string `json:"targets,omitempty"`
	DefaultTargets []string `json:"default_targets,omitempty"`
	KeepPerMinute  int      `json:"keep_per_minute,omitempty"`
}

// previewToken computes everything the token can show (makes no change, does not consume the token).
func (s *IgnoreService) previewToken(ctx context.Context, token string, authed bool) (actionPreview, ignoreToken) {
	out := actionPreview{State: "invalid"}
	if !validTokenShape(token) {
		return out, ignoreToken{}
	}
	tk, st, err := s.store.lookupToken(ctx, token)
	if err != nil {
		out.State, out.Message, out.MessageEN = "invalid", "bağlantı doğrulanamadı", "the link could not be verified"
		return out, tk
	}
	if st != tokenOK {
		out.State = string(st)
		return out, tk
	}
	set, serr := s.store.settings(ctx)
	if serr != nil {
		// If the settings cannot be read it does NOT fall back to the defaults (login required = off): an unknown state is not counted as "allowed".
		out.State, out.Message, out.MessageEN = "error", "ayarlar okunamadı", "settings could not be read"
		return out, tk
	}
	// The mail link alone is not enough: no detail of the suggestion is shown to a caller without a session, and approval also asks for a session
	// (a product rule: no operation is performed without authentication). The old "login required" setting is now always counted as on.
	out.Action, out.RequireLogin = tk.Action, true
	exp := tk.ExpiresAt
	out.ExpiresAt = &exp
	if !authed {
		out.State = "login_required"
		return out, tk
	}
	p, err := s.store.proposal(ctx, tk.ProposalID)
	if err != nil {
		out.State = "invalid"
		return out, tk
	}
	if p.Status != ignoreStatusPending {
		out.State, out.Status = "decided", p.Status
		return out, tk
	}
	// Available targets: Guardium only when there is an integration AND the ignore feature is on, QubeSight when it is not turned off in the settings.
	available, def := s.noiseTargetsFor(ctx, set)
	if !set.Enabled {
		available = removeTarget(available, noiseTargetGuardium)
		def = removeTarget(def, noiseTargetGuardium)
		if len(def) == 0 && len(available) > 0 {
			def = []string{available[0]}
		}
	}
	if len(available) == 0 && tk.Action == ignoreActionIgnore {
		out.State = "disabled"
		return out, tk
	}
	// A suggestion that needs review is neither ignored nor declined by link (declining would also silence the bucket for days): it is decided with a session in QubeSight. The decision is made NOT from the saved marker but
	// from the current settings (the protected-user pattern may have changed later); a bucket that cannot be applied by any path cannot be applied by link either.
	// If there is no Guardium target (QubeSight summarisation only) the review gate is the bucket's scope (qsReviewReasons): violation/sensitive access rows are not folded anyway.
	reviewNeeded := set.reviewNeeded(p)
	if !hasTarget(available, noiseTargetGuardium) {
		reviewNeeded = len(qsReviewReasons(checkTuple(p.Tuple, set.protectedRe(), set.MemberSeparator))) > 0
	}
	if reviewNeeded || (tk.Action == ignoreActionIgnore && checkTuple(p.Tuple, set.protectedRe(), set.MemberSeparator).blocked()) {
		out.State = "review_required"
		return out, tk
	}
	out.State = "ok"
	out.Targets, out.DefaultTargets, out.KeepPerMinute = available, def, set.QSKeepPerMinute
	if pt := s.store.proposalTargets(ctx, []string{p.ID})[p.ID]; len(pt.Targets) > 0 {
		var pre []string
		for _, t := range pt.Targets {
			if hasTarget(available, t) {
				pre = append(pre, t)
			}
		}
		if len(pre) > 0 {
			out.DefaultTargets = pre
		}
	}
	out.Proposal = publicProposalOf(p)
	out.DefaultTTL, out.TTLChoices = tokenTTLChoices(set)
	out.DefaultMode, out.Policy = firstNonEmpty(p.Mode, set.DefaultMode), set.PolicyName
	out.MemberSample = p.Tuple.member(set.MemberSeparator)
	sessionPolicy := s.a.ignoreSessionPolicyCached(ctx, set.PolicyName)
	for _, m := range ignoreModes {
		action, ok := set.actionFor(m.Mode, sessionPolicy)
		if !ok {
			continue
		}
		out.Modes = append(out.Modes, actionModeChoice{Mode: m.Mode, Label: m.Label, Action: action, Group: set.groupDescFor(m.Mode, sessionPolicy), Rule: set.ruleDesc(m.Mode)})
	}
	return out, tk
}

type actionConfirmBody struct {
	Token string `json:"token"`
	Mode  string `json:"mode"`
	TTL   *int   `json:"ttl_days"`
	Note  string `json:"note"`
	// Targets: guardium | qubesight (empty: the suggested choice in the preview); only the targets the preview offered are accepted.
	Targets []string `json:"targets"`
}

func removeTarget(ts []string, t string) []string {
	out := []string{}
	for _, x := range ts {
		if x != t {
			out = append(out, x)
		}
	}
	return out
}

// publicErrorMessage is the error text shown to a caller without a session (mail link): internal detail (the Guardium error message, appliance names, database error) does not leak;
// the detail is in the audit record and the server log. The full text is shown to a logged-in user.
func publicErrorMessage(e *ignoreError) Loc {
	switch e.Code {
	case "guardium_failed":
		return L("Guardium'a şu anda yazılamadı. Birkaç dakika sonra aynı bağlantıdan yeniden deneyin; sürerse QubeSight yöneticisine başvurun.",
			"Guardium cannot be written right now. Try again from the same link in a few minutes; if it persists, contact the QubeSight administrator.")
	case "store":
		return L("İşlem şu anda tamamlanamadı. Birkaç dakika sonra aynı bağlantıdan yeniden deneyin.",
			"The operation could not be completed right now. Try again from the same link in a few minutes.")
	case "no_installed_appliance":
		return L("Ignore şu anda uygulanamıyor (Guardium politika yapılandırması). QubeSight yöneticisine başvurun.",
			"Ignore cannot be applied right now (Guardium policy configuration). Contact the QubeSight administrator.")
	}
	return L(e.Message, e.MessageEN)
}

// confirmToken consumes the token and executes the action. If sessionUser is not nil the action is done in the name of the logged-in user.
func (a *Assurance) confirmToken(r *http.Request, in actionConfirmBody, sessionUser *auth.User) (int, map[string]any) {
	s := a.Ignore
	ctx := r.Context()
	prev, tk := s.previewToken(ctx, strings.TrimSpace(in.Token), sessionUser != nil)
	actor := ignoreActor{Via: ignoreViaMail, IP: auth.ClientIP(r), Agent: r.UserAgent()}
	if sessionUser != nil {
		actor.Name, actor.Role = sessionUser.Username, string(sessionUser.Role)
	}
	if prev.State != "ok" {
		// Invalid (nonexistent / corrupt) tokens are not written to the audit record: a random guessing attack must not bloat the audit record. A token that exists but cannot be used is written.
		if prev.State != "login_required" && prev.State != "invalid" {
			s.audit(ignoreActor{Name: "mail-bağlantısı", Via: ignoreViaMail, IP: actor.IP, Agent: actor.Agent}, "guardium_ignore_token_rejected", "failure", "guardium_ignore_token", tk.ID, map[string]any{"state": prev.State})
		}
		code := http.StatusOK
		if prev.State == "login_required" {
			code = http.StatusUnauthorized
		}
		return code, map[string]any{"state": prev.State, "status": prev.Status, "message": prev.Message, "message_en": prev.MessageEN}
	}
	// The duration can only be one of the offered choices (verified without consuming the token).
	ttl, choices := prev.DefaultTTL, prev.TTLChoices
	if in.TTL != nil {
		ttl = *in.TTL
		allowed := false
		for _, c := range choices {
			if c == ttl {
				allowed = true
			}
		}
		if !allowed {
			return http.StatusBadRequest, map[string]any{"state": "error", "code": "bad_ttl", "message": "geçersiz süre seçimi", "message_en": "invalid duration choice", "transient": false}
		}
	}
	targets := prev.DefaultTargets
	if len(in.Targets) > 0 {
		targets = normalizeTargetList(in.Targets)
		for _, t := range targets {
			if !hasTarget(prev.Targets, t) {
				return http.StatusBadRequest, map[string]any{"state": "error", "code": "bad_target", "message": "geçersiz hedef seçimi", "message_en": "invalid target choice", "transient": false}
			}
		}
		if len(targets) == 0 {
			return http.StatusBadRequest, map[string]any{"state": "error", "code": "bad_target", "message": "geçersiz hedef seçimi", "message_en": "invalid target choice", "transient": false}
		}
	}
	if sessionUser == nil {
		actor.Name, actor.Role = "mail-bağlantısı:"+tk.ID, "mail_link"
	}
	consumed, err := s.store.consumeToken(ctx, tk.ID, actor.IP, actor.Agent)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"state": "error", "message": "bağlantı tüketilemedi", "message_en": "the link could not be consumed"}
	}
	if !consumed {
		return http.StatusOK, map[string]any{"state": "used"}
	}
	var e *ignoreError
	result := map[string]any{"state": "done", "action": tk.Action}
	switch tk.Action {
	case ignoreActionIgnore:
		var res NoiseApplyResult
		res, e = s.ApplyTargets(ctx, tk.ProposalID, NoiseApplyRequest{IgnoreApplyRequest: IgnoreApplyRequest{Mode: in.Mode, TTL: &ttl, Note: firstNonEmpty(in.Note, "posta bağlantısından"), Actor: actor},
			Targets: targets})
		if e == nil {
			result["proposal"], result["targets"] = publicProposalOf(res.Proposal), res.Targets
			if res.Rule != nil {
				result["rule"] = publicRuleOf(*res.Rule)
			}
			if res.QSRule != nil {
				result["qs_rule"] = map[string]any{"id": res.QSRule.ID, "keep_per_minute": res.QSRule.KeepPerMinute, "expires_at": res.QSRule.ExpiresAt, "status": res.QSRule.Status}
			}
			if res.Warning != "" {
				result["warning"], result["warning_en"] = res.Warning, res.WarningEN
			}
		}
	case ignoreActionDismiss:
		var p IgnoreProposal
		p, e = s.Decline(ctx, tk.ProposalID, actor, firstNonEmpty(in.Note, "posta bağlantısından"), 0)
		if e == nil {
			result["proposal"] = publicProposalOf(p)
		}
	}
	if e != nil {
		// The token is given back only on a TEMPORARY error (the user can retry from the same link). On a permanent error (decided, no permission, invalid choice...) the token stays used up.
		if e.Transient {
			_ = s.store.unconsumeToken(ctx, tk.ID)
		}
		msg := L(e.Message, e.MessageEN)
		if sessionUser == nil {
			msg = publicErrorMessage(e)
		}
		return e.Status, map[string]any{"state": "error", "code": e.Code, "message": msg.TR, "message_en": msg.EN, "transient": e.Transient}
	}
	return http.StatusOK, result
}

// Session equivalents: in "login required" mode the confirmation page calls these (the middleware verifies the session and CSRF).

func (a *Assurance) handleActionPreviewAuthed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := auth.UserFromContext(r.Context())
	if !ok || u == nil {
		writeJSONErrorLoc(w, http.StatusUnauthorized, L("kimlik doğrulaması gerekli", "authentication required"))
		return
	}
	out, _ := a.Ignore.previewToken(r.Context(), strings.TrimSpace(r.URL.Query().Get("token")), true)
	writeJSON(w, http.StatusOK, out)
}

func (a *Assurance) handleActionConfirmAuthed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := a.ignoreWriter(w, r)
	if !ok {
		return
	}
	var in actionConfirmBody
	if !decodeJSON(w, r, &in) {
		return
	}
	code, body := a.confirmToken(r, in, u)
	writeJSON(w, code, body)
}
