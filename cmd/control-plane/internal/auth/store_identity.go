// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/secrets"
	"golang.org/x/crypto/bcrypt"
)

// Identity governance: account lifecycle, lockout, password history/expiry, session tracking, LDAP.
// The in-memory user table is the primary cache; every change is also written to the database.

const identityDDL = `
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS display_name VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS email VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS person_ref VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS auth_source VARCHAR(16) NOT NULL DEFAULT 'local';
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS disabled BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS must_change_password BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS password_changed_at TIMESTAMPTZ;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS password_policy_ok BOOLEAN;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS failed_attempts INT NOT NULL DEFAULT 0;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS last_login_at TIMESTAMPTZ;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS last_login_ip VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS last_failed_at TIMESTAMPTZ;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS mfa_enabled BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS mfa_secret_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE auth_users ADD COLUMN IF NOT EXISTS created_by VARCHAR(128) NOT NULL DEFAULT '';
ALTER TABLE auth_sessions ADD COLUMN IF NOT EXISTS ip VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE auth_sessions ADD COLUMN IF NOT EXISTS user_agent VARCHAR(255) NOT NULL DEFAULT '';
ALTER TABLE auth_sessions ADD COLUMN IF NOT EXISTS auth_method VARCHAR(16) NOT NULL DEFAULT 'local';
CREATE TABLE IF NOT EXISTS auth_password_history (
    user_id VARCHAR(64) NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
    password_hash VARCHAR(255) NOT NULL,
    changed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, changed_at)
);`

