// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/guardiumsync"
	"github.com/qubesight/control-plane/internal/notify"
)

// IgnoreService covers the whole "shall we ignore the excessive Guardium activity?" flow: proposal generation, notification action links, approval, writing to Guardium
// (tuple group + policy rule + reinstall), revert and expiry. Actions are channel-independent: the mail link, the UI and (soon) the mobile
// app call the same Apply/Decline/Revert functions; only the identity and the channel (ignoreActor.Via) differ.
type IgnoreService struct {
	a     *Assurance
	store ignoreStore

	mu         sync.Mutex
	cache      map[string]ignoreDetectCache
	burstCache map[string]burstCache // latest result of the sudden-burst detector (noise_qs_burst.go)
	ipHits     map[string][]time.Time
	lastPurge  time.Time

	// PublicURL is the base of the mail links (QUBESIGHT_PUBLIC_URL); when empty, no action button is offered in the mail.
	PublicURL string
	started   bool
}

const (
	// ignoreOpTimeout: upper time limit of one apply / revert operation. The operation runs in a context SEPARATE from the request context: closing the browser tab or the mail
	// client dropping the connection must not abandon the write to Guardium (group member, rule, reinstall) half-way. The policy lease is longer than this.
	ignoreOpTimeout = 4 * time.Minute
	// ignoreRollbackTimeout: separate (short) time for rolling back a failed write; the rollback is attempted even if the operation context has already timed out.
	ignoreRollbackTimeout = 90 * time.Second
	// ignoreLeaseTTL: the policy lease is longer than operation + rollback time (otherwise, on a slow Guardium the lease would drop while the rollback is still running and another operation would enter the same policy).
	ignoreLeaseTTL = ignoreOpTimeout + ignoreRollbackTimeout + time.Minute
	// ignoreFinalizeTimeout: separate time for writing the result record (status updates).
	ignoreFinalizeTimeout = 20 * time.Second
	// ignoreStuckAfter: a proposal/record that stays in "applying" longer than this is considered crashed (longer than the operation time).
	ignoreStuckAfter = 10 * time.Minute
	// ignoreStaleProposalAfter: a pending proposal that has not been refreshed (is no longer detected) for this long is closed.
	ignoreStaleProposalAfter = 14 * 24 * time.Hour
	// ignoreTickBudget: total time that may be spent on expiry/retry in one round; the remaining work is left to the next round.
	ignoreTickBudget = 8 * time.Minute
	// ignoreNoteMax: karar/geri alma notunun en uzun hali (karakter).
	ignoreNoteMax = 500
)

// NewIgnoreService builds the service (does not start it).
func NewIgnoreService(a *Assurance) *IgnoreService {
	s := &IgnoreService{a: a, cache: map[string]ignoreDetectCache{}, burstCache: map[string]burstCache{}, ipHits: map[string][]time.Time{}}
	if a != nil && a.GM != nil {
		s.store = ignoreStore{db: a.GM.getDB}
	}
	if a != nil && a.Alerts != nil {
		s.PublicURL = a.Alerts.PublicURL
	}
	return s
}

// Start starts the background loop that handles expiry and applies left hanging.
func (s *IgnoreService) Start(ctx context.Context) {
	if s == nil || s.started {
		return
	}
	s.started = true
	s.startQSLoop(ctx)
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.tick(ctx)
			}
		}
	}()
}

// tick: collects stuck proposals and records, reverts ignores that have expired or could not be reverted, and cleans up old records. Runs a single instance in the cluster.
func (s *IgnoreService) tick(ctx context.Context) {
	if restoreHold(ctx, s.a.GM.getDB(), "Guardium ignore expiry") {
		return
	}
	release, ok, err := clusterTryLock(ctx, s.a.GM.getDB(), lockIgnoreExpiry)
	if err != nil || !ok {
		return
	}
	defer release()
	if n, err := s.store.reapStuck(ctx, ignoreStuckAfter); err == nil && n > 0 {
		log.Printf("[guardium-ignore] %d stuck applications set back to pending", n)
	}
	if n, err := s.store.reconcileStuckRules(ctx, ignoreStuckAfter); err == nil && n > 0 {
		log.Printf("[guardium-ignore] %d half-finished ignore records were marked for rollback", n)
	}
	if n, err := s.store.expireStalePending(ctx, ignoreStaleProposalAfter); err == nil && n > 0 {
		log.Printf("[guardium-ignore] %d old pending suggestions closed (no longer detected)", n)
	}
	s.expireDue(ctx)
	s.store.purgeOld(ctx)
}

func (s *IgnoreService) publicURL() string { return strings.TrimRight(s.PublicURL, "/") }

// baseURL is the base of the mail links: the public address from the settings, otherwise QUBESIGHT_PUBLIC_URL.
func (s *IgnoreService) baseURL(set IgnoreSettings) string {
	if u := strings.TrimRight(strings.TrimSpace(set.PublicURL), "/"); u != "" {
		return u
	}
	return s.publicURL()
}

// ignoreOpContext is the context of a write operation: it is not affected by cancellation of the request context (keeps its values) and has its own time limit.
func ignoreOpContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), ignoreOpTimeout)
}

// ignoreFinalizeContext is a short, separate context for writing the outcome of an operation to the database (the operation context may have expired).
func ignoreFinalizeContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), ignoreFinalizeTimeout)
}

func cleanNote(note string) string {
	note = trunc(strings.TrimSpace(note), ignoreNoteMax*4)
	if r := []rune(note); len(r) > ignoreNoteMax {
		note = string(r[:ignoreNoteMax])
	}
	return note
}

// ---- denetim ----

func (s *IgnoreService) audit(actor ignoreActor, action, outcome, targetType, targetID string, details map[string]any) {
	if s.a == nil || s.a.Audit == nil {
		return
	}
	sev := "notice"
	if outcome != "success" {
		sev = "warning"
	}
	method := "session"
	if actor.Via == ignoreViaMail {
		method = "mail_link"
	} else if actor.Via == ignoreViaSystem {
		method = "system"
	}
	s.a.Audit.Enqueue(AuditEvent{Category: AuditCatConfig, Action: action, Outcome: outcome, Severity: sev, Actor: actor.Name, ActorRole: actor.Role, AuthMethod: method,
		SourceIP: actor.IP, UserAgent: actor.Agent, TargetType: targetType, TargetID: targetID, Details: details})
}

// ---- proposal ----

// ensureProposal updates the open proposal for the tuple the detector found, or opens a new one. detectorRule: the alarm rule that produces the proposal (proposals that are no longer detected
// are closed only by the same rule).
func (s *IgnoreService) ensureProposal(ctx context.Context, detectorRule string, c tupleActivity, v ignoreVerdict, set IgnoreSettings, evidence map[string]any) (string, error) {
	reasons := append(append([]string{}, v.Hard...), v.Review...)
	p := IgnoreProposal{
		Fingerprint: "guardium_excess|" + c.IgnoreTuple.key()[:24], ReviewReq: len(reasons) > 0, ReviewReasons: reasons, Tuple: c.IgnoreTuple.normalized(),
		TupleKey: c.IgnoreTuple.key(), Evidence: evidence, Mode: set.DefaultMode, Source: "detector", DetectorRule: detectorRule,
	}
	id, created, err := s.store.upsertProposal(ctx, p)
	if err != nil {
		return "", err
	}
	if created {
		s.audit(ignoreActor{Name: "system", Role: "system", Via: ignoreViaSystem}, "guardium_ignore_proposed", "success", "guardium_ignore_proposal", id,
			map[string]any{"tuple": p.Tuple.display(), "review_required": p.ReviewReq, "reasons": reasons, "recent_per_hour": evidence["recent_per_hour"]})
	}
	return id, nil
}

