// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

// The Directory and SSO tab also opens with the shell like every page. Of the shell's background reads these three are closed to access_manager and stay closed
// (separation of duties: licence, disaster recovery and Guardium archive environments are not account management). In 2.0.107 the 403 of the archive verification
// dropped the module information and closed the page with "Module information could not be retrieved"; the UI no longer calls these endpoints in that role at all
// (ui/src/lib/roleReads.ts). This test verifies that the server rule and the list in the UI are the same.
func TestAccessManagerShellReadsStayForbidden(t *testing.T) {
	forbidden := []string{"/api/v1/assurance/restore/status", "/api/v1/guardium/restore/envs", "/api/v1/license"}
	allowed := []string{"/api/v1/auth/me", "/api/v1/system/capabilities", "/api/v1/system/time-zone", "/api/v1/auth/password-policy",
		"/api/v1/assurance/identity/overview", "/api/v1/assurance/identity/ldap", "/api/v1/assurance/identity/sso", "/api/v1/assurance/users", "/api/v1/assurance/sessions"}
	for _, enforce := range []bool{false, true} {
		sod := auth.SoDPolicy{Enforce: enforce}
		for _, p := range forbidden {
			if d := auth.Decide(auth.RoleAccessManager, nil, http.MethodGet, p, sod); d.Allowed {
				t.Errorf("access_manager GET %s açık olmamalı (SoD=%v)", p, enforce)
			}
			if d := auth.Decide(auth.RoleAdmin, nil, http.MethodGet, p, sod); !d.Allowed {
				t.Errorf("admin GET %s açık olmalı (SoD=%v): %s", p, enforce, d.Message)
			}
		}
		for _, p := range allowed {
			if d := auth.Decide(auth.RoleAccessManager, nil, http.MethodGet, p, sod); !d.Allowed {
				t.Errorf("access_manager GET %s açık olmalı (SoD=%v): %s", p, enforce, d.Message)
			}
		}
	}

	src, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ui", "src", "lib", "roleReads.ts"))
	if err != nil {
		t.Skipf("arayüz kaynağı yok (yalnız Go modülü): %v", err)
	}
	m := regexp.MustCompile(`ACCESS_MANAGER_FORBIDDEN_SHELL_READS = \[([^\]]*)\]`).FindSubmatch(src)
	if m == nil {
		t.Fatal("ui/src/lib/roleReads.ts: ACCESS_MANAGER_FORBIDDEN_SHELL_READS bulunamadı")
	}
	var ui []string
	for _, q := range regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(m[1], -1) {
		ui = append(ui, string(q[1]))
	}
	sort.Strings(ui)
	sort.Strings(forbidden)
	if strings.Join(ui, ",") != strings.Join(forbidden, ",") {
		t.Fatalf("arayüzün access_manager'da atladığı okumalar sunucunun kapalı listesiyle aynı olmalı: ui=%v go=%v", ui, forbidden)
	}
}

// 2.0.139 full test int5 (P1/P2): the UI requests the notification channels list and the password policy only for the roles the server allows to read
// (ui/src/lib/roleReads.ts). The lists must stay the same as notifyReaderRoles and identityReaderRoles on the server; if they diverge either a role
// gets an unnecessary 403 or an authorised role sees an empty screen.
func TestRoleReadListsMatchServer(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ui", "src", "lib", "roleReads.ts"))
	if err != nil {
		t.Skipf("arayüz kaynağı yok (yalnız Go modülü): %v", err)
	}
	for name, roles := range map[string][]auth.Role{"NOTIFY_CHANNELS_READ_ROLES": notifyReaderRoles, "PASSWORD_POLICY_READ_ROLES": identityReaderRoles} {
		m := regexp.MustCompile(name + ` = \[([^\]]*)\]`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("ui/src/lib/roleReads.ts: %s bulunamadı", name)
		}
		var ui, goRoles []string
		for _, q := range regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(m[1], -1) {
			ui = append(ui, string(q[1]))
		}
		for _, r := range roles {
			goRoles = append(goRoles, string(auth.NormalizeRole(r)))
		}
		sort.Strings(ui)
		sort.Strings(goRoles)
		if strings.Join(ui, ",") != strings.Join(goRoles, ",") {
			t.Errorf("%s: ui=%v go=%v", name, ui, goRoles)
		}
	}
}
