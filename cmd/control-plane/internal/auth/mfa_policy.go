// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// MFA policy (system_settings.mfa_policy). Default: the feature is ON (users can add it to their own account, those who add it are asked at login) and no one
// is forced. `required` is the administrator's enforcement level:
//   - none   : no requirement (default)
//   - admins : admin and access_manager accounts (the roles that manage the platform and identities)
//   - all    : all local/LDAP accounts that log in with a password
//
// SSO (oidc) accounts are exempt at EVERY level: password/MFA/passkey are done at the identity provider.

const settingMFAPolicy = "mfa_policy"

const (
	MFARequiredNone   = "none"
	MFARequiredAdmins = "admins"
	MFARequiredAll    = "all"
)

// MFAPolicy is the two-step verification policy.
type MFAPolicy struct {
	Enabled   bool      `json:"enabled"`
	Required  string    `json:"required"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DefaultMFAPolicy is the policy that applies when there is no record.
func DefaultMFAPolicy() MFAPolicy { return MFAPolicy{Enabled: true, Required: MFARequiredNone} }

var (
	// ErrMFAPolicyInvalid: unknown enforcement level.
	ErrMFAPolicyInvalid = errors.New("invalid MFA policy: required must be none, admins or all")
	// ErrMFAPolicyLocksOutActor: the policy would lock out the saving administrator's own account (without MFA).
	ErrMFAPolicyLocksOutActor = errors.New("the MFA policy would lock your own account out: enable two-step verification for your account first")
)

// Check verifies the policy's own limits.
func (p MFAPolicy) Check() error {
	switch p.Required {
	case MFARequiredNone, MFARequiredAdmins, MFARequiredAll:
		return nil
	}
	return ErrMFAPolicyInvalid
}

// MFAExempt says whether the account is exempt from QubeSight's own MFA: SSO accounts are verified at the identity provider.
func MFAExempt(u *User) bool { return u != nil && u.AuthSource == "oidc" }

// RequiredFor says whether the policy makes MFA mandatory for this account (always false for exempt accounts).
func (p MFAPolicy) RequiredFor(u *User) bool {
	if !p.Enabled || u == nil || MFAExempt(u) {
		return false
	}
	switch p.Required {
	case MFARequiredAll:
		return true
	case MFARequiredAdmins:
		r := NormalizeRole(u.Role)
		return r == RoleAdmin || r == RoleAccessManager
	}
	return false
}

// MFAPolicy returns the current policy (the default if there is no record or it is broken).
func (s *SessionStore) MFAPolicy() MFAPolicy {
	p := DefaultMFAPolicy()
	if s.LoadSetting(settingMFAPolicy, &p) && p.Check() != nil {
		return DefaultMFAPolicy()
	}
	return p
}

// MFAPolicyConfigured says whether the policy was explicitly saved.
func (s *SessionStore) MFAPolicyConfigured() bool {
	_, ok := s.loadSettingRaw(settingMFAPolicy)
	return ok
}

// SaveMFAPolicy validates and saves the policy. A policy that would lock the saving administrator's own account out without MFA is REJECTED: otherwise with one click
// they would lock themselves out (and if they are the only administrator, the system).
func (s *SessionStore) SaveMFAPolicy(p MFAPolicy, actor *User) error {
	if err := p.Check(); err != nil {
		return err
	}
	if actor != nil {
		// The user in the context carries only identity/role (no authentication source): an SSO administrator must be treated as "exempt", otherwise this account, which never has MFA,
		// could not save the mandatory policy on the grounds of a "policy that would lock itself out". The account is re-read from its source; if it cannot be read it carries on with the given user.
		if full, err := s.authoritativeUserByID(actor.ID); err == nil && full != nil {
			actor = full
		}
	}
	if actor != nil && p.RequiredFor(actor) {
		enrolled, err := s.mfaEnrolledNow(actor)
		if err != nil {
			return err
		}
		if !enrolled {
			return ErrMFAPolicyLocksOutActor
		}
	}
	p.UpdatedAt = time.Now().UTC()
	if actor != nil {
		p.UpdatedBy = actor.Username
	}
	if err := s.SaveSetting(settingMFAPolicy, p); err != nil {
		return err
	}
	s.invalidateMFAGate("") // policy changed: let the gate decision of all sessions be recomputed
	return nil
}

// ---- mandatory enrolment gate ----

// mfaGateTTL is the cache lifetime of a session's "enrolment required" decision (the same as the policy cache).
const mfaGateTTL = settingsCacheTTL

// MFAEnrollmentRequired says that the session can reach only the enrolment endpoints until it completes the MFA enrolment. The decision is computed at request time (policy + role +
// enrolment state + session method) and cached briefly per session: when the policy tightens open sessions are caught too.
func (s *SessionStore) MFAEnrollmentRequired(sess *Session) bool {
	if sess == nil {
		return false
	}
	now := time.Now()
	s.mu.RLock()
	if !sess.mfaGateAt.IsZero() && now.Sub(sess.mfaGateAt) < mfaGateTTL {
		v := sess.mfaGate
		s.mu.RUnlock()
		return v
	}
	s.mu.RUnlock()
	return s.mfaGateFresh(sess)
}

// mfaGateFresh computes the decision without looking at the cache and writes it to the session (places the UI sees directly, such as GET /me, use this).
func (s *SessionStore) mfaGateFresh(sess *Session) bool {
	v := s.computeMFAGate(sess)
	s.mu.Lock()
	sess.mfaGate, sess.mfaGateAt = v, time.Now()
	s.mu.Unlock()
	return v
}

func (s *SessionStore) computeMFAGate(sess *Session) bool {
	if sess.AuthMethod == "oidc" {
		return false
	}
	pol := s.MFAPolicy()
	if !pol.Enabled || pol.Required == MFARequiredNone {
		return false
	}
	u := s.lookupUserByID(sess.UserID)
	if u == nil {
		// Not in the cache: read from the source (it may have been created on another copy). If it truly does not exist the gate is meaningless; if it cannot be read the previous decision stands.
		full, err := s.authoritativeUserByID(sess.UserID)
		if err != nil {
			return s.gateOnReadFailure(sess)
		}
		if full == nil {
			return false
		}
		u = full
	}
	if !pol.RequiredFor(u) {
		return false
	}
	enrolled, err := s.mfaEnrolledNow(u)
	if err != nil {
		return s.gateOnReadFailure(sess)
	}
	return !enrolled
}

// gateOnReadFailure is the gate decision when the enrolment state cannot be read: the session's previous decision stands (an enrolled administrator is not locked out by a temporary database failure, an unenrolled
// person cannot exploit the failure to pass the gate); a new session that has no decision yet starts CLOSED in the safe direction (the policy makes MFA mandatory for this account).
func (s *SessionStore) gateOnReadFailure(sess *Session) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !sess.mfaGateAt.IsZero() {
		return sess.mfaGate
	}
	return true
}

// mfaGateStale is the "has a decision but it expired" marker: when the cache becomes invalid the decision is recomputed; if the recomputation fails the previous decision stands.
var mfaGateStale = time.Unix(1, 0)

// invalidateMFAGate invalidates a user's gate cache (all sessions' if userID is "") (the next request recomputes).
func (s *SessionStore) invalidateMFAGate(userID string) {
	s.mu.Lock()
	for _, sess := range s.sessions {
		if (userID == "" || sess.UserID == userID) && !sess.mfaGateAt.IsZero() {
			sess.mfaGateAt = mfaGateStale
		}
	}
	s.mu.Unlock()
}

// MFAGateAllowedPath are the endpoints that stay open while the enrolment gate is closed (until the enrolment completes).
func MFAGateAllowedPath(path string) bool {
	switch path {
	case "/api/v1/auth/mfa/status", "/api/v1/auth/mfa/enroll/begin", "/api/v1/auth/mfa/enroll/confirm",
		"/api/v1/auth/me", "/api/v1/auth/logout", "/api/v1/auth/change-password", "/api/v1/auth/password-policy":
		return true
	}
	return false
}

// MFASelfServicePath are the MFA endpoints that EVERY authenticated role (auditor included) can call for its own account; like changing the password.
func MFASelfServicePath(path string) bool { return strings.HasPrefix(path, "/api/v1/auth/mfa/") }

func (p MFAPolicy) String() string {
	return fmt.Sprintf("enabled=%t required=%s", p.Enabled, p.Required)
}
