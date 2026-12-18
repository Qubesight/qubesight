// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"errors"
	"github.com/qubesight/control-plane/internal/capabilities"
	"net/http"
	"strconv"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// Channel management (contains personal data/secret values): platform administrator only. Read: administrator + auditor.
var notifyReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAuditor}

func (a *Assurance) handleChannelsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, notifyReaderRoles...); !ok {
		return
	}
	chs, err := a.Notify.ListChannels(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if chs == nil {
		chs = []NotifyChannel{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": chs})
}

func (a *Assurance) handleChannelSave(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var in ChannelInput
	if !decodeJSON(w, r, &in) {
		return
	}
	// Community: e-mail and webhook. Slack, Teams, PagerDuty and syslog/SIEM forwarding are in Enterprise (existing channels continue to send).
	if enterpriseChannel(in.Type) && (a.capReg == nil || !a.capReg.IsEnabled(capabilities.CapAlertDelivery)) {
		writeEnterpriseRequired(w, L("Slack, Teams, PagerDuty ve syslog kanalları Enterprise özelliğidir", "Slack, Teams, PagerDuty and syslog channels are an Enterprise feature"))
		return
	}
	id := r.PathValue("id")
	ch, err := a.Notify.SaveChannel(r.Context(), id, in, u.Username)
	if err != nil {
		a.auditReq(r, AuditCatNotify, "channel_save_failed", "failure", "notification_channel", id, map[string]any{"name": in.Name, "type": in.Type, "error": err.Error()})
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
		return
	}
	action := "channel_updated"
	if id == "" {
		action = "channel_created"
	}
	a.auditReq(r, AuditCatNotify, action, "success", "notification_channel", ch.ID, map[string]any{
		"name": ch.Name, "type": ch.Type, "enabled": ch.Enabled, "audit_forward": ch.AuditForward, "min_severity": ch.MinSeverity, "include_sql": ch.IncludeSQL})
	status := http.StatusOK
	if id == "" {
		status = http.StatusCreated
	}
	writeJSON(w, status, ch)
}

func (a *Assurance) handleChannelDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	id := r.PathValue("id")
	ch, _ := a.Notify.GetChannel(r.Context(), id)
	if err := a.Notify.DeleteChannel(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSONErrorLoc(w, http.StatusNotFound, L("kanal bulunamadı", "channel not found"))
			return
		}
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	a.auditReq(r, AuditCatNotify, "channel_deleted", "success", "notification_channel", id, map[string]any{"name": ch.Name, "type": ch.Type})
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted"})
}

func (a *Assurance) handleChannelTest(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	id := r.PathValue("id")
	res, err := a.Notify.TestChannel(r.Context(), id, u.Username)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSONErrorLoc(w, http.StatusNotFound, L("kanal bulunamadı", "channel not found"))
			return
		}
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	outcome := "success"
	if !res.OK {
		outcome = "failure"
	}
	a.auditReq(r, AuditCatNotify, "channel_tested", outcome, "notification_channel", id, map[string]any{"ok": res.OK, "error": res.Error, "duration_ms": res.DurationMS})
	writeJSON(w, http.StatusOK, res)
}

func (a *Assurance) handleOutboxList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, notifyReaderRoles...); !ok {
		return
	}
	q, bad := parseOutboxQuery(r, time.Now())
	if bad != nil {
		writeJSONErrorLoc(w, http.StatusBadRequest, *bad)
		return
	}
	page, err := a.Notify.ListOutboxPage(r.Context(), q)
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// parseOutboxQuery reads the query parameters of the queue list. from/to are RFC3339; if neither is given the last outboxDefaultWindow
// is shown (the queue is never read unbounded: the page size is at most outboxMaxPageSize).
func parseOutboxQuery(r *http.Request, now time.Time) (OutboxQuery, *Loc) {
	v := r.URL.Query()
	q := OutboxQuery{ChannelID: v.Get("channel_id"), Status: v.Get("status"), Limit: clampOutboxPageSize(queryInt(r, "limit", outboxDefaultPageSize))}
	if q.Status != "" && !outboxStatuses[q.Status] {
		l := L("geçersiz durum (pending, sending, sent, dead)", "invalid status (pending, sending, sent, dead)")
		return q, &l
	}
	if raw := v.Get("before_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			l := L("geçersiz before_id", "invalid before_id")
			return q, &l
		}
		q.BeforeID = id
	}
	for _, f := range []struct {
		key string
		dst *time.Time
	}{{"from", &q.From}, {"to", &q.To}} {
		if raw := v.Get(f.key); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				l := L("geçersiz "+f.key+" (RFC3339 bekleniyor)", "invalid "+f.key+" (RFC3339 expected)")
				return q, &l
			}
			*f.dst = t
		}
	}
	if q.From.IsZero() && q.To.IsZero() {
		q.From = now.Add(-outboxDefaultWindow)
	}
	if !q.From.IsZero() && !q.To.IsZero() && !q.To.After(q.From) {
		l := L("bitiş zamanı başlangıçtan sonra olmalı", "to must be after from")
		return q, &l
	}
	return q, nil
}

func (a *Assurance) handleOutboxRetry(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := a.Notify.RetryOutbox(r.Context(), id); err != nil {
		writeJSONErrorLoc(w, http.StatusNotFound, L("kayıt bulunamadı ya da yeniden denenemez", "record not found or it cannot be retried"))
		return
	}
	a.auditReq(r, AuditCatNotify, "outbox_retry", "success", "notification_outbox", r.PathValue("id"), nil)
	writeJSON(w, http.StatusOK, map[string]any{"status": "queued"})
}

func (a *Assurance) handleNotifyStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, notifyReaderRoles...); !ok {
		return
	}
	st, err := a.Notify.Stats(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}
	if st == nil {
		st = []ChannelStats{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": st})
}

// enterpriseChannel are the notification channel kinds belonging to the Enterprise edition.
func enterpriseChannel(t string) bool {
	switch t {
	case ChanSlack, ChanTeams, ChanPagerDuty, ChanSyslog:
		return true
	}
	return false
}
