// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/directory"
)

// 2.0.139 assurance chain, item 3: "mark as application account" with one click from an alarm / ticket / row awaiting mapping. There is no second store:
// the mark is the kind=service entry in the account directory (directory.MarkService). From then on the account is excluded from the intent e-mail (alert_intent) and from the
// sensitive_read alarm (resolution service_account). Every mark and undo is audited; the undo is done from the same place and
// reverses only what this button did.
//
// Roles: administrator, analyst and access manager. DBA is deliberately absent: the owner of the monitored accounts cannot remove their own account from alarms and the question.
// Read (status): alarm readers + access manager.

var (
	serviceMarkRoles       = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleAccessManager}
	serviceMarkReaderRoles = []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleAccessManager}
)

type serviceMarkInput struct {
	Source string `json:"source"` // alert | ticket | account
	Ref    string `json:"ref"`    // alarm id or ticket id (empty for account)
	DBUser string `json:"db_user"`
	Server string `json:"server"`
	Undo   bool   `json:"undo"`
}

// serviceMarkTarget derives the scope of the mark from the source: for an alarm and a ticket the account is read on the server (the name sent by the client is ignored).
func (a *Assurance) serviceMarkTarget(ctx context.Context, in serviceMarkInput) (directory.MarkRequest, int, Loc) {
	switch strings.TrimSpace(in.Source) {
	case "alert":
		id, err := strconv.ParseInt(strings.TrimSpace(in.Ref), 10, 64)
		if err != nil || id <= 0 {
			return directory.MarkRequest{}, http.StatusBadRequest, L("geçersiz alarm kimliği", "invalid alert id")
		}
		if a.Alerts == nil {
			return directory.MarkRequest{}, http.StatusServiceUnavailable, L("alarm motoru hazır değil", "the alert engine is not ready")
		}
		al, err := a.Alerts.GetAlert(ctx, id)
		if err != nil {
			return directory.MarkRequest{}, http.StatusNotFound, L("alarm bulunamadı", "alert not found")
		}
		evUser, evServer := alertEvidenceAccount(al)
		if strings.TrimSpace(evUser) == "" {
			return directory.MarkRequest{}, http.StatusBadRequest, L("alarm kanıtında veritabanı hesabı yok", "the alert evidence has no database account")
		}
		return directory.MarkRequest{DBUser: evUser, Server: evServer, Ref: "alert " + strconv.FormatInt(id, 10)}, 0, Loc{}
	case "ticket":
		tk := a.serviceMarkTickets()
		if tk == nil {
			return directory.MarkRequest{}, http.StatusServiceUnavailable, L("ticket servisi hazır değil", "the ticket service is not ready")
		}
		ticketID := strings.TrimSpace(in.Ref)
		tUser, tServer, err := tk.Account(ctx, ticketID)
		if err != nil {
			return directory.MarkRequest{}, http.StatusNotFound, L("ticket bulunamadı", "ticket not found")
		}
		if strings.TrimSpace(tUser) == "" {
			return directory.MarkRequest{}, http.StatusBadRequest, L("ticket'ta veritabanı hesabı yok", "the ticket has no database account")
		}
		return directory.MarkRequest{DBUser: tUser, Server: tServer, Ref: ticketID}, 0, Loc{}
	case "account":
		if strings.TrimSpace(in.DBUser) == "" {
			return directory.MarkRequest{}, http.StatusBadRequest, L("hesap adı zorunlu", "the account name is required")
		}
		return directory.MarkRequest{DBUser: in.DBUser, Server: in.Server, Ref: "needs-mapping"}, 0, Loc{}
	}
	return directory.MarkRequest{}, http.StatusBadRequest, L("kaynak alert, ticket ya da account olmalı", "source must be alert, ticket or account")
}

