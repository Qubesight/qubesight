// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

const (
	DefaultSessionTTL = 24 * time.Hour
	DefaultAdminUser  = "admin"
)

// DBProvider provides a database connection pool that dynamically updates on credential reload.
type DBProvider interface {
	DB() *sql.DB
}

type staticDBProvider struct {
	db *sql.DB
}

func (s staticDBProvider) DB() *sql.DB {
	return s.db
}

type SessionStore struct {
	mu         sync.RWMutex
	dbMu       sync.RWMutex
	db         *sql.DB
	dbProvider DBProvider
	users      map[string]*User    // username -> User
	sessions   map[string]*Session // token -> Session
	ttl        time.Duration
	settings   settingsCache
	memHistory map[string][]string // password history when there is no database (user ID -> hashes, newest to oldest)
	flows      memSSOFlows         // SSO flow state when there is no database
	mfa        memMFA              // MFA state when there is no database (secret, recovery codes, pending second steps)
	accounts   accountLocks        // serializes password verification per account (mfa_attempts.go)
	firstLogin firstLoginCache     // the first login hint of the login page (first_login.go)

	bootstrapAdminKey string // the key of initBootstrapAdmin's in-memory installation administrator (written only to an empty user table)
}

func NewSessionStore() (*SessionStore, error) {
	store := &SessionStore{
		users:    make(map[string]*User),
		sessions: make(map[string]*Session),
		ttl:      DefaultSessionTTL,
	}

	if err := store.initBootstrapAdmin(); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *SessionStore) getDB() *sql.DB {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	if s.dbProvider != nil {
		return s.dbProvider.DB()
	}
	return s.db
}

func (s *SessionStore) SetDB(db *sql.DB) error {
	if db == nil {
		return errors.New("nil db")
	}
	s.dbMu.Lock()
	s.db = db
	s.dbProvider = staticDBProvider{db: db}
	s.dbMu.Unlock()
	return s.initSchemaAndSync(db)
}

func (s *SessionStore) SetDBProvider(provider DBProvider) error {
	if provider == nil {
		return errors.New("nil db provider")
	}
	db := provider.DB()
	if db == nil {
		return errors.New("nil db from provider")
	}
	s.dbMu.Lock()
	s.dbProvider = provider
	s.db = db
	s.dbMu.Unlock()
	return s.initSchemaAndSync(db)
}

func (s *SessionStore) UpdateDB(newDB *sql.DB) error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	s.db = newDB
	if s.dbProvider == nil {
		s.dbProvider = staticDBProvider{db: newDB}
	}
	return nil
}

// authDDLAllowed: whether the bound role can create tables in the session schema and whether auth_users (if present) belongs to it. If unknown (e.g. empty search path)
// true: the old behavior (DDL is attempted, the error is swallowed).
func authDDLAllowed(db *sql.DB) bool {
	var ok sql.NullBool
	err := db.QueryRow(`SELECT has_schema_privilege(current_schema(), 'CREATE')
		AND COALESCE((SELECT pg_has_role(current_user, c.relowner, 'USAGE') FROM pg_class c WHERE c.oid = to_regclass('auth_users')), true)`).Scan(&ok)
	if err != nil || !ok.Valid {
		return true
	}
	return ok.Bool
}

