// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/qubesight/control-plane/internal/noisefp"
	"github.com/qubesight/control-plane/internal/worker"
)

// Noise management - shared by Guardium and QubeSight (Pipeline -> Noise management).
//
// For a proposal (the EE-13 hourly "excessive activity" detector or the minute-scale sudden burst detector, noise_qs_burst.go) or a manually opened
// request, the user chooses the target:
//   - guardium: the existing path (guardium_ignore_*.go) - tuple group + an IGNORE rule at the top of the policy + reload;
//   - qubesight: "Summarize" - a timed rule is written to qs_noise_rules, the worker (internal/worker/noise_summarize.go) writes the first N rows in full for every minute of
//     every SQL pattern that matches the rule and folds the rest into a single summary row (event_count = number of events);
//   - both.
// If there is no Guardium integration only the QubeSight target is offered. The trigger is chosen from the settings: proposal + approval (default) or automatic (QubeSight
// target only; timed, closes when the burst ends). Tuples that need review (protected user, violation, failed login, sensitive access,
// missing tuple, unverifiable flags) are summarized neither with one click from the mail nor automatically; at row level the review class is never folded either.

const (
	noiseTargetGuardium  = "guardium"
	noiseTargetQubeSight = "qubesight"

	qsTriggerApproval = "approval"
	qsTriggerAuto     = "auto"
	qsTriggerManual   = "manual"

	qsRuleActive  = "active"
	qsRuleEnded   = "ended"
	qsRuleExpired = "expired"
)

// normalizeTargetList cleans the target list (unknowns are dropped, the order is fixed: guardium, qubesight).
func normalizeTargetList(in []string) []string {
	var g, q bool
	for _, t := range in {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case noiseTargetGuardium:
			g = true
		case noiseTargetQubeSight:
			q = true
		}
	}
	out := []string{}
	if g {
		out = append(out, noiseTargetGuardium)
	}
	if q {
		out = append(out, noiseTargetQubeSight)
	}
	return out
}

func hasTarget(ts []string, t string) bool {
	for _, x := range ts {
		if x == t {
			return true
		}
	}
	return false
}

// QSNoiseRule is a summarization rule on the QubeSight side.
type QSNoiseRule struct {
	ID            int64          `json:"id"`
	ProposalID    string         `json:"proposal_id,omitempty"`
	Tuple         IgnoreTuple    `json:"tuple"`
	TupleKey      string         `json:"tuple_key"`
	SQLFP         string         `json:"sql_fp,omitempty"`
	SQLPattern    string         `json:"sql_pattern,omitempty"`
	KeepPerMinute int            `json:"keep_per_minute"`
	Trigger       string         `json:"trigger"`
	Status        string         `json:"status"`
	CreatedBy     string         `json:"created_by"`
	CreatedVia    string         `json:"created_via"`
	CreatedAt     time.Time      `json:"created_at"`
	ExpiresAt     *time.Time     `json:"expires_at,omitempty"`
	EndedAt       *time.Time     `json:"ended_at,omitempty"`
	EndedBy       string         `json:"ended_by,omitempty"`
	EndReason     string         `json:"end_reason,omitempty"`
	Note          string         `json:"note,omitempty"`
	Evidence      map[string]any `json:"evidence,omitempty"`
	AlertID       *int64         `json:"alert_id,omitempty"`
	LastSeenBurst *time.Time     `json:"last_seen_burst,omitempty"`
	// Statistics (from ClickHouse summary rows; filled in the list endpoints).
	SummaryRows  uint64     `json:"summary_rows"`
	FoldedEvents uint64     `json:"folded_events"`
	LastSummary  *time.Time `json:"last_summary,omitempty"`
}

const qsRuleColumns = `id, COALESCE(proposal_id, ''), tuple, tuple_key, sql_fp, sql_pattern, keep_per_minute, trigger, status, created_by, created_via, created_at,
	expires_at, ended_at, ended_by, end_reason, note, evidence, alert_id, last_seen_burst`

