// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"testing"
)

// The source IP allow list of the log ingest endpoints (read included) is open only to the administrator in the middleware too: the list determines who cannot write forged events,
// the suggestions give a map of the log senders on the network.
func TestIngestAllowlistIsAdminOnlyInTheMiddleware(t *testing.T) {
	paths := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/system/ingest-allowlist"},
		{http.MethodPut, "/api/v1/system/ingest-allowlist"},
		{http.MethodGet, "/api/v1/system/ingest-allowlist/suggest"},
		{http.MethodGet, "/api/v1/system/ingest-allowlist/rejected"},
	}
	for _, p := range paths {
		if d := Decide(RoleAdmin, nil, p.method, p.path, SoDPolicy{}); !d.Allowed {
			t.Errorf("yönetici %s %s: %+v", p.method, p.path, d)
		}
		for _, role := range []Role{RoleAnalyst, RoleDBA, RoleAuditor, RoleAccessManager} {
			if d := Decide(role, []string{"restore:trigger", "reports:export"}, p.method, p.path, SoDPolicy{}); d.Allowed {
				t.Errorf("%s %s %s izinli olmamalı", role, p.method, p.path)
			}
		}
	}
}