// linkAlert records the alarm of the proposal (the alarm id is known only after the alarm has been opened).
func (s *IgnoreService) linkAlert(ctx context.Context, proposalID string, alertID int64) {
	db, err := s.store.conn()
	if err != nil {
		return
	}
	_, _ = db.ExecContext(ctx, `UPDATE guardium_ignore_proposals SET alert_id = $2 WHERE id = $1 AND alert_id IS DISTINCT FROM $2`, proposalID, alertID)
}

// notificationActions are the actions the notification will carry. Only the Ref is stored in the queue; the links are produced at send time (resolveActions).
func (s *IgnoreService) notificationActions(proposalID string, v ignoreVerdict) []notify.Action {
	var acts []notify.Action
	if v.oneClickAllowed() {
		acts = append(acts,
			notify.Action{Kind: notify.ActionIgnore, Label: "Bu aktiviteyi ignore et", LabelEN: "Ignore this activity", Style: "primary", Ref: proposalID},
			notify.Action{Kind: notify.ActionDismiss, Label: "İzlemeye devam et", LabelEN: "Keep monitoring", Style: "secondary", Ref: proposalID})
	}
	return append(acts, notify.Action{Kind: notify.ActionReview, Label: "QubeSight'ta incele", LabelEN: "Review in QubeSight", Style: "link", Ref: proposalID})
}

// resolveActions produces the action links at send time (NotifyService.ActionResolver). Links are offered only in e-mail, only for pending proposals that can be
// applied from the mail, and only when the settings are on; otherwise a "Review in QubeSight" link remains instead of the button.
func (s *IgnoreService) resolveActions(ctx context.Context, ch channelRuntime, outboxID int64, n *notify.Notification) {
	if len(n.Actions) == 0 {
		return
	}
	// Links are produced only in e-mail. In other channels the actions stay without a URL (only kind/label/ref): no adapter shows an action without a URL, but the webhook
	// payload (mobile/automation) carries the action's ref and can call the authenticated API.
	if ch.Type != ChanSMTP {
		return
	}
	set, err := s.store.settings(ctx)
	if err != nil {
		return
	}
	base := s.baseURL(set)
	if base == "" {
		return
	}
	ttl := time.Duration(set.TokenTTLHours) * time.Hour
	var live []notify.Action
	for _, act := range n.Actions {
		switch act.Kind {
		case notify.ActionReview:
			act.URL = base + "/pipeline?tab=noise&proposal=" + url.QueryEscape(act.Ref)
			live = append(live, act)
		case notify.ActionIgnore, notify.ActionDismiss:
			if !set.Enabled || act.Ref == "" {
				continue
			}
			p, err := s.store.proposal(ctx, act.Ref)
			if err != nil || p.Status != ignoreStatusPending || set.reviewNeeded(p) || checkTuple(p.Tuple, set.protectedRe(), set.MemberSeparator).blocked() {
				continue
			}
			kind := ignoreActionIgnore
			if act.Kind == notify.ActionDismiss {
				kind = ignoreActionDismiss
			}
			token, _, err := s.store.mintToken(ctx, p.ID, kind, ch.ID, outboxID, ttl)
			if err != nil {
				log.Printf("[guardium-ignore] could not create the action token (suggestion %s): %v", p.ID, err)
				continue
			}
			act.URL = base + "/a/" + token
			live = append(live, act)
		default:
			// Actions that carry their own link (e.g. open_report in a report alarm) stay as they are; they used to be dropped silently here.
			if strings.TrimSpace(act.URL) != "" {
				live = append(live, act)
			}
		}
	}
	n.Actions = live // only actions whose link can be produced remain in the e-mail
}

// ---- hatalar ----

// ignoreError is a coded error that can be shown to the user (the HTTP layer picks the status and text by code).
type ignoreError struct {
	Code    string
	Message string
	// MessageEN is the English version of Message (message_en / error_en in the response).
	MessageEN string
	Status    int
	// Transient: the token is given back, the user can retry from the same link.
	Transient bool
}

func (e *ignoreError) Error() string { return e.Code + ": " + e.Message }

// ierr produces a bilingual ignore error: both templates are formatted with the same arguments (the raw details are the same in both languages).
func ierr(status int, code, trFormat, enFormat string, args ...any) *ignoreError {
	return ierrL(status, code, Lf(trFormat, enFormat, args...))
}

// ierrL produces an ignore error with ready-made bilingual text.
func ierrL(status int, code string, msg Loc) *ignoreError {
	return &ignoreError{Code: code, Message: msg.TR, MessageEN: msg.EN, Status: status}
}

// reasonLabelsEN is the English counterpart of reasonLabels (an unknown code stays as it is).
func reasonLabelsEN(codes []string) []string {
	labels := map[string]string{
		"protected_user": "a protected DB user", "policy_violations": "produced policy violations", "failed_logins": "has failed logins",
		"sensitive_access": "accessed sensitive objects", "db_user_missing": "no DB user", "too_broad": "tuple too broad (no client IP and program)",
		"bad_chars": "unsupported characters in values", "bad_client_ip": "invalid client address",
		"incomplete_tuple":    "incomplete tuple (no client IP or source program): it covers all clients / programs of that user",
		"aws_managed_user":    "rdsadmin (RDSSEC on Oracle) and azuresu are Amazon RDS/Aurora's and Azure PostgreSQL's own management users; some audits require its activity, so it is never summarized or ignored automatically",
		"signals_unavailable": "violation / failed login / sensitive access signals could not be verified (summary table missing, behind or unreadable)",
	}
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if l, ok := labels[c]; ok {
			out = append(out, l)
		} else {
			out = append(out, c)
		}
	}
	return out
}

func transient(e *ignoreError) *ignoreError {
	e.Transient = true
	return e
}

// isLeaseConflict: the policy is locked by another operation (nothing was written).
func isLeaseConflict(err error) bool { return errors.Is(err, guardiumsync.ErrLeaseConflict) }

// ---- uygulama ----

// IgnoreApplyRequest is the request to apply a proposal.
type IgnoreApplyRequest struct {
	Mode  string      `json:"mode"`
	TTL   *int        `json:"ttl_days"` // nil: default from the settings; 0: unlimited
	Note  string      `json:"note"`
	Ack   bool        `json:"acknowledge_review"`
	Actor ignoreActor `json:"-"`
}

// IgnoreApplyResult is the result of the apply.
type IgnoreApplyResult struct {
	Proposal IgnoreProposal `json:"proposal"`
	Rule     IgnoreRule     `json:"rule"`
	Log      []string       `json:"log"`
}

// deniedApply writes a rejected apply attempt to the audit log (those caught by the permission/gate checks): who could not apply which tuple, and why.
func (s *IgnoreService) deniedApply(req IgnoreApplyRequest, p IgnoreProposal, e *ignoreError) *ignoreError {
	s.audit(req.Actor, "guardium_ignore_apply_denied", "failure", "guardium_ignore_proposal", p.ID,
		map[string]any{"tuple": p.Tuple.display(), "code": e.Code, "reason": trunc(e.Message, 300), "via": req.Actor.Via})
	return e
}