func scanQSRule(sc interface{ Scan(...any) error }) (QSNoiseRule, error) {
	var r QSNoiseRule
	var tuple, evidence []byte
	var exp, ended, seen sql.NullTime
	var alert sql.NullInt64
	if err := sc.Scan(&r.ID, &r.ProposalID, &tuple, &r.TupleKey, &r.SQLFP, &r.SQLPattern, &r.KeepPerMinute, &r.Trigger, &r.Status, &r.CreatedBy, &r.CreatedVia, &r.CreatedAt,
		&exp, &ended, &r.EndedBy, &r.EndReason, &r.Note, &evidence, &alert, &seen); err != nil {
		return r, err
	}
	_ = json.Unmarshal(tuple, &r.Tuple)
	r.Evidence = map[string]any{}
	_ = json.Unmarshal(evidence, &r.Evidence)
	r.CreatedAt = r.CreatedAt.UTC()
	if exp.Valid {
		t := exp.Time.UTC()
		r.ExpiresAt = &t
	}
	if ended.Valid {
		t := ended.Time.UTC()
		r.EndedAt = &t
	}
	if seen.Valid {
		t := seen.Time.UTC()
		r.LastSeenBurst = &t
	}
	if alert.Valid {
		v := alert.Int64
		r.AlertID = &v
	}
	return r, nil
}

// qsReviewReasons: "review needed" reasons for the QubeSight target - only the tuple's SCOPE (protected user, missing tuple). Policy violation,
// failed login, sensitive object access and "flags could not be verified" are reasons for a Guardium ignore: in Guardium all the tuple's activity becomes invisible.
// In QubeSight summarization these rows are never folded at row level in the worker (types other than DB_SQL, failed/erroneous statements, sensitive objects,
// protected users, DB_ALERT matches), so they do not block the QubeSight target; they appear in the proposal as information.
func qsReviewReasons(v ignoreVerdict) []string {
	var out []string
	for _, r := range v.Review {
		if r == "protected_user" || r == "incomplete_tuple" || r == "aws_managed_user" {
			out = append(out, r)
		}
	}
	return out
}

// ---- depo ----

var errQSRuleExists = errors.New("bu demet ve kalıp için etkin bir özetleme kuralı zaten var")

