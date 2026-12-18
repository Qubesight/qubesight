// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"net/http"
	"testing"
)

type methodPath struct{ method, path string }

// Requests that change the product/integration configuration are open only to the administrator: the analyst and DBA (even with privilege permissions)
// get 403, the auditor is read-only anyway.
var configAdminMutations = []methodPath{
	{http.MethodPost, "/api/v1/system/time-zone"},
	{http.MethodPut, "/api/v1/system/time-zone"},
	{http.MethodPost, "/api/v1/assets"},
	{http.MethodDelete, "/api/v1/assets"},
	{http.MethodPost, "/api/v1/system/reports"},
	{http.MethodDelete, "/api/v1/system/reports"},
	{http.MethodPost, "/api/v1/guardium/reports/params"},
	{http.MethodPost, "/api/v1/system/policies"},
	{http.MethodPut, "/api/v1/system/policies"},
	{http.MethodDelete, "/api/v1/system/policies"},
	{http.MethodPost, "/api/v1/system/policies/reprocess"},
	{http.MethodPost, "/api/v1/ingest/policies"},
	{http.MethodDelete, "/api/v1/ingest/policies"},
	{http.MethodPost, "/api/v1/ingest/policies/activate"},
	{http.MethodPost, "/api/v1/ingest/policies/guardium/import"},
	{http.MethodPost, "/api/v1/filebeat/settings"},
	{http.MethodPost, "/api/v1/eventhub/integrations"},
	{http.MethodDelete, "/api/v1/eventhub/integrations"},
	{http.MethodPost, "/api/v1/eventhub/test"},
	{http.MethodPost, "/api/v1/kinesis/integrations"},
	{http.MethodDelete, "/api/v1/kinesis/integrations"},
	{http.MethodPost, "/api/v1/kinesis/test"},
	{http.MethodPost, "/api/v1/cloudwatch-logs/integrations"},
	{http.MethodDelete, "/api/v1/cloudwatch-logs/integrations"},
	{http.MethodPost, "/api/v1/cloudwatch-logs/test"},
	{http.MethodPost, "/api/v1/cloudwatch-logs/log-groups"},
	{http.MethodPost, "/api/v1/guardium/settings"},
	{http.MethodDelete, "/api/v1/guardium/settings"},
	{http.MethodPost, "/api/v1/guardium/bootstrap"},
	{http.MethodPost, "/api/v1/guardium/ingest/mode"},
	{http.MethodPost, "/api/v1/guardium/smtp"},
	{http.MethodPost, "/api/v1/guardium/snmp/apply"},
	{http.MethodPost, "/api/v1/guardium/snmp/test"},
	{http.MethodPost, "/api/v1/guardium/health/engine-config"},
	{http.MethodPost, "/api/v1/guardium/health/snmp/community"},
	{http.MethodPost, "/api/v1/guardium/health/buffer-usage"},
	{http.MethodPost, "/api/v1/guardium/health/buffer-usage/import-status"},
	{http.MethodPost, "/api/v1/guardium/groups"},
	{http.MethodPut, "/api/v1/guardium/groups"},
	{http.MethodDelete, "/api/v1/guardium/groups"},
	{http.MethodPost, "/api/v1/guardium/groups/sync"},
	{http.MethodPost, "/api/v1/guardium/groups/members"},
	{http.MethodDelete, "/api/v1/guardium/groups/members"},
	{http.MethodPost, "/api/v1/guardium/groups/members/import"},
	{http.MethodPost, "/api/v1/guardium/policies"},
	{http.MethodPost, "/api/v1/guardium/policies/sync"},
	{http.MethodPost, "/api/v1/guardium/policies/resolve"},
	{http.MethodPost, "/api/v1/guardium/policies/rules/reorder"},
	{http.MethodPut, "/api/v1/guardium/policies/rules/update"},
	{http.MethodPost, "/api/v1/guardium/policies/rules/update"},
	{http.MethodPost, "/api/v1/guardium/policies/rules/create"},
	{http.MethodPost, "/api/v1/guardium/policies/rules/delete"},
	{http.MethodDelete, "/api/v1/guardium/policies/rules/delete"},
	{http.MethodPost, "/api/v1/guardium/policies/rules/actions/add"},
	{http.MethodPost, "/api/v1/guardium/policies/rules/actions/update"},
	{http.MethodPost, "/api/v1/guardium/policies/rules/actions/delete"},
	{http.MethodPost, "/api/v1/guardium/rollback"},
	{http.MethodPost, "/api/v1/guardium/restore/envs"},
	{http.MethodDelete, "/api/v1/guardium/restore/envs"},
	{http.MethodPost, "/api/v1/guardium/restore/envs/test"},
	{http.MethodPost, "/api/v1/guardium/restore/paths/discover"},
}