// The auth_users.assigned_dbs column stays in the table but is neither read nor written (SEC-02 #3: the database scope was not enforced anywhere, the field was removed).
const userColumns = `id, username, role, password_hash, permissions, created_at,
	display_name, email, person_ref, auth_source, disabled, must_change_password, password_changed_at, password_policy_ok,
	failed_attempts, locked_until, last_login_at, last_login_ip, last_failed_at, mfa_enabled, created_by, updated_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanUser(sc rowScanner) (*User, error) {
	var u User
	var roleStr, permsRaw string
	var pwChanged, locked, lastLogin, lastFailed, updated sql.NullTime
	var policyOK sql.NullBool
	if err := sc.Scan(&u.ID, &u.Username, &roleStr, &u.PasswordHash, &permsRaw, &u.CreatedAt,
		&u.DisplayName, &u.Email, &u.PersonRef, &u.AuthSource, &u.Disabled, &u.MustChangePassword, &pwChanged, &policyOK,
		&u.FailedAttempts, &locked, &lastLogin, &u.LastLoginIP, &lastFailed, &u.MFAEnabled, &u.CreatedBy, &updated); err != nil {
		return nil, err
	}
	u.Role = NormalizeRole(Role(roleStr))
	if permsRaw != "" && permsRaw != "[]" {
		_ = json.Unmarshal([]byte(permsRaw), &u.Permissions)
	}
	if pwChanged.Valid {
		u.PasswordChangedAt = pwChanged.Time
	}
	if policyOK.Valid {
		b := policyOK.Bool
		u.PasswordPolicyOK = &b
	}
	if locked.Valid {
		u.LockedUntil = locked.Time
	}
	if lastLogin.Valid {
		u.LastLoginAt = lastLogin.Time
	}
	if lastFailed.Valid {
		u.LastFailedAt = lastFailed.Time
	}
	if updated.Valid {
		u.UpdatedAt = updated.Time
	}
	if u.AuthSource == "" {
		u.AuthSource = "local"
	}
	return &u, nil
}

func (u *User) clone() *User {
	if u == nil {
		return nil
	}
	c := *u
	if c.AuthSource == "" {
		c.AuthSource = "local"
	}
	c.Permissions = append([]string(nil), u.Permissions...)
	c.Groups = append([]string(nil), u.Groups...)
	if u.PasswordPolicyOK != nil {
		b := *u.PasswordPolicyOK
		c.PasswordPolicyOK = &b
	}
	return &c
}

// IsLocked says whether the account is locked right now.
func (u *User) IsLocked(now time.Time) bool { return u.LockedUntil.After(now) }

var (
	// ErrInvalidCredentials: the user does not exist or the password is wrong (no distinction is made).
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrAccountDisabled: the credentials are correct but the account is disabled.
	ErrAccountDisabled = errors.New("account is disabled")
	// ErrDirectoryUnavailable: the LDAP directory could not be reached.
	ErrDirectoryUnavailable = errors.New("directory service unavailable")
	// ErrLoginUnavailable: the account record could not be read from the database; the login is rejected on the safe side (no session is opened with a stale cache).
	ErrLoginUnavailable = errors.New("sign-in is temporarily unavailable")
	// ErrNoDirectoryRole: verified in the directory but no group matched a role.
	ErrNoDirectoryRole = errors.New("directory user has no mapped role")
	// ErrNotFound: user not found.
	ErrNotFound = errors.New("user not found")
	// ErrLocalLoginDisabled: the local password is correct but LDAP is enabled; only admin and access_manager can log in with a local password.
	ErrLocalLoginDisabled = errors.New("local sign-in is disabled while LDAP is enabled: sign in with your directory account")
	// ErrLocalAccountBlockedByLDAP: while LDAP is enabled, local accounts can exist only in the admin and access_manager roles.
	ErrLocalAccountBlockedByLDAP = lerr("LDAP etkinken yalnızca yönetici ve hesap yöneticisi rolünde yerel hesap oluşturulabilir; diğer kullanıcılar dizin hesabıyla giriş yapar (rolü dizin gruplarından/varsayılan rolden gelir)", "While LDAP is enabled only the administrator and access manager roles can have local accounts; other users sign in with their directory account (the role comes from the directory groups / the default role)")
)

// BreakGlassRole is the roles that can log in with a local password while LDAP is enabled (emergency / break-glass): only admin and
// access_manager. Everyone else logs in with a directory account; this way a local account to administer the system remains even when the directory is unreachable.
func BreakGlassRole(r Role) bool {
	switch NormalizeRole(r) {
	case RoleAdmin, RoleAccessManager:
		return true
	}
	return false
}

// LockedError reports that the account is temporarily locked.
type LockedError struct{ Until time.Time }

func (e *LockedError) Error() string { return "account temporarily locked" }

// LoginMeta is the client information of the login request.
type LoginMeta struct {
	IP, UserAgent, RequestID string
	// SessionToken is the token of the session performing the operation (only in session-bound MFA operations): when a device is changed/removed, the account's OTHER sessions are closed while this session stays open.
	SessionToken string
}

// dummyHash is used to equalize bcrypt timing for non-existent users.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("qubesight-timing-equalizer"), bcrypt.DefaultCost)

func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// SessionID is the identifier of the session shown in the list (token digest; not a credential).
func SessionID(sess *Session) string {
	if sess == nil {
		return ""
	}
	if sess.ID != "" {
		return sess.ID
	}
	return hashToken(sess.Token)
}

// lookupUser returns a copy of the user (memory first, then the database).
func (s *SessionStore) lookupUser(username string) *User {
	key := strings.ToLower(strings.TrimSpace(username))
	s.mu.RLock()
	u := s.users[key]
	c := u.clone()
	s.mu.RUnlock()
	if c != nil {
		return c
	}
	if db := s.getDB(); db != nil {
		row := db.QueryRow(`SELECT `+userColumns+` FROM auth_users WHERE LOWER(username) = LOWER($1)`, username)
		if du, err := scanUser(row); err == nil {
			s.mu.Lock()
			if cur, ok := s.users[key]; ok {
				du = cur // race: someone else has loaded it
			} else {
				s.users[key] = du
			}
			c = du.clone()
			s.mu.Unlock()
			return c
		}
	}
	return nil
}

// lookupUserByID returns a copy by ID.
func (s *SessionStore) lookupUserByID(id string) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, u := range s.users {
		if u.ID == id {
			return u.clone()
		}
	}
	return nil
}

// mutateUser changes the in-memory user under the lock (by ID).
func (s *SessionStore) mutateUser(id string, fn func(u *User)) *User {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.users {
		if u.ID == id {
			fn(u)
			return u.clone()
		}
	}
	return nil
}

func (s *SessionStore) exec(query string, args ...any) error {
	db := s.getDB()
	if db == nil {
		return nil
	}
	_, err := db.Exec(query, args...)
	return err
}

// ---- LDAP settings ----

// LDAPConfig returns the saved LDAP setting (the default, disabled, if none).
func (s *SessionStore) LDAPConfig() LDAPConfig {
	c := DefaultLDAPConfig()
	var stored LDAPConfig
	if s.LoadSetting(settingLDAP, &stored) {
		c = stored
	}
	return c
}

// LDAPConfigured says whether the setting was explicitly saved.
func (s *SessionStore) LDAPConfigured() bool {
	_, ok := s.loadSettingRaw(settingLDAP)
	return ok
}

// SaveLDAPConfig validates and saves the setting; the service account password is encrypted. If the password field is empty the existing one is kept.
func (s *SessionStore) SaveLDAPConfig(c LDAPConfig) error {
	if c.Enabled || c.URL != "" {
		if err := c.Validate(); err != nil {
			return err
		}
	}
	if c.BindPassword != "" {
		enc, err := secrets.Encrypt(c.BindPassword)
		if err != nil {
			return fmt.Errorf("parola şifrelenemedi: %w", err)
		}
		c.BindPasswordEnc = enc
	} else if c.BindPasswordEnc == "" {
		c.BindPasswordEnc = s.LDAPConfig().BindPasswordEnc
	}
	c.BindPassword = ""
	_, wasActive := s.ldapActive()
	if err := s.SaveSetting(settingLDAP, c); err != nil {
		return err
	}
	// The moment LDAP becomes mandatory, the open sessions of accounts whose local login closes are terminated (so the rule takes effect immediately).
	if _, nowActive := s.ldapActive(); nowActive && !wasActive {
		if names := s.revokeBlockedLocalSessions(); len(names) > 0 {
			emit(context.Background(), Event{Category: "account", Action: "ldap_enforced_sessions_revoked", Outcome: "success", Severity: "notice", Actor: "system", ActorRole: "system",
				Details: map[string]any{"accounts": names, "reason": "ldap_enabled_local_login_restricted"}})
		}
	}
	return nil
}

// LDAPEnforced says whether LDAP authentication is enabled and valid (whether the local login restriction applies).
func (s *SessionStore) LDAPEnforced() bool {
	_, ok := s.ldapActive()
	return ok
}

func localSource(u *User) bool { return u.AuthSource == "" || u.AuthSource == "local" }

// LocalAccountsBlockedByLDAP returns the names of the active local accounts that could not log in with a local password when LDAP is enabled (or would not be able to if it were)
// (admin and access_manager excluded).
func (s *SessionStore) LocalAccountsBlockedByLDAP() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := []string{}
	for _, u := range s.users {
		if localSource(u) && !u.Disabled && !BreakGlassRole(u.Role) {
			out = append(out, u.Username)
		}
	}
	sort.Strings(out)
	return out
}

// CountBreakGlass is the number of active accounts that could log in with a local password even while LDAP is enabled (local admin and access_manager).
func (s *SessionStore) CountBreakGlass() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, u := range s.users {
		if localSource(u) && !u.Disabled && BreakGlassRole(u.Role) {
			n++
		}
	}
	return n
}

// revokeBlockedLocalSessions closes the sessions of accounts whose local login is closed because of LDAP; it returns the account names.
func (s *SessionStore) revokeBlockedLocalSessions() []string {
	type target struct{ id, name string }
	var ts []target
	s.mu.RLock()
	for _, u := range s.users {
		if localSource(u) && !u.Disabled && !BreakGlassRole(u.Role) {
			ts = append(ts, target{u.ID, u.Username})
		}
	}
	s.mu.RUnlock()
	names := []string{}
	for _, t := range ts {
		s.revokeUserSessionsExcept(t.id, "")
		s.RevokeUserAPIKeys(t.id, "system:ldap-enforced")
		names = append(names, t.name)
	}
	sort.Strings(names)
	return names
}

func (s *SessionStore) ldapActive() (LDAPConfig, bool) {
	c := s.LDAPConfig()
	if !c.Enabled || c.Validate() != nil {
		return c, false
	}
	return c, true
}

// ---- authentication ----

// unlimitedSessionTTL is the lifetime of the session and the cookie when the maximum session duration "unlimited" (0) is selected: practically unlimited; the session ends by logout,
// the idle time or revocation.
const unlimitedSessionTTL = 10 * 365 * 24 * time.Hour

func (s *SessionStore) sessionTTL(pol PasswordPolicy) time.Duration {
	ttl := s.ttl
	if pol.SessionMaxHours <= 0 {
		if ttl < unlimitedSessionTTL {
			ttl = unlimitedSessionTTL
		}
		return ttl
	}
	if pol.SessionMaxHours > 0 {
		if d := time.Duration(pol.SessionMaxHours) * time.Hour; d < ttl {
			ttl = d
		}
	}
	return ttl
}

// Authenticate opens a session with user name/password (without client information).
func (s *SessionStore) Authenticate(username, password string) (*Session, error) {
	return s.AuthenticateMeta(username, password, LoginMeta{})
}

// AuthenticateMeta performs local or LDAP authentication; it applies lockout, disabled account, password expiry and
// policy compliance.
func (s *SessionStore) AuthenticateMeta(username, password string, meta LoginMeta) (*Session, error) {
	username = strings.TrimSpace(username)
	now := time.Now()
	pol := s.Policy()
	// The account is read from the SOURCE if there is a database (SEC-02 #0): disabling, password reset, role downgrade or lock may have been done on another replica (cluster node,
	// the old replica running side by side in a blue/green patch); this replica's in-memory cache stays stale and a session would be opened with the old password/role.
	// If it cannot be read the login is rejected (it is not opened with a stale cache).
	u, err := s.authoritativeUserByName(username)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLoginUnavailable, err)
	}
	if u != nil && u.AuthSource != "oidc" {
		// Password verification is SERIALIZED per account: the lock state is re-read in this critical section right before verification and the failure is incremented atomically; this way
		// hundreds of concurrent attempts cannot be evaluated before the first failure is recorded (the "check, then count" window is closed). Different accounts do not wait for each other.
		release := s.accounts.lock(u.ID)
		defer release()
		// while waiting in the queue the counter/lock/password/status may have changed (on this or another replica): it is re-read from the source; if the account was deleted in the meantime it is treated as absent
		if u, err = s.authoritativeUserByID(u.ID); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrLoginUnavailable, err)
		}
		now = time.Now()
	}

	if u != nil && u.IsLocked(now) {
		return nil, &LockedError{Until: u.LockedUntil}
	}

	var ident *LDAPIdentity
	method := "local"
	switch {
	case u != nil && u.AuthSource == "ldap":
		method = "ldap"
		cfg, ok := s.ldapActive()
		if !ok {
			return nil, ErrInvalidCredentials
		}
		id, err := cfg.Authenticate(username, password)
		if err != nil {
			if errors.Is(err, ErrLDAPUnavailable) {
				emit(context.Background(), Event{Category: "auth", Action: "ldap_unavailable", Outcome: "failure", Severity: "warning", Actor: username, AuthMethod: "ldap", IP: meta.IP, Details: map[string]any{"error": err.Error()}})
				return nil, ErrDirectoryUnavailable
			}
			return nil, s.failureOutcome(u, s.recordLoginPasswordFailure(u, pol), meta, "password")
		}
		ident = id
	case u != nil && u.AuthSource == "oidc":
		// An SSO account has no local password. A login attempt with a password is NOT COUNTED as a failure: otherwise an attacker could lock the SSO user's account by trying the user name.
		// The timing is equalized with local accounts.
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return nil, ErrInvalidCredentials
	case u != nil:
		if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
			return nil, s.failureOutcome(u, s.recordLoginPasswordFailure(u, pol), meta, "password")
		}
		// While LDAP is enabled only admin and access_manager can log in with a local password. The password is verified FIRST: a wrong password always gives the
		// same error (the existence/locality of the account does not leak to someone who does not know the password).
		if _, active := s.ldapActive(); active && !BreakGlassRole(u.Role) {
			emit(context.Background(), Event{Category: "auth", Action: "login_blocked_ldap_required", Outcome: "denied", Severity: "warning", Actor: u.Username, ActorRole: string(u.Role), AuthMethod: "local", IP: meta.IP})
			return nil, ErrLocalLoginDisabled
		}
	default:
		cfg, ok := s.ldapActive()
		if !ok || !cfg.AutoProvision {
			_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
			return nil, ErrInvalidCredentials
		}
		id, err := cfg.Authenticate(username, password)
		if err != nil {
			if errors.Is(err, ErrLDAPUnavailable) {
				emit(context.Background(), Event{Category: "auth", Action: "ldap_unavailable", Outcome: "failure", Severity: "warning", Actor: username, AuthMethod: "ldap", IP: meta.IP, Details: map[string]any{"error": err.Error()}})
				return nil, ErrDirectoryUnavailable
			}
			return nil, ErrInvalidCredentials
		}
		method, ident = "ldap", id
		var perr error
		if u, perr = s.provisionLDAPUser(cfg, id, meta); perr != nil {
			return nil, perr
		}
	}

	if u.Disabled {
		emit(context.Background(), Event{Category: "auth", Action: "login_blocked_disabled", Outcome: "denied", Severity: "warning", Actor: u.Username, ActorRole: string(u.Role), AuthMethod: method, IP: meta.IP})
		return nil, ErrAccountDisabled
	}

	// Directory user: the role and profile are synchronized from the directory at every login.
	if method == "ldap" && ident != nil {
		cfg, _ := s.ldapActive()
		var err error
		if u, err = s.syncLDAPUser(cfg, u, ident); err != nil {
			return nil, err
		}
	}

	mustChange := u.MustChangePassword
	var policyOK *bool
	if method == "local" {
		ok := len(pol.Validate(u.Username, password)) == 0
		policyOK = &ok
		if !ok && pol.EnforceOnLogin {
			mustChange = true
		}
		if pol.MaxAgeDays > 0 && !u.PasswordChangedAt.IsZero() && now.Sub(u.PasswordChangedAt) > time.Duration(pol.MaxAgeDays)*24*time.Hour {
			mustChange = true // expired (only for passwords whose age is known)
		}
	}

	groups := u.Groups
	if ident != nil {
		groups = ident.Groups
	}
	// Second step (EE-15): the password is correct; if the account has MFA the session is NOT opened and a single-use challenge is returned. The counters are NOT RESET at this point
	// (otherwise a "password -> 4 wrong codes -> password -> ..." loop would give unlimited attempts without a lock); completeLogin resets them when it completes.
	challenge, needed, err := s.mfaLoginChallenge(u, method, groups, mustChange, policyOK, meta)
	if err != nil {
		return nil, err
	}
	if needed {
		return nil, challenge
	}
	return s.completeLogin(u, method, groups, mustChange, policyOK, meta)
}

// completeLogin opens the session for an authenticated account (that has passed the second step if required): it resets the counters and writes the last login information.
func (s *SessionStore) completeLogin(u *User, method string, groups []string, mustChange bool, policyOK *bool, meta LoginMeta) (*Session, error) {
	now := time.Now()
	pol := s.Policy()
	// Reset the counters, write the last login information.
	u = s.mutateUser(u.ID, func(x *User) {
		x.FailedAttempts, x.LockedUntil = 0, time.Time{}
		x.LastLoginAt, x.LastLoginIP = now, meta.IP
		x.MustChangePassword = mustChange
		if policyOK != nil {
			x.PasswordPolicyOK = policyOK
		}
	})
	if u == nil {
		return nil, ErrInvalidCredentials
	}
	_ = s.exec(`UPDATE auth_users SET failed_attempts = 0, locked_until = NULL, last_login_at = $2, last_login_ip = $3, must_change_password = $4, password_policy_ok = $5 WHERE id = $1`,
		u.ID, now, meta.IP, mustChange, nullBool(policyOK))

	token, err := newToken()
	if err != nil {
		return nil, err
	}
	session := &Session{Token: token, ID: hashToken(token), UserID: u.ID, Username: u.Username, Role: u.Role, Permissions: u.Permissions,
		Groups: groups, ExpiresAt: now.Add(s.sessionTTL(pol)), CreatedAt: now, LastSeen: now, persistedSeen: now, IP: meta.IP, UserAgent: truncate(meta.UserAgent, 250),
		AuthMethod: method, MustChangePassword: mustChange}
	if err := s.persistSession(session); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.sessions[token] = session
	s.mu.Unlock()
	return session, nil
}

func nullBool(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", fmt.Errorf("token generation failed: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func (s *SessionStore) persistSession(sess *Session) error {
	db := s.getDB()
	if db == nil {
		return nil
	}
	_, err := db.Exec(`INSERT INTO auth_sessions (token_hash, token, user_id, username, role, created_at, expires_at, last_seen, ip, user_agent, auth_method)
		VALUES ($1, '', $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (token_hash) DO UPDATE SET expires_at = EXCLUDED.expires_at, last_seen = EXCLUDED.last_seen`,
		hashToken(sess.Token), sess.UserID, sess.Username, string(sess.Role), sess.CreatedAt, sess.ExpiresAt, sess.LastSeen, sess.IP, sess.UserAgent, sess.AuthMethod)
	if err != nil {
		// While the primary is changing (PostgreSQL is being promoted: the connection is down or read-only) the write fails: this is NOT a credential error;
		// the caller gives 503 "try again" and it is not counted as a failed login (2.0.115 N1).
		return fmt.Errorf("%w: failed to persist session in postgres: %v", ErrLoginUnavailable, err)
	}
	return nil
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// ---- LDAP user synchronization ----

func (s *SessionStore) provisionLDAPUser(cfg LDAPConfig, id *LDAPIdentity, meta LoginMeta) (*User, error) {
	role, conflict := cfg.ResolveRoleFor(id.Username, id.Groups, s.SoD())
	if role == "" {
		emit(context.Background(), Event{Category: "auth", Action: "ldap_login_denied_no_role", Outcome: "denied", Severity: "warning", Actor: id.Username, AuthMethod: "ldap", IP: meta.IP, Details: map[string]any{"groups": id.Groups}})
		return nil, ErrNoDirectoryRole
	}
	perms := cfg.permissionsFor(id.Username, id.Groups, role)
	u := &User{ID: uuid.NewString(), Username: id.Username, Role: role, PasswordHash: "!ldap", Permissions: perms, CreatedAt: time.Now(),
		DisplayName: id.DisplayName, Email: id.Email, PersonRef: id.PersonRef, AuthSource: "ldap", CreatedBy: "ldap-jit"}
	s.mu.Lock()
	key := strings.ToLower(u.Username)
	if existing, ok := s.users[key]; ok { // race or name collision with a local account
		s.mu.Unlock()
		if existing.AuthSource != "ldap" {
			return nil, ErrInvalidCredentials
		}
		return existing.clone(), nil
	}
	s.users[key] = u
	s.mu.Unlock()
	permsJSON, _ := json.Marshal(perms)
	if err := s.exec(`INSERT INTO auth_users (id, username, role, password_hash, permissions, created_at, display_name, email, person_ref, auth_source, created_by)
		VALUES ($1,$2,$3,'!ldap',$4,$5,$6,$7,$8,'ldap','ldap-jit') ON CONFLICT (username) DO NOTHING`,
		u.ID, u.Username, string(u.Role), string(permsJSON), u.CreatedAt, u.DisplayName, u.Email, u.PersonRef); err != nil {
		return nil, fmt.Errorf("dizin kullanıcısı kaydedilemedi: %w", err)
	}
	emit(context.Background(), Event{Category: "account", Action: "ldap_user_provisioned", Outcome: "success", Severity: "notice", Actor: "ldap-jit", ActorRole: "system", AuthMethod: "ldap", IP: meta.IP,
		TargetType: "user", TargetID: u.ID, Details: map[string]any{"username": u.Username, "role": string(u.Role), "groups": id.Groups, "sod_conflict": conflict, "user_mapped": userMapped(cfg, id)}})
	return u.clone(), nil
}

func userMapped(cfg LDAPConfig, id *LDAPIdentity) bool {
	_, ok := cfg.UserMappingFor(id.Username)
	return ok
}

// permissionsForRole combines the permissions of the mappings that belong to the resolved role and match the user's groups.
func permissionsForRole(mappings []GroupMapping, groups []string, role Role) (perms []string) {
	seen := map[string]bool{}
	for _, m := range matchGroupMappings(mappings, groups) {
		if NormalizeRole(m.Role) != NormalizeRole(role) {
			continue
		}
		for _, v := range m.Permissions {
			if !seen[v] {
				perms = append(perms, v)
				seen[v] = true
			}
		}
	}
	return perms
}

// syncLDAPUser reflects the group/profile changes in the directory to the local record; if the role changes it produces an audit event.
func (s *SessionStore) syncLDAPUser(cfg LDAPConfig, u *User, id *LDAPIdentity) (*User, error) {
	role, conflict := cfg.ResolveRoleFor(id.Username, id.Groups, s.SoD())
	if role == "" {
		emit(context.Background(), Event{Category: "auth", Action: "ldap_login_denied_no_role", Outcome: "denied", Severity: "warning", Actor: u.Username, AuthMethod: "ldap", Details: map[string]any{"groups": id.Groups}})
		return nil, ErrNoDirectoryRole
	}
	perms := cfg.permissionsFor(id.Username, id.Groups, role)
	oldRole := u.Role
	after := s.mutateUser(u.ID, func(x *User) {
		x.Role, x.Permissions = role, perms
		if id.DisplayName != "" {
			x.DisplayName = id.DisplayName
		}
		if id.Email != "" {
			x.Email = id.Email
		}
		if id.PersonRef != "" {
			x.PersonRef = id.PersonRef
		}
	})
	if after == nil {
		return nil, ErrInvalidCredentials
	}
	permsJSON, _ := json.Marshal(perms)
	_ = s.exec(`UPDATE auth_users SET role=$2, permissions=$3, display_name=$4, email=$5, person_ref=$6, updated_at=NOW() WHERE id=$1`,
		u.ID, string(role), string(permsJSON), after.DisplayName, after.Email, after.PersonRef)
	if oldRole != role {
		emit(context.Background(), Event{Category: "account", Action: "role_synced_from_directory", Outcome: "success", Severity: "notice", Actor: "ldap-sync", ActorRole: "system", AuthMethod: "ldap",
			TargetType: "user", TargetID: u.ID, Details: map[string]any{"username": u.Username, "from": string(oldRole), "to": string(role), "groups": id.Groups, "sod_conflict": conflict, "user_mapped": userMapped(cfg, id)}})
	}
	if conflict {
		emit(context.Background(), Event{Category: "account", Action: "directory_sod_conflict", Outcome: "failure", Severity: "high", Actor: "ldap-sync", ActorRole: "system", AuthMethod: "ldap",
			TargetType: "user", TargetID: u.ID, Details: map[string]any{"username": u.Username, "resolved_role": string(role), "groups": id.Groups}})
	}
	return after, nil
}

// ---- password management ----

func (s *SessionStore) passwordHistory(userID string, n int) []string {
	db := s.getDB()
	if n <= 0 {
		return nil
	}
	if db == nil {
		s.mu.RLock()
		defer s.mu.RUnlock()
		h := s.memHistory[userID]
		if len(h) > n {
			h = h[:n]
		}
		return append([]string(nil), h...)
	}
	rows, err := db.Query(`SELECT password_hash FROM auth_password_history WHERE user_id = $1 ORDER BY changed_at DESC LIMIT $2`, userID, n)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if rows.Scan(&h) == nil {
			out = append(out, h)
		}
	}
	return out
}

func reused(hashes []string, password string) bool {
	for _, h := range hashes {
		if bcrypt.CompareHashAndPassword([]byte(h), []byte(password)) == nil {
			return true
		}
	}
	return false
}

// applyPassword writes the verified new password (history included).
func (s *SessionStore) applyPassword(u *User, newPassword string, mustChange bool) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}
	now := time.Now()
	ok := true
	if err := s.exec(`UPDATE auth_users SET password_hash=$2, password_changed_at=$3, must_change_password=$4, password_policy_ok=TRUE, failed_attempts=0, locked_until=NULL, updated_at=NOW() WHERE id=$1`,
		u.ID, string(hash), now, mustChange); err != nil {
		return fmt.Errorf("parola kaydedilemedi: %w", err)
	}
	_ = s.exec(`INSERT INTO auth_password_history (user_id, password_hash, changed_at) VALUES ($1,$2,$3)`, u.ID, string(hash), now)
	s.pushMemHistory(u.ID, string(hash))
	keep := s.Policy().HistoryCount + 1
	_ = s.exec(`DELETE FROM auth_password_history WHERE user_id = $1 AND changed_at NOT IN (SELECT changed_at FROM auth_password_history WHERE user_id = $1 ORDER BY changed_at DESC LIMIT $2)`, u.ID, keep)
	s.mutateUser(u.ID, func(x *User) {
		x.PasswordHash, x.PasswordChangedAt, x.MustChangePassword, x.PasswordPolicyOK = string(hash), now, mustChange, &ok
		x.FailedAttempts, x.LockedUntil = 0, time.Time{}
	})
	// The password changed/was reset: logins opened with the old password and waiting for the second step are no longer valid (otherwise an attacker could complete the challenge left over after an administrator's password
	// reset with a code and obtain a session).
	s.mfaChallengesDelete(u.ID)
	return nil
}

func (s *SessionStore) pushMemHistory(userID, hash string) {
	if s.getDB() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memHistory == nil {
		s.memHistory = map[string][]string{}
	}
	s.memHistory[userID] = append([]string{hash}, s.memHistory[userID]...)
}

// ChangeOwnPassword changes the user's own password: the current password, policy, history and minimum age are checked;
// other sessions are closed.
func (s *SessionStore) ChangeOwnPassword(userID, currentToken, current, newPassword string) error {
	u, err := s.authoritativeUserByID(userID)
	if err != nil {
		return err
	}
	if u == nil {
		return ErrNotFound
	}
	if u.AuthSource != "local" {
		return lerr("dizin hesaplarının parolası dizinde değiştirilir", "the password of directory accounts is changed in the directory")
	}
	// The current password is checked by the SAME path as the re-verification in MFA operations (SEC-02 #1): serialized per account, not attempted on a locked account, a wrong password
	// is counted in the login lock counter. Otherwise a stolen session cookie could try the real password without limit, and when found change it and take over the account.
	if err := s.reauthenticate(u, current, LoginMeta{SessionToken: currentToken}); err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			return lerr("mevcut parola hatalı", "the current password is wrong")
		}
		return err // *LockedError: the account is locked (or this attempt locked it)
	}
	pol := s.Policy()
	if v := pol.Validate(u.Username, newPassword); len(v) > 0 {
		return &PolicyError{Violations: v}
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(newPassword)) == nil || reused(s.passwordHistory(u.ID, pol.HistoryCount), newPassword) {
		return &PolicyError{Violations: []Violation{{Code: "history", Message: fmt.Sprintf("son %d parola yeniden kullanılamaz", max(pol.HistoryCount, 1)), MessageEN: fmt.Sprintf("the last %d passwords cannot be reused", max(pol.HistoryCount, 1))}}}
	}
	if pol.MinAgeHours > 0 && !u.PasswordChangedAt.IsZero() && !u.MustChangePassword && time.Since(u.PasswordChangedAt) < time.Duration(pol.MinAgeHours)*time.Hour {
		return &PolicyError{Violations: []Violation{{Code: "min_age", Message: fmt.Sprintf("parola en erken %d saat sonra değiştirilebilir", pol.MinAgeHours), MessageEN: fmt.Sprintf("the password can be changed after %d hours at the earliest", pol.MinAgeHours)}}}
	}
	if err := s.applyPassword(u, newPassword, false); err != nil {
		return err
	}
	s.revokeUserSessionsExcept(u.ID, currentToken)
	s.RevokeUserAPIKeys(u.ID, "system:password-changed")
	s.clearMustChange(u.ID, currentToken)
	return nil
}

func (s *SessionStore) clearMustChange(userID, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sess := range s.sessions {
		if sess.UserID == userID && sess.Token == token {
			sess.MustChangePassword = false
		}
	}
}

// ResetPassword is an authorized person resetting another account's password. If no password is given one is generated (returned once).
// The user must change the password at the next login; all their sessions are closed.
func (s *SessionStore) ResetPassword(userID, newPassword string) (generated string, err error) {
	u, err := s.authoritativeUserByID(userID) // from the source (SEC-02 #0): a record changed on another replica must not be processed with a stale cache
	if err != nil {
		return "", err
	}
	if u == nil {
		return "", ErrNotFound
	}
	if u.AuthSource != "local" {
		return "", errors.New("dizin hesaplarının parolası dizinde yönetilir")
	}
	pol := s.Policy()
	if newPassword == "" {
		if newPassword, err = GeneratePassword(pol); err != nil {
			return "", err
		}
		generated = newPassword
	} else if v := pol.Validate(u.Username, newPassword); len(v) > 0 {
		return "", &PolicyError{Violations: v}
	}
	if reused(s.passwordHistory(u.ID, pol.HistoryCount), newPassword) {
		return "", &PolicyError{Violations: []Violation{{Code: "history", Message: fmt.Sprintf("son %d parola yeniden kullanılamaz", max(pol.HistoryCount, 1)), MessageEN: fmt.Sprintf("the last %d passwords cannot be reused", max(pol.HistoryCount, 1))}}}
	}
	if err := s.applyPassword(u, newPassword, true); err != nil {
		return "", err
	}
	s.revokeUserSessionsExcept(u.ID, "")
	s.RevokeUserAPIKeys(u.ID, "system:password-reset")
	return generated, nil
}

// ---- account management ----

var usernameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{2,63}$`)

