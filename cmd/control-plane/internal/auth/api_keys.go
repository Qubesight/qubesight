// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"time"
)

// Personal API keys (migration 068). A key works with its owner's account but is not a session: it is accepted only on the endpoints in APIKeyPaths
// (today MCP), it carries no cookie so it is not subject to CSRF, and on every request the account's current state (role, disabled, lock, password
// change requirement) is read. The key itself is not stored: it is found by prefix, its SHA-256 digest is compared in constant time.

const (
	// APIKeyPrefix is the beginning of personal API keys (so they are not confused with session tokens).
	APIKeyPrefix = "qsk_"
	// MCPPath, MCP sunucusunun ucudur.
	MCPPath = "/api/v1/mcp"
)

// IsAPIKeyToken says whether the token has the form of a personal API key.
func IsAPIKeyToken(tok string) bool { return strings.HasPrefix(tok, APIKeyPrefix) }

// APIKeyPathAllowed are the endpoints on which an API key is accepted.
func APIKeyPathAllowed(path string) bool { return path == MCPPath }

// MCPKeysPath is the management endpoint of personal API keys (with a session; not with a key).
const MCPKeysPath = "/api/v1/mcp/keys"

// MCPKeySelfServicePath are the endpoints where the user manages their own keys.
func MCPKeySelfServicePath(path string) bool {
	return path == MCPKeysPath || strings.HasPrefix(path, MCPKeysPath+"/")
}

// HashAPIKey is the stored digest of the key.
func HashAPIKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewAPIKey generates a new key: qsk_<12 hex prefix>_<43 characters secret>. The prefix is a unique lookup key, it is not secret.
func NewAPIKey() (token, prefix, hash string, err error) {
	p := make([]byte, 6)
	sec := make([]byte, 32)
	if _, err = rand.Read(p); err != nil {
		return
	}
	if _, err = rand.Read(sec); err != nil {
		return
	}
	prefix = hex.EncodeToString(p)
	token = APIKeyPrefix + prefix + "_" + base64.RawURLEncoding.EncodeToString(sec)
	return token, prefix, HashAPIKey(token), nil
}

// apiKeyPrefixOf extracts the prefix from the token ("" if the form is broken).
func apiKeyPrefixOf(tok string) string {
	rest := strings.TrimPrefix(tok, APIKeyPrefix)
	i := strings.IndexByte(rest, '_')
	if i != 12 || len(rest) < 13+40 {
		return ""
	}
	if _, err := hex.DecodeString(rest[:12]); err != nil {
		return ""
	}
	return rest[:12]
}

// ErrAPIKeyInvalid means the key is invalid, expired or revoked (the reason is not told to the outside).
var ErrAPIKeyInvalid = errors.New("invalid API key")

// RevokeUserAPIKeys revokes all active API keys of a user; it returns the number of keys revoked. Sessions end on password
// change, reset, deletion or when access is closed; if keys were not closed on the same events, a key created with a stolen session
// would keep working even after the account was recovered (for at most 365 days) (SEC-05 #2). The error is written to the log, it does not stop the calling operation.
func (s *SessionStore) RevokeUserAPIKeys(userID, by string) int {
	db := s.getDB()
	if db == nil || userID == "" {
		return 0
	}
	res, err := db.Exec(`UPDATE api_keys SET revoked_at = NOW(), revoked_by = $2 WHERE user_id = $1 AND revoked_at IS NULL`, userID, by)
	if err != nil {
		log.Printf("[auth] could not revoke the API keys (%s): %v", userID, err)
		return 0
	}
	n, _ := res.RowsAffected()
	return int(n)
}

// ValidateAPIKey validates the key and builds a session view from its owner's current account. ip is for the last-use record.
func (s *SessionStore) ValidateAPIKey(tok, ip string) (*Session, error) {
	prefix := apiKeyPrefixOf(tok)
	if prefix == "" {
		return nil, ErrAPIKeyInvalid
	}
	db := s.getDB()
	if db == nil {
		return nil, ErrAPIKeyInvalid
	}
	var id int64
	var userID, hash string
	var expires time.Time
	var revoked, lastUsed sql.NullTime
	var scopes string
	err := db.QueryRow(`SELECT id, user_id, hash, expires_at, revoked_at, last_used_at, array_to_string(scopes, ',') FROM api_keys WHERE prefix = $1`, prefix).
		Scan(&id, &userID, &hash, &expires, &revoked, &lastUsed, &scopes)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("[auth] could not read the API key: %v", err)
		}
		return nil, ErrAPIKeyInvalid
	}
	now := time.Now()
	if subtle.ConstantTimeCompare([]byte(HashAPIKey(tok)), []byte(hash)) != 1 || revoked.Valid || !expires.After(now) {
		return nil, ErrAPIKeyInvalid
	}
	u, err := s.authoritativeUserByID(userID)
	if err != nil || u == nil || u.Disabled || u.IsLocked(now) {
		return nil, ErrAPIKeyInvalid
	}
	// Last use is written once a minute (so as not to write to the database on every tool call).
	if !lastUsed.Valid || now.Sub(lastUsed.Time) > time.Minute {
		go func() {
			if _, err := db.Exec(`UPDATE api_keys SET last_used_at = NOW(), last_used_ip = $2, use_count = use_count + 1 WHERE id = $1`, id, ip); err != nil {
				log.Printf("[auth] could not write the API key usage record: %v", err)
			}
		}()
	}
	return &Session{
		UserID:             u.ID,
		Username:           u.Username,
		Role:               NormalizeRole(u.Role),
		Permissions:        append([]string(nil), u.Permissions...),
		Groups:             append([]string(nil), u.Groups...),
		ExpiresAt:          expires,
		ID:                 "apikey-" + prefix,
		IP:                 ip,
		AuthMethod:         "api_key",
		LastSeen:           now,
		MustChangePassword: u.MustChangePassword,
		Scopes:             strings.Split(scopes, ","),
	}, nil
}

// ScopeMCPWrite: the key sees the create/update tools in MCP (with approval; no delete). It is chosen explicitly when the key is created.
const ScopeMCPWrite = "mcp_write"

// HasScope says whether the session's (API key's) scope includes it. Browser sessions have no scope.
func (s *Session) HasScope(scope string) bool {
	if s == nil {
		return false
	}
	for _, x := range s.Scopes {
		if x == scope {
			return true
		}
	}
	return false
}
