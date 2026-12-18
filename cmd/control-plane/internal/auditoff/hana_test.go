// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auditoff

import "testing"

func TestHanaAuditOffRule(t *testing.T) {
	for _, sql := range []string{
		"ALTER AUDIT POLICY qs_data DISABLE",
		"ALTER SYSTEM ALTER CONFIGURATION ('global.ini', 'SYSTEM') SET ('auditing configuration', 'global_auditing_state') = 'false'",
		"ALTER SYSTEM CLEAR AUDIT LOG UNTIL '2026-01-01'",
	} {
		hit := false
		for _, h := range Detect(sql) {
			hit = hit || h.RuleID == "hana_audit_off"
		}
		if !hit {
			t.Errorf("not detected: %s", sql)
		}
	}
	for _, h := range Detect("ALTER AUDIT POLICY qs_data ENABLE") {
		if h.RuleID == "hana_audit_off" {
			t.Error("ENABLE flagged")
		}
	}
}