// NewUserSpec is a new account request.
type NewUserSpec struct {
	Username    string
	DisplayName string
	Email       string
	PersonRef   string
	Role        Role
	Permissions []string
	Password    string // empty: generated
	CreatedBy   string
}

// ValidRole: is it an assignable role?
func ValidRole(r Role) bool {
	switch NormalizeRole(r) {
	case RoleAdmin, RoleAnalyst, RoleDBA, RoleAuditor, RoleAccessManager:
		return true
	}
	return false
}

// CreateManagedUser creates a new local account that complies with the policy. The generated temporary password is returned only here.
func (s *SessionStore) CreateManagedUser(n NewUserSpec) (*User, string, error) {
	n.Username = strings.TrimSpace(n.Username)
	if !usernameRE.MatchString(n.Username) {
		return nil, "", lerr("kullanıcı adı 3-64 karakter olmalı (harf, rakam, . _ @ -)", "the user name must be 3-64 characters (letters, digits, . _ @ -)")
	}
	if !ValidRole(n.Role) {
		return nil, "", lerrf("geçersiz rol: %q", "invalid role: %q", n.Role)
	}
	if s.LDAPEnforced() && !BreakGlassRole(n.Role) {
		return nil, "", ErrLocalAccountBlockedByLDAP
	}
	pol := s.Policy()
	generated := ""
	pw := n.Password
	if pw == "" {
		var err error
		if pw, err = GeneratePassword(pol); err != nil {
			return nil, "", err
		}
		generated = pw
	} else if v := pol.Validate(n.Username, pw); len(v) > 0 {
		return nil, "", &PolicyError{Violations: v}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return nil, "", fmt.Errorf("failed to hash password: %w", err)
	}
	now := time.Now()
	ok := true
	u := &User{ID: uuid.NewString(), Username: n.Username, Role: NormalizeRole(n.Role), PasswordHash: string(hash), Permissions: n.Permissions,
		CreatedAt: now, DisplayName: strings.TrimSpace(n.DisplayName), Email: strings.TrimSpace(n.Email), PersonRef: strings.TrimSpace(n.PersonRef), AuthSource: "local",
		MustChangePassword: true, PasswordChangedAt: now, PasswordPolicyOK: &ok, CreatedBy: n.CreatedBy}
	key := strings.ToLower(u.Username)
	s.mu.Lock()
	if _, exists := s.users[key]; exists {
		s.mu.Unlock()
		return nil, "", lerrf("%s kullanıcısı zaten var", "user %s already exists", n.Username)
	}
	s.users[key] = u
	s.mu.Unlock()
	permsJSON, _ := json.Marshal(u.Permissions)
	if err := s.exec(`INSERT INTO auth_users (id, username, role, password_hash, permissions, created_at, display_name, email, person_ref, auth_source, must_change_password, password_changed_at, password_policy_ok, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'local',TRUE,$6,TRUE,$10)`,
		u.ID, u.Username, string(u.Role), u.PasswordHash, string(permsJSON), now, u.DisplayName, u.Email, u.PersonRef, u.CreatedBy); err != nil {
		s.mu.Lock()
		delete(s.users, key)
		s.mu.Unlock()
		return nil, "", fmt.Errorf("hesap kaydedilemedi: %w", err)
	}
	_ = s.exec(`INSERT INTO auth_password_history (user_id, password_hash, changed_at) VALUES ($1,$2,$3)`, u.ID, u.PasswordHash, now)
	s.pushMemHistory(u.ID, u.PasswordHash)
	return u.clone(), generated, nil
}