// qsRules lists the rules (all if statuses is empty; newest to oldest).
func (s ignoreStore) qsRules(ctx context.Context, statuses []string, limit int) ([]QSNoiseRule, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT ` + qsRuleColumns + ` FROM qs_noise_rules`
	args := []any{}
	if len(statuses) > 0 {
		q += ` WHERE status = ANY($1)`
		args = append(args, pq.Array(statuses))
	}
	q += fmt.Sprintf(` ORDER BY (status = 'active') DESC, created_at DESC LIMIT %d`, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []QSNoiseRule{}
	for rows.Next() {
		r, err := scanQSRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s ignoreStore) qsRule(ctx context.Context, id int64) (QSNoiseRule, error) {
	db, err := s.conn()
	if err != nil {
		return QSNoiseRule{}, err
	}
	return scanQSRule(db.QueryRowContext(ctx, `SELECT `+qsRuleColumns+` FROM qs_noise_rules WHERE id = $1`, id))
}

// insertQSRule opens an active rule. If there is an active rule for the same tuple + pattern: if extend=true its duration is extended (if longer) and the existing one is returned
// (idempotent approval), otherwise errQSRuleExists.
func (s ignoreStore) insertQSRule(ctx context.Context, r QSNoiseRule, extend bool) (QSNoiseRule, bool, error) {
	db, err := s.conn()
	if err != nil {
		return r, false, err
	}
	tuple, _ := json.Marshal(r.Tuple.normalized())
	evidence, _ := json.Marshal(nonNilMap(r.Evidence))
	var exp, alert, prop any
	if r.ExpiresAt != nil {
		exp = *r.ExpiresAt
	}
	if r.AlertID != nil {
		alert = *r.AlertID
	}
	if r.ProposalID != "" {
		prop = r.ProposalID
	}
	var id int64
	err = db.QueryRowContext(ctx, `INSERT INTO qs_noise_rules (proposal_id, tuple, tuple_key, sql_fp, sql_pattern, keep_per_minute, trigger, status, created_by, created_via,
			expires_at, note, evidence, alert_id, last_seen_burst)
		VALUES ($1,$2,$3,$4,$5,$6,$7::varchar,'active',$8,$9,$10,$11,$12,$13, CASE WHEN $7::varchar = 'auto' THEN NOW() END)
		ON CONFLICT (tuple_key, sql_fp) WHERE status = 'active' DO NOTHING RETURNING id`,
		prop, string(tuple), r.TupleKey, r.SQLFP, trunc(r.SQLPattern, 2000), r.KeepPerMinute, r.Trigger, trunc(r.CreatedBy, 160), trunc(r.CreatedVia, 16),
		exp, trunc(r.Note, 2000), string(evidence), alert).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		existing, gerr := scanQSRule(db.QueryRowContext(ctx, `SELECT `+qsRuleColumns+` FROM qs_noise_rules WHERE tuple_key = $1 AND sql_fp = $2 AND status = 'active'`, r.TupleKey, r.SQLFP))
		if gerr != nil {
			return r, false, gerr
		}
		if !extend {
			return existing, false, errQSRuleExists
		}
		// The duration only extends (an unlimited rule does not become timed); an automatic rule "rises" to an approved/manual one.
		_, uerr := db.ExecContext(ctx, `UPDATE qs_noise_rules SET
				expires_at = CASE WHEN expires_at IS NULL OR $2::timestamptz IS NULL THEN NULL ELSE GREATEST(expires_at, $2::timestamptz) END,
				trigger = CASE WHEN trigger = 'auto' AND $3::varchar <> 'auto' THEN $3::varchar ELSE trigger END,
				keep_per_minute = CASE WHEN $3::varchar <> 'auto' THEN $4::int ELSE keep_per_minute END,
				proposal_id = COALESCE(proposal_id, $5)
			WHERE id = $1`, existing.ID, exp, r.Trigger, r.KeepPerMinute, prop)
		if uerr != nil {
			return existing, false, uerr
		}
		existing, gerr = s.qsRule(ctx, existing.ID)
		return existing, false, gerr
	}
	if err != nil {
		return r, false, err
	}
	out, err := s.qsRule(ctx, id)
	return out, true, err
}

// endQSRule ends the active rule. ok=false: no such rule or already ended.
func (s ignoreStore) endQSRule(ctx context.Context, id int64, status, by, reason, note string) (bool, error) {
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	res, err := db.ExecContext(ctx, `UPDATE qs_noise_rules SET status = $2, ended_at = NOW(), ended_by = $3, end_reason = $4,
			note = CASE WHEN $5 = '' THEN note ELSE $5 END
		WHERE id = $1 AND status = 'active'`, id, status, trunc(by, 160), trunc(reason, 32), trunc(note, 2000))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// expireQSRules closes active rules whose time has expired and returns the ones closed.
func (s ignoreStore) expireQSRules(ctx context.Context) ([]QSNoiseRule, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `UPDATE qs_noise_rules SET status = 'expired', ended_at = NOW(), ended_by = 'system', end_reason = 'expired'
		WHERE status = 'active' AND expires_at IS NOT NULL AND expires_at <= NOW() RETURNING `+qsRuleColumns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QSNoiseRule
	for rows.Next() {
		r, err := scanQSRule(rows)
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// touchBurst updates the moment the burst was last seen for the automatic rule.
func (s ignoreStore) touchBurst(ctx context.Context, id int64) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `UPDATE qs_noise_rules SET last_seen_burst = NOW() WHERE id = $1 AND status = 'active'`, id)
	return err
}

// setProposalTargets writes the targets the proposal was applied to and the link to the QubeSight rule.
func (s ignoreStore) setProposalTargets(ctx context.Context, proposalID string, targets []string, qsRuleID *int64) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(normalizeTargetList(targets))
	var q any
	if qsRuleID != nil {
		q = *qsRuleID
	}
	_, err = db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET targets = $2, qs_rule_id = COALESCE($3, qs_rule_id), updated_at = NOW() WHERE id = $1`, proposalID, string(raw), q)
	return err
}

