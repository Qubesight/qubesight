// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Password recovery from the server console (2.0.141): on an installation nobody can sign in to, a forgotten local account password is reset by someone with root access to the server
// with the `control-plane -reset-password` command. The password itself, the closing of sessions, the revoking of API keys, the unlocking and the
// "change at first sign-in" flag go through the SAME store code (ResetPassword) as the UI's password reset; there is no second hashing/policy path here.
// This file adds only the three things the command needs: a side-effect-free store constructor, a pre-check of the target account and a result summary.
// There is no edition tag: local accounts are in the same store in the Community and Enterprise builds.

var (
	// ErrRecoveryNotLocal: the account is not local (LDAP / SSO); its password is managed in the directory or at the identity provider.
	ErrRecoveryNotLocal = errors.New("account is not a local account")
	// ErrRecoveryNoDatabase: no connection (recovery is only for accounts in PostgreSQL).
	ErrRecoveryNoDatabase = errors.New("recovery needs the PostgreSQL connection")
)

// NewRecoveryStore is only for server-console commands: unlike NewSessionStore + SetDB it does not produce/write the setup administrator (initBootstrapAdmin
// can create the secrets/admin_password file and in production rejects a weak password), it does not run the schema DDL or the old session key cleanup,
// and it does not create an account in an empty table. It only binds the given connection; accounts and settings are read from the source (PostgreSQL).
func NewRecoveryStore(db *sql.DB) (*SessionStore, error) {
	if db == nil {
		return nil, ErrRecoveryNoDatabase
	}
	s := &SessionStore{
		users:    make(map[string]*User),
		sessions: make(map[string]*Session),
		ttl:      DefaultSessionTTL,
	}
	s.dbMu.Lock()
	s.db = db
	s.dbProvider = staticDBProvider{db: db}
	s.dbMu.Unlock()
	return s, nil
}

// RecoveryTarget is the command's summary of the account to be reset (it contains no password digest or other secret).
type RecoveryTarget struct {
	ID       string
	Username string
	Role     Role
	Locked   bool
	MFA      bool // whether a second step is registered (false if the registration state could not be read)
}

// RecoveryTargetFor finds the account for recovery and says IN ADVANCE which cases will be refused; it changes nothing.
//
//	ErrNotFound         no such account (nothing else matching the name is leaked)
//	ErrRecoveryNotLocal the account comes from LDAP / SSO
//	ErrAccountDisabled  the account is disabled (it is not silently enabled; recovery does not enable it)
func (s *SessionStore) RecoveryTargetFor(username string) (*RecoveryTarget, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, ErrNotFound
	}
	u, err := s.authoritativeUserByName(username)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, ErrNotFound
	}
	if u.AuthSource != "local" {
		return nil, fmt.Errorf("%w (%s)", ErrRecoveryNotLocal, u.AuthSource)
	}
	if u.Disabled {
		return nil, ErrAccountDisabled
	}
	t := &RecoveryTarget{ID: u.ID, Username: u.Username, Role: u.Role, Locked: u.IsLocked(time.Now())}
	if enrolled, err := s.mfaEnrolledNow(u); err == nil {
		t.MFA = enrolled
	}
	return t, nil
}

// RecoveryResult is the result of a recovery reset. TemporaryPassword is only written to the command's standard output; it does not enter the log or the audit record.
type RecoveryResult struct {
	TemporaryPassword string
	WasLocked         bool
	SessionsRevoked   int
	APIKeysRevoked    int
	MFAWasEnrolled    bool
	MFAReset          bool
}

// RecoveryResetPassword resets the account's password: ResetPassword (generated temporary password, change at first sign-in mandatory, all sessions close,
// API keys are revoked, the lock and the failed-attempt counter are reset; all the same code as the reset in the UI). If resetMFA is true the UI's "reset two-step
// verification" (ResetMFA) is applied too.
//
// If the MFA reset fails after the password has changed, the result (with a non-nil error) is returned together: the password HAS NOW CHANGED and the caller must still
// show it (otherwise the account would be left with an unknown password).
func (s *SessionStore) RecoveryResetPassword(userID string, resetMFA bool) (*RecoveryResult, error) {
	if s.getDB() == nil {
		return nil, ErrRecoveryNoDatabase
	}
	t, err := s.recoveryTargetByID(userID)
	if err != nil {
		return nil, err
	}
	res := &RecoveryResult{WasLocked: t.Locked}
	// The counts are read BEFORE the reset (the reset deletes sessions and revokes keys); if they cannot be read they stay 0 and the command does not print that as "unknown",
	// it shows the count for information only (no security effect: the deletion is independent of the count).
	db := s.getDB()
	_ = db.QueryRow(`SELECT COUNT(*) FROM auth_sessions WHERE user_id = $1`, t.ID).Scan(&res.SessionsRevoked)
	_ = db.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE user_id = $1 AND revoked_at IS NULL`, t.ID).Scan(&res.APIKeysRevoked)

	var pw string
	for attempt := 0; attempt < 3; attempt++ {
		pw, err = s.ResetPassword(t.ID, "")
		var pe *PolicyError
		// If the generated password happens to be among the recent passwords (a negligible chance) it is overcome by generating again; any other error is returned as it is.
		if err == nil || !errors.As(err, &pe) || !onlyHistoryViolation(pe) {
			break
		}
	}
	if err != nil {
		return nil, err
	}
	res.TemporaryPassword = pw
	if resetMFA {
		was, err := s.ResetMFA(t.ID)
		if err != nil {
			return res, fmt.Errorf("two-step verification could not be reset: %w", err)
		}
		res.MFAWasEnrolled, res.MFAReset = was, was
	}
	return res, nil
}

func (s *SessionStore) recoveryTargetByID(id string) (*RecoveryTarget, error) {
	u, err := s.authoritativeUserByID(id)
	if err != nil {
		return nil, err
	}
	if u == nil {
		return nil, ErrNotFound
	}
	if u.AuthSource != "local" {
		return nil, fmt.Errorf("%w (%s)", ErrRecoveryNotLocal, u.AuthSource)
	}
	if u.Disabled {
		return nil, ErrAccountDisabled
	}
	return &RecoveryTarget{ID: u.ID, Username: u.Username, Role: u.Role, Locked: u.IsLocked(time.Now())}, nil
}

func onlyHistoryViolation(pe *PolicyError) bool {
	if len(pe.Violations) == 0 {
		return false
	}
	for _, v := range pe.Violations {
		if v.Code != "history" {
			return false
		}
	}
	return true
}