// UserUpdate is an account update request (nil fields do not change).
type UserUpdate struct {
	Role        *Role
	DisplayName *string
	Email       *string
	PersonRef   *string
	Permissions *[]string
	Disabled    *bool
}

// UpdateUser updates the account; it returns the previous and next state. Role/disabled changes are reflected in the sessions.
func (s *SessionStore) UpdateUser(id string, upd UserUpdate) (before, after *User, err error) {
	// The record is first read from the source (SEC-02 #0): a change made on another replica (disabled, role, scope) must not be OVERWRITTEN by this replica's stale cache
	// (e.g. when the e-mail of an account disabled there is changed here, the account would become active again).
	if before, err = s.authoritativeUserByID(id); err != nil {
		return nil, nil, err
	}
	if before == nil {
		return nil, nil, ErrNotFound
	}
	if upd.Role != nil && !ValidRole(*upd.Role) {
		return nil, nil, lerrf("geçersiz rol: %q", "invalid role: %q", *upd.Role)
	}
	if upd.Role != nil && localSource(before) && NormalizeRole(*upd.Role) != before.Role && !BreakGlassRole(*upd.Role) && s.LDAPEnforced() {
		return nil, nil, ErrLocalAccountBlockedByLDAP
	}
	after = s.mutateUser(id, func(u *User) {
		if upd.Role != nil {
			u.Role = NormalizeRole(*upd.Role)
		}
		if upd.DisplayName != nil {
			u.DisplayName = strings.TrimSpace(*upd.DisplayName)
		}
		if upd.Email != nil {
			u.Email = strings.TrimSpace(*upd.Email)
		}
		if upd.PersonRef != nil {
			u.PersonRef = strings.TrimSpace(*upd.PersonRef)
		}
		if upd.Permissions != nil {
			u.Permissions = append([]string(nil), (*upd.Permissions)...)
		}
		if upd.Disabled != nil {
			u.Disabled = *upd.Disabled
		}
		u.UpdatedAt = time.Now()
	})
	permsJSON, _ := json.Marshal(after.Permissions)
	if err := s.exec(`UPDATE auth_users SET role=$2, display_name=$3, email=$4, person_ref=$5, permissions=$6, disabled=$7, updated_at=NOW() WHERE id=$1`,
		id, string(after.Role), after.DisplayName, after.Email, after.PersonRef, string(permsJSON), after.Disabled); err != nil {
		return before, after, fmt.Errorf("hesap güncellenemedi: %w", err)
	}
	if before.Role != after.Role {
		s.applyScopesToSessions(id, after.Role, after.Permissions, true)
	} else if upd.Permissions != nil {
		s.applyScopesToSessions(id, after.Role, after.Permissions, false)
	}
	if after.Disabled && !before.Disabled {
		s.revokeUserSessionsExcept(id, "")
		s.RevokeUserAPIKeys(id, "system:account-disabled")
	}
	return before, after, nil
}

