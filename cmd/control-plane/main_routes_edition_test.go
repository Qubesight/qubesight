// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strings"
	"testing"
)

// main.go registers its routes either behind a capability gate (requireCapability / capabilities.RequireCapabilityFunc) or deliberately
// ungated (sign-in, health, documentation). Adding a route to the ungated list is an EDITION DECISION: an Enterprise feature registered
// without a gate fails this test. (Routes registered in internal/api are covered by TestEditionRouteManifest.)
var mainUngatedRoutes = map[string]string{
	`"/api/v1/auth/login"`:                       "sign-in",
	`"/api/v1/auth/logout"`:                      "sign-in",
	`"/api/v1/auth/me"`:                          "sign-in",
	`"/api/v1/auth/change-password"`:             "sign-in",
	`"/api/v1/auth/password-policy"`:             "sign-in",
	`"/api/v1/auth/mfa/verify"`:                  "MFA (Community)",
	`"/api/v1/auth/mfa/status"`:                  "MFA (Community)",
	`"/api/v1/auth/mfa/enroll/begin"`:            "MFA (Community)",
	`"/api/v1/auth/mfa/enroll/confirm"`:          "MFA (Community)",
	`"/api/v1/auth/mfa/disable"`:                 "MFA (Community)",
	`"/api/v1/auth/mfa/recovery-codes"`:          "MFA (Community)",
	`"/api/v1/auth/sso/status"`:                  "SSO status; the SSO flow itself answers 'not enabled' without a licence (auth.SSOEnabled)",
	`"/api/v1/auth/login-info"`:                  "sign-in page",
	`auth.SSOAuthorizePath`:                      "SSO flow, refuses when SSO is not configured",
	`auth.SSOCallbackPath`:                       "SSO flow, refuses when SSO is not configured",
	`"/healthz"`:                                 "health",
	`"/ready"`:                                   "health",
	`"/readyz"`:                                  "health",
	`"/api/v1/system/time-zone"`:                 "display time zone",
	`"/api/v1/system/capabilities"`:              "the capability contract itself",
	`apidocs.SpecPath`:                           "API documentation",
	`"GET /api/v1/audit-export"`:                 "DBA export job scripts (SQL Server/Oracle/ClickHouse/HANA) that the Filebeat source page downloads: Community onboarding. NOT the product audit export (assurance/audit/export) or the evidence pack, which are audit_export routes in the manifest. Owner asked on 2.0.140 to gate it as audit_export; kept open on purpose, see docs/testing/2.0.140/licence-2140.md item 2",
	`"GET /api/v1/audit-export/{engine}/{file}"`: "DBA export job scripts (SQL Server/Oracle/ClickHouse/HANA) that the Filebeat source page downloads: Community onboarding. NOT the product audit export (assurance/audit/export) or the evidence pack, which are audit_export routes in the manifest. Owner asked on 2.0.140 to gate it as audit_export; kept open on purpose, see docs/testing/2.0.140/licence-2140.md item 2",
	`"/api/v1/assets"`:                           "asset inventory (Community)",
	`"/api/v1/internal/checkpoints"`:             "internal, token authenticated",
	`"/api/v1/internal/quarantine"`:              "internal, token authenticated",
	`"/api/v1/admin/metadata/reload"`:            "admin",
}

func TestMainRoutesAreGatedOrKnownUngated(t *testing.T) {
	gated, ungated := 0, map[string]bool{}
	// main.go plus the Guardium management route file of the official build (round 6; absent in the Community export, whose
	// guardium_mgmt_routes_ce.go registers only 501 stubs).
	for _, name := range []string{"main.go", "guardium_mgmt_routes_ee.go"} {
		src, err := os.ReadFile(name)
		if err != nil {
			if name != "main.go" && os.IsNotExist(err) {
				continue
			}
			t.Fatal(err)
		}
		scanRouteRegistrations(t, name, src, &gated, ungated)
	}
	if gated < 60 {
		t.Fatalf("only %d capability-gated registrations found in main.go; the scanner is broken", gated)
	}
	var unknown []string
	for p := range ungated {
		if _, ok := mainUngatedRoutes[p]; !ok {
			unknown = append(unknown, p)
		}
	}
	sort.Strings(unknown)
	for _, p := range unknown {
		t.Errorf("main.go registers %s without a capability gate and it is not in mainUngatedRoutes: gate it (an Enterprise feature must be) or list it with the reason", p)
	}
	for p := range mainUngatedRoutes {
		if !ungated[p] {
			t.Errorf("mainUngatedRoutes lists %s but main.go no longer registers it ungated: remove it", p)
		}
	}
}

// scanRouteRegistrations counts the capability-gated http.HandleFunc/Handle registrations of one main-package file and records the ungated paths.
func scanRouteRegistrations(t *testing.T, name string, src []byte, gatedOut *int, ungated map[string]bool) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := func(n ast.Node) string {
		return string(src[fset.Position(n.Pos()).Offset:fset.Position(n.End()).Offset])
	}
	gated := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "http" || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
			return true
		}
		h := text(call.Args[1])
		if strings.HasPrefix(h, "requireCapability(") || strings.HasPrefix(h, "capabilities.RequireCapability") {
			gated++
			return true
		}
		ungated[text(call.Args[0])] = true
		return true
	})
	*gatedOut += gated
}