// Apply applies an ignore proposal: writes the tuple member to the Guardium group, ensures the ignore rule at the top of the policy and reinstalls
// the policy. Of two concurrent calls only one applies; if it fails, the proposal goes back to pending and Guardium returns to its old state.
//
// Order (crash-resilient): validate -> claim the proposal -> OPEN the ignore record as "applying" (rate limit at this stage, under the same lock) -> write to Guardium -> activate the record.
// Because the record is opened BEFORE the first write to Guardium, a revertible trace remains even if the process dies during the write (the reconcile loop reverts it).
func (s *IgnoreService) Apply(ctx context.Context, proposalID string, req IgnoreApplyRequest) (IgnoreApplyResult, *ignoreError) {
	var res IgnoreApplyResult
	req.Note = cleanNote(req.Note)
	set, err := s.store.settings(ctx)
	if err != nil {
		return res, ierr(500, "store", "ayarlar okunamadı: %v", "settings could not be read: %v", err)
	}
	p, err := s.store.proposal(ctx, proposalID)
	if err != nil {
		return res, ierr(404, "not_found", "öneri bulunamadı", "proposal not found")
	}
	if !set.Enabled {
		return res, s.deniedApply(req, p, ierr(409, "disabled", "Guardium ignore özelliği devre dışı (Boru Hattı → Gürültü yönetimi → Ayarlar)", "the Guardium ignore feature is off (Pipeline → Noise management → Settings)"))
	}
	if strings.TrimSpace(set.PolicyName) == "" {
		return res, ierr(409, "policy_not_set", "ignore kuralının yazılacağı Guardium politikası seçilmemiş", "no Guardium policy is selected for the ignore rule")
	}
	if p.Status != ignoreStatusPending {
		return res, ierr(409, "not_pending", "öneri artık bekleyen durumda değil (%s)", "the proposal is no longer pending (%s)", p.Status)
	}
	verdict := checkTuple(p.Tuple, set.protectedRe(), set.MemberSeparator)
	if verdict.blocked() {
		return res, s.deniedApply(req, p, ierrL(422, "tuple_not_allowed", L("bu demet ignore edilemez: "+strings.Join(reasonLabels(verdict.Hard), "; "), "this tuple cannot be ignored: "+strings.Join(reasonLabelsEN(verdict.Hard), "; "))))
	}
	// After the proposal was opened, the tuple may have produced a violation / failed login / sensitive access (or the summary cannot be read reliably): the flags are recomputed AT APPLY TIME.
	liveReasons, _, _ := s.signalReasons(ctx, set, p.Tuple)
	reviewReasons := unionStrings(p.ReviewReasons, verdict.Review, liveReasons)
	needsReview := p.ReviewReq || verdict.needsReview() || len(liveReasons) > 0
	if needsReview {
		if req.Actor.Via == ignoreViaMail {
			return res, s.deniedApply(req, p, ierrL(403, "review_required", L("bu öneri postadan uygulanamaz; QubeSight'ta inceleyip onaylayın ("+strings.Join(reasonLabels(reviewReasons), "; ")+")",
				"this proposal cannot be applied from e-mail; review and approve it in QubeSight ("+strings.Join(reasonLabelsEN(reviewReasons), "; ")+")")))
		}
		if !req.Ack {
			return res, s.deniedApply(req, p, ierrL(412, "ack_required", L("bu öneri inceleme gerektiriyor ("+strings.Join(reasonLabels(reviewReasons), "; ")+"): uygulamak için açıkça onaylayın",
				"this proposal requires review ("+strings.Join(reasonLabelsEN(reviewReasons), "; ")+"): approve it explicitly to apply")))
		}
	}
	mode := firstNonEmpty(req.Mode, p.Mode, set.DefaultMode)
	if _, ok := ignoreModeOf(mode); !ok {
		return res, ierr(400, "bad_mode", "bilinmeyen ignore düzeyi: %q", "unknown ignore level: %q", mode)
	}
	// The level of the policy determines the group type/name and the rule action (a session rule is bound only to the "Tuples" group, its actions are different);
	// the record uses the same group when reverting.
	sessionPolicy := s.policyIsSession(ctx, set.PolicyName)
	action, actionOK := set.actionFor(mode, sessionPolicy)
	if !actionOK {
		return res, ierr(409, "mode_unsupported", "%q oturum düzeyinde bir politika: Guardium oturum kuralında SQL düzeyi ignore yoktur, \"Oturum seviyesi\" ignore düzeyini seçin",
			"%q is a session-level policy: Guardium session rules have no SQL-level ignore, choose the \"Session level\" ignore level", set.PolicyName)
	}
	ttlDays := set.DefaultTTLDays
	if req.TTL != nil {
		ttlDays = *req.TTL
	}
	if ttlDays < 0 || ttlDays > 3650 {
		return res, ierr(400, "bad_ttl", "süre 0 (süresiz) ile 3650 gün arasında olmalı", "the duration must be between 0 (unlimited) and 3650 days")
	}

	// From here on it is separate from the request context (see ignoreOpTimeout).
	opCtx, cancel := ignoreOpContext(ctx)
	defer cancel()
	release := func(msg string) {
		fc, fcancel := ignoreFinalizeContext(ctx)
		defer fcancel()
		_ = s.store.releaseProposal(fc, p.ID, msg)
	}

	claimed, ok, err := s.store.claimProposal(opCtx, proposalID)
	if err != nil {
		return res, ierr(500, "store", "öneri kilitlenemedi: %v", "the proposal could not be locked: %v", err)
	}
	if !ok {
		return res, ierr(409, "already_processing", "öneri şu anda başka bir istekle işleniyor ya da karara bağlandı", "the proposal is being processed by another request or has already been decided")
	}
	p = claimed

	rule := IgnoreRule{ProposalID: p.ID, Tuple: p.Tuple.normalized(), TupleKey: p.TupleKey, Member: p.Tuple.member(set.MemberSeparator), Mode: mode, ActionName: action,
		PolicyName: set.PolicyName, GroupDesc: set.groupDescFor(mode, sessionPolicy), RuleDesc: set.ruleDesc(mode), CreatedBy: req.Actor.Name, CreatedVia: req.Actor.Via}
	if ttlDays > 0 {
		exp := time.Now().UTC().Add(time.Duration(ttlDays) * 24 * time.Hour)
		rule.ExpiresAt = &exp
	}
	ruleID, rerr := s.store.reserveRule(opCtx, rule, set.MaxAppliesPerHour)
	switch {
	case errors.Is(rerr, errIgnoreRateLimited):
		release("saatlik ignore sınırı")
		return res, s.deniedApply(req, p, transient(ierr(429, "rate_limited", "saatlik ignore sınırına ulaşıldı (%d): bir süre sonra yeniden deneyin", "the hourly ignore limit was reached (%d): try again later", set.MaxAppliesPerHour)))
	case errors.Is(rerr, errIgnoreRuleBusy):
		return s.resolveBusy(ctx, opCtx, p, mode, req)
	case rerr != nil:
		release("ignore kaydı açılamadı: " + rerr.Error())
		return res, transient(ierr(500, "store", "ignore kaydı açılamadı: %v", "the ignore record could not be opened: %v", rerr))
	}

	wres, werr := s.writeIgnore(opCtx, set, p.Tuple, mode, sessionPolicy, req.Actor)
	if werr != nil {
		status := ignoreRuleFailed
		if !wres.Clean {
			status = ignoreRuleRevertFailed
		}
		fc, fcancel := ignoreFinalizeContext(ctx)
		_ = s.store.failRule(fc, ruleID, status, werr.Error(), wres.Log)
		_ = s.store.releaseProposal(fc, p.ID, werr.Error())
		fcancel()
		s.audit(req.Actor, "guardium_ignore_apply_failed", "failure", "guardium_ignore_proposal", p.ID,
			map[string]any{"tuple": p.Tuple.display(), "mode": mode, "error": trunc(werr.Error(), 500), "log": wres.Log, "rolled_back": wres.Clean, "leftover": wres.Leftover})
		switch {
		case !wres.Clean:
			return res, transient(ierr(502, "guardium_failed", "Guardium'a yazılamadı (%v) ve değişiklik tamamen geri alınamadı (%s); sistem birkaç dakikada bir yeniden dener, ayrıntı Gürültü yönetimi → Etkin ignore'larda", "writing to Guardium failed (%v) and the change could not be fully rolled back (%s); the system retries every few minutes, details under Noise management → Active ignores",
				werr, strings.Join(wres.Leftover, "; ")))
		case isLeaseConflict(werr):
			return res, transient(ierr(409, "policy_locked", "ignore politikası şu anda başka bir işlem tarafından değiştiriliyor: biraz sonra yeniden deneyin", "the ignore policy is being changed by another operation: try again shortly"))
		case errors.Is(werr, errNoInstalledAppliance):
			return res, transient(ierr(409, "no_installed_appliance", "%v", "%v", werr))
		}
		return res, transient(ierr(502, "guardium_failed", "Guardium'a yazılamadı (Guardium eski haline döndürüldü): %v", "writing to Guardium failed (Guardium was restored to its previous state): %v", werr))
	}

	// Written to Guardium: activate the record (retried for short-lived database errors).
	var actErr error
	for i := 0; i < 3; i++ {
		fc, fcancel := ignoreFinalizeContext(ctx)
		actErr = s.store.activateRule(fc, ruleID, wres.Log)
		fcancel()
		if actErr == nil {
			break
		}
		time.Sleep(time.Duration(i+1) * 300 * time.Millisecond)
	}
	if actErr != nil {
		// The change in Guardium is in place but the record stayed "applying": the reconcile loop marks it as to be reverted and Guardium is cleaned up. The user is told explicitly.
		release("ignore kaydı etkinleştirilemedi: " + actErr.Error())
		s.audit(req.Actor, "guardium_ignore_apply_failed", "failure", "guardium_ignore_proposal", p.ID,
			map[string]any{"tuple": p.Tuple.display(), "mode": mode, "error": trunc(actErr.Error(), 500), "stage": "activate"})
		return res, transient(ierr(500, "store", "ignore kaydı etkinleştirilemedi: %v — Guardium'daki değişiklik birkaç dakika içinde otomatik geri alınacak", "the ignore record could not be activated: %v — the change in Guardium will be rolled back automatically within a few minutes", actErr))
	}
	fc, fcancel := ignoreFinalizeContext(ctx)
	defer fcancel()
	if err := s.store.finishApplied(fc, p.ID, req.Actor, req.Note, ruleID); err != nil {
		log.Printf("[guardium-ignore] could not write the suggestion state (%s): %v", p.ID, err)
	}
	_ = s.store.revokeProposalTokens(fc, p.ID)
	details := map[string]any{"tuple": p.Tuple.display(), "member": rule.Member, "mode": mode, "action": rule.ActionName, "policy": set.PolicyName, "ttl_days": ttlDays, "rule_id": ruleID, "note": req.Note}
	if needsReview {
		details["acknowledged_review"] = true
		details["review_reasons"] = reviewReasons
	}
	s.audit(req.Actor, "guardium_ignore_applied", "success", "guardium_ignore_proposal", p.ID, details)
	res.Proposal, _ = s.store.proposal(fc, p.ID)
	res.Rule, _ = s.store.rule(fc, ruleID)
	res.Log = wres.Log
	return res, nil
}