// applyScopesToSessions reflects the current role/permissions to a user's open sessions (in-memory sessions; if roleToo, the role in the persistent record as well).
func (s *SessionStore) applyScopesToSessions(userID string, role Role, permissions []string, roleToo bool) {
	if roleToo {
		_ = s.exec(`UPDATE auth_sessions SET role = $2 WHERE user_id = $1`, userID, string(role))
	}
	s.mu.Lock()
	for _, sess := range s.sessions {
		if sess.UserID != userID {
			continue
		}
		if roleToo {
			sess.Role = role
		}
		sess.Permissions = permissions
	}
	s.mu.Unlock()
}

// UnlockUser unlocks a locked account.
func (s *SessionStore) UnlockUser(id string) error {
	u := s.mutateUser(id, func(u *User) { u.FailedAttempts, u.LockedUntil = 0, time.Time{} })
	if u == nil {
		return ErrNotFound
	}
	return s.exec(`UPDATE auth_users SET failed_attempts = 0, locked_until = NULL WHERE id = $1`, id)
}

// DeleteUser deletes the account (its sessions are closed). The audit record stays in the self-audit chain.
func (s *SessionStore) DeleteUser(id string) (*User, error) {
	u := s.lookupUserByID(id)
	if u == nil {
		return nil, ErrNotFound
	}
	s.revokeUserSessionsExcept(id, "")
	s.RevokeUserAPIKeys(id, "system:account-deleted") // the SSO identity is deterministic: the keys of a deleted account must not come alive at the next login
	if err := s.exec(`DELETE FROM auth_users WHERE id = $1`, id); err != nil {
		return nil, fmt.Errorf("hesap silinemedi: %w", err)
	}
	_ = s.exec(`DELETE FROM user_preferences WHERE username = $1`, u.Username) // personal preferences (migration 099); the delete flow is unaffected if the table is missing/fails
	s.mu.Lock()
	delete(s.users, strings.ToLower(u.Username))
	s.mu.Unlock()
	if s.getDB() == nil { // in the database the foreign key chain deletes; in memory mode the MFA state is cleared by hand
		s.mfa.mu.Lock()
		delete(s.mfa.state, id)
		for k, c := range s.mfa.challenges {
			if c.UserID == id {
				delete(s.mfa.challenges, k)
			}
		}
		s.mfa.mu.Unlock()
	}
	return u, nil
}