// finishAppliedQS closes a proposal applied only on the QubeSight side (there is no Guardium ignore record: rule_id stays empty).
func (s ignoreStore) finishAppliedQS(ctx context.Context, id string, a ignoreActor, note string) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	res, err := db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET status='applied', decided_by=$2, decided_via=$3, decided_at=NOW(), decision_note=$4,
		last_error='', updated_at=NOW() WHERE id=$1 AND status='applying'`, id, trunc(a.Name, 160), a.Via, trunc(note, 1000))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("öneri %s uygulanıyor durumunda değil (durumu başka bir işlem değiştirmiş)", id)
	}
	return nil
}

// proposalTargets is the target and QubeSight rule information of the proposals (for the list endpoints; returns empty if the table is old).
func (s ignoreStore) proposalTargets(ctx context.Context, ids []string) map[string]proposalTargetInfo {
	out := map[string]proposalTargetInfo{}
	db, err := s.conn()
	if err != nil || len(ids) == 0 {
		return out
	}
	rows, err := db.QueryContext(ctx, `SELECT id, targets, qs_rule_id FROM guardium_ignore_proposals WHERE id = ANY($1)`, pq.Array(ids))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		var q sql.NullInt64
		if rows.Scan(&id, &raw, &q) != nil {
			continue
		}
		var info proposalTargetInfo
		_ = json.Unmarshal(raw, &info.Targets)
		if q.Valid {
			v := q.Int64
			info.QSRuleID = &v
		}
		out[id] = info
	}
	return out
}

type proposalTargetInfo struct {
	Targets  []string `json:"targets"`
	QSRuleID *int64   `json:"qs_rule_id,omitempty"`
}

// ---- servis ----

// guardiumAvailable: whether the Guardium target can be offered (licence/gate open and at least one Guardium CM defined).
func (a *Assurance) guardiumAvailable(ctx context.Context) bool {
	if a == nil || a.GM == nil {
		return false
	}
	if a.capReg != nil && !a.capReg.IsEnabled("guardium_management") {
		return false
	}
	db := a.GM.getDB()
	if db == nil {
		return false
	}
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM guardium_cm_settings WHERE cm_ip != '')`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// noiseTargetsFor: the available targets and the default selection for a proposal.
func (s *IgnoreService) noiseTargetsFor(ctx context.Context, set IgnoreSettings) (available, def []string) {
	if s.a.guardiumAvailable(ctx) {
		available = append(available, noiseTargetGuardium)
	}
	if !set.QSDisabled {
		available = append(available, noiseTargetQubeSight)
	}
	for _, t := range set.DefaultTargets {
		if hasTarget(available, t) {
			def = append(def, t)
		}
	}
	if len(def) == 0 {
		// Suggested target: Guardium if the Guardium ignore is ready to use (feature on, policy selected), otherwise QubeSight.
		switch {
		case hasTarget(available, noiseTargetGuardium) && set.Enabled && strings.TrimSpace(set.PolicyName) != "":
			def = []string{noiseTargetGuardium}
		case hasTarget(available, noiseTargetQubeSight):
			def = []string{noiseTargetQubeSight}
		case len(available) > 0:
			def = []string{available[0]}
		}
	}
	return available, def
}

// NoiseApplyRequest is the application of a proposal to the selected target(s).
type NoiseApplyRequest struct {
	IgnoreApplyRequest
	Targets []string
	// QubeSight side: rows written in full per minute per pattern (nil: setting) and duration (hours; nil: setting, 0: unlimited).
	KeepPerMinute *int
	QSTTLHours    *int
}

// NoiseApplyResult is the result of the application: the Guardium side (if applied) and the QubeSight rule (if opened).
type NoiseApplyResult struct {
	Proposal IgnoreProposal `json:"proposal"`
	Targets  []string       `json:"targets"`
	Rule     *IgnoreRule    `json:"rule,omitempty"`
	QSRule   *QSNoiseRule   `json:"qs_rule,omitempty"`
	Log      []string       `json:"log,omitempty"`
	// Warning: Guardium was applied but the QubeSight rule could not be opened (not the reverse: if Guardium fails nothing is done).
	Warning   string `json:"warning,omitempty"`
	WarningEN string `json:"warning_en,omitempty"`
}

// ApplyTargets applies the proposal to the selected targets. Order: Guardium (the side that may fail and is reversible) first; if it succeeds the QubeSight rule.
// If only QubeSight is selected the proposal goes through the same gates (review, mail) and the rule is opened.
func (s *IgnoreService) ApplyTargets(ctx context.Context, proposalID string, req NoiseApplyRequest) (NoiseApplyResult, *ignoreError) {
	var res NoiseApplyResult
	set, err := s.store.settings(ctx)
	if err != nil {
		return res, ierr(500, "store", "ayarlar okunamadı: %v", "settings could not be read: %v", err)
	}
	available, def := s.noiseTargetsFor(ctx, set)
	targets := normalizeTargetList(req.Targets)
	if len(req.Targets) == 0 {
		targets = def
	}
	if len(targets) == 0 {
		return res, ierr(409, "no_target", "kullanılabilir bir hedef yok (Guardium entegrasyonu yok ve QubeSight özetleme devre dışı)", "no target is available (no Guardium integration and QubeSight summarizing is off)")
	}
	for _, t := range targets {
		if !hasTarget(available, t) {
			if t == noiseTargetGuardium {
				return res, ierr(409, "guardium_unavailable", "Guardium hedefi kullanılamıyor (Guardium entegrasyonu yok ya da lisansta devre dışı)", "the Guardium target is not available (no Guardium integration or not licensed)")
			}
			return res, ierr(409, "qubesight_disabled", "QubeSight özetleme hedefi ayarlarda devre dışı", "the QubeSight summarize target is turned off in the settings")
		}
	}
	res.Targets = targets
	if hasTarget(targets, noiseTargetGuardium) {
		gres, e := s.Apply(ctx, proposalID, req.IgnoreApplyRequest)
		if e != nil {
			return res, e
		}
		res.Proposal, res.Log = gres.Proposal, gres.Log
		rule := gres.Rule
		res.Rule = &rule
		if hasTarget(targets, noiseTargetQubeSight) {
			qr, qe := s.createQSFromProposal(ctx, set, gres.Proposal, req)
			if qe != nil {
				res.Warning = "Guardium'da ignore uygulandı ama QubeSight özetleme kuralı açılamadı: " + qe.Message
				res.WarningEN = "the ignore was applied in Guardium but the QubeSight summarize rule could not be opened: " + firstNonEmpty(qe.MessageEN, qe.Message)
			} else {
				res.QSRule = &qr
			}
		}
		fc, cancel := ignoreFinalizeContext(ctx)
		defer cancel()
		var qid *int64
		if res.QSRule != nil {
			qid = &res.QSRule.ID
		}
		applied := []string{noiseTargetGuardium}
		if res.QSRule != nil {
			applied = append(applied, noiseTargetQubeSight)
		}
		_ = s.store.setProposalTargets(fc, proposalID, applied, qid)
		res.Proposal, _ = s.store.proposal(fc, proposalID)
		return res, nil
	}
	return s.applyQSOnly(ctx, proposalID, set, req)
}