// resolveBusy: a live ignore record already exists for this tuple and level. If it is active, the apply completes idempotently (nothing is rewritten to Guardium); if it is being written or could not be reverted,
// the proposal returns to pending and the user is informed.
func (s *IgnoreService) resolveBusy(ctx, opCtx context.Context, p IgnoreProposal, mode string, req IgnoreApplyRequest) (IgnoreApplyResult, *ignoreError) {
	var res IgnoreApplyResult
	fc, fcancel := ignoreFinalizeContext(ctx)
	defer fcancel()
	existing, found, err := s.store.liveRule(opCtx, p.TupleKey, mode)
	if err != nil || !found {
		_ = s.store.releaseProposal(fc, p.ID, "ignore kaydı belirlenemedi")
		return res, transient(ierr(409, "already_processing", "bu demet için bir ignore işlemi sürüyor: biraz sonra yeniden deneyin", "an ignore operation is in progress for this tuple: try again shortly"))
	}
	switch existing.Status {
	case ignoreRuleActive:
		if err := s.store.finishApplied(fc, p.ID, req.Actor, req.Note, existing.ID); err != nil {
			log.Printf("[guardium-ignore] could not write the suggestion state (%s): %v", p.ID, err)
		}
		_ = s.store.revokeProposalTokens(fc, p.ID)
		s.audit(req.Actor, "guardium_ignore_applied", "success", "guardium_ignore_proposal", p.ID,
			map[string]any{"tuple": p.Tuple.display(), "mode": mode, "rule_id": existing.ID, "already_active": true})
		res.Proposal, _ = s.store.proposal(fc, p.ID)
		res.Rule = existing
		res.Log = []string{"bu demet için ignore zaten etkin; Guardium'a yeniden yazılmadı"}
		return res, nil
	case ignoreRuleApplying:
		_ = s.store.releaseProposal(fc, p.ID, "bu demet için ignore şu anda uygulanıyor")
		return res, transient(ierr(409, "already_processing", "bu demet için ignore şu anda uygulanıyor: biraz sonra yeniden deneyin", "ignore is being applied for this tuple right now: try again shortly"))
	}
	_ = s.store.releaseProposal(fc, p.ID, "önceki ignore geri alınamadı; geri alma yeniden deneniyor")
	return res, transient(ierr(409, "revert_pending", "bu demetin önceki ignore'u Guardium'dan kaldırılamadı ve sistem kaldırmayı yeniden deniyor; tamamlanınca yeniden uygulayabilirsiniz", "the previous ignore of this tuple could not be removed from Guardium and the system is retrying the removal; you can apply it again once it completes"))
}

// ignoreWriteResult is the result of the write to Guardium.
type ignoreWriteResult struct {
	Log []string
	// Clean (meaningful only on failure): Guardium returned to its state before this call. false: there are items that could not be reverted (Leftover); the record becomes "revert_failed"
	// and is retried by the system.
	Clean    bool
	Leftover []string
}