// GetUserByID returns a copy of the account by ID.
func (s *SessionStore) GetUserByID(id string) (*User, bool) {
	u := s.lookupUserByID(id)
	return u, u != nil
}

// ListUsers returns all accounts (without password hash) sorted by user name.
func (s *SessionStore) ListUsers() []*User {
	s.mu.RLock()
	out := make([]*User, 0, len(s.users))
	for _, u := range s.users {
		c := u.clone()
		c.PasswordHash = ""
		out = append(out, c)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Username) < strings.ToLower(out[j].Username) })
	return out
}

// ---- oturumlar ----

// SessionInfo is the view of an active session that contains no credentials.
type SessionInfo struct {
	ID         string    `json:"id"`
	UserID     string    `json:"user_id"`
	Username   string    `json:"username"`
	Role       Role      `json:"role"`
	IP         string    `json:"ip"`
	UserAgent  string    `json:"user_agent"`
	AuthMethod string    `json:"auth_method"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeen   time.Time `json:"last_seen"`
	ExpiresAt  time.Time `json:"expires_at"`
	// Current: the session that requested the list itself (the UI marks it so that the administrator does not terminate their own session by mistake).
	Current bool `json:"current,omitempty"`
}

// ListSessions returns the sessions that have not expired (most recent activity first).
func (s *SessionStore) ListSessions() []SessionInfo {
	byID := map[string]SessionInfo{}
	if db := s.getDB(); db != nil {
		rows, err := db.Query(`SELECT token_hash, user_id, username, role, ip, user_agent, auth_method, created_at, last_seen, expires_at FROM auth_sessions WHERE expires_at > NOW()`)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var si SessionInfo
				var role string
				if rows.Scan(&si.ID, &si.UserID, &si.Username, &role, &si.IP, &si.UserAgent, &si.AuthMethod, &si.CreatedAt, &si.LastSeen, &si.ExpiresAt) == nil {
					si.Role = NormalizeRole(Role(role))
					byID[si.ID] = si
				}
			}
		}
	}
	inMem := map[string]bool{}
	s.mu.RLock()
	now := time.Now()
	for _, sess := range s.sessions {
		if now.After(sess.ExpiresAt) {
			continue
		}
		id := sess.ID
		if id == "" {
			id = hashToken(sess.Token)
		}
		inMem[id] = true
		si := byID[id]
		si.ID, si.UserID, si.Username, si.Role = id, sess.UserID, sess.Username, sess.Role
		si.IP, si.UserAgent, si.AuthMethod = sess.IP, sess.UserAgent, sess.AuthMethod
		si.CreatedAt, si.ExpiresAt = sess.CreatedAt, sess.ExpiresAt
		if sess.LastSeen.After(si.LastSeen) {
			si.LastSeen = sess.LastSeen
		}
		byID[id] = si
	}
	s.mu.RUnlock()
	// A session that exceeded the idle / maximum duration limit is not "active": it will close if its owner sends another request (touchSession), and the sweeper
	// deletes it shortly after. The last activity of a session seen only in the database lags by at most sessionPersistInterval; that margin
	// is tolerated (so that a session active on another replica is not hidden).
	pol := s.Policy()
	out := make([]SessionInfo, 0, len(byID))
	for id, si := range byID {
		slack := sessionPersistInterval
		if inMem[id] {
			slack = 0
		}
		if idle, tooOld := sessionPolicyExpired(pol, now, si.CreatedAt, si.LastSeen, slack); idle || tooOld {
			continue
		}
		out = append(out, si)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	return out
}

// RevokeSessionByID closes a session by its ID (token digest) and returns its owner.
func (s *SessionStore) RevokeSessionByID(id string) (string, error) {
	s.mu.RLock()
	var token, username string
	for t, sess := range s.sessions {
		sid := sess.ID
		if sid == "" {
			sid = hashToken(t)
		}
		if sid == id {
			token, username = t, sess.Username
			break
		}
	}
	s.mu.RUnlock()
	if token != "" {
		return username, s.RevokeToken(token)
	}
	db := s.getDB()
	if db == nil {
		return "", ErrNotFound
	}
	if err := db.QueryRow(`SELECT username FROM auth_sessions WHERE token_hash = $1`, id).Scan(&username); err != nil {
		return "", ErrNotFound
	}
	tx, err := db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM auth_sessions WHERE token_hash = $1`, id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO auth_revoked_tokens (token_hash, revoked_at, expires_at) VALUES ($1, NOW(), NOW() + INTERVAL '24 hours') ON CONFLICT DO NOTHING`, id); err != nil {
		return "", err
	}
	return username, tx.Commit()
}

// revokeUserSessionsExcept closes all sessions of a user (except an optional token).
func (s *SessionStore) revokeUserSessionsExcept(userID, keepToken string) {
	var tokens []string
	s.mu.RLock()
	for t, sess := range s.sessions {
		if sess.UserID == userID && t != keepToken {
			tokens = append(tokens, t)
		}
	}
	s.mu.RUnlock()
	for _, t := range tokens {
		_ = s.RevokeToken(t)
	}
	if db := s.getDB(); db != nil {
		keepHash := ""
		if keepToken != "" {
			keepHash = hashToken(keepToken)
		}
		rows, err := db.Query(`SELECT token_hash FROM auth_sessions WHERE user_id = $1 AND token_hash <> $2`, userID, keepHash)
		if err == nil {
			var hashes []string
			for rows.Next() {
				var h string
				if rows.Scan(&h) == nil {
					hashes = append(hashes, h)
				}
			}
			rows.Close()
			for _, h := range hashes {
				_, _ = db.Exec(`DELETE FROM auth_sessions WHERE token_hash = $1`, h)
				_, _ = db.Exec(`INSERT INTO auth_revoked_tokens (token_hash, revoked_at, expires_at) VALUES ($1, NOW(), NOW() + INTERVAL '24 hours') ON CONFLICT DO NOTHING`, h)
			}
		}
	}
}

// touchSession performs the idle/maximum duration check of the session and updates the last activity.
func (s *SessionStore) touchSession(sess *Session) (*Session, bool) {
	pol := s.Policy()
	now := time.Now()
	s.mu.Lock()
	last := sess.LastSeen
	if last.IsZero() {
		last = sess.CreatedAt
	}
	idle, tooOld := sessionPolicyExpired(pol, now, sess.CreatedAt, last, 0)
	if idle && !tooOld {
		// This replica's in-memory last activity knows only the requests that arrive here. If the user worked on another replica in the meantime (while the VIP was on the other
		// node, or directly through the node address) the shared record (auth_sessions.last_seen, lagging by at most sessionPersistInterval)
		// is newer; the session closes only if it looks idle there too. Otherwise the stale replica was closing the session everywhere while the user was working
		// (2.0.108 idle bug).
		hash := sess.ID
		if hash == "" {
			hash = hashToken(sess.Token)
		}
		s.mu.Unlock()
		shared, ok := s.sharedLastSeen(hash)
		s.mu.Lock()
		if ok && shared.After(sess.LastSeen) {
			sess.LastSeen = shared
			sess.persistedSeen = shared
		}
		if ok {
			idle, _ = sessionPolicyExpired(pol, now, sess.CreatedAt, shared, sessionPersistInterval)
			if lastIdle, _ := sessionPolicyExpired(pol, now, sess.CreatedAt, sess.LastSeen, 0); !lastIdle {
				idle = false // a request has also arrived on this replica in the meantime
			}
		}
	}
	if idle || tooOld {
		user, token := sess.Username, sess.Token
		s.mu.Unlock()
		_ = s.RevokeToken(token)
		action := "session_idle_timeout"
		if !idle {
			action = "session_max_age"
		}
		emit(context.Background(), Event{Category: "auth", Action: action, Outcome: "success", Severity: "info", Actor: user, AuthMethod: "session",
			Details: map[string]any{"idle_minutes": pol.IdleTimeoutMinutes, "max_hours": pol.SessionMaxHours}})
		return nil, false
	}
	sess.LastSeen = now
	persist := now.Sub(sess.persistedSeen) > sessionPersistInterval
	if persist {
		sess.persistedSeen = now
	}
	hash := sess.ID
	if hash == "" {
		hash = hashToken(sess.Token)
		sess.ID = hash
	}
	token := sess.Token
	s.mu.Unlock()
	if !persist {
		return sess, true
	}
	row := s.persistSessionSeen(hash, now)
	if !row.found {
		// The session row no longer exists: it was closed on another replica (logout, password change, MFA reset, account disabled). The in-memory copy dies too; otherwise
		// the revocation would be effective only on the replica that performed it.
		s.mu.Lock()
		delete(s.sessions, token)
		s.mu.Unlock()
		return nil, false
	}
	if row.known {
		if row.disabled { // the account was disabled (on another replica)
			_ = s.RevokeToken(token)
			return nil, false
		}
		// The role and scope are pulled to the account's current record (SEC-02 #0): a role downgrade/privilege change made on another replica is also reflected in the open session on this replica.
		s.mu.Lock()
		if sess.Role != row.role || !slices.Equal(sess.Permissions, row.permissions) {
			sess.Role, sess.Permissions = row.role, row.permissions
		}
		s.mu.Unlock()
	}
	return sess, true
}

// TouchActiveSession counts "a live stream of this signed-in user is still running" as session activity: it does exactly what an arriving request does (idle and
// maximum-age check, last activity, shared record), so a long-running stream such as a slow local-model answer is not swept as idle while its browser is still
// connected. It never revives anything: a session already past the idle limit, past the absolute lifetime (session_max_hours), revoked or swept returns false and is
// closed like any request would close it. API-key sessions have no idle timeout and are not in the store (false, nothing to do). The caller invokes it only while
// the stream's client is connected (a successful keep-alive write).
func (s *SessionStore) TouchActiveSession(sess *Session) bool {
	if s == nil || sess == nil || sess.Token == "" || sess.AuthMethod == "api_key" {
		return false
	}
	s.mu.RLock()
	cur, ok := s.sessions[sess.Token]
	s.mu.RUnlock()
	if !ok || cur == nil {
		return false
	}
	_, alive := s.touchSession(cur)
	return alive
}

// sessionPersistInterval is the interval at which a session's last activity (and the fact that it still exists) is refreshed in the database; a session closed on another replica dies at the
// first request after this time at the latest.
var sessionPersistInterval = time.Minute

// sessionRow is the session row read in the periodic refresh and the account's current role/scope/status.
type sessionRow struct {
	found       bool // false: no row (the session was closed on another replica)
	known       bool // false: no database or it could not be read (the session is not dropped, the previous values continue)
	role        Role
	disabled    bool
	permissions []string
}

// persistSessionSeen writes the session's last activity and, in the same query, returns the account's current role, scope and status (the session row's role is also pulled
// to the account's). If the row no longer exists found=false; if there is no database or the write fails found=true, known=false (the session is not dropped, it is looked at again on the next attempt).
func (s *SessionStore) persistSessionSeen(hash string, at time.Time) sessionRow {
	db := s.getDB()
	if db == nil {
		return sessionRow{found: true}
	}
	var roleStr, permsRaw string
	var disabled bool
	err := db.QueryRow(`UPDATE auth_sessions s SET last_seen = $2, role = u.role FROM auth_users u
		WHERE s.token_hash = $1 AND u.id = s.user_id
		RETURNING u.role, u.disabled, u.permissions`, hash, at).Scan(&roleStr, &disabled, &permsRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionRow{}
	}
	if err != nil {
		return sessionRow{found: true}
	}
	return sessionRow{found: true, known: true, role: NormalizeRole(Role(roleStr)), disabled: disabled,
		permissions: jsonStringList(permsRaw)}
}

// sharedLastSeen reads the session's shared last activity (auth_sessions.last_seen) written by all replicas. ok=false: no database,
// no row (the session was closed elsewhere) or it could not be read; then only the value known to this replica applies.
func (s *SessionStore) sharedLastSeen(hash string) (time.Time, bool) {
	db := s.getDB()
	if db == nil {
		return time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), revokeTimeout)
	defer cancel()
	var last time.Time
	if err := db.QueryRowContext(ctx, `SELECT last_seen FROM auth_sessions WHERE token_hash = $1`, hash).Scan(&last); err != nil {
		return time.Time{}, false
	}
	return last, true
}

// jsonStringList decodes the JSON array column in auth_users (an empty array becomes nil; same as scanUser).
func jsonStringList(raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var out []string
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

// sessionPolicyExpired says that the session exceeded the idle or maximum duration (tooOld) limit. slack is how old the known value of the last activity
// may be: last_seen in the database lags by at most sessionPersistInterval; thanks to this margin a session still active on another replica
// is not closed early.
func sessionPolicyExpired(pol PasswordPolicy, now, created, last time.Time, slack time.Duration) (idle, tooOld bool) {
	if last.IsZero() {
		last = created
	}
	idle = pol.IdleTimeoutMinutes > 0 && now.Sub(last) > time.Duration(pol.IdleTimeoutMinutes)*time.Minute+slack
	tooOld = pol.SessionMaxHours > 0 && now.Sub(created) > time.Duration(pol.SessionMaxHours)*time.Hour
	return idle, tooOld
}

// PruneExpiredSessions closes the sessions that exceeded the idle or maximum duration limit and returns the number of sessions closed. The limit is also checked at every
// request (touchSession); but a session whose browser has been closed sends no further request and without this sweep would stay "active" until its absolute
// expiry time (expires_at). Every closure is written to the audit as session_idle_timeout / session_max_age, as in the request.
func (s *SessionStore) PruneExpiredSessions() int {
	pol := s.Policy()
	if pol.IdleTimeoutMinutes <= 0 && pol.SessionMaxHours <= 0 {
		return 0
	}
	type ended struct {
		user string
		idle bool
	}
	var out []ended
	db := s.getDB()
	if db != nil {
		// The database is the single source of truth: with DELETE ... RETURNING only one replica closes each session (the event is written once).
		idleMin, maxHours := pol.IdleTimeoutMinutes, pol.SessionMaxHours
		slackSec := int(sessionPersistInterval / time.Second)
		rows, err := db.Query(`
			DELETE FROM auth_sessions
			WHERE ($1 > 0 AND last_seen < NOW() - make_interval(mins => $1) - make_interval(secs => $3))
			   OR ($2 > 0 AND created_at < NOW() - make_interval(hours => $2))
			RETURNING token_hash, username, ($1 > 0 AND last_seen < NOW() - make_interval(mins => $1) - make_interval(secs => $3))`,
			idleMin, maxHours, slackSec)
		if err != nil {
			return 0
		}
		var hashes []string
		for rows.Next() {
			var h, user string
			var idle bool
			if rows.Scan(&h, &user, &idle) == nil {
				hashes = append(hashes, h)
				out = append(out, ended{user: user, idle: idle})
			}
		}
		rows.Close()
		for _, h := range hashes {
			_, _ = db.Exec(`INSERT INTO auth_revoked_tokens (token_hash, revoked_at, expires_at) VALUES ($1, NOW(), NOW() + INTERVAL '24 hours') ON CONFLICT DO NOTHING`, h)
		}
		if len(hashes) > 0 {
			gone := make(map[string]bool, len(hashes))
			for _, h := range hashes {
				gone[h] = true
			}
			s.mu.Lock()
			for t, sess := range s.sessions {
				id := sess.ID
				if id == "" {
					id = hashToken(t)
				}
				if gone[id] {
					delete(s.sessions, t)
				}
			}
			s.mu.Unlock()
		}
	} else {
		now := time.Now()
		var tokens []string
		s.mu.RLock()
		for t, sess := range s.sessions {
			if idle, tooOld := sessionPolicyExpired(pol, now, sess.CreatedAt, sess.LastSeen, 0); idle || tooOld {
				tokens = append(tokens, t)
				out = append(out, ended{user: sess.Username, idle: idle})
			}
		}
		s.mu.RUnlock()
		for _, t := range tokens {
			_ = s.RevokeToken(t)
		}
	}
	for _, e := range out {
		action := "session_idle_timeout"
		if !e.idle {
			action = "session_max_age"
		}
		emit(context.Background(), Event{Category: "auth", Action: action, Outcome: "success", Severity: "info", Actor: e.user, AuthMethod: "session",
			Details: map[string]any{"idle_minutes": pol.IdleTimeoutMinutes, "max_hours": pol.SessionMaxHours, "swept": true}})
	}
	return len(out)
}

// RunSessionSweeper runs PruneExpiredSessions at every interval until ctx ends.
func (s *SessionStore) RunSessionSweeper(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.PruneExpiredSessions()
		}
	}
}

// MustChangePassword says that the session is waiting for a password change.
func (s *SessionStore) MustChangePassword(sess *Session) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return sess.MustChangePassword
}

// CountActive is the number of active (not disabled) accounts in a given role.
func (s *SessionStore) CountActive(role Role) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, u := range s.users {
		if !u.Disabled && NormalizeRole(u.Role) == NormalizeRole(role) {
			n++
		}
	}
	return n
}