// applyQSOnly applies the proposal only on the QubeSight side (does not touch Guardium).
func (s *IgnoreService) applyQSOnly(ctx context.Context, proposalID string, set IgnoreSettings, req NoiseApplyRequest) (NoiseApplyResult, *ignoreError) {
	res := NoiseApplyResult{Targets: []string{noiseTargetQubeSight}}
	req.Note = cleanNote(req.Note)
	p, err := s.store.proposal(ctx, proposalID)
	if err != nil {
		return res, ierr(404, "not_found", "öneri bulunamadı", "proposal not found")
	}
	if p.Status != ignoreStatusPending {
		return res, ierr(409, "not_pending", "öneri artık bekleyen durumda değil (%s)", "the proposal is no longer pending (%s)", p.Status)
	}
	verdict := checkTuple(p.Tuple, set.protectedRe(), set.MemberSeparator)
	if verdict.blocked() {
		return res, s.deniedApply(req.IgnoreApplyRequest, p, ierrL(422, "tuple_not_allowed", L("bu demet özetlenemez: "+strings.Join(reasonLabels(verdict.Hard), "; "), "this tuple cannot be summarized: "+strings.Join(reasonLabelsEN(verdict.Hard), "; "))))
	}
	// The review gate of the QubeSight target is the tuple's scope (protected user, missing tuple): the violation / failed login / sensitive access flags matter for the Guardium
	// ignore (there everything of the tuple becomes invisible); QubeSight never folds these rows at row level (see qsReviewReasons).
	reviewReasons := qsReviewReasons(verdict)
	needsReview := len(reviewReasons) > 0
	if needsReview {
		if req.Actor.Via == ignoreViaMail {
			return res, s.deniedApply(req.IgnoreApplyRequest, p, ierrL(403, "review_required", L("bu öneri postadan uygulanamaz; QubeSight'ta inceleyip onaylayın ("+strings.Join(reasonLabels(reviewReasons), "; ")+")",
				"this proposal cannot be applied from e-mail; review and approve it in QubeSight ("+strings.Join(reasonLabelsEN(reviewReasons), "; ")+")")))
		}
		if !req.Ack {
			return res, s.deniedApply(req.IgnoreApplyRequest, p, ierrL(412, "ack_required", L("bu öneri inceleme gerektiriyor ("+strings.Join(reasonLabels(reviewReasons), "; ")+"): uygulamak için açıkça onaylayın",
				"this proposal requires review ("+strings.Join(reasonLabelsEN(reviewReasons), "; ")+"): approve it explicitly to apply")))
		}
	}
	opCtx, cancel := ignoreOpContext(ctx)
	defer cancel()
	claimed, ok, err := s.store.claimProposal(opCtx, proposalID)
	if err != nil {
		return res, ierr(500, "store", "öneri kilitlenemedi: %v", "the proposal could not be locked: %v", err)
	}
	if !ok {
		return res, ierr(409, "already_processing", "öneri şu anda başka bir istekle işleniyor ya da karara bağlandı", "the proposal is being processed by another request or has already been decided")
	}
	qr, qe := s.createQSFromProposal(opCtx, set, claimed, req)
	if qe != nil {
		fc, fcancel := ignoreFinalizeContext(ctx)
		_ = s.store.releaseProposal(fc, p.ID, qe.Message)
		fcancel()
		return res, qe
	}
	fc, fcancel := ignoreFinalizeContext(ctx)
	defer fcancel()
	if err := s.store.finishAppliedQS(fc, p.ID, req.Actor, req.Note); err != nil {
		log.Printf("[noise] could not write the suggestion state (%s): %v", p.ID, err)
	}
	_ = s.store.setProposalTargets(fc, p.ID, []string{noiseTargetQubeSight}, &qr.ID)
	_ = s.store.revokeProposalTokens(fc, p.ID)
	details := map[string]any{"tuple": p.Tuple.display(), "targets": []string{noiseTargetQubeSight}, "qs_rule_id": qr.ID, "note": req.Note, "via": req.Actor.Via}
	if needsReview {
		details["acknowledged_review"] = true
		details["review_reasons"] = reviewReasons
	}
	s.audit(req.Actor, "noise_proposal_applied", "success", "guardium_ignore_proposal", p.ID, details)
	res.Proposal, _ = s.store.proposal(fc, p.ID)
	res.QSRule = &qr
	return res, nil
}