// ignoreWrite tracks the progress of a single apply on Guardium: on failure exactly what this call wrote is reverted.
type ignoreWrite struct {
	g                           *ignoreGuardium
	policy, groupDesc, ruleDesc string
	member                      string
	groupID                     int64
	added                       bool     // the member was added by this call (or may have been added)
	maybeAdded                  bool     // the add was reported successful but could not be read back from the group (may be a format difference): removal is still attempted
	uncertain                   bool     // the member write failed with an UNCERTAIN result (timeout): it may appear later; a tracking record is left and the system looks again
	ruleCreated                 bool     // the rule was created by this call (even if left half-done)
	reinstalled                 []string // devices that may carry the new policy: those whose reinstall completed + those that failed with an uncertain result
}

// rollback reverts a failed write. The ORDER matters: no rule bound to an empty (or soon-to-be-empty) group is left behind. If this call created the rule, or the group will become empty
// (or the membership cannot be read: the safe side), the rule is deleted FIRST; if it cannot be deleted, the member is left in place too (the rule exists only with a non-empty group) and the result is "not clean".
// A manually modified rule (not bound to the tuple group) is not touched.
func (w *ignoreWrite) rollback(ctx context.Context) ignoreWriteResult {
	g := w.g
	res := ignoreWriteResult{Clean: true}
	if !w.added && !w.ruleCreated {
		return res
	}
	others, known, present := 0, false, false
	if members, err := g.groupMembers(ctx, w.groupID); err == nil {
		known = true
		for _, m := range members {
			if memberKey(m) != memberKey(w.member) {
				others++
			} else {
				present = true
			}
		}
	}
	switch {
	case w.ruleCreated:
		if err := g.deleteRuleIfPresent(ctx, w.policy, w.ruleDesc, ""); err != nil {
			g.note("yarattığımız kural silinemedi (üye de bırakıldı): %v", err)
			res.Clean = false
			res.Leftover = append(res.Leftover, "ignore kuralı "+w.ruleDesc)
			return res
		}
	case !known || others == 0:
		if err := g.deleteRuleIfPresent(ctx, w.policy, w.ruleDesc, w.groupDesc); err != nil {
			g.note("grup boşalacak ama kural silinemedi (üye de bırakıldı): %v", err)
			res.Clean = false
			res.Leftover = append(res.Leftover, "ignore kuralı "+w.ruleDesc)
			return res
		}
	}
	if w.added {
		if known && !present && !w.maybeAdded {
			g.note("tuple üyesi grupta görünmüyor; çıkarılacak bir şey yok: %s", w.member)
		} else if err := g.removeMember(ctx, w.groupDesc, w.member); err != nil {
			g.note("üye geri alınamadı: %s: %v", w.member, err)
			res.Clean = false
			res.Leftover = append(res.Leftover, "tuple üyesi "+w.member)
		} else {
			g.note("tuple üyesi geri alındı: %s", w.member)
		}
	}
	if len(w.reinstalled) > 0 {
		// The reverted state is reinstalled on every device that MAY have received the new (ignore) policy: not only those that reported success but also those whose call
		// failed with an uncertain result (such as a timeout) - Guardium may have completed the install even though the call broke. A device that Guardium definitively rejected is still running the old policy and is not pushed to.
		if _, _, err := g.reinstallOn(ctx, w.policy, w.reinstalled); err != nil {
			g.note("yeni politikayı almış olabilecek cihazlar eski politikaya döndürülemedi: %v", err)
			res.Clean = false
			res.Leftover = append(res.Leftover, "politika yeniden yüklemesi")
		}
	}
	if w.uncertain {
		// The member write timed out: Guardium may complete the operation later. A trace is left (revert_failed); the system looks every 5 minutes and removes the member if it has appeared.
		res.Clean = false
		res.Leftover = append(res.Leftover, "tuple üyesi yazımı belirsiz ("+w.member+")")
	}
	return res
}

// writeIgnore runs the Guardium steps under the lock. On error it reverts what THIS call wrote (does not leave a half ignore); reports the result in detail.
// policyIsSession: whether the ignore policy is at session level (live from Guardium, from the synced list if unreadable; no if neither is available).
func (s *IgnoreService) policyIsSession(ctx context.Context, policy string) bool {
	if s.a == nil || s.a.GM == nil || strings.TrimSpace(policy) == "" {
		return false
	}
	g, err := s.a.GM.newIgnoreGuardium(ctx)
	if err != nil {
		return false
	}
	return g.sessionLevelPolicy(ctx, policy)
}

