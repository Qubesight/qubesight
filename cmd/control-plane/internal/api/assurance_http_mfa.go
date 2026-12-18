// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"net/http"
	"sort"

	"github.com/qubesight/control-plane/internal/auth"
)

// Built-in two-step verification (EE-15) management endpoints: the policy (Identity and Access > MFA tab) and resetting an account's MFA (Users tab).
// The user's OWN MFA (enrolment, disabling, recovery codes) is in the /api/v1/auth/mfa/* endpoints in the auth package.

// MFAPendingUser is an account without MFA (expected to enrol by policy or recommended to).
type MFAPendingUser struct {
	Username   string    `json:"username"`
	Role       auth.Role `json:"role"`
	AuthSource string    `json:"auth_source"`
	Required   bool      `json:"required"` // the policy makes it mandatory for this account (it will hit the enrolment gate on the next request)
}

// MFASummary is the MFA policy and coverage summary (contains no secret).
type MFASummary struct {
	Policy            auth.MFAPolicy   `json:"policy"`
	Configured        bool             `json:"configured"`
	Eligible          int              `json:"eligible"`            // accounts that sign in with a password (local/LDAP) and are not disabled
	Enrolled          int              `json:"enrolled"`            // of these, those with MFA
	ExemptSSO         int              `json:"exempt_sso"`          // SSO accounts (verified at the identity provider)
	Privileged        int              `json:"privileged"`          // admin + access_manager (uygun olanlar)
	PrivilegedEnroled int              `json:"privileged_enrolled"` // of these, those with MFA
	Pending           []MFAPendingUser `json:"pending"`             // those without MFA (at most 100; administrators/mandatory ones first)
	PendingTotal      int              `json:"pending_total"`
}

const mfaPendingListMax = 100

// MFASummary summarises the policy and the enrolment state read from the source.
func (s *IdentityService) MFASummary(users []*auth.User) MFASummary {
	pol := s.store.MFAPolicy()
	sum := MFASummary{Policy: pol, Configured: s.store.MFAPolicyConfigured(), Pending: []MFAPendingUser{}}
	enrolled := s.store.MFAEnabledSet()
	if enrolled == nil { // the source could not be read: fall back to the cache state (the screen is informational)
		enrolled = map[string]bool{}
		for _, u := range users {
			enrolled[u.ID] = u.MFAEnabled
		}
	}
	var pending []MFAPendingUser
	for _, u := range users {
		if u.Disabled {
			continue
		}
		if auth.MFAExempt(u) {
			sum.ExemptSSO++
			continue
		}
		sum.Eligible++
		priv := auth.NormalizeRole(u.Role) == auth.RoleAdmin || auth.NormalizeRole(u.Role) == auth.RoleAccessManager
		if priv {
			sum.Privileged++
		}
		if enrolled[u.ID] {
			sum.Enrolled++
			if priv {
				sum.PrivilegedEnroled++
			}
			continue
		}
		pending = append(pending, MFAPendingUser{Username: u.Username, Role: u.Role, AuthSource: u.AuthSource, Required: pol.RequiredFor(u)})
	}
	sort.SliceStable(pending, func(i, j int) bool {
		if pending[i].Required != pending[j].Required {
			return pending[i].Required
		}
		pi, pj := auth.NormalizeRole(pending[i].Role) == auth.RoleAdmin || auth.NormalizeRole(pending[i].Role) == auth.RoleAccessManager, auth.NormalizeRole(pending[j].Role) == auth.RoleAdmin || auth.NormalizeRole(pending[j].Role) == auth.RoleAccessManager
		if pi != pj {
			return pi
		}
		return pending[i].Username < pending[j].Username
	})
	sum.PendingTotal = len(pending)
	if len(pending) > mfaPendingListMax {
		pending = pending[:mfaPendingListMax]
	}
	if pending != nil {
		sum.Pending = pending
	}
	return sum
}

type mfaPolicyView struct {
	MFASummary
	Defaults auth.MFAPolicy `json:"defaults"`
	// RecoveryNote are fixed keys for the UI to describe the recovery/emergency path (the text is in the UI dictionary).
	SelfEnrolled bool `json:"self_enrolled"` // whether the administrator making the request has MFA on their own account (a precondition for being able to save when the policy is "administrators")
}