// createQSFromProposal opens a QubeSight summarization rule from the proposal's tuple (approved trigger).
func (s *IgnoreService) createQSFromProposal(ctx context.Context, set IgnoreSettings, p IgnoreProposal, req NoiseApplyRequest) (QSNoiseRule, *ignoreError) {
	keep := set.QSKeepPerMinute
	if req.KeepPerMinute != nil {
		keep = *req.KeepPerMinute
	}
	ttl := set.QSDefaultTTLHours
	if req.QSTTLHours != nil {
		ttl = *req.QSTTLHours
	} else if req.TTL != nil && *req.TTL > 0 {
		ttl = *req.TTL * 24 // the day selection in the mail link is applied to both sides
	}
	evidence := map[string]any{}
	for _, k := range []string{"recent_per_hour", "per_minute", "baseline_per_minute", "ratio", "patterns", "window_hours"} {
		if v, ok := p.Evidence[k]; ok {
			evidence[k] = v
		}
	}
	return s.CreateQSRule(ctx, QSRuleRequest{Tuple: p.Tuple, KeepPerMinute: keep, TTLHours: &ttl, Note: req.Note, Trigger: qsTriggerApproval, ProposalID: p.ID,
		Evidence: evidence, Actor: req.Actor, AllowExtend: true})
}

// QSRuleRequest is the request to open a summarization rule.
type QSRuleRequest struct {
	Tuple         IgnoreTuple
	SQLSample     string // optional: statements of the same pattern as this sample (the fingerprint comes from here)
	SQLFP         string // optional: the fingerprint directly
	KeepPerMinute int
	TTLHours      *int // nil: setting; 0: unlimited
	TTLMinutes    int  // > 0 ise TTLHours yerine (otomatik kip)
	Note          string
	Trigger       string
	ProposalID    string
	Evidence      map[string]any
	AlertID       *int64
	Actor         ignoreActor
	AllowExtend   bool
	AckReview     bool // manual rule: the review reasons were explicitly approved
}

