// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"sort"
)

// DefaultSoDPolicy contains the default conflict pairs (enforcement comes off; the evidence page shows this explicitly).
func DefaultSoDPolicy() SoDPolicy {
	return SoDPolicy{Enforce: false, Conflicts: [][2]string{
		{string(RoleAdmin), string(RoleAccessManager)}, // system management <-> account management
		{string(RoleAdmin), string(RoleAuditor)},       // an administrator cannot audit their own actions
		{string(RoleAccessManager), string(RoleAuditor)},
		{string(RoleDBA), string(RoleAuditor)}, // someone who accesses data cannot audit their own access
	}}
}

// Conflicting says whether two roles conflict.
func (p SoDPolicy) Conflicting(a, b Role) bool {
	a, b = NormalizeRole(a), NormalizeRole(b)
	if a == b {
		return false
	}
	for _, c := range p.Conflicts {
		x, y := NormalizeRole(Role(c[0])), NormalizeRole(Role(c[1]))
		if (a == x && b == y) || (a == y && b == x) {
			return true
		}
	}
	return false
}

// ConflictsIn returns the conflicting pairs in a set of roles.
func (p SoDPolicy) ConflictsIn(roles []Role) [][2]Role {
	seen := map[Role]bool{}
	var uniq []Role
	for _, r := range roles {
		r = NormalizeRole(r)
		if !seen[r] {
			seen[r] = true
			uniq = append(uniq, r)
		}
	}
	sort.Slice(uniq, func(i, j int) bool { return uniq[i] < uniq[j] })
	var out [][2]Role
	for i := 0; i < len(uniq); i++ {
		for j := i + 1; j < len(uniq); j++ {
			if p.Conflicting(uniq[i], uniq[j]) {
				out = append(out, [2]Role{uniq[i], uniq[j]})
			}
		}
	}
	return out
}

// leastPrivilegeOrder: if an LDAP group mapping yields conflicting roles, the least privileged role is chosen (no escalation).
var leastPrivilegeOrder = []Role{RoleAuditor, RoleAccessManager, RoleAnalyst, RoleDBA, RoleAdmin}

// ResolveRoleConflict returns the least privileged one if the candidate roles conflict.
func (p SoDPolicy) ResolveRoleConflict(roles []Role) (Role, bool) {
	if len(roles) == 0 {
		return "", false
	}
	conflict := len(p.ConflictsIn(roles)) > 0
	rank := func(r Role) int {
		for i, x := range leastPrivilegeOrder {
			if x == NormalizeRole(r) {
				return i
			}
		}
		return len(leastPrivilegeOrder)
	}
	best := NormalizeRole(roles[0])
	if conflict {
		for _, r := range roles[1:] {
			if rank(r) < rank(best) {
				best = NormalizeRole(r)
			}
		}
	}
	return best, conflict
}
