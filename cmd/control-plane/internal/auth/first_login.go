// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// First login hint: if the installation's initial passwords were written somewhere outside the server (AWS Marketplace: the stack's Secrets Manager record) the login page,
// while the setup administrator has never changed the password, says WHERE the passwords are. The password itself or the record name is not given.
//
// Endpoint: GET /api/v1/auth/login-info (first_login_hint). The source is system_settings 'initial_credentials' = {"where":"aws-secrets-manager","user":"admin"} (written by control-plane -require-password-change
// --credentials-in). The hint is shown while that account's password_changed_at value is empty; once the password is changed (or the account
// manager resets it) it disappears by itself.

const settingInitialCredentials = "initial_credentials"

// InitialCredentialsLocations: the known places of the hint (the login page shows text only for these).
var InitialCredentialsLocations = map[string]bool{"aws-secrets-manager": true, "azure-key-vault": true}

// FirstLoginHint is the first login hint ("" or one of InitialCredentialsLocations).
type FirstLoginHint struct {
	Hint string
}

// LoginInfo is the narrow response the login page sees without a session: the installation's edition (the card's label) and the first login hint. It contains no secret, account or version
// number.
type LoginInfo struct {
	Edition        string `json:"edition"`          // community | enterprise (lisanstan; bilinmiyorsa "")
	FirstLoginHint string `json:"first_login_hint"` // "" ya da InitialCredentialsLocations'tan biri
	// DefaultLanguage: the UI language the installation chose (tr | en; QUBESIGHT_DEFAULT_LANGUAGE). If the user has not chosen a language the UI (login page included)
	// opens in this language; if empty, the UI's old default. 2.0.108: after the English wizard the login page opened in Turkish.
	DefaultLanguage string `json:"default_language,omitempty"`
}

// DefaultUILanguage is the UI language the installation chose ("tr", "en" or "").
func DefaultUILanguage() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("QUBESIGHT_DEFAULT_LANGUAGE"))) {
	case "en":
		return "en"
	case "tr":
		return "tr"
	}
	return ""
}

type firstLoginCache struct {
	mu   sync.Mutex
	at   time.Time
	hint FirstLoginHint
}

const firstLoginCacheTTL = 30 * time.Second

// firstLoginHint computes the hint from the database (a session-less endpoint: the result is cached for 30 s, so every request does not open a query).
func (s *SessionStore) firstLoginHint(now time.Time) FirstLoginHint {
	c := &s.firstLogin
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && now.Sub(c.at) < firstLoginCacheTTL {
		return c.hint
	}
	c.hint, c.at = queryFirstLoginHint(s.getDB()), now
	return c.hint
}

func queryFirstLoginHint(db *sql.DB) FirstLoginHint {
	if db == nil {
		return FirstLoginHint{}
	}
	var raw string
	if err := db.QueryRow(`SELECT value::text FROM system_settings WHERE key = $1`, settingInitialCredentials).Scan(&raw); err != nil {
		return FirstLoginHint{}
	}
	var v struct {
		Where string `json:"where"`
		User  string `json:"user"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil || !InitialCredentialsLocations[v.Where] || strings.TrimSpace(v.User) == "" {
		return FirstLoginHint{}
	}
	var changed sql.NullTime
	err := db.QueryRow(`SELECT password_changed_at FROM auth_users WHERE LOWER(username) = LOWER($1)`, v.User).Scan(&changed)
	if errors.Is(err, sql.ErrNoRows) || err != nil || changed.Valid {
		return FirstLoginHint{}
	}
	return FirstLoginHint{Hint: v.Where}
}

// SetEditionSource wires in the source of the edition to be shown on the login page (control-plane: the capability record, tied to the licence).
func (h *AuthHandler) SetEditionSource(f func() string) { h.edition = f }

// LoginInfoHandler: GET /api/v1/auth/login-info (without authentication; no secret).
func (h *AuthHandler) LoginInfoHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed")
		return
	}
	info := LoginInfo{FirstLoginHint: h.store.firstLoginHint(time.Now()).Hint, DefaultLanguage: DefaultUILanguage()}
	if h.edition != nil {
		switch e := strings.ToLower(strings.TrimSpace(h.edition())); e {
		case "community", "enterprise":
			info.Edition = e
		}
	}
	noStore(w)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

// RequirePasswordChangeResult, RequireInitialPasswordChange'in sonucudur.
type RequirePasswordChangeResult struct {
	Marked          bool // flag set (the account's password had never been changed)
	AlreadyChanged  bool // password changed before: untouched
	SessionsDropped int64
}

// ErrNoSuchLocalUser: the account does not exist or is not local (SSO/LDAP).
var ErrNoSuchLocalUser = errors.New("no such local account")

// RequireInitialPasswordChange marks a local account as "must change the password at first login" - only if its password has NEVER been changed
// (password_changed_at empty): even if the setup script runs again, the password the customer chose is not forced again. The account's open sessions are closed
// (so that a session opened before the flag does not bypass the change; other copies drop the session at the periodic refresh). Since logins read the account from the database
// every time, the flag takes effect on all copies (cluster nodes) without a restart. If where is not empty the login page's hint
// is written too (InitialCredentialsLocations).
func RequireInitialPasswordChange(db *sql.DB, username, where string) (RequirePasswordChangeResult, error) {
	var res RequirePasswordChangeResult
	username = strings.TrimSpace(username)
	if !usernameRE.MatchString(username) {
		return res, errors.New("invalid username")
	}
	if where != "" && !InitialCredentialsLocations[where] {
		return res, errors.New("unknown credentials location: " + where)
	}
	tx, err := db.Begin()
	if err != nil {
		return res, err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	var changed sql.NullTime
	err = tx.QueryRow(`SELECT id, password_changed_at FROM auth_users WHERE LOWER(username) = LOWER($1) AND auth_source = 'local' FOR UPDATE`, username).
		Scan(&id, &changed)
	if errors.Is(err, sql.ErrNoRows) {
		return res, ErrNoSuchLocalUser
	}
	if err != nil {
		return res, err
	}
	if changed.Valid {
		res.AlreadyChanged = true
		return res, tx.Commit()
	}
	if _, err := tx.Exec(`UPDATE auth_users SET must_change_password = TRUE, updated_at = NOW() WHERE id = $1`, id); err != nil {
		return res, err
	}
	r, err := tx.Exec(`DELETE FROM auth_sessions WHERE user_id = $1`, id)
	if err != nil {
		return res, err
	}
	res.SessionsDropped, _ = r.RowsAffected()
	if where != "" {
		v, _ := json.Marshal(map[string]string{"where": where, "user": username})
		if _, err := tx.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingInitialCredentials, string(v)); err != nil {
			return res, err
		}
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	res.Marked = true
	return res, nil
}