func (a *Assurance) registerServiceMarkRoutes(mux *http.ServeMux, id func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/v1/assurance/identity/service-mark", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, serviceMarkReaderRoles...)
		if !ok || !serviceMarkSourceAllowed(w, u, r.URL.Query().Get("source")) {
			return
		}
		q := r.URL.Query()
		m, code, msg := a.serviceMarkTarget(r.Context(), serviceMarkInput{Source: q.Get("source"), Ref: q.Get("ref"), DBUser: q.Get("db_user"), Server: q.Get("server")})
		if code != 0 {
			writeJSONErrorLoc(w, code, msg)
			return
		}
		st, err := a.Directory.ServiceState(r.Context(), m)
		if err != nil {
			writeDirErr(w, err)
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, st)
	}))

	mux.HandleFunc("POST /api/v1/assurance/identity/service-mark", id(func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, serviceMarkRoles...)
		if !ok {
			return
		}
		var in serviceMarkInput
		if !decodeJSON(w, r, &in) || !serviceMarkSourceAllowed(w, u, in.Source) {
			return
		}
		m, code, msg := a.serviceMarkTarget(r.Context(), in)
		if code != 0 {
			writeJSONErrorLoc(w, code, msg)
			return
		}
		action := "directory_service_mark"
		if in.Undo {
			action = "directory_service_unmark"
		}
		d := map[string]any{"source": in.Source, "ref": m.Ref, "db_user": m.DBUser, "server": m.Server}
		var err error
		changed := true
		if in.Undo {
			err = a.Directory.UnmarkService(r.Context(), m, u.Username)
		} else {
			changed, err = a.Directory.MarkService(r.Context(), m, u.Username)
		}
		if err != nil {
			d["reason"] = trunc(err.Error(), 200)
			a.auditReq(r, AuditCatAccount, action, "failure", "directory_account", m.DBUser, d)
			if errors.Is(err, directory.ErrNotMarked) {
				writeJSONErrorLoc(w, http.StatusConflict, L("hesap buradan uygulama hesabı olarak işaretlenmemiş; hesap dizininden düzenleyin",
					"the account was not marked as an application account here; edit it in the account directory"))
				return
			}
			writeDirErr(w, err)
			return
		}
		d["changed"] = changed
		// The application account was identified: the items awaiting mapping drop, and the tickets opened only because the mapping was missing are closed (service_mark_reconcile.go).
		var applied serviceApplyResult
		if !in.Undo {
			if ar, aerr := a.applyServiceAccount(r.Context(), a.serviceAccountItems(), m.DBUser, m.Server, u.Username); aerr == nil {
				applied = ar
				d["items_resolved"], d["tickets_closed"] = ar.Items, ar.Tickets
			}
		}
		invalidateDecisionCounters()
		a.auditReq(r, AuditCatAccount, action, "success", "directory_account", m.DBUser, d)
		// If it was given from a ticket a visible note stays in the chain (if a note cannot be added to a closed ticket it is silently skipped).
		if tk := a.serviceMarkTickets(); in.Source == "ticket" && changed && tk != nil {
			note := "Hesap uygulama hesabı olarak işaretlendi; niyet e-postası ve hassas okuma alarmı bu hesabı artık atlar. / The account was marked as an application account; intent mails and the sensitive-read alert now skip it."
			if in.Undo {
				note = "Uygulama hesabı işareti geri alındı. / The application-account mark was undone."
			}
			_ = tk.AddNote(r.Context(), m.Ref, note, u.Username)
		}
		st, _ := a.Directory.ServiceState(r.Context(), m)
		writeJSON(w, http.StatusOK, map[string]any{"changed": changed, "state": st, "items_resolved": applied.Items, "tickets_closed": applied.Tickets})
	}))
}

// serviceMarkSourceAllowed: the access manager cannot read alarms and tickets (separation of duties); marks only by account name (those awaiting mapping).
func serviceMarkSourceAllowed(w http.ResponseWriter, u *auth.User, source string) bool {
	if u != nil && auth.NormalizeRole(u.Role) == auth.RoleAccessManager && strings.TrimSpace(source) != "account" {
		writeJSONErrorLoc(w, http.StatusForbidden, L("erişim yöneticisi yalnız hesap adıyla işaretleyebilir", "the access manager can mark by account name only"))
		return false
	}
	return true
}