// The everyday work of the analyst/DBA: requests that modify but work with data (running a report, acknowledging an alarm, refreshing the health check...).
var dataWorkMutations = []methodPath{
	{http.MethodPost, "/api/v1/system/reports/execute"},
	{http.MethodPost, "/api/v1/guardium/reports/execute"},
	{http.MethodPost, "/api/v1/system/policies/simulate"},
	{http.MethodPost, "/api/v1/guardium/recheck"},
	{http.MethodPost, "/api/v1/guardium/health/refresh"},
	{http.MethodPost, "/api/v1/assurance/alerts/7/ack"},
	{http.MethodPost, "/api/v1/assurance/alerts/7/resolve"},
}

func TestProductConfigMutationsAreAdminOnly(t *testing.T) {
	privileged := []string{string(ActionTriggerRestore), string(ActionExportReports), string(ActionReinstallPolicy), string(ActionManageConfig), string(ActionPublishRules)}
	for _, c := range configAdminMutations {
		if d := Decide(RoleAdmin, nil, c.method, c.path, SoDPolicy{}); !d.Allowed {
			t.Errorf("yönetici %s %s izinli olmalı: %+v", c.method, c.path, d)
		}
		// Even when separation of duties is mandatory the administrator manages the product configuration (only account management is separated to access_manager).
		if d := Decide(RoleAdmin, nil, c.method, c.path, SoDPolicy{Enforce: true}); !d.Allowed {
			t.Errorf("yönetici (SoD açık) %s %s izinli olmalı: %+v", c.method, c.path, d)
		}
		for _, role := range []Role{RoleAnalyst, RoleDBA} {
			for _, perms := range [][]string{nil, privileged} {
				if d := Decide(role, perms, c.method, c.path, SoDPolicy{}); d.Allowed {
					t.Errorf("%s (izinler %v) %s %s yapamamalı", role, perms, c.method, c.path)
				}
			}
		}
		for _, role := range []Role{RoleAuditor, RoleAccessManager, RoleOperator} {
			if d := Decide(role, privileged, c.method, c.path, SoDPolicy{}); d.Allowed {
				t.Errorf("%s %s %s yapamamalı", role, c.method, c.path)
			}
		}
	}
}

// Only modifying requests are affected: reads of the same paths remain open to the analyst/DBA.
func TestProductConfigReadsStayOpen(t *testing.T) {
	reads := []string{
		"/api/v1/system/time-zone", "/api/v1/assets", "/api/v1/system/reports", "/api/v1/guardium/reports/params",
		"/api/v1/system/policies", "/api/v1/ingest/policies", "/api/v1/filebeat/integrations", "/api/v1/eventhub/integrations",
		"/api/v1/kinesis/integrations", "/api/v1/cloudwatch-logs/integrations", "/api/v1/guardium/settings", "/api/v1/guardium/smtp", "/api/v1/guardium/groups",
		"/api/v1/guardium/policies", "/api/v1/guardium/policies/rules", "/api/v1/guardium/health/snmp/community",
	}
	for _, p := range reads {
		for _, role := range []Role{RoleAdmin, RoleAnalyst, RoleDBA, RoleAuditor} {
			if d := Decide(role, nil, http.MethodGet, p, SoDPolicy{}); !d.Allowed {
				t.Errorf("%s GET %s okuyabilmeli: %+v", role, p, d)
			}
		}
	}
}

