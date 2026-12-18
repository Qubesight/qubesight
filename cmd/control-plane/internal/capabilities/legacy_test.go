// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import (
	"sort"
	"testing"
)

// LegacyClientIDs is the set known by the last strictly checking UI (2.0.94) and is FROZEN. This test catches an ID being added to or removed from the set:
// an added ID locks the old UI with an "unknown capability" error, a removed ID with a "missing set" error (2026-11-13 lab incident).
func TestLegacyClientIDsAreFrozen(t *testing.T) {
	want := []string{
		"active_sensitive_scan", "alert_delivery", "alerts", "analytics", "audit_export", "audit_logs", "auto_update", "backup",
		"change_reconciliation", "dead_mans_switch", "disaster_recovery", "enterprise_auth", "guardium_management", "ha_cluster",
		"identity", "immutable_vault", "ingest_eventhub", "ingest_filebeat", "ingest_guardium_live", "ingest_guardium_restore",
		"ingest_kinesis", "offline_license", "policies", "reports", "scheduled_reports", "topology",
	}
	got := make([]string, 0, len(LegacyClientIDs))
	seen := map[CapabilityID]bool{}
	for _, id := range LegacyClientIDs {
		if seen[id] {
			t.Fatalf("LegacyClientIDs içinde tekrar: %s", id)
		}
		seen[id] = true
		got = append(got, string(id))
	}
	sort.Strings(got)
	if len(got) != len(want) {
		t.Fatalf("LegacyClientIDs donmuş kümeden farklı: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("LegacyClientIDs donmuş kümeden farklı: got %v want %v", got, want)
		}
	}
}

// The old UI expects every ID in the set: if a capability is removed from the registry the old UI locks.
func TestLegacyClientIDsStayRegistered(t *testing.T) {
	// The edition (Community/Enterprise) turns capabilities off but does not delete them from the registry; a closed capability also appears in the response as false.
	reg := DefaultRegistry()
	for _, id := range LegacyClientIDs {
		if _, ok := reg.Get(id); !ok {
			t.Fatalf("eski arayüzün beklediği %q kayıt defterinde yok", id)
		}
	}
}

func TestForLegacyClientDropsNewerCapabilitiesWithoutMutating(t *testing.T) {
	const future CapabilityID = "future_capability"
	src := SystemCapabilities{
		SchemaVersion: CapabilitySchemaVersion,
		Edition:       "enterprise",
		Capabilities:  map[CapabilityID]bool{CapAnalytics: true, CapReports: false, future: true},
		Modules: []CapabilityInfo{
			{ID: CapAnalytics, Name: "a", Category: CategoryCore, Enabled: true},
			{ID: future, Name: "f", Category: CategoryEnterprise, Enabled: true},
			{ID: CapReports, Name: "r", Category: CategoryCore, Enabled: false},
		},
		Timestamp: 7,
	}
	out := src.ForLegacyClient()
	if _, ok := out.Capabilities[future]; ok {
		t.Fatal("yeni yetenek eski istemciye gitmemeli")
	}
	if !out.Capabilities[CapAnalytics] || out.Capabilities[CapReports] {
		t.Fatalf("bilinen yeteneklerin durumu korunmalı: %v", out.Capabilities)
	}
	if len(out.Modules) != 2 || out.Modules[0].ID != CapAnalytics || out.Modules[1].ID != CapReports {
		t.Fatalf("modüller aynı kümeye ve sıraya süzülmeli: %+v", out.Modules)
	}
	if out.Timestamp != 7 || out.Edition != "enterprise" {
		t.Fatalf("diğer alanlar korunmalı: %+v", out)
	}
	if _, ok := src.Capabilities[future]; !ok || len(src.Modules) != 3 {
		t.Fatal("kaynak (önbellekteki) yanıt değiştirilmemeli")
	}
}
