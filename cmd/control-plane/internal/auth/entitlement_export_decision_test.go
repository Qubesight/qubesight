// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"testing"
)

// Permission inventory (2.0.139): the CSV export requires the administrator or reports:export; the read endpoints are open to the four reader roles.
func TestEntitlementExportNeedsExportPermission(t *testing.T) {
	const exp = "/api/v1/assurance/entitlements/export"
	if d := Decide(RoleAdmin, nil, http.MethodGet, exp, SoDPolicy{}); !d.Allowed {
		t.Fatalf("yönetici: %+v", d)
	}
	for _, role := range []Role{RoleAnalyst, RoleDBA, RoleAuditor} {
		if d := Decide(role, nil, http.MethodGet, exp, SoDPolicy{}); d.Allowed {
			t.Errorf("%s izinsiz dışa aktarmamalı", role)
		}
		if d := Decide(role, []string{string(ActionExportReports)}, http.MethodGet, exp, SoDPolicy{}); !d.Allowed {
			t.Errorf("%s reports:export ile dışa aktarabilmeli: %+v", role, d)
		}
		for _, p := range []string{"/api/v1/assurance/entitlements/targets", "/api/v1/assurance/entitlements/changes", "/api/v1/assurance/entitlements/targets/t1/who-can"} {
			if d := Decide(role, nil, http.MethodGet, p, SoDPolicy{}); !d.Allowed {
				t.Errorf("%s %s okuyabilmeli: %+v", role, p, d)
			}
		}
	}
}
