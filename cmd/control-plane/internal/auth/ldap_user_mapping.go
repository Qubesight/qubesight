// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"strings"
	"unicode"
)

// Role per user (without a group): a directory user is given a role directly, without a group or independent of groups, in the directory.
// As in Guardium the role is assigned from the product, but the account is still verified with the directory at every login; there is no local password. The mapping is part of
// the LDAP setting: it can be defined before the user logs in for the first time, and at login and every re-login the role is resolved from here.

// UserMapping is the role of a directory user. Username is the value of the user name attribute in the LDAP setting (UsernameAttr, e.g. uid).
type UserMapping struct {
	Username string `json:"username"`
	Role     Role   `json:"role"`
}

// maxUserMappings is the maximum number of user mappings in the LDAP setting (groups are recommended for many users).
const maxUserMappings = 500

func normUser(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// validateUserMappings: a user name cannot be empty/contain spaces/contain control characters, the same user cannot be written twice, the role must be one of the five roles.
func validateUserMappings(ms []UserMapping) error {
	if len(ms) > maxUserMappings {
		return lerrf("en fazla %d kullanıcı eşlemesi yazılabilir; çok kullanıcı için dizin grubu kullanın", "at most %d user mappings can be written; use a directory group for many users", maxUserMappings)
	}
	seen := map[string]bool{}
	for _, m := range ms {
		u := strings.TrimSpace(m.Username)
		if u == "" {
			return lerr("kullanıcı eşlemesinde kullanıcı adı boş olamaz", "the user name of a user mapping cannot be empty")
		}
		if strings.IndexFunc(u, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 || len(u) > 256 {
			return lerrf("kullanıcı eşlemesinde geçersiz kullanıcı adı: %q", "invalid user name in a user mapping: %q", m.Username)
		}
		if seen[normUser(u)] {
			return lerrf("kullanıcı eşlemesinde %q iki kez yazılmış", "%q appears twice in the user mappings", u)
		}
		seen[normUser(u)] = true
		switch NormalizeRole(m.Role) {
		case RoleAdmin, RoleAnalyst, RoleDBA, RoleAuditor, RoleAccessManager:
		default:
			return lerrf("kullanıcı eşlemesinde geçersiz rol (%s): %q", "invalid role in a user mapping (%s): %q", u, m.Role)
		}
	}
	return nil
}

// UserMappingFor returns the user's own specific mapping (case-insensitive).
func (c LDAPConfig) UserMappingFor(username string) (UserMapping, bool) {
	return userMappingIn(c.UserMappings, username)
}

func userMappingIn(ms []UserMapping, username string) (UserMapping, bool) {
	key := normUser(username)
	if key == "" {
		return UserMapping{}, false
	}
	for _, m := range ms {
		if normUser(m.Username) == key {
			return m, true
		}
	}
	return UserMapping{}, false
}

// ResolveRoleFor resolves a directory user's role: first the user mapping, if none the group mappings and the default role (ResolveRole).
// A user mapping is an explicit assignment; the group conflict rule is not applied to it.
func (c LDAPConfig) ResolveRoleFor(username string, groups []string, sod SoDPolicy) (Role, bool) {
	if m, ok := c.UserMappingFor(username); ok {
		return NormalizeRole(m.Role), false
	}
	return c.ResolveRole(groups, sod)
}

// permissionsFor are the user's extra permissions: a user mapping gives only a role (no extra permissions); otherwise the permissions of the group mappings.
func (c LDAPConfig) permissionsFor(username string, groups []string, role Role) []string {
	if _, ok := c.UserMappingFor(username); ok {
		return nil
	}
	return permissionsForRole(c.GroupMappings, groups, role)
}

// UserMappingGains returns, in the form "user name: old -> new", the users that changing the user mappings from before to after could raise to a privileged role
// (for the separation of duties lock). The rules:
//   - a user who gets a privileged role in after and whose role in before is different;
//   - a user whose mapping is removed, if one of the group mappings in after is privileged: it will now be resolved from their groups and since their
//     groups in the directory are unknown they may rise to a privileged role.
func UserMappingGains(before, after []UserMapping, afterGroups []GroupMapping, privileged func(Role) bool) []string {
	groupPriv := false
	for _, g := range afterGroups {
		if privileged(NormalizeRole(g.Role)) {
			groupPriv = true
			break
		}
	}
	var out []string
	for _, m := range after {
		a := NormalizeRole(m.Role)
		if !privileged(a) {
			continue
		}
		b, had := userMappingIn(before, m.Username)
		if had && NormalizeRole(b.Role) == a {
			continue
		}
		from := "—"
		if had {
			from = string(NormalizeRole(b.Role))
		}
		out = append(out, "kullanıcı "+strings.TrimSpace(m.Username)+": "+from+" → "+string(a))
	}
	if groupPriv {
		for _, m := range before {
			if _, still := userMappingIn(after, m.Username); still {
				continue
			}
			out = append(out, "kullanıcı "+strings.TrimSpace(m.Username)+": "+string(NormalizeRole(m.Role))+" → grup eşlemesi (ayrıcalıklı olabilir)")
		}
	}
	return out
}