func (s *IgnoreService) writeIgnore(ctx context.Context, set IgnoreSettings, tuple IgnoreTuple, mode string, sessionPolicy bool, actor ignoreActor) (res ignoreWriteResult, err error) {
	if s.a == nil || s.a.GM == nil {
		return ignoreWriteResult{Clean: true}, errors.New("Guardium entegrasyonu bulunamadı")
	}
	gm := s.a.GM
	g, err := gm.newIgnoreGuardium(ctx)
	if err != nil {
		return ignoreWriteResult{Clean: true}, err
	}
	engine := gm.GetSyncEngine()
	lease, lerr := engine.LeaseMgr.Acquire(guardiumsync.TargetTypePolicy, set.PolicyName, actor.Name, ignoreLeaseTTL)
	if lerr != nil {
		return ignoreWriteResult{Clean: true}, fmt.Errorf("politika şu anda başka bir işlem tarafından kilitli: %w", lerr)
	}
	defer func() { _ = engine.LeaseMgr.Release(lease.ID) }()
	defer func() { res.Log = g.log }()

	// The level was determined once at the start of the apply: the group type, the group name (also the one in the record) and the rule type/criterion rest on the same decision.
	g.sessionLevel = map[string]bool{normSpace(set.PolicyName): sessionPolicy}
	w := &ignoreWrite{g: g, policy: set.PolicyName, groupDesc: set.groupDescFor(mode, sessionPolicy), ruleDesc: set.ruleDesc(mode), member: tuple.member(set.MemberSeparator)}
	action, _ := set.actionFor(mode, sessionPolicy)
	fail := func(cause error) (ignoreWriteResult, error) {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ignoreRollbackTimeout)
		defer cancel()
		return w.rollback(rctx), cause
	}

	// If the installed devices are unknown it is rejected WITHOUT writing ANYTHING to Guardium: if the policy could not be reinstalled the ignore would be left half-done.
	hosts, src := g.installedAppliances(ctx, set.PolicyName)
	if len(hosts) == 0 {
		return ignoreWriteResult{Clean: true}, noInstalledError(set.PolicyName)
	}
	g.note("politikanın kurulu olduğu cihazlar (%s): %s", src, strings.Join(hosts, ", "))

	before, _ := g.rules(ctx, set.PolicyName)
	_, _ = engine.Snapshots.CreateSnapshot(ctx, guardiumsync.TargetTypePolicy, set.PolicyName, before, actor.Name, "ignore öncesi: "+tuple.display())

	gr, err := g.ensureGroupFor(ctx, set, w.groupDesc, sessionPolicy)
	if err != nil {
		return ignoreWriteResult{Clean: true}, err
	}
	w.groupID = gr.ID
	members, err := g.groupMembers(ctx, gr.ID)
	if err != nil {
		return ignoreWriteResult{Clean: true}, err
	}
	if hasMember(members, w.member) {
		g.note("tuple üyesi zaten grupta: %s", w.member)
	} else {
		aerr := g.addMember(ctx, w.groupDesc, w.member)
		// Even if the call returned an error (such as a timeout) the member may have been written: determined by reading from the group.
		cur, rerr := g.groupMembers(ctx, gr.ID)
		switch {
		case rerr != nil:
			w.added = true // state cannot be read: assumed to be written (the revert is idempotent)
			return fail(fmt.Errorf("tuple üyesi doğrulanamadı (%s): %v", w.member, firstErr(aerr, rerr)))
		case hasMember(cur, w.member):
			w.added = true
			if aerr != nil {
				return fail(fmt.Errorf("tuple üyesi eklenirken hata alındı ama yazılmış görünüyor (%s): %w", w.member, aerr))
			}
			g.note("tuple üyesi eklendi: %s", w.member)
		case aerr != nil && isAmbiguousFailure(aerr):
			// The write call ended with an uncertain error such as a timeout and the member is not currently visible in the group: Guardium may complete the operation later. Not counted as clean (a trace is left).
			w.added, w.uncertain = true, true
			return fail(fmt.Errorf("tuple üyesi eklenirken belirsiz hata (%s): %w", w.member, aerr))
		case aerr != nil:
			return ignoreWriteResult{Clean: true}, fmt.Errorf("tuple üyesi eklenemedi (%s): %w", w.member, aerr)
		default:
			// The add was reported successful but could not be read back from the group (Guardium's display format may differ): the member was most likely written; the revert attempts the removal anyway.
			w.added, w.maybeAdded = true, true
			return fail(fmt.Errorf("tuple üyesi yazıldı ama gruptan okunamadı (%s); Guardium şunu gösteriyor: %v", w.member, cur))
		}
	}
	created, err := g.ensureRule(ctx, set.PolicyName, w.ruleDesc, w.groupDesc, action)
	w.ruleCreated = created
	if err != nil {
		return fail(err)
	}
	done, maybe, err := g.reinstallOn(ctx, set.PolicyName, hosts)
	w.reinstalled = append(append([]string{}, done...), maybe...)
	if err != nil {
		return fail(err)
	}
	after, _ := g.rules(ctx, set.PolicyName)
	_, _ = engine.Snapshots.CreateSnapshot(ctx, guardiumsync.TargetTypePolicy, set.PolicyName, after, actor.Name, "ignore sonrası: "+tuple.display())
	_, _ = engine.Audit.Log(ctx, actor.Name, actor.Role, "ignore_apply", guardiumsync.TargetTypePolicy, set.PolicyName,
		jsonText(map[string]interface{}{"rules": len(before)}), jsonText(map[string]interface{}{"rules": len(after), "member": w.member, "mode": mode}), "success", actor.IP)
	g.refreshPolicyView(ctx, set.PolicyName)
	return ignoreWriteResult{Clean: true}, nil
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// refreshPolicyView refreshes the rule cache (ClickHouse) of the Policies page: so the ignore rule is visible there immediately and disappears when reverted. Best effort; only on real
// Guardium (skipped if there is a fake REST in tests). The general refresh only adds (ReplacingMergeTree): the cache rows of rules no longer in Guardium
// would stay, and a reverted ignore rule would keep appearing as a ghost on the Policies page; therefore rows not present live are deleted separately.
func (g *ignoreGuardium) refreshPolicyView(ctx context.Context, policy string) {
	invalidatePoliciesListCache()
	if g.gm == nil || g.gm.Repo == nil || g.gm.Repo.Conn == nil || g.gm.healthRESTCall != nil {
		return
	}
	rules, err := g.gm.fetchPolicyRulesFromGuardium(ctx, g.cmIP, g.tok, policy, 0)
	if err != nil {
		log.Printf("[guardium-ignore] could not refresh the policy view (%s): %v", policy, err)
		return
	}
	live := make([]int64, 0, len(rules))
	for _, r := range rules {
		live = append(live, r.RuleID)
	}
	if err := pruneCachedPolicyRules(ctx, g.gm, policy, live); err != nil {
		log.Printf("[guardium-ignore] could not clear the policy cache (%s): %v", policy, err)
	}
}

// pruneCachedPolicyRules deletes those cached rule rows of the policy that are no longer in Guardium (liveIDs). The deletion is asynchronous (a ClickHouse mutation); live rules are not affected.
func pruneCachedPolicyRules(ctx context.Context, gm *GuardiumManager, policy string, liveIDs []int64) error {
	if len(liveIDs) == 0 {
		return gm.Repo.Conn.Exec(ctx, `ALTER TABLE guardium_policy_rules DELETE WHERE policy_name = ?`, policy)
	}
	return gm.Repo.Conn.Exec(ctx, `ALTER TABLE guardium_policy_rules DELETE WHERE policy_name = ? AND rule_id NOT IN (?)`, policy, liveIDs)
}

// ---- link ----

// IssueLink produces a single-use approval link for a proposal (e.g. to forward to the responsible person from a chat). The link follows the same rules as the mail link:
// the preview changes nothing, it is applied with the button on the approval page, used once, and expires. No link is produced for proposals that require review
// (neither for ignore nor for "keep watching": silencing the re-proposal of a tuple under review by link is also a decision and must be made with a session).
func (s *IgnoreService) IssueLink(ctx context.Context, proposalID, action string, actor ignoreActor) (string, time.Time, *ignoreError) {
	if action != ignoreActionIgnore && action != ignoreActionDismiss {
		return "", time.Time{}, ierr(400, "bad_action", "eylem ignore ya da dismiss olmalı", "the action must be ignore or dismiss")
	}
	set, err := s.store.settings(ctx)
	if err != nil {
		return "", time.Time{}, ierr(500, "store", "ayarlar okunamadı: %v", "settings could not be read: %v", err)
	}
	if action == ignoreActionIgnore && !set.Enabled {
		return "", time.Time{}, ierr(409, "disabled", "ignore özelliği devre dışı", "the ignore feature is off")
	}
	p, err := s.store.proposal(ctx, proposalID)
	if err != nil {
		return "", time.Time{}, ierr(404, "not_found", "öneri bulunamadı", "proposal not found")
	}
	if p.Status != ignoreStatusPending {
		return "", time.Time{}, ierr(409, "not_pending", "öneri artık bekleyen durumda değil (%s)", "the proposal is no longer pending (%s)", p.Status)
	}
	if set.reviewNeeded(p) || checkTuple(p.Tuple, set.protectedRe(), set.MemberSeparator).blocked() {
		return "", time.Time{}, ierr(403, "review_required", "bu öneri için bağlantı üretilemez; QubeSight'ta inceleyip karar verin", "a link cannot be created for this proposal; review and decide in QubeSight")
	}
	ttl := time.Duration(set.TokenTTLHours) * time.Hour
	token, id, err := s.store.mintToken(ctx, p.ID, action, "link:"+actor.Name, 0, ttl)
	if err != nil {
		return "", time.Time{}, ierr(500, "store", "bağlantı üretilemedi: %v", "the link could not be created: %v", err)
	}
	path := "/a/" + token
	s.audit(actor, "guardium_ignore_link_issued", "success", "guardium_ignore_proposal", p.ID, map[string]any{"action": action, "token_id": id, "tuple": p.Tuple.display(), "ttl_hours": set.TokenTTLHours})
	return s.baseURL(set) + path, time.Now().UTC().Add(ttl), nil
}

