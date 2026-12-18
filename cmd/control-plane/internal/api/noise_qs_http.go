// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// Noise management (shared by Guardium + QubeSight) HTTP endpoints: /api/v1/noise/... Opened with the Pipeline gate (policies), no Guardium licence/integration
// needed; the Guardium target is offered and applied only while Guardium is available. Read endpoints are for admin/analyst/DBA/auditor, write endpoints for the roles that can
// reload the policy (admin) (the same gates as the Guardium ignore endpoints). Every write goes to the audit record.

func (a *Assurance) registerNoiseRoutes(mux *http.ServeMux, cap func(capabilities.CapabilityID, http.HandlerFunc) http.HandlerFunc) {
	pc := capabilities.CapPolicies
	mux.HandleFunc("GET /api/v1/noise/overview", cap(pc, a.handleNoiseOverview))
	mux.HandleFunc("PUT /api/v1/noise/settings", cap(pc, a.handleIgnoreSettingsPut))
	mux.HandleFunc("POST /api/v1/noise/proposals/{id}/apply", cap(pc, a.handleNoiseProposalApply))
	mux.HandleFunc("POST /api/v1/noise/proposals/{id}/decline", cap(pc, a.handleIgnoreProposalDecline))
	mux.HandleFunc("POST /api/v1/noise/manual", cap(pc, a.handleNoiseManual))
	mux.HandleFunc("GET /api/v1/noise/qs-rules", cap(pc, a.handleNoiseQSRules))
	mux.HandleFunc("POST /api/v1/noise/qs-rules/{id}/end", cap(pc, a.handleNoiseQSRuleEnd))
	mux.HandleFunc("GET /api/v1/noise/summaries", cap(pc, a.handleNoiseSummaries))
	// Approval page of the mail link (with session): the target selection (Guardium / QubeSight / both) is made here.
	mux.HandleFunc("GET /api/v1/noise/token/preview", cap(pc, a.handleActionPreviewAuthed))
	mux.HandleFunc("POST /api/v1/noise/token/confirm", cap(pc, a.handleActionConfirmAuthed))
}

// handleNoiseOverview: the screen's single request - settings, available targets, proposals, Guardium ignore records (if any), QubeSight summarization rules
// (with their statistics) and the detector status.
func (a *Assurance) handleNoiseOverview(w http.ResponseWriter, r *http.Request) {
	if !a.ignoreReader(w, r) {
		return
	}
	ctx := r.Context()
	s := a.Ignore
	set, err := s.store.settings(ctx)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("ayarlar okunamadı: ", "settings could not be read: ", err))
		return
	}
	available, def := s.noiseTargetsFor(ctx, set)
	guardium := hasTarget(available, noiseTargetGuardium)
	counts, _ := s.store.counts(ctx)
	pending, _ := s.store.proposals(ctx, []string{ignoreStatusPending, ignoreStatusApplying}, 100)
	recent, _ := s.store.proposals(ctx, []string{ignoreStatusApplied, ignoreStatusDeclined, ignoreStatusClosed, ignoreStatusFailed}, 30)
	ids := make([]string, 0, len(pending)+len(recent))
	for _, p := range append(append([]IgnoreProposal{}, pending...), recent...) {
		ids = append(ids, p.ID)
	}
	qsActive, _ := s.store.qsRules(ctx, []string{qsRuleActive}, 200)
	qsPast, _ := s.store.qsRules(ctx, []string{qsRuleEnded, qsRuleExpired}, 50)
	all := append(append([]QSNoiseRule{}, qsActive...), qsPast...)
	a.qsRuleStats(ctx, all)
	out := map[string]any{
		"settings": set, "counts": counts, "pending": pending, "recent": recent, "proposal_targets": s.store.proposalTargets(ctx, ids),
		"targets_available": available, "default_targets": def, "guardium_available": guardium,
		"qs_rules": all, "burst": a.noiseBurstStatus(ctx, set),
		"public_url_configured": s.baseURL(set) != "", "public_url": s.baseURL(set), "email_channels": a.ignoreEmailChannels(ctx),
	}
	if guardium {
		rules, _ := s.store.rules(ctx, nil, 100)
		out["rules"] = rules
		out["modes"] = ignoreModeOptions(set, a.ignoreSessionPolicyCached(ctx, set.PolicyName))
		out["policies"] = a.ignorePolicyOptions(ctx)
		out["detector"] = a.ignoreDetectorStatus(ctx)
	} else {
		out["rules"] = []IgnoreRule{}
	}
	writeJSON(w, http.StatusOK, out)
}

