// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"context"
	"errors"
	"strings"
	"time"
)

type Role string

const (
	RoleAdmin   Role = "admin"
	RoleAnalyst Role = "analyst"
	RoleDBA     Role = "dba"
	RoleAuditor Role = "auditor"
	// RoleAccessManager: only account and role management (separation of duties: no configuration/data access).
	RoleAccessManager Role = "access_manager"
	RoleOperator      Role = "operator" // Legacy alias -> maps to RoleAnalyst
	RoleViewer        Role = "viewer"   // Legacy alias -> maps to RoleAuditor
)

// NormalizeRole maps legacy or alternate names to canonical roles.
func NormalizeRole(r Role) Role {
	switch strings.ToLower(string(r)) {
	case "admin", "administrator":
		return RoleAdmin
	case "analyst", "security_analyst", "operator":
		return RoleAnalyst
	case "dba", "database_administrator":
		return RoleDBA
	case "auditor", "viewer", "readonly":
		return RoleAuditor
	case "access_manager", "accessmgr", "access-manager", "user_admin":
		return RoleAccessManager
	default:
		return r
	}
}

// Action represents a granular protected operation in Qubesight.
type Action string

const (
	ActionManageUsers      Action = "users:manage"
	ActionManageLicense    Action = "license:manage"
	ActionManageConfig     Action = "config:manage"
	ActionQueryActivity    Action = "activity:query"
	ActionViewSensitiveSQL Action = "sql:sensitive"
	ActionDraftRules       Action = "rules:draft"
	ActionPublishRules     Action = "rules:publish"
	ActionTriggerRestore   Action = "restore:trigger"
	ActionReviewAlerts     Action = "alerts:review"
	ActionExportReports    Action = "reports:export"
	ActionReinstallPolicy  Action = "policies:reinstall"
)

var (
	ErrForbiddenAdminOnly         = errors.New("forbidden: action requires administrator privileges")
	ErrForbiddenSpecialPermission = errors.New("forbidden: action requires explicit special permission grant")
	ErrForbiddenReadOnly          = errors.New("forbidden: auditor role is read-only")
	ErrTokenExpired               = errors.New("token has expired")
	ErrInvalidAudience            = errors.New("token audience mismatch")
	ErrUntrustedIssuer            = errors.New("untrusted or invalid token issuer")
	ErrInvalidSignature           = errors.New("cryptographic signature verification failed")
)

type User struct {
	ID           string    `json:"id"`
	Username     string    `json:"username"`
	Role         Role      `json:"role"`
	PasswordHash string    `json:"-"`
	Permissions  []string  `json:"permissions,omitempty"` // Special permission grants (e.g. "reports:export")
	Groups       []string  `json:"groups,omitempty"`      // Directory groups from IdP
	CreatedAt    time.Time `json:"created_at"`

	// Identity governance fields (migration 014).
	DisplayName        string    `json:"display_name,omitempty"`
	Email              string    `json:"email,omitempty"`
	PersonRef          string    `json:"person_ref,omitempty"`  // links the accounts that belong to the same real person (separation of duties)
	AuthSource         string    `json:"auth_source,omitempty"` // local | ldap | oidc
	Disabled           bool      `json:"disabled,omitempty"`
	MustChangePassword bool      `json:"must_change_password,omitempty"`
	PasswordChangedAt  time.Time `json:"password_changed_at,omitempty"`
	PasswordPolicyOK   *bool     `json:"password_policy_ok,omitempty"` // did the password comply with the policy at the last login (nil: unknown)
	FailedAttempts     int       `json:"failed_attempts,omitempty"`
	LockedUntil        time.Time `json:"locked_until,omitempty"`
	LastLoginAt        time.Time `json:"last_login_at,omitempty"`
	LastLoginIP        string    `json:"last_login_ip,omitempty"`
	LastFailedAt       time.Time `json:"last_failed_at,omitempty"`
	MFAEnabled         bool      `json:"mfa_enabled,omitempty"`
	CreatedBy          string    `json:"created_by,omitempty"`
	UpdatedAt          time.Time `json:"updated_at,omitempty"`
}

type Session struct {
	Token        string    `json:"token"`
	UserID       string    `json:"user_id"`
	Username     string    `json:"username"`
	Role         Role      `json:"role"`
	Permissions  []string  `json:"permissions,omitempty"`
	Groups       []string  `json:"groups,omitempty"`
	IDToken      string    `json:"id_token,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
	CreatedAt    time.Time `json:"created_at"`

	// Oturum izleme (migration 014).
	ID                 string    `json:"id,omitempty"` // token digest (not a credential)
	IP                 string    `json:"ip,omitempty"`
	UserAgent          string    `json:"user_agent,omitempty"`
	AuthMethod         string    `json:"auth_method,omitempty"`
	LastSeen           time.Time `json:"last_seen,omitempty"`
	MustChangePassword bool      `json:"must_change_password,omitempty"`
	// Scopes: the scopes of the API key (api_keys.scopes; e.g. mcp, mcp_write). Empty in a browser session.
	Scopes        []string `json:"scopes,omitempty"`
	persistedSeen time.Time

	// Short-lived cache of the MFA enrollment gate decision (see MFAEnrollmentRequired); protected by s.mu.
	mfaGate   bool
	mfaGateAt time.Time
}

func (s *Session) IsExpired() bool {
	return time.Now().After(s.ExpiresAt)
}

type contextKey string

const (
	userContextKey    contextKey = "qubesight_user"
	sessionContextKey contextKey = "qubesight_session"
)

func ContextWithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, userContextKey, u)
}

func ContextWithSession(ctx context.Context, s *Session) context.Context {
	return context.WithValue(ctx, sessionContextKey, s)
}

func UserFromContext(ctx context.Context) (*User, bool) {
	u, ok := ctx.Value(userContextKey).(*User)
	return u, ok
}

func SessionFromContext(ctx context.Context) (*Session, bool) {
	s, ok := ctx.Value(sessionContextKey).(*Session)
	return s, ok
}