// ---- reddetme ----

// Decline rejects the pending proposal: the tuple is not proposed again for snooze days; Guardium is not touched. A proposal that requires review cannot be declined from the mail (by link):
// silencing its re-proposal is also a security decision.
func (s *IgnoreService) Decline(ctx context.Context, proposalID string, actor ignoreActor, note string, snoozeDays int) (IgnoreProposal, *ignoreError) {
	note = cleanNote(note)
	set, serr := s.store.settings(ctx)
	if serr != nil {
		return IgnoreProposal{}, ierr(500, "store", "ayarlar okunamadı: %v", "settings could not be read: %v", serr)
	}
	if snoozeDays <= 0 {
		snoozeDays = set.SnoozeDays
	}
	if snoozeDays > 365 {
		return IgnoreProposal{}, ierr(400, "bad_snooze", "erteleme süresi en çok 365 gün olabilir", "the snooze period can be at most 365 days")
	}
	if actor.Via == ignoreViaMail {
		if cur, err := s.store.proposal(ctx, proposalID); err == nil && set.reviewNeeded(cur) {
			e := ierr(403, "review_required", "bu öneri postadan karara bağlanamaz; QubeSight'ta inceleyin", "this proposal cannot be decided from e-mail; review it in QubeSight")
			s.audit(actor, "guardium_ignore_decline_denied", "failure", "guardium_ignore_proposal", proposalID, map[string]any{"code": e.Code, "via": actor.Via})
			return IgnoreProposal{}, e
		}
	}
	p, ok, err := s.store.decline(ctx, proposalID, actor, note, snoozeDays)
	if err != nil {
		return IgnoreProposal{}, ierr(500, "store", "öneri reddedilemedi: %v", "the proposal could not be declined: %v", err)
	}
	if !ok {
		cur, gerr := s.store.proposal(ctx, proposalID)
		if gerr != nil {
			return IgnoreProposal{}, ierr(404, "not_found", "öneri bulunamadı", "proposal not found")
		}
		return cur, ierr(409, "not_pending", "öneri artık bekleyen durumda değil (%s)", "the proposal is no longer pending (%s)", cur.Status)
	}
	_ = s.store.revokeProposalTokens(ctx, proposalID)
	s.audit(actor, "guardium_ignore_declined", "success", "guardium_ignore_proposal", proposalID,
		map[string]any{"tuple": p.Tuple.display(), "snooze_days": snoozeDays, "note": note})
	return p, nil
}

// ---- manual proposal ----

// CreateManual opens a pending proposal for a tuple (independent of the detector); the user then applies it with Apply. A manual proposal goes through the SAME safety gates as a detector proposal:
// if the tuple produced a policy violation / failed login / sensitive object access in the last 24 hours, or is a protected user, it becomes "review required" (asks for explicit approval).
func (s *IgnoreService) CreateManual(ctx context.Context, t IgnoreTuple, mode string, actor ignoreActor) (IgnoreProposal, *ignoreError) {
	set, err := s.store.settings(ctx)
	if err != nil {
		return IgnoreProposal{}, ierr(500, "store", "ayarlar okunamadı: %v", "settings could not be read: %v", err)
	}
	t = t.normalized()
	v := checkTuple(t, set.protectedRe(), set.MemberSeparator)
	if v.blocked() {
		return IgnoreProposal{}, ierrL(422, "tuple_not_allowed", L("bu demet ignore edilemez: "+strings.Join(reasonLabels(v.Hard), "; "), "this tuple cannot be ignored: "+strings.Join(reasonLabelsEN(v.Hard), "; ")))
	}
	if mode == "" {
		mode = set.DefaultMode
	}
	if _, ok := ignoreModeOf(mode); !ok {
		return IgnoreProposal{}, ierr(400, "bad_mode", "bilinmeyen ignore düzeyi: %q", "unknown ignore level: %q", mode)
	}
	extra, sig, sigOK := s.signalReasons(ctx, set, t)
	reasons := unionStrings(v.Review, extra)
	evidence := map[string]any{"manual": true, "created_by": actor.Name}
	if sigOK {
		evidence["window_hours"] = 24
		evidence["recent_events"] = sig.Events
		evidence["violations"] = sig.Violations
		evidence["failed_logins"] = sig.FailedLogins
		evidence["sensitive_objects"] = sig.SensitiveObjects
	}
	p := IgnoreProposal{Fingerprint: "manual|" + t.key()[:24], ReviewReq: len(reasons) > 0, ReviewReasons: reasons, Tuple: t, TupleKey: t.key(), Mode: mode, Source: "manual", Evidence: evidence}
	id, _, err := s.store.upsertProposal(ctx, p)
	if err != nil {
		return IgnoreProposal{}, ierr(500, "store", "öneri yazılamadı: %v", "the proposal could not be written: %v", err)
	}
	s.audit(actor, "guardium_ignore_proposed", "success", "guardium_ignore_proposal", id, map[string]any{"tuple": t.display(), "manual": true, "review_required": len(reasons) > 0, "reasons": reasons})
	out, _ := s.store.proposal(ctx, id)
	return out, nil
}

// ---- revert / expiry ----