// CreateQSRule opens a summarization rule (validation + audit record). A manually opened rule also goes through the review gate.
func (s *IgnoreService) CreateQSRule(ctx context.Context, req QSRuleRequest) (QSNoiseRule, *ignoreError) {
	set, err := s.store.settings(ctx)
	if err != nil {
		return QSNoiseRule{}, ierr(500, "store", "ayarlar okunamadı: %v", "settings could not be read: %v", err)
	}
	if set.QSDisabled {
		return QSNoiseRule{}, ierr(409, "qubesight_disabled", "QubeSight özetleme hedefi ayarlarda devre dışı", "the QubeSight summarize target is turned off in the settings")
	}
	t := req.Tuple.normalized()
	verdict := checkTuple(t, set.protectedRe(), set.MemberSeparator)
	if verdict.blocked() {
		return QSNoiseRule{}, ierrL(422, "tuple_not_allowed", L("bu demet özetlenemez: "+strings.Join(reasonLabels(verdict.Hard), "; "), "this tuple cannot be summarized: "+strings.Join(reasonLabelsEN(verdict.Hard), "; ")))
	}
	if req.Trigger == qsTriggerManual {
		reasons := qsReviewReasons(verdict)
		if len(reasons) > 0 && !req.AckReview {
			return QSNoiseRule{}, ierrL(412, "ack_required", L("bu demet inceleme gerektiriyor ("+strings.Join(reasonLabels(reasons), "; ")+"): açmak için açıkça onaylayın",
				"this tuple requires review ("+strings.Join(reasonLabelsEN(reasons), "; ")+"): approve it explicitly to open the rule"))
		}
	}
	keep := req.KeepPerMinute
	if keep <= 0 {
		keep = set.QSKeepPerMinute
	}
	if keep < 1 || keep > 10000 {
		return QSNoiseRule{}, ierr(400, "bad_keep", "dakikada tam yazılan satır 1-10000 olmalı", "rows kept per minute must be 1-10000")
	}
	fp := strings.ToLower(strings.TrimSpace(req.SQLFP))
	pattern := ""
	if strings.TrimSpace(req.SQLSample) != "" {
		fp = noisefp.Of(req.SQLSample)
		pattern = noisefp.Normalize(req.SQLSample)
		if fp == "" {
			return QSNoiseRule{}, ierr(400, "bad_sql", "örnek SQL'den kalıp çıkarılamadı", "no pattern could be derived from the sample SQL")
		}
	}
	if fp != "" && !noisefp.Valid(fp) {
		return QSNoiseRule{}, ierr(400, "bad_fp", "SQL kalıp parmak izi geçersiz", "invalid SQL pattern fingerprint")
	}
	r := QSNoiseRule{ProposalID: req.ProposalID, Tuple: t, TupleKey: t.key(), SQLFP: fp, SQLPattern: pattern, KeepPerMinute: keep, Trigger: req.Trigger,
		CreatedBy: req.Actor.Name, CreatedVia: req.Actor.Via, Note: cleanNote(req.Note), Evidence: req.Evidence, AlertID: req.AlertID}
	switch {
	case req.TTLMinutes > 0:
		exp := time.Now().UTC().Add(time.Duration(req.TTLMinutes) * time.Minute)
		r.ExpiresAt = &exp
	default:
		ttl := set.QSDefaultTTLHours
		if req.TTLHours != nil {
			ttl = *req.TTLHours
		}
		if ttl < 0 || ttl > 24*90 {
			return QSNoiseRule{}, ierr(400, "bad_ttl", "süre 0 (süresiz) ile 2160 saat (90 gün) arasında olmalı", "the duration must be between 0 (unlimited) and 2160 hours (90 days)")
		}
		if ttl > 0 {
			exp := time.Now().UTC().Add(time.Duration(ttl) * time.Hour)
			r.ExpiresAt = &exp
		}
	}
	out, created, err := s.store.insertQSRule(ctx, r, req.AllowExtend)
	if errors.Is(err, errQSRuleExists) {
		return out, ierr(409, "rule_exists", "bu demet ve kalıp için etkin bir özetleme kuralı zaten var (#%d)", "an active summarize rule already exists for this tuple and pattern (#%d)", out.ID)
	}
	if err != nil {
		return out, transient(ierr(500, "store", "özetleme kuralı yazılamadı: %v", "the summarize rule could not be written: %v", err))
	}
	action := "noise_qs_rule_created"
	if !created {
		action = "noise_qs_rule_extended"
	}
	details := map[string]any{"rule_id": out.ID, "tuple": t.display(), "sql_fp": out.SQLFP, "keep_per_minute": out.KeepPerMinute, "trigger": out.Trigger, "proposal_id": req.ProposalID}
	if out.ExpiresAt != nil {
		details["expires_at"] = out.ExpiresAt.Format(time.RFC3339)
	}
	s.audit(req.Actor, action, "success", "qs_noise_rule", fmt.Sprint(out.ID), details)
	return out, nil
}

// EndQSRule ends an active summarization rule (manually).
func (s *IgnoreService) EndQSRule(ctx context.Context, id int64, actor ignoreActor, note string) (QSNoiseRule, *ignoreError) {
	r, err := s.store.qsRule(ctx, id)
	if err != nil {
		return r, ierr(404, "not_found", "özetleme kuralı bulunamadı", "summarize rule not found")
	}
	ok, err := s.store.endQSRule(ctx, id, qsRuleEnded, actor.Name, "manual", cleanNote(note))
	if err != nil {
		return r, transient(ierr(500, "store", "kural bitirilemedi: %v", "the rule could not be ended: %v", err))
	}
	if !ok {
		return r, ierr(409, "not_active", "kural zaten etkin değil (%s)", "the rule is not active (%s)", r.Status)
	}
	s.audit(actor, "noise_qs_rule_ended", "success", "qs_noise_rule", fmt.Sprint(id), map[string]any{"tuple": r.Tuple.display(), "sql_fp": r.SQLFP, "trigger": r.Trigger, "note": cleanNote(note)})
	r, _ = s.store.qsRule(ctx, id)
	return r, nil
}