func TestDailyDataWorkStaysWithAnalystAndDBA(t *testing.T) {
	for _, c := range dataWorkMutations {
		for _, role := range []Role{RoleAdmin, RoleAnalyst, RoleDBA, RoleOperator} {
			if d := Decide(role, nil, c.method, c.path, SoDPolicy{}); !d.Allowed {
				t.Errorf("%s %s %s yapabilmeli: %+v", role, c.method, c.path, d)
			}
		}
		// Running a report is POST but read-only: the auditor runs it too. Other data jobs (alarm acknowledgement etc.) are closed to the auditor.
		want := c.method == http.MethodPost && (c.path == "/api/v1/system/reports/execute" || c.path == "/api/v1/guardium/reports/execute")
		if d := Decide(RoleAuditor, nil, c.method, c.path, SoDPolicy{}); d.Allowed != want {
			t.Errorf("denetçi %s %s: izin=%v, beklenen %v", c.method, c.path, d.Allowed, want)
		}
	}
}

// Operations opened by a permission: the holder of the permission or the administrator.
func TestPermissionGatedMutations(t *testing.T) {
	cases := []struct {
		method, path, perm string
	}{
		{http.MethodPost, "/api/v1/guardium/policies/reinstall", string(ActionReinstallPolicy)},
		{http.MethodPost, "/api/v1/guardium/reports/export/prepare", string(ActionExportReports)},
		{http.MethodPost, "/api/v1/guardium/restore/start", string(ActionTriggerRestore)},
		{http.MethodPost, "/api/v1/guardium/restore/scan", string(ActionTriggerRestore)},
		{http.MethodPost, "/api/v1/guardium/restore/auto/trigger", string(ActionTriggerRestore)},
		{http.MethodPost, "/api/v1/guardium/restore/files/delete-secret-errors", string(ActionTriggerRestore)},
	}
	for _, c := range cases {
		if d := Decide(RoleAdmin, nil, c.method, c.path, SoDPolicy{}); !d.Allowed {
			t.Errorf("yönetici %s %s izinli olmalı: %+v", c.method, c.path, d)
		}
		for _, role := range []Role{RoleAnalyst, RoleDBA} {
			if d := Decide(role, nil, c.method, c.path, SoDPolicy{}); d.Allowed {
				t.Errorf("%s izinsiz %s %s yapamamalı", role, c.method, c.path)
			}
			if d := Decide(role, []string{c.perm}, c.method, c.path, SoDPolicy{}); !d.Allowed {
				t.Errorf("%s '%s' izniyle %s %s yapabilmeli: %+v", role, c.perm, c.method, c.path, d)
			}
			if d := Decide(role, []string{"all"}, c.method, c.path, SoDPolicy{}); !d.Allowed {
				t.Errorf("%s 'all' izniyle %s %s yapabilmeli: %+v", role, c.method, c.path, d)
			}
		}
		if d := Decide(RoleAuditor, []string{c.perm}, c.method, c.path, SoDPolicy{}); d.Allowed {
			t.Errorf("denetçi %s %s yapamamalı", c.method, c.path)
		}
	}
	// Verify that one permission does not open another configuration operation.
	if d := Decide(RoleAnalyst, []string{string(ActionReinstallPolicy)}, http.MethodPost, "/api/v1/guardium/policies/rules/create", SoDPolicy{}); d.Allowed {
		t.Error("policies:reinstall kural düzenlemeyi açmamalı")
	}
	if d := Decide(RoleAnalyst, []string{string(ActionTriggerRestore)}, http.MethodPost, "/api/v1/guardium/restore/envs", SoDPolicy{}); d.Allowed {
		t.Error("restore:trigger arşiv ortamı yapılandırmayı açmamalı")
	}
}

// The Ignore flow applies its own role/permission rules in the handler: Decide must not block it with the configuration rule.
func TestIgnoreFlowIsNotCaughtByConfigRule(t *testing.T) {
	for _, p := range []string{
		"/api/v1/guardium/ignore/proposals", "/api/v1/guardium/ignore/proposals/ign_1/apply", "/api/v1/guardium/ignore/proposals/ign_1/decline",
		"/api/v1/guardium/ignore/rules/r1/revert", "/api/v1/guardium/ignore/preflight", "/api/v1/guardium/ignore/dry-run",
	} {
		if ConfigMutationPath(p) {
			t.Errorf("%s yapılandırma yolu sayılmamalı", p)
		}
		if d := Decide(RoleAnalyst, nil, http.MethodPost, p, SoDPolicy{}); !d.Allowed {
			t.Errorf("analist %s ara katmanda engellenmemeli (işleyici karar verir): %+v", p, d)
		}
	}
}