// noiseBurstStatus: the status of the sudden burst detector (alarm rule noise-burst).
func (a *Assurance) noiseBurstStatus(ctx context.Context, set IgnoreSettings) map[string]any {
	st := map[string]any{"enabled": !set.BurstDisabled, "trigger": set.QSTrigger, "rule_enabled": false}
	if a.Alerts == nil {
		return st
	}
	if rule, err := a.Alerts.GetRule(ctx, "noise-burst"); err == nil {
		st["rule_enabled"] = rule.Enabled
		st["rule_id"] = rule.ID
		st["mail_recipients"] = len(rule.MailRecipients)
		st["channels"] = len(rule.ChannelIDs)
	}
	return st
}

type noiseApplyBody struct {
	Targets       []string `json:"targets"`
	Mode          string   `json:"mode"`
	TTL           *int     `json:"ttl_days"`
	QSTTLHours    *int     `json:"qs_ttl_hours"`
	KeepPerMinute *int     `json:"keep_per_minute"`
	Note          string   `json:"note"`
	Ack           bool     `json:"acknowledge_review"`
	Via           string   `json:"via"`
}

func (a *Assurance) handleNoiseProposalApply(w http.ResponseWriter, r *http.Request) {
	u, ok := a.ignoreWriter(w, r)
	if !ok {
		return
	}
	var in noiseApplyBody
	if !decodeJSON(w, r, &in) {
		return
	}
	actor := a.ignoreActorOf(r, u, in.Via)
	res, e := a.Ignore.ApplyTargets(r.Context(), ignoreIDParam(r), NoiseApplyRequest{
		IgnoreApplyRequest: IgnoreApplyRequest{Mode: in.Mode, TTL: in.TTL, Note: in.Note, Ack: in.Ack, Actor: actor},
		Targets:            in.Targets, KeepPerMinute: in.KeepPerMinute, QSTTLHours: in.QSTTLHours,
	})
	if e != nil {
		writeIgnoreError(w, e)
		return
	}
	auth.SuppressRequestAudit(r) // the service wrote the specific records (noise_proposal_applied, ...) with their targets
	writeJSON(w, http.StatusOK, res)
}

type noiseManualBody struct {
	Tuple         IgnoreTuple `json:"tuple"`
	Targets       []string    `json:"targets"`
	SQLSample     string      `json:"sql_sample"`
	KeepPerMinute *int        `json:"keep_per_minute"`
	QSTTLHours    *int        `json:"qs_ttl_hours"`
	TTL           *int        `json:"ttl_days"`
	Mode          string      `json:"mode"`
	Note          string      `json:"note"`
	Ack           bool        `json:"acknowledge_review"`
	Via           string      `json:"via"`
}

