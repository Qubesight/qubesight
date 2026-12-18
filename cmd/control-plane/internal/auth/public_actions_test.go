// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import "testing"

// Only the preview of the mail action link answers without a session (and it only says "sign in" / invalid); the approval and proposal endpoints
// require a session (no action without authentication).
func TestActionLinkEndpointsArePublicAndEverythingNearThemIsNot(t *testing.T) {
	for _, p := range []string{"/api/v1/actions/preview"} {
		if !IsPublicEndpoint(p) {
			t.Errorf("%s herkese açık olmalı", p)
		}
	}
	for _, p := range []string{
		"/api/v1/actions", "/api/v1/actions/", "/api/v1/actions/preview/", "/api/v1/actions/other", "/api/v1/actions/confirm", "/api/v1/actions/confirm/x",
		"/api/v1/system/capabilities",
		"/api/v1/guardium/ignore/token/preview", "/api/v1/guardium/ignore/token/confirm", "/api/v1/guardium/ignore/overview",
		"/api/v1/guardium/ignore/proposals", "/api/v1/guardium/ignore/proposals/ign_1/apply", "/api/v1/guardium/ignore/settings", "/api/v1/guardium/ignore/preflight",
	} {
		if IsPublicEndpoint(p) {
			t.Errorf("%s korumalı olmalı", p)
		}
	}
}

// The auditor and the access manager are not authorized for the write ignore endpoints (middleware decision); only the access manager cannot enter the read endpoints.
func TestIgnoreEndpointsFollowTheRoleModel(t *testing.T) {
	sod := DefaultSoDPolicy()
	if d := Decide(RoleAuditor, nil, "POST", "/api/v1/guardium/ignore/proposals/ign_1/apply", sod); d.Allowed {
		t.Error("denetçi uygulayamamalı")
	}
	if d := Decide(RoleAuditor, nil, "GET", "/api/v1/guardium/ignore/overview", sod); !d.Allowed {
		t.Error("denetçi okuyabilmeli")
	}
	if d := Decide(RoleAccessManager, nil, "GET", "/api/v1/guardium/ignore/overview", sod); d.Allowed {
		t.Error("hesap yöneticisi (görev ayrılığı) Guardium ignore uçlarına giremez")
	}
	if d := Decide(RoleAdmin, nil, "POST", "/api/v1/guardium/ignore/proposals/ign_1/apply", sod); !d.Allowed {
		t.Error("yönetici uygulayabilmeli")
	}
}
