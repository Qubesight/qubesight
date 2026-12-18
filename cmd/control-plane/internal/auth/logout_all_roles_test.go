// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"testing"
)

// Every role (the read-only auditor included) can end its own session; logout does not open any other modifying endpoint.
func TestEveryRoleMayLogOut(t *testing.T) {
	for _, r := range []Role{RoleAdmin, RoleAnalyst, RoleDBA, RoleAuditor, RoleAccessManager} {
		if d := Decide(r, nil, http.MethodPost, "/api/v1/auth/logout", SoDPolicy{}); !d.Allowed {
			t.Errorf("%s POST /auth/logout denied: %s", r, d.Message)
		}
	}
	if d := Decide(RoleAuditor, nil, http.MethodPost, "/api/v1/auth/logout/x", SoDPolicy{}); d.Allowed {
		t.Error("auditor POST /auth/logout/x must stay denied")
	}
}