func (s *SessionStore) initSchemaAndSync(db *sql.DB) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Ensure auth tables exist
	ddl := `
	CREATE TABLE IF NOT EXISTS auth_users (
		id VARCHAR(64) PRIMARY KEY,
		username VARCHAR(128) UNIQUE NOT NULL,
		role VARCHAR(64) NOT NULL,
		password_hash VARCHAR(255) NOT NULL,
		assigned_dbs JSONB NOT NULL DEFAULT '[]'::jsonb,
		permissions JSONB NOT NULL DEFAULT '[]'::jsonb,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);

	CREATE TABLE IF NOT EXISTS auth_sessions (
		token_hash VARCHAR(64) PRIMARY KEY,
		token VARCHAR(128) NOT NULL,
		user_id VARCHAR(64) NOT NULL REFERENCES auth_users(id) ON DELETE CASCADE,
		username VARCHAR(128) NOT NULL,
		role VARCHAR(64) NOT NULL,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		expires_at TIMESTAMPTZ NOT NULL,
		last_seen TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE INDEX IF NOT EXISTS idx_auth_sessions_expires ON auth_sessions(expires_at);

	CREATE TABLE IF NOT EXISTS auth_revoked_tokens (
		token_hash VARCHAR(64) PRIMARY KEY,
		revoked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		expires_at TIMESTAMPTZ NOT NULL
	);
	`
	// At installation the control-plane connects with the least privileged runtime role: the tables come with migrations, the role has no CREATE privilege on the schema.
	// PostgreSQL checks the schema privilege first even for "CREATE TABLE IF NOT EXISTS"; when DDL was attempted at every startup the server log got
	// "permission denied for schema public" (2.0.138 EC2 P10, harmless but misleading). If the role cannot do DDL it is not attempted at all.
	if authDDLAllowed(db) {
		if _, err := db.Exec(ddl); err != nil {
			// If DDL execution fails, check if the required auth_users table is already accessible (e.g. from migrations).
			if _, probeErr := db.Exec("SELECT 1 FROM auth_users LIMIT 1;"); probeErr != nil {
				return fmt.Errorf("failed to init auth tables: %w", err)
			}
		}
		// Identity governance columns (same as migration 014), the SSO flow state table (023) and the MFA columns/tables (024).
		_, _ = db.Exec(identityDDL)
		_, _ = db.Exec(ssoFlowDDL)
		_, _ = db.Exec(mfaDDL)
	} else if _, probeErr := db.Exec("SELECT 1 FROM auth_users LIMIT 1;"); probeErr != nil {
		return fmt.Errorf("auth tables are missing and the database role may not create them (run the migrations): %w", probeErr)
	}

	// A session credential must never be recoverable from a metadata backup or
	// a read-only database compromise. Older releases wrote the bearer token to
	// auth_sessions.token; authentication already keys solely on token_hash, so
	// blank legacy values as part of the forward-only cleanup.
	if _, err := db.Exec("UPDATE auth_sessions SET token = '' WHERE token <> ''"); err != nil {
		return fmt.Errorf("failed to clear legacy plaintext session tokens: %w", err)
	}

	// The installation administrator (initBootstrapAdmin) sits in memory ahead of the database; if the table is not empty it is dropped below.
	bootstrapKey := s.bootstrapAdminKey
	bootstrapAdmin := s.users[bootstrapKey]

	// Load existing users from database into memory
	rows, err := db.Query("SELECT " + userColumns + " FROM auth_users")
	if err != nil {
		return fmt.Errorf("failed to query auth_users: %w", err)
	}
	defer rows.Close()
	dbUsers := 0
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return fmt.Errorf("failed to scan auth_users row: %w", err)
		}
		s.users[strings.ToLower(u.Username)] = u
		dbUsers++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("auth_users cursor iteration error: %w", err)
	}
	// First installation (user table empty): the access manager account is created along with the administrator.
	bootstrapped := ""
	if dbUsers == 0 {
		bootstrapped = s.bootstrapAccessManagerLocked()
	} else if bootstrapKey != "" && bootstrapAdmin != nil && s.users[bootstrapKey] == bootstrapAdmin {
		// SEC-02 R2: the installation administrator is written only to an EMPTY user table (same rule as the access manager). If the table is full and this name is
		// not in the database, the account has been deleted: it must not come back with the installation password at every start (patch twin, restart, cluster node);
		// the in-memory copy is dropped so that it cannot be used.
		delete(s.users, bootstrapKey)
		log.Printf("[auth] the bootstrap admin %q does not exist in the database (deleted); not re-created", bootstrapAdmin.Username)
	}

	// Accounts that are in memory but not in the database are written (on first installation the installation administrator and the access manager).
	for _, u := range s.users {
		permsJSON, _ := json.Marshal(u.Permissions)
		if _, err := db.Exec(`
			INSERT INTO auth_users (id, username, role, password_hash, permissions, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (username) DO NOTHING
		`, u.ID, u.Username, string(u.Role), u.PasswordHash, string(permsJSON), u.CreatedAt); err != nil {
			return fmt.Errorf("failed to persist initial user %s to postgres: %w", u.Username, err)
		}
	}
	if bootstrapped != "" {
		// Password change is mandatory at first login; if the column does not exist for the unprivileged runtime user the error is ignored.
		_, _ = db.Exec(`UPDATE auth_users SET must_change_password = TRUE, created_by = 'bootstrap', display_name = 'Access Manager' WHERE LOWER(username) = LOWER($1)`, bootstrapped)
	}
	if dbUsers == 0 && bootstrapKey != "" && bootstrapAdmin != nil && s.users[bootstrapKey] == bootstrapAdmin {
		if err := s.markBootstrapAdminMustChangeLocked(db, bootstrapAdmin); err != nil {
			return err
		}
	}

	return nil
}

