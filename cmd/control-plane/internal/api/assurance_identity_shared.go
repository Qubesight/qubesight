// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"github.com/qubesight/control-plane/internal/auth"
	"net/http"
	"strings"
)

// identitySourceWriterRoles: the roles that can write the LDAP/SSO setting and run the connection test. Since access_manager can already assign every
// role in account management, writing the identity source gives it no new permission; when separation of duties is mandatory only it makes the privileged changes.
var identitySourceWriterRoles = []auth.Role{auth.RoleAdmin, auth.RoleAccessManager}

// privilegedDirectoryRole: the roles whose being granted through an identity source mapping is within the scope of separation of duties.
func privilegedDirectoryRole(r auth.Role) bool {
	n := auth.NormalizeRole(r)
	return n == auth.RoleAdmin || n == auth.RoleAccessManager
}

// ldapDirectoryIdentity is the "which directory and who is who in the directory" identity of the LDAP setting: the server endpoint identity (scheme://server:port, bind DN, TLS
// trust; see ldapSecretBinding) with the user and group resolution fields. If one of these changes the same privileged mapping goes to other people.
func ldapDirectoryIdentity(c auth.LDAPConfig) string {
	low := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	return strings.Join([]string{ldapSecretBinding(c), low(c.BaseDN), strings.TrimSpace(c.UserFilter), low(c.UsernameAttr), low(c.PersonRefAttr),
		low(c.GroupBaseDN), strings.TrimSpace(c.GroupFilter), low(c.MemberOfAttr)}, "\x00")
}

// identitySourceLock returns the identity source changes the admin cannot make when separation of duties is mandatory (empty: free).
type identitySourceLock struct {
	ProviderChanged    bool
	PrivilegedGains    []string // group combinations that escalate to the admin/access_manager role
	MappingsUnprovable bool     // mappings changed but there are too many groups for an exact comparison
}

// writeSSOError is a bilingual error response: "error" Turkish, "error_en" English (the UI chooses by the user's language).
func writeSSOError(w http.ResponseWriter, status int, err error) {
	t := auth.AsLocText(err)
	writeJSON(w, status, map[string]any{"status": "failed", "error": t.TR, "error_en": t.EN})
}