// Revert reverts an active (or unreverted) ignore entry: the tuple member is removed from the group (if it is the last member the rule is deleted first) and the policy is reinstalled.
// If the lock is held by another operation the state is NOT CHANGED (nothing was written; can be retried); if it cannot be removed from Guardium the record becomes "revert_failed" and the system retries.
func (s *IgnoreService) Revert(ctx context.Context, ruleID int64, actor ignoreActor, note string) (IgnoreRule, *ignoreError) {
	note = cleanNote(note)
	r, err := s.store.rule(ctx, ruleID)
	if err != nil {
		return IgnoreRule{}, ierr(404, "not_found", "ignore girdisi bulunamadı", "ignore entry not found")
	}
	if r.Status != ignoreRuleActive && r.Status != ignoreRuleRevertFailed {
		return r, ierr(409, "not_active", "ignore girdisi etkin değil (%s)", "the ignore entry is not active (%s)", r.Status)
	}
	opCtx, cancel := ignoreOpContext(ctx)
	defer cancel()
	// BEFORE touching Guardium the active record is put into the "retryable" state (revert_failed + marker) (like the "applying" trace of Apply): if the process dies after cleaning Guardium but before
	// updating the record, or the database write fails, the record does not keep appearing "active"; the background round completes the revert idempotently.
	flipped := false
	if r.Status == ignoreRuleActive {
		fc, fcancel := ignoreFinalizeContext(ctx)
		ok, ferr := s.store.beginRevert(fc, r.ID)
		fcancel()
		if ferr != nil {
			return r, transient(ierr(500, "store", "geri alma başlatılamadı: %v", "the rollback could not be started: %v", ferr))
		}
		if !ok { // another operation started or finished the revert at the same time
			fc, fcancel := ignoreFinalizeContext(ctx)
			cur, _ := s.store.rule(fc, r.ID)
			fcancel()
			if cur.Status == ignoreRuleActive || cur.Status == ignoreRuleRevertFailed {
				return cur, transient(ierr(409, "already_processing", "bu ignore şu anda başka bir istekle geri alınıyor: biraz sonra yeniden deneyin", "this ignore is being rolled back by another request: try again shortly"))
			}
			return cur, ierr(409, "not_active", "ignore girdisi etkin değil (%s)", "the ignore entry is not active (%s)", cur.Status)
		}
		flipped = true
	}
	s.store.touchAttempt(opCtx, r.ID)
	if rerr := s.removeFromGuardium(opCtx, r, actor); rerr != nil {
		fc, fcancel := ignoreFinalizeContext(ctx)
		defer fcancel()
		if isLeaseConflict(rerr) {
			if flipped {
				_ = s.store.abortRevert(fc, r.ID) // nothing was written because of the lock: only the marker placed by THIS call is removed
			}
			return r, transient(ierr(409, "policy_locked", "ignore politikası şu anda başka bir işlem tarafından değiştiriliyor: biraz sonra yeniden deneyin", "the ignore policy is being changed by another operation: try again shortly"))
		}
		_, _ = s.store.markReverted(fc, r.ID, ignoreRuleRevertFailed, actor.Name, note, rerr.Error())
		s.audit(actor, "guardium_ignore_revert_failed", "failure", "guardium_ignore_rule", fmt.Sprint(r.ID), map[string]any{"tuple": r.Tuple.display(), "error": trunc(rerr.Error(), 500)})
		return r, transient(ierr(502, "guardium_failed", "Guardium'dan kaldırılamadı: %v", "could not be removed from Guardium: %v", rerr))
	}
	status := ignoreRuleReverted
	if actor.Via == ignoreViaSystem && r.ExpiresAt != nil && !r.ExpiresAt.After(time.Now()) {
		status = ignoreRuleExpired // the system reverted it because it expired (even if an earlier attempt had failed)
	}
	fc, fcancel := ignoreFinalizeContext(ctx)
	defer fcancel()
	var changed bool
	var merr error
	for i := 0; i < 3; i++ { // retry against short-lived database errors (Guardium is already cleaned)
		if changed, merr = s.store.markReverted(fc, r.ID, status, actor.Name, note, ""); merr == nil {
			break
		}
		time.Sleep(time.Duration(i+1) * 300 * time.Millisecond)
	}
	if merr != nil {
		// Guardium was cleaned but the record could not be updated: the record stays with the "reverting" (revert_failed) marker and the background round completes it (idempotently) within 5 minutes.
		return r, transient(ierr(500, "store", "geri alma kaydı yazılamadı (Guardium'dan kaldırıldı; sistem 5 dakika içinde kaydı tamamlayacak): %v", "the rollback record could not be written (removed from Guardium; the system will complete the record within 5 minutes): %v", merr))
	}
	out, _ := s.store.rule(fc, r.ID)
	if !changed {
		// Another operation (a concurrent revert or expiry) has already finalized the record: no audit record is written again.
		return out, nil
	}
	s.audit(actor, "guardium_ignore_reverted", "success", "guardium_ignore_rule", fmt.Sprint(r.ID),
		map[string]any{"tuple": r.Tuple.display(), "mode": r.Mode, "status": status, "note": note})
	return out, nil
}

// removeFromGuardium removes the ignore from Guardium. It is idempotent (if the member/rule is already absent that step is skipped) and reinstalls the policy in every case.
func (s *IgnoreService) removeFromGuardium(ctx context.Context, r IgnoreRule, actor ignoreActor) error {
	if s.a == nil || s.a.GM == nil {
		return errors.New("Guardium entegrasyonu bulunamadı")
	}
	gm := s.a.GM
	g, err := gm.newIgnoreGuardium(ctx)
	if err != nil {
		return err
	}
	engine := gm.GetSyncEngine()
	lease, lerr := engine.LeaseMgr.Acquire(guardiumsync.TargetTypePolicy, r.PolicyName, actor.Name, ignoreLeaseTTL)
	if lerr != nil {
		return fmt.Errorf("politika şu anda başka bir işlem tarafından kilitli: %w", lerr)
	}
	defer func() { _ = engine.LeaseMgr.Release(lease.ID) }()
	groups, err := g.groups(ctx)
	if err != nil {
		return err
	}
	gr, found := findGroup(groups, r.GroupDesc)
	var members []string
	others := 0
	if found {
		if members, err = g.groupMembers(ctx, gr.ID); err != nil {
			return err
		}
		for _, m := range members {
			if memberKey(m) != memberKey(r.Member) {
				others++
			}
		}
	}
	// If no other member will remain (or the group does not exist) the ignore rule is deleted FIRST: no rule bound to an empty group is left in the saved policy. Even if the member has already been removed from the group
	// (manually) the rule of the emptied group is cleaned up. Only a rule bound to our tuple group is deleted.
	if !found || others == 0 {
		if err := g.deleteRuleIfPresent(ctx, r.PolicyName, r.RuleDesc, r.GroupDesc); err != nil {
			return err
		}
	}
	if found && hasMember(members, r.Member) {
		if err := g.removeMember(ctx, r.GroupDesc, r.Member); err != nil {
			return err
		}
	}
	if _, err := g.reinstall(ctx, r.PolicyName); err != nil {
		return err
	}
	_, _ = engine.Audit.Log(ctx, actor.Name, actor.Role, "ignore_revert", guardiumsync.TargetTypePolicy, r.PolicyName, jsonText(map[string]interface{}{"member": r.Member}), `{"removed":true}`, "success", actor.IP)
	g.refreshPolicyView(ctx, r.PolicyName)
	return nil
}

// expireDue reverts ignore entries that have expired and those that could not be reverted (revert_failed); each round has a time budget, the remainder is left to the next round.
func (s *IgnoreService) expireDue(ctx context.Context) {
	due, err := s.store.dueRules(ctx)
	if err != nil {
		return
	}
	deadline := time.Now().Add(ignoreTickBudget)
	for _, r := range due {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return
		}
		actor := ignoreActor{Name: "system", Role: "system", Via: ignoreViaSystem}
		note := "süre doldu"
		if r.Status == ignoreRuleRevertFailed {
			note = "otomatik geri alma (önceki deneme tamamlanamamıştı)"
		}
		if _, e := s.Revert(ctx, r.ID, actor, note); e != nil {
			log.Printf("[guardium-ignore] automatic rollback could not finish (%d, %s): %v", r.ID, r.Tuple.display(), e)
		}
	}
}

// ---- rate limit (public endpoints) ----

func (s *IgnoreService) allowIP(ip, bucket string, perMinute int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := bucket + "|" + ip
	now := time.Now()
	cut := now.Add(-time.Minute)
	w := s.ipHits[key]
	i := 0
	for i < len(w) && w[i].Before(cut) {
		i++
	}
	w = w[i:]
	if len(w) >= perMinute {
		s.ipHits[key] = w
		return false
	}
	s.ipHits[key] = append(w, now)
	// Memory bound: old buckets are dropped. Cleanup is done at most once a minute (so that it does not walk the whole map on every request under attack).
	if len(s.ipHits) > 4096 && now.Sub(s.lastPurge) > time.Minute {
		s.lastPurge = now
		for k, v := range s.ipHits {
			if len(v) == 0 || v[len(v)-1].Before(cut) {
				delete(s.ipHits, k)
			}
		}
	}
	return true
}