// BootstrapAdminMustChange: the installation administrator is created at first installation (EMPTY user table) as "password must be changed at first login"
// (BOOTSTRAP_ADMIN_MUST_CHANGE=true). Because the marketplace first boot (Azure Key Vault / AWS Secrets Manager) writes the password outside the server, the
// flag is set together with the account, before the control-plane accepts requests: previously the flag was set by a separate command at the end of the installation
// and in the ~1 minute after the UI opened the first password could be used without a change prompt (Azure 2.0.96 E2E finding). For the login page hint
// BOOTSTRAP_ADMIN_CREDENTIALS_IN (aws-secrets-manager | azure-key-vault) is written at the same time. If the flag cannot be set, startup stops (an account
// without the flag is not silently created).
const (
	envBootstrapAdminMustChange    = "BOOTSTRAP_ADMIN_MUST_CHANGE"
	envBootstrapAdminCredentialsIn = "BOOTSTRAP_ADMIN_CREDENTIALS_IN"
)

func bootstrapAdminMustChangeRequested() (bool, string) {
	on := false
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envBootstrapAdminMustChange))) {
	case "1", "true", "yes", "on":
		on = true
	}
	return on, strings.TrimSpace(os.Getenv(envBootstrapAdminCredentialsIn))
}

// markBootstrapAdminMustChangeLocked: called only at first installation, at the moment the account has just been written (its password never changed); s.mu is held.
func (s *SessionStore) markBootstrapAdminMustChangeLocked(db *sql.DB, admin *User) error {
	on, where := bootstrapAdminMustChangeRequested()
	if !on {
		return nil
	}
	if where != "" && !InitialCredentialsLocations[where] {
		return lerrf("%s geçersiz (%q): aws-secrets-manager ya da azure-key-vault olmalı", "%s is invalid (%q): it must be aws-secrets-manager or azure-key-vault", envBootstrapAdminCredentialsIn, where)
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("kurulum yöneticisi işaretlenemedi: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE auth_users SET must_change_password = TRUE, created_by = 'bootstrap', updated_at = NOW()
		WHERE LOWER(username) = LOWER($1) AND password_changed_at IS NULL`, admin.Username); err != nil {
		return fmt.Errorf("kurulum yöneticisine ilk girişte parola değişikliği zorunluluğu konamadı: %w", err)
	}
	if where != "" {
		v, _ := json.Marshal(map[string]string{"where": where, "user": admin.Username})
		if _, err := tx.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingInitialCredentials, string(v)); err != nil {
			return fmt.Errorf("giriş sayfası ipucu yazılamadı: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("kurulum yöneticisi işaretlenemedi: %w", err)
	}
	admin.MustChangePassword = true
	log.Printf("[auth] the bootstrap admin %q must change the password at the first login (BOOTSTRAP_ADMIN_MUST_CHANGE)", admin.Username)
	return nil
}

// bootstrapAccessManagerLocked creates the access manager account at first installation and returns the user name
// ("" if none was created). It runs only if BOOTSTRAP_ACCESS_MANAGER_USER is defined (the docker-compose default is "accessmgr";
// "none" turns it off). The password is generated randomly and written to the file SECRETS_DIR/accessmgr_password (0600); it must be changed
// at first login. It runs only on an EMPTY user table: if the administrator deleted this account, a restart does not bring it back.
// Called with s.mu held.
func (s *SessionStore) bootstrapAccessManagerLocked() string {
	name := strings.TrimSpace(os.Getenv("BOOTSTRAP_ACCESS_MANAGER_USER"))
	if name == "" || strings.EqualFold(name, "none") || strings.EqualFold(name, "off") {
		return ""
	}
	if !usernameRE.MatchString(name) {
		log.Printf("[auth] BOOTSTRAP_ACCESS_MANAGER_USER is invalid (%q); the access manager account was not created", name)
		return ""
	}
	if _, exists := s.users[strings.ToLower(name)]; exists {
		return ""
	}
	secretDir := os.Getenv("SECRETS_DIR")
	if secretDir == "" {
		secretDir = "./secrets"
	}
	path := filepath.Join(secretDir, "accessmgr_password")
	pw, err := ensureSecretFile(path)
	if err != nil || pw == "" {
		log.Printf("[auth] could not read/generate the access manager password file (%s): %v; the account was not created", path, err)
		return ""
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		log.Printf("[auth] could not hash the access manager password: %v", err)
		return ""
	}
	s.users[strings.ToLower(name)] = &User{ID: uuid.NewString(), Username: name, Role: RoleAccessManager, PasswordHash: string(hash), CreatedAt: time.Now(),
		AuthSource: "local", CreatedBy: "bootstrap", DisplayName: "Access Manager", MustChangePassword: true}
	return name
}

func (s *SessionStore) initBootstrapAdmin() error {
	adminUser := os.Getenv("BOOTSTRAP_ADMIN_USER")
	if adminUser == "" {
		adminUser = DefaultAdminUser
	}

	configuredHash := strings.TrimSpace(os.Getenv("BOOTSTRAP_ADMIN_PASSWORD_HASH"))
	if encodedHash := strings.TrimSpace(os.Getenv("BOOTSTRAP_ADMIN_PASSWORD_HASH_B64")); encodedHash != "" {
		decoded, err := base64.StdEncoding.DecodeString(encodedHash)
		if err != nil {
			return fmt.Errorf("bootstrap admin password hash encoding is invalid: %w", err)
		}
		configuredHash = string(decoded)
	}

	var hash []byte
	if configuredHash != "" {
		if _, err := bcrypt.Cost([]byte(configuredHash)); err != nil {
			return fmt.Errorf("bootstrap admin password hash is invalid: %w", err)
		}
		hash = []byte(configuredHash)
	} else {
		adminPass := ""
		if passFile := os.Getenv("BOOTSTRAP_ADMIN_PASSWORD_FILE"); passFile != "" {
			if data, err := os.ReadFile(passFile); err == nil {
				adminPass = strings.TrimSpace(string(data))
			}
		}
		if adminPass == "" {
			adminPass = os.Getenv("BOOTSTRAP_ADMIN_PASSWORD")
		}
		if adminPass == "" {
			secretDir := os.Getenv("SECRETS_DIR")
			if secretDir == "" {
				secretDir = "./secrets"
			}
			adminSecretPath := filepath.Join(secretDir, "admin_password")
			sec, err := ensureSecretFile(adminSecretPath)
			if err != nil || sec == "" {
				return fmt.Errorf("bootstrap admin secret dosyası okunamadı veya üretilemedi (%s): %w (güvenli startup engellendi)", adminSecretPath, err)
			}
			adminPass = sec
		}

		isProd := strings.EqualFold(os.Getenv("ENVIRONMENT"), "production") ||
			strings.EqualFold(os.Getenv("NODE_ENV"), "production") ||
			os.Getenv("REQUIRE_POSTGRES") == "true"
		if isProd {
			if strings.EqualFold(adminPass, "admin") || strings.EqualFold(adminPass, "password") || strings.EqualFold(adminPass, "123456") || len(adminPass) < 8 {
				return errors.New("production mode prohibits default, weak, or insecure admin passwords (minimum 8 chars required, default 'admin' rejected)")
			}
		}

		var err error
		hash, err = bcrypt.GenerateFromPassword([]byte(adminPass), bcrypt.DefaultCost)
		if err != nil {
			return fmt.Errorf("bootstrap admin şifre hashleme başarısız: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	admin := &User{
		ID:           uuid.NewString(),
		Username:     adminUser,
		Role:         RoleAdmin,
		PasswordHash: string(hash),
		CreatedAt:    time.Now(),
		AuthSource:   "local",
		CreatedBy:    "bootstrap",
	}
	s.users[strings.ToLower(adminUser)] = admin
	s.bootstrapAdminKey = strings.ToLower(adminUser)
	return nil
}

func ensureSecretFile(secretPath string) (string, error) {
	cleanPath := filepath.Clean(secretPath)
	if info, err := os.Stat(cleanPath); err == nil && !info.IsDir() {
		data, readErr := os.ReadFile(cleanPath)
		if readErr == nil && len(strings.TrimSpace(string(data))) > 0 {
			return strings.TrimSpace(string(data)), nil
		}
	}
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	buf := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, buf); err != nil {
		return "", err
	}
	sec := hex.EncodeToString(buf)
	if err := os.WriteFile(cleanPath, []byte(sec+"\n"), 0600); err != nil {
		return "", err
	}
	return sec, nil
}

func (s *SessionStore) CreateUser(username, password string, role Role) (*User, error) {
	return s.CreateUserWithScopes(username, password, role, nil)
}

func (s *SessionStore) CreateUserWithScopes(username, password string, role Role, permissions []string) (*User, error) {
	if strings.TrimSpace(username) == "" || len(password) < 4 {
		return nil, errors.New("invalid username or password too short")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	norm := strings.ToLower(username)
	if _, exists := s.users[norm]; exists {
		return nil, fmt.Errorf("user %s already exists", username)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("failed to hash password: %w", err)
	}

	user := &User{
		ID:           uuid.NewString(),
		Username:     username,
		Role:         NormalizeRole(role),
		PasswordHash: string(hash),
		Permissions:  permissions,
		CreatedAt:    time.Now(),
		AuthSource:   "local",
	}
	if db := s.getDB(); db != nil {
		permsJSON, _ := json.Marshal(permissions)
		if _, err := db.Exec(`
			INSERT INTO auth_users (id, username, role, password_hash, permissions, created_at)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (username) DO UPDATE SET
				role = EXCLUDED.role,
				password_hash = EXCLUDED.password_hash,
				permissions = EXCLUDED.permissions
		`, user.ID, user.Username, string(user.Role), user.PasswordHash, string(permsJSON), user.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to persist user %s to postgres: %w", user.Username, err)
		}
	}

	s.users[norm] = user
	return user, nil
}

// CreateSessionForUser opens a session for the given account without verifying credentials: NOT CALLED IN PRODUCTION CODE (for tests and tools). The session's method comes from the account's
// source; a non-SSO account does not get an "oidc" session and is not treated as exempt from the two-step verification gate.
func (s *SessionStore) CreateSessionForUser(user *User, ttl time.Duration, idToken string) (*Session, error) {
	method := "oidc"
	if user.AuthSource != "" && user.AuthSource != "oidc" {
		method = user.AuthSource
	}
	if ttl == 0 {
		ttl = s.sessionTTL(s.Policy())
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	session := &Session{
		Token:       token,
		ID:          hashToken(token),
		UserID:      user.ID,
		Username:    user.Username,
		Role:        NormalizeRole(user.Role),
		Permissions: user.Permissions,
		Groups:      user.Groups,
		IDToken:     idToken,
		ExpiresAt:   now.Add(ttl),
		CreatedAt:   now,
		LastSeen:    now,
		AuthMethod:  method,
	}
	session.persistedSeen = now

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.persistSession(session); err != nil {
		return nil, err
	}
	s.sessions[token] = session
	return session, nil
}

func (s *SessionStore) ValidateToken(token string) (*Session, bool) {
	sess, err := s.ValidateTokenErr(token)
	return sess, err == nil && sess != nil
}

// ErrSessionStoreUnavailable: the session record could not be read from the database (the primary is changing, the connection dropped). The session is NOT invalid; the caller
// gives 503 "try again" instead of 401, the client does not drop its session (2.0.115 N1: while the primary changed, valid sessions got 401 for ~24 s).
var ErrSessionStoreUnavailable = errors.New("session store temporarily unavailable")

// ValidateTokenErr is the error-returning form of ValidateToken: (nil, nil) session invalid/absent, (nil, ErrSessionStoreUnavailable) could not be verified.
func (s *SessionStore) ValidateTokenErr(token string) (*Session, error) {
	if token == "" {
		return nil, nil
	}

	s.mu.RLock()
	session, exists := s.sessions[token]
	s.mu.RUnlock()
	db := s.getDB()

	if !exists && db != nil {
		tokenHash := hashToken(token)

		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM auth_revoked_tokens WHERE token_hash = $1", tokenHash).Scan(&count); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSessionStoreUnavailable, err)
		}
		if count > 0 {
			return nil, nil
		}

		var sess Session
		var roleStr, permsRaw string
		var disabled bool
		// Role, scope and status are read from the ACCOUNT's record in the database (SEC-02 #0): this replica's in-memory cache does not see a role downgrade,
		// privilege change or deactivation made on another replica.
		err := db.QueryRow(`
			SELECT s.user_id, s.username, u.role, s.created_at, s.expires_at, s.last_seen, s.ip, s.user_agent, s.auth_method,
			       u.disabled, u.permissions, u.must_change_password
			FROM auth_sessions s JOIN auth_users u ON u.id = s.user_id
			WHERE s.token_hash = $1 AND s.expires_at > NOW()
		`, tokenHash).Scan(&sess.UserID, &sess.Username, &roleStr, &sess.CreatedAt, &sess.ExpiresAt, &sess.LastSeen, &sess.IP, &sess.UserAgent, &sess.AuthMethod,
			&disabled, &permsRaw, &sess.MustChangePassword)
		if err == nil {
			if disabled {
				return nil, nil
			}
			sess.Token = token
			sess.ID = tokenHash
			sess.Role = NormalizeRole(Role(roleStr))
			sess.persistedSeen = sess.LastSeen
			sess.Permissions = jsonStringList(permsRaw)
			if u, ok := s.GetUser(sess.Username); ok {
				sess.Groups = u.Groups // directory groups are kept in memory only
			}
			s.mu.Lock()
			s.sessions[token] = &sess
			s.mu.Unlock()
			if out, ok := s.touchSession(&sess); ok {
				return out, nil
			}
			return nil, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			// No row = invalid session; any other error (connection, read-only, timeout) means could not be verified.
			return nil, fmt.Errorf("%w: %v", ErrSessionStoreUnavailable, err)
		}
	}

	if !exists {
		return nil, nil
	}

	if session.IsExpired() {
		s.RevokeToken(token)
		return nil, nil
	}

	if out, ok := s.touchSession(session); ok {
		return out, nil
	}
	return nil, nil
}

// revokeTimeout is the time given to the PostgreSQL operation of a session revocation.
const revokeTimeout = 5 * time.Second

// RevokeToken deletes the session from PostgreSQL, writes it to the revocation list and removes it from memory.
// The PostgreSQL operation is done OUTSIDE s.mu and with a time limit: a PG call that hangs while the lock is held (e.g. a primary switch) would make every request's
// RLock wait and freeze the whole UI/API. The in-memory session is deleted even if the PG step fails; the error is still returned.
func (s *SessionStore) RevokeToken(token string) error {
	if token == "" {
		return nil
	}
	var dbErr error
	if db := s.getDB(); db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), revokeTimeout)
		dbErr = revokeTokenInDB(ctx, db, hashToken(token))
		cancel()
	}

	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
	return dbErr
}

func revokeTokenInDB(ctx context.Context, db *sql.DB, tokenHash string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin revocation transaction: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "DELETE FROM auth_sessions WHERE token_hash = $1", tokenHash); err != nil {
		return fmt.Errorf("failed to delete session from postgres: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO auth_revoked_tokens (token_hash, revoked_at, expires_at) VALUES ($1, NOW(), NOW() + INTERVAL '24 hours') ON CONFLICT DO NOTHING", tokenHash); err != nil {
		return fmt.Errorf("failed to record revoked token in postgres: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit revocation transaction: %w", err)
	}
	return nil
}

func (s *SessionStore) GetUser(username string) (*User, bool) {
	u := s.lookupUser(username)
	return u, u != nil
}
