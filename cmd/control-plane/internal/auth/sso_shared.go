// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

// Types and helpers that the Community sign-in code (LDAP, local accounts, MFA, the login handler) shares with the Enterprise single sign-on and
// separation-of-duties files (docs/oss/PHASE_B_NOTES.md, round 3). Moved verbatim from the files that are now tagged `ee`.

// GroupMapping maps an enterprise directory group (AD/LDAP/OIDC provider) to a Qubesight role and scopes.
type GroupMapping struct {
	DirectoryGroup string   `json:"directory_group"`
	Role           Role     `json:"role"`
	Permissions    []string `json:"permissions,omitempty"`
}

// Paths that the Community middleware must recognise as public sign-in endpoints (the handlers are Enterprise, sso_*_ee.go).
const (
	// SSOCallbackPath is the path of the redirect address that must be registered with the identity provider.
	SSOCallbackPath = "/api/v1/auth/oidc/callback"
	// SSOAuthorizePath is the path the button on the login page goes to.
	SSOAuthorizePath = "/api/v1/auth/oidc/authorize"
)

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// SoDPolicy is the separation-of-duties policy value. Its conflict rules (sod.go) are Community: LDAP role mapping picks the least privileged role
// of a conflicting pair. Enforcing the policy, storing it and the evidence report are Enterprise (store_sod_ee.go, internal/api *_ee.go).
type SoDPolicy struct {
	Enforce   bool        `json:"enforce"`
	Conflicts [][2]string `json:"conflicts"`
	UpdatedBy string      `json:"updated_by"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// IAMPath: account and session management endpoints (write operations within the scope of separation of duties).
func IAMPath(path string) bool {
	return path == "/api/v1/assurance/users" || strings.HasPrefix(path, "/api/v1/assurance/users/") ||
		path == "/api/v1/assurance/sessions" || strings.HasPrefix(path, "/api/v1/assurance/sessions/")
}
