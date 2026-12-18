// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"testing"
)

// 2.0.119: the alarm explanation and the masked sample of sensitive data are POST but only read: the middleware also allows the auditor that the handlers allow;
// no other alarm / sensitive data change is opened to the auditor.
func TestAuditorMayCallReadOnlyAIPaths(t *testing.T) {
	for _, p := range []string{"/api/v1/assurance/alerts/12/explain", "/api/v1/assurance/sensitive/ai-review/samples"} {
		if d := Decide(RoleAuditor, nil, http.MethodPost, p, SoDPolicy{}); !d.Allowed {
			t.Errorf("auditor POST %s denied: %s", p, d.Message)
		}
	}
	for _, p := range []string{"/api/v1/assurance/alerts/12/ack", "/api/v1/assurance/alerts//explain", "/api/v1/assurance/alerts/12/explain/x", "/api/v1/assurance/sensitive/ai-review/apply", "/api/v1/assurance/sensitive/ai-review/undo", "/api/v1/person-tickets/plan", "/api/v1/person-tickets/create",
		// Marking sensitive-group members reviewed stores state: the auditor stays read-only.
		"/api/v1/assurance/groups/7/review"} {
		if d := Decide(RoleAuditor, nil, http.MethodPost, p, SoDPolicy{}); d.Allowed {
			t.Errorf("auditor POST %s must stay denied", p)
		}
	}
	if d := Decide(RoleAccessManager, nil, http.MethodPost, "/api/v1/assurance/alerts/12/explain", SoDPolicy{}); d.Allowed {
		t.Error("access_manager must not reach alert explain")
	}
}
