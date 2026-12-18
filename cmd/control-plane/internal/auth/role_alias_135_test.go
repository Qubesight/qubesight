// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import "testing"

// A user created with the legacy role "viewer" is an auditor everywhere (API answers, session, labels). The UI role
// picker offers only the five canonical roles; "viewer"/"operator" stay accepted by the API as aliases.
func TestLegacyViewerRoleIsTheAuditorAlias(t *testing.T) {
	for in, want := range map[Role]Role{"viewer": RoleAuditor, "readonly": RoleAuditor, "Viewer": RoleAuditor, "auditor": RoleAuditor, "operator": RoleAnalyst} {
		if got := NormalizeRole(in); got != want {
			t.Fatalf("NormalizeRole(%q) = %q, want %q", in, got, want)
		}
	}
	if !ValidRole(RoleViewer) {
		t.Fatal("the legacy alias viewer must stay a valid role for API callers")
	}
}