// qsTick: closes rules whose time has expired, closes automatic rules whose burst has ended. A single instance in the cluster (the caller takes the lock).
func (s *IgnoreService) qsTick(ctx context.Context, set IgnoreSettings) {
	if expired, err := s.store.expireQSRules(ctx); err == nil {
		for _, r := range expired {
			s.audit(ignoreActor{Name: "system", Role: "system", Via: ignoreViaSystem}, "noise_qs_rule_expired", "success", "qs_noise_rule", fmt.Sprint(r.ID),
				map[string]any{"tuple": r.Tuple.display(), "trigger": r.Trigger})
		}
	}
	db, err := s.store.conn()
	if err != nil {
		return
	}
	rows, err := db.QueryContext(ctx, `SELECT `+qsRuleColumns+` FROM qs_noise_rules WHERE status = 'active' AND trigger = 'auto'
		AND COALESCE(last_seen_burst, created_at) < NOW() - make_interval(mins => $1)`, set.QSQuietMinutes)
	if err != nil {
		return
	}
	var quiet []QSNoiseRule
	for rows.Next() {
		if r, err := scanQSRule(rows); err == nil {
			quiet = append(quiet, r)
		}
	}
	rows.Close()
	for _, r := range quiet {
		if ok, err := s.store.endQSRule(ctx, r.ID, qsRuleEnded, "system", "burst_over", ""); err == nil && ok {
			log.Printf("[noise] automatic summarizing rule #%d closed: the burst has not been seen for %d minutes (%s)", r.ID, set.QSQuietMinutes, r.Tuple.display())
			s.audit(ignoreActor{Name: "system", Role: "system", Via: ignoreViaSystem}, "noise_qs_rule_auto_ended", "success", "qs_noise_rule", fmt.Sprint(r.ID),
				map[string]any{"tuple": r.Tuple.display(), "reason": "burst_over", "quiet_minutes": set.QSQuietMinutes})
		}
	}
}

// qsRuleStats are the summary row statistics of the rules (ClickHouse; the rule id is in the summary row's additional_info). since: the opening of the oldest rule.
func (a *Assurance) qsRuleStats(ctx context.Context, rules []QSNoiseRule) {
	if len(rules) == 0 || a.GM == nil || a.GM.Repo == nil || a.GM.Repo.Conn == nil {
		return
	}
	since := rules[0].CreatedAt
	ids := make([]int64, 0, len(rules))
	for _, r := range rules {
		if r.CreatedAt.Before(since) {
			since = r.CreatedAt
		}
		ids = append(ids, r.ID)
	}
	qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	rows, err := a.GM.Repo.Conn.Query(qctx, `SELECT JSONExtractInt(additional_info, 'qs_summary', 'rule') AS rid, count(), sum(event_count), max(sql_timestamp)
		FROM global_db_activity_logs WHERE sql_timestamp >= ? AND `+qsSummaryCond+` AND rid IN (?) GROUP BY rid SETTINGS max_execution_time = 8`, since.Add(-time.Minute), ids)
	if err != nil {
		return
	}
	defer rows.Close()
	byID := map[int64]int{}
	for i, r := range rules {
		byID[r.ID] = i
	}
	for rows.Next() {
		var rid int64
		var n, ev uint64
		var last time.Time
		if rows.Scan(&rid, &n, &ev, &last) != nil {
			continue
		}
		if i, ok := byID[rid]; ok {
			rules[i].SummaryRows, rules[i].FoldedEvents = n, ev
			t := last.UTC()
			rules[i].LastSummary = &t
		}
	}
}

// qsSummaryCond: a QubeSight summary row (the row carrying several events that the worker writes with the "Summarize" rule). In DB_SQL rows event_count is greater than 1
// only in a summary row (the Guardium archive's DB_ACCESS/EXCEPTION/violation rows carry COUNT but are not DB_SQL); the marker is at the start of additional_info.
const qsSummaryCond = `request_type = 'DB_SQL' AND event_count > 1 AND startsWith(additional_info, '{"qs_summary"')`

var _ = worker.DefaultKeepPerMinute
