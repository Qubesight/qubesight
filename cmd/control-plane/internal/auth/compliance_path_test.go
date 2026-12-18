// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"testing"
)

func TestComplianceRunPath(t *testing.T) {
	yes := [][2]string{
		{http.MethodPost, "/api/v1/assurance/compliance/runs"},
		{http.MethodPost, "/api/v1/assurance/compliance/runs/12/cancel"},
	}
	no := [][2]string{
		{http.MethodGet, "/api/v1/assurance/compliance/runs"},
		{http.MethodDelete, "/api/v1/assurance/compliance/runs/12"},
		{http.MethodPut, "/api/v1/assurance/compliance/settings"},
		{http.MethodPost, "/api/v1/assurance/compliance/runs/12"},
		{http.MethodPost, "/api/v1/assurance/compliance/runs/12/cancel/x"},
		{http.MethodPost, "/api/v1/assurance/compliance/runs//cancel"},
		{http.MethodPost, "/api/v1/assurance/compliance/runsX"},
	}
	for _, c := range yes {
		if !complianceRunPath(c[0], c[1]) {
			t.Errorf("%v must be allowed", c)
		}
	}
	for _, c := range no {
		if complianceRunPath(c[0], c[1]) {
			t.Errorf("%v must stay denied", c)
		}
	}
	// the auditor starts/cancels; cannot delete, cannot change the setting; the analyst and DBA cannot do administrator operations either (the handler requires it)
	if d := Decide(RoleAuditor, nil, http.MethodPost, "/api/v1/assurance/compliance/runs", SoDPolicy{}); !d.Allowed {
		t.Error("auditor must be able to start a compliance run")
	}
	if d := Decide(RoleAuditor, nil, http.MethodDelete, "/api/v1/assurance/compliance/runs/3", SoDPolicy{}); d.Allowed {
		t.Error("auditor must not delete runs")
	}
	if d := Decide(RoleAuditor, nil, http.MethodPut, "/api/v1/assurance/compliance/settings", SoDPolicy{}); d.Allowed {
		t.Error("auditor must not change the retention setting")
	}
}
