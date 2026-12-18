// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"errors"
	"testing"
)

// 1. Positive OIDC login (PKCE + group mapping) and 6. removal of the group permission: they are in sso_flow_test.go as a real flow with a browser redirect
// (TestSSOHappyPathCreatesAnAccountAndASession, TestSSOMapsRolesGivenAsAnObject, TestSSORemovingTheLastMappedGroupRevokesOpenSessions).

// 3. RBAC Matrix: Analyst cannot perform Admin actions
func TestEE02_RBAC_AnalystAdminRestriction(t *testing.T) {
	authorizer := NewAuthorizer()

	analyst := &User{
		ID:       "user-analyst-1",
		Username: "analyst1",
		Role:     RoleAnalyst,
	}

	// Analyst CANNOT manage users, licenses, or system config
	forbiddenActions := []Action{
		ActionManageUsers,
		ActionManageLicense,
		ActionManageConfig,
	}

	for _, act := range forbiddenActions {
		err := authorizer.CanAccess(analyst, act)
		if !errors.Is(err, ErrForbiddenAdminOnly) {
			t.Fatalf("expected ErrForbiddenAdminOnly for action %s on Analyst, got: %v", act, err)
		}
	}

	// Analyst CAN query activity, draft rules, review alerts
	allowedActions := []Action{
		ActionQueryActivity,
		ActionDraftRules,
		ActionReviewAlerts,
	}

	for _, act := range allowedActions {
		if err := authorizer.CanAccess(analyst, act); err != nil {
			t.Fatalf("analyst should be allowed to perform %s, got: %v", act, err)
		}
	}

	// Analyst CANNOT publish rules without special permission
	if err := authorizer.CanAccess(analyst, ActionPublishRules); !errors.Is(err, ErrForbiddenSpecialPermission) {
		t.Fatalf("expected ErrForbiddenSpecialPermission for publishing rules without grant, got: %v", err)
	}

	// Analyst with explicit permission CAN publish rules
	analystWithPerm := &User{
		ID:          "user-analyst-2",
		Username:    "senior_analyst",
		Role:        RoleAnalyst,
		Permissions: []string{string(ActionPublishRules)},
	}
	if err := authorizer.CanAccess(analystWithPerm, ActionPublishRules); err != nil {
		t.Fatalf("analyst with explicit grant should be permitted to publish rules: %v", err)
	}
}

// 4. RBAC Matrix: DBA. The per-database scope (assigned_dbs) was removed (SEC-02 #3); the DBA's limits come from the role and permissions.
func TestEE02_RBAC_DBA(t *testing.T) {
	authorizer := NewAuthorizer()

	dba := &User{
		ID:          "user-dba-1",
		Username:    "finance_dba",
		Role:        RoleDBA,
		Permissions: []string{string(ActionManageConfig), string(ActionTriggerRestore)},
	}

	// 4.1 DBA CAN query activity and, with explicit grants, manage config / trigger restore
	if err := authorizer.CanAccess(dba, ActionQueryActivity); err != nil {
		t.Fatalf("DBA should be allowed to query activity: %v", err)
	}
	if err := authorizer.CanAccess(dba, ActionManageConfig); err != nil {
		t.Fatalf("DBA with grant should be allowed to manage config: %v", err)
	}
	if err := authorizer.CanAccess(dba, ActionTriggerRestore); err != nil {
		t.Fatalf("DBA with grant should be allowed to trigger restore: %v", err)
	}

	// 4.2 DBA without grant CANNOT manage config
	if err := authorizer.CanAccess(&User{ID: "user-dba-2", Role: RoleDBA}, ActionManageConfig); !errors.Is(err, ErrForbiddenSpecialPermission) {
		t.Fatalf("expected ErrForbiddenSpecialPermission for DBA config without grant, got: %v", err)
	}

	// 4.3 DBA CANNOT manage users or licenses
	if err := authorizer.CanAccess(dba, ActionManageUsers); !errors.Is(err, ErrForbiddenAdminOnly) {
		t.Fatalf("expected ErrForbiddenAdminOnly on DBA manage users, got: %v", err)
	}
}

// 5. RBAC Matrix: Export Permission Enforcement & Auditor Read-Only
func TestEE02_RBAC_ExportAndAuditorEnforcement(t *testing.T) {
	authorizer := NewAuthorizer()

	// 5.1 Exporting reports requires explicit permission
	analystNoExport := &User{ID: "u1", Role: RoleAnalyst}
	if err := authorizer.CanAccess(analystNoExport, ActionExportReports); !errors.Is(err, ErrForbiddenSpecialPermission) {
		t.Fatalf("expected ErrForbiddenSpecialPermission for export without grant, got: %v", err)
	}

	analystWithExport := &User{ID: "u2", Role: RoleAnalyst, Permissions: []string{string(ActionExportReports)}}
	if err := authorizer.CanAccess(analystWithExport, ActionExportReports); err != nil {
		t.Fatalf("expected export to be allowed with explicit permission, got: %v", err)
	}

	// 5.2 Auditor is strictly read-only
	auditor := &User{ID: "u3", Role: RoleAuditor}

	// Auditor CAN query activity and review alerts
	if err := authorizer.CanAccess(auditor, ActionQueryActivity); err != nil {
		t.Fatalf("auditor should be permitted to query activity: %v", err)
	}
	if err := authorizer.CanAccess(auditor, ActionReviewAlerts); err != nil {
		t.Fatalf("auditor should be permitted to review alerts: %v", err)
	}

	// Auditor CANNOT mutate configuration, draft rules, trigger restore or reinstall policies
	mutatingActions := []Action{
		ActionManageConfig,
		ActionDraftRules,
		ActionPublishRules,
		ActionTriggerRestore,
		ActionReinstallPolicy,
	}
	for _, act := range mutatingActions {
		err := authorizer.CanAccess(auditor, act)
		if !errors.Is(err, ErrForbiddenReadOnly) {
			t.Fatalf("expected ErrForbiddenReadOnly for auditor on action %s, got: %v", act, err)
		}
	}

	// 5.3 Policy Reinstall specific RBAC verification (EE-03)
	admin := &User{ID: "adm", Role: RoleAdmin}
	if err := authorizer.CanAccess(admin, ActionReinstallPolicy); err != nil {
		t.Fatalf("admin should have policy reinstall permission by default: %v", err)
	}

	analystNoReinstall := &User{ID: "ana1", Role: RoleAnalyst}
	if err := authorizer.CanAccess(analystNoReinstall, ActionReinstallPolicy); !errors.Is(err, ErrForbiddenSpecialPermission) {
		t.Fatalf("analyst without policies:reinstall should be forbidden with ErrForbiddenSpecialPermission, got %v", err)
	}

	analystWithReinstall := &User{ID: "ana2", Role: RoleAnalyst, Permissions: []string{"policies:reinstall"}}
	if err := authorizer.CanAccess(analystWithReinstall, ActionReinstallPolicy); err != nil {
		t.Fatalf("analyst with policies:reinstall permission should be allowed: %v", err)
	}
}