// handleNoiseManual: manual noise rule. QubeSight only -> a direct summarization rule (optionally with an SQL pattern). If Guardium is also selected a manual proposal
// is opened and applied to the selected targets (the Guardium path does not know a pattern-level ignore; the pattern is applied only to the QubeSight side).
func (a *Assurance) handleNoiseManual(w http.ResponseWriter, r *http.Request) {
	u, ok := a.ignoreWriter(w, r)
	if !ok {
		return
	}
	var in noiseManualBody
	if !decodeJSON(w, r, &in) {
		return
	}
	actor := a.ignoreActorOf(r, u, in.Via)
	targets := normalizeTargetList(in.Targets)
	if len(targets) == 0 {
		targets = []string{noiseTargetQubeSight}
	}
	if !hasTarget(targets, noiseTargetGuardium) {
		keep := 0
		if in.KeepPerMinute != nil {
			keep = *in.KeepPerMinute
		}
		rule, e := a.Ignore.CreateQSRule(r.Context(), QSRuleRequest{Tuple: in.Tuple, SQLSample: in.SQLSample, KeepPerMinute: keep, TTLHours: in.QSTTLHours, Note: in.Note,
			Trigger: qsTriggerManual, Actor: actor, AckReview: in.Ack})
		if e != nil {
			writeIgnoreError(w, e)
			return
		}
		auth.SuppressRequestAudit(r) // noise_qs_rule_created (target qs_noise_rule) is the record of this request
		writeJSON(w, http.StatusOK, map[string]any{"qs_rule": rule, "targets": targets})
		return
	}
	if !a.guardiumAvailable(r.Context()) {
		writeIgnoreError(w, ierr(409, "guardium_unavailable", "Guardium hedefi kullanılamıyor (Guardium entegrasyonu yok ya da lisansta devre dışı)", "the Guardium target is not available (no Guardium integration or not licensed)"))
		return
	}
	p, e := a.Ignore.CreateManual(r.Context(), in.Tuple, in.Mode, actor)
	if e != nil {
		writeIgnoreError(w, e)
		return
	}
	a.auditReq(r, AuditCatConfig, "guardium_ignore_manual_proposal", "success", "guardium_ignore_proposal", p.ID, map[string]any{"tuple": p.Tuple.display(), "targets": targets})
	res, e := a.Ignore.ApplyTargets(r.Context(), p.ID, NoiseApplyRequest{
		IgnoreApplyRequest: IgnoreApplyRequest{Mode: in.Mode, TTL: in.TTL, Note: in.Note, Ack: in.Ack, Actor: actor},
		Targets:            targets, KeepPerMinute: in.KeepPerMinute, QSTTLHours: in.QSTTLHours,
	})
	if e != nil {
		// The proposal was opened but could not be applied: it stays as pending (visible on the screen, can be retried from there).
		body := map[string]any{"error": e.Message, "code": e.Code, "transient": e.Transient, "proposal": p}
		if e.MessageEN != "" {
			body["error_en"] = e.MessageEN
		}
		writeJSON(w, e.Status, body)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleNoiseQSRules(w http.ResponseWriter, r *http.Request) {
	if !a.ignoreReader(w, r) {
		return
	}
	list, err := a.Ignore.store.qsRules(r.Context(), queryList(r, "status"), queryInt(r, "limit", 200))
	if err != nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	a.qsRuleStats(r.Context(), list)
	writeJSON(w, http.StatusOK, map[string]any{"qs_rules": list})
}

func (a *Assurance) handleNoiseQSRuleEnd(w http.ResponseWriter, r *http.Request) {
	u, ok := a.ignoreWriter(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(ignoreIDParam(r), 10, 64)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz kimlik", "invalid ID"))
		return
	}
	var in ignoreRevertBody
	if r.ContentLength != 0 && !decodeJSON(w, r, &in) {
		return
	}
	rule, e := a.Ignore.EndQSRule(r.Context(), id, a.ignoreActorOf(r, u, in.Via), in.Note)
	if e != nil {
		writeIgnoreError(w, e)
		return
	}
	auth.SuppressRequestAudit(r) // noise_qs_rule_ended (target qs_noise_rule) is the record of this request
	writeJSON(w, http.StatusOK, map[string]any{"qs_rule": rule})
}

// noiseSummaryRow is the essence of a summary row shown on the screen.
type noiseSummaryRow struct {
	LogID         string `json:"log_id"`
	SQLTimestamp  string `json:"sql_timestamp"`
	DBUser        string `json:"db_user"`
	ClientIP      string `json:"client_ip"`
	SourceProgram string `json:"source_program"`
	EventCount    uint32 `json:"event_count"`
	SQLQuery      string `json:"sql_query"`
	Summary       string `json:"summary"` // additional_info'daki qs_summary nesnesi (JSON)
}

// handleNoiseSummaries: the latest summary rows (diagnostics: where "1 row = N events" comes from). Can be filtered by rule_id; at most 200, last 7 days.
func (a *Assurance) handleNoiseSummaries(w http.ResponseWriter, r *http.Request) {
	if !a.ignoreReader(w, r) {
		return
	}
	if a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		writeJSON(w, http.StatusOK, map[string]any{"summaries": []noiseSummaryRow{}})
		return
	}
	limit := queryInt(r, "limit", 50)
	if limit < 1 || limit > 200 {
		limit = 50
	}
	q := `SELECT toString(log_id), formatDateTime(sql_timestamp, '%Y-%m-%d %H:%i:%S', 'UTC'), db_user, client_ip, source_program, event_count, substring(sql_query, 1, 300),
		JSONExtractRaw(additional_info, 'qs_summary')
		FROM global_db_activity_logs WHERE sql_timestamp >= now() - INTERVAL 7 DAY AND ` + qsSummaryCond
	args := []any{}
	if v := strings.TrimSpace(r.URL.Query().Get("rule_id")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz kural kimliği", "invalid rule ID"))
			return
		}
		q += ` AND JSONExtractInt(additional_info, 'qs_summary', 'rule') = ?`
		args = append(args, id)
	}
	q += ` ORDER BY sql_timestamp DESC LIMIT ` + strconv.Itoa(limit) + ` SETTINGS max_execution_time = 15`
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	rows, err := a.GM.Repo.Conn.Query(ctx, q, args...)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, err)
		return
	}
	defer rows.Close()
	out := []noiseSummaryRow{}
	for rows.Next() {
		var s noiseSummaryRow
		if err := rows.Scan(&s.LogID, &s.SQLTimestamp, &s.DBUser, &s.ClientIP, &s.SourceProgram, &s.EventCount, &s.SQLQuery, &s.Summary); err != nil {
			continue
		}
		out = append(out, s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"summaries": out})
}