// handleMFAPolicyGet gives the MFA policy and the coverage summary (identity readers: admin, access_manager, auditor).
func (a *Assurance) handleMFAPolicyGet(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, identityReaderRoles...)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	noStore(w)
	view := mfaPolicyView{MFASummary: svc.MFASummary(svc.store.ListUsers()), Defaults: auth.DefaultMFAPolicy()}
	if st, err := svc.store.MFAStatusFor(u.ID); err == nil {
		view.SelfEnrolled = st.Enrolled
	}
	writeJSON(w, http.StatusOK, view)
}

type mfaPolicyInput struct {
	Enabled  *bool   `json:"enabled"`
	Required *string `json:"required"`
}

// handleMFAPolicyPut changes the MFA policy (admin only; the same rule as the password policy/LDAP/SSO settings). A policy that would lock out one's own account without MFA is rejected.
func (a *Assurance) handleMFAPolicyPut(w http.ResponseWriter, r *http.Request) {
	actor, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	var in mfaPolicyInput
	if !decodeJSON(w, r, &in) {
		return
	}
	before := svc.store.MFAPolicy()
	next := before
	if in.Enabled != nil {
		next.Enabled = *in.Enabled
	}
	if in.Required != nil {
		next.Required = *in.Required
	}
	if err := svc.store.SaveMFAPolicy(next, actor); err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, auth.ErrMFAPolicyInvalid):
			status = http.StatusBadRequest
		case errors.Is(err, auth.ErrMFAPolicyLocksOutActor):
			status = http.StatusConflict
		}
		a.auditReq(r, AuditCatConfig, "mfa_policy_change_failed", "failure", "mfa_policy", "", map[string]any{"error": err.Error(), "enabled": next.Enabled, "required": next.Required})
		writeJSONErrorFrom(w, status, err)
		return
	}
	saved := svc.store.MFAPolicy()
	diff := map[string]any{}
	if before.Enabled != saved.Enabled {
		diff["enabled"] = map[string]any{"from": before.Enabled, "to": saved.Enabled}
	}
	if before.Required != saved.Required {
		diff["required"] = map[string]any{"from": before.Required, "to": saved.Required}
	}
	a.auditReq(r, AuditCatConfig, "mfa_policy_changed", "success", "mfa_policy", "", map[string]any{"changes": diff})
	noStore(w)
	writeJSON(w, http.StatusOK, mfaPolicyView{MFASummary: svc.MFASummary(svc.store.ListUsers()), Defaults: auth.DefaultMFAPolicy(), SelfEnrolled: true})
}

// handleUserResetMFA resets an account's two-step verification (when the user has lost their device and recovery codes). It is account/session management:
// if separation of duties is mandatory only access_manager, otherwise admin. All the account's sessions are closed; if the policy requires it the user enrols again at the next sign-in.
func (a *Assurance) handleUserResetMFA(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.iamWrite(w, r)
	if !ok {
		return
	}
	svc := a.identity(w)
	if svc == nil {
		return
	}
	id := r.PathValue("id")
	target, found := svc.store.GetUserByID(id)
	if !found {
		writeJSONErrorLoc(w, http.StatusNotFound, L("hesap bulunamadı", "account not found"))
		return
	}
	if target.ID == actor.ID {
		writeJSONErrorLoc(w, http.StatusConflict, L("kendi iki adımlı doğrulamanızı buradan sıfırlayamazsınız; Hesap güvenliği ekranındaki 'cihazı değiştir' ya da 'kapat' işlemini kullanın", "you cannot reset your own two-step verification here; use 'change device' or 'turn off' on the Account security screen"))
		return
	}
	was, err := svc.store.ResetMFA(id)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, auth.ErrMFANotApplicable) {
			status = http.StatusConflict
		}
		a.auditReq(r, AuditCatAccount, "mfa_reset_failed", "failure", "user", id, map[string]any{"reason": err.Error()})
		writeJSONErrorFrom(w, status, err)
		return
	}
	a.auditReq(r, AuditCatAccount, "mfa_reset", "success", "user", id, map[string]any{"username": target.Username, "was_enrolled": was, "sessions_revoked": was})
	noStore(w)
	writeJSON(w, http.StatusOK, map[string]any{"status": "reset", "was_enrolled": was})
}
