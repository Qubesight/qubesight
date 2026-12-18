// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"testing"
)

// The CSV export of sensitive data findings, like other exports, requires admin or reports:export; the paged list stays open to everyone.
func TestSensitiveFindingsExportNeedsExportPermission(t *testing.T) {
	const exp = "/api/v1/assurance/sensitive/findings/export"
	if d := Decide(RoleAdmin, nil, http.MethodGet, exp, SoDPolicy{}); !d.Allowed {
		t.Fatalf("yönetici: %+v", d)
	}
	for _, role := range []Role{RoleAnalyst, RoleDBA, RoleAuditor} {
		if d := Decide(role, nil, http.MethodGet, exp, SoDPolicy{}); d.Allowed {
			t.Errorf("%s izinsiz dışa aktarmamalı", role)
		}
		if d := Decide(role, nil, http.MethodGet, "/api/v1/assurance/sensitive/findings", SoDPolicy{}); !d.Allowed {
			t.Errorf("%s listeyi okuyabilmeli: %+v", role, d)
		}
	}
	if d := Decide(RoleAnalyst, []string{string(ActionExportReports)}, http.MethodGet, exp, SoDPolicy{}); !d.Allowed {
		t.Fatalf("reports:export sahibi analist: %+v", d)
	}
}
