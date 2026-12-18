// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/dnsfanout"
)

var (
	alertReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor}
	alertActorRoles  = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA}
)

func (a *Assurance) handleAlertsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	q := r.URL.Query()
	alerts, total, err := a.Alerts.ListAlerts(r.Context(), AlertFilter{Status: queryList(r, "status"), Severities: queryList(r, "severity"), RuleID: q.Get("rule_id"),
		Category: q.Get("category"), Q: q.Get("q"), IncludeTest: q.Get("include_test") == "1", Limit: queryInt(r, "limit", 100), Offset: queryInt(r, "offset", 0),
		From: parseTimeParam(q.Get("from")), To: parseTimeParam(q.Get("to")),
		RaisedFrom: parseTimeParam(q.Get("raised_from")), RaisedTo: parseTimeParam(q.Get("raised_to")), ResolvedHours: queryInt(r, "resolved_hours", 0)})
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	stats, _ := a.Alerts.Stats(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "alerts": alerts, "stats": stats})
}

func (a *Assurance) handleAlertGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	al, err := a.Alerts.GetAlert(r.Context(), id)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusNotFound, L("alarm bulunamadı", "alert not found"))
		return
	}
	deliveries, _ := a.Notify.ListOutboxByAlert(r.Context(), al.ID, 500)
	writeJSON(w, http.StatusOK, map[string]any{"alert": al, "deliveries": deliveries})
}

func (a *Assurance) handleAlertAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, alertActorRoles...)
		if !ok {
			return
		}
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		var body struct {
			Note string `json:"note"`
		}
		_ = decodeJSONOptional(r, &body)
		var err error
		if action == "ack" {
			err = a.Alerts.Acknowledge(r.Context(), id, u.Username, body.Note)
		} else {
			err = a.Alerts.Resolve(r.Context(), id, u.Username, body.Note)
		}
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSONErrorLoc(w, http.StatusConflict, L("alarm bulunamadı ya da bu durumda işlem yapılamaz", "alert not found or it cannot be acted on in this state"))
				return
			}
			writeJSONErrorFrom(w, http.StatusInternalServerError, err)
			return
		}
		a.auditReq(r, AuditCatAlert, "alert_"+action, "success", "alert", r.PathValue("id"), map[string]any{"note": body.Note})
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	}
}

func (a *Assurance) handleRulesList(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, alertReaderRoles...)
	if !ok {
		return
	}
	rules, err := a.Alerts.ListRules(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	// E-mail recipients are personal data: like the recipients in notification channels only the administrator and the auditor see them; other roles see only the count.
	if !roleIn(u, notifyReaderRoles) {
		for i := range rules {
			rules[i].MailRecipients = []string{}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules, "kinds": alertKindList(), "catalog": alertKindCatalog()})
}

func alertKindList() []string {
	var out []string
	for k := range alertKinds() {
		out = append(out, k)
	}
	return out
}

func (a *Assurance) handleRuleSave(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in RuleInput
	if !decodeJSON(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	rule, err := a.Alerts.SaveRule(r.Context(), id, in, u.Username)
	if err != nil {
		ev := a.auditEventFor(r, AuditCatAlert, "rule_save_failed", "failure", "alert_rule", id, map[string]any{"name": in.Name, "error": err.Error()})
		ev.HTTPStatus = http.StatusBadRequest // the record carries the status the caller gets
		a.Audit.Enqueue(ev)
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	action := "rule_updated"
	if id == "" {
		action = "rule_created"
	}
	a.auditReq(r, AuditCatAlert, action, "success", "alert_rule", rule.ID, map[string]any{"name": rule.Name, "kind": rule.Kind, "enabled": rule.Enabled, "severity": rule.Severity,
		"mail_recipients": rule.MailRecipients})
	status := http.StatusOK
	if id == "" {
		status = http.StatusCreated
	}
	writeJSON(w, status, rule)
}

func (a *Assurance) handleRuleDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	id := r.PathValue("id")
	if err := a.Alerts.DeleteRule(r.Context(), id); err != nil {
		writeJSONErrorLoc(w, http.StatusConflict, L("kural silinemedi (yerleşik kurallar yalnız devre dışı bırakılabilir)", "rule could not be deleted (built-in rules can only be disabled)"))
		return
	}
	a.auditReq(r, AuditCatAlert, "rule_deleted", "success", "alert_rule", id, nil)
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}

func (a *Assurance) handleRuleBacktest(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin, auth.RoleAnalyst); !ok {
		return
	}
	var body struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Hours int    `json:"hours"`
		Limit int    `json:"limit"`
	}
	_ = decodeJSONOptional(r, &body)
	to := time.Now().UTC().Add(time.Hour)
	if t, ok := parseDashTime(body.To); ok {
		to = t
	}
	from := to.Add(-7 * 24 * time.Hour)
	if body.Hours > 0 {
		from = to.Add(-time.Duration(body.Hours) * time.Hour)
	}
	if t, ok := parseDashTime(body.From); ok {
		from = t
	}
	res, err := a.Alerts.Backtest(r.Context(), r.PathValue("id"), from, to, body.Limit)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.auditReq(r, AuditCatAlert, "rule_backtest", "success", "alert_rule", r.PathValue("id"), map[string]any{"total": res.Total})
	writeJSON(w, http.StatusOK, res)
}

// handleRulePreview validates the (unsaved) rule in the editor and evaluates it without side effects: "What would this rule catch now / in the last N hours?"
func (a *Assurance) handleRulePreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	var body struct {
		Rule  RuleInput `json:"rule"`
		Hours int       `json:"hours"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	res, err := a.Alerts.PreviewRule(r.Context(), body.Rule, body.Hours)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.auditReq(r, AuditCatAlert, "rule_preview", "success", "alert_rule", "", map[string]any{"kind": body.Rule.Kind, "total": res.Total})
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleRuleSimulate(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	var body struct {
		Event   SyntheticEvent `json:"event"`
		Repeat  int            `json:"repeat"`
		Deliver bool           `json:"deliver"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	res, err := a.Alerts.Simulate(r.Context(), r.PathValue("id"), body.Event, body.Repeat, body.Deliver)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	a.auditReq(r, AuditCatAlert, "rule_simulated", "success", "alert_rule", r.PathValue("id"), map[string]any{"matched": res.Matched, "deliver": body.Deliver, "alert_id": res.AlertID})
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleCoverage(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	cov, err := a.Alerts.Coverage(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, cov)
}

func (a *Assurance) handleComponents(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	// The name resolution check runs at the same time as the component probes (internal/dnsfanout): the "split DNS" on Podman CNI + external DNS is explained here.
	dnsc := make(chan dnsfanout.Report, 1)
	go func() {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		dnsc <- dnsfanout.Check(ctx, dnsfanout.NamesFromEnv())
	}()
	comps := a.ProbeAll(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"components": comps, "dns": <-dnsc})
}
