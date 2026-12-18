// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

// Version skew protection (2026-11-13 lab incident): the UI of 2.0.94 and earlier strictly checks the /system/capabilities response - when it sees a capability ID it does not know
// or a missing ID it locks the whole content area with "Could not get module information"; Patch Management is included in this.
// When a patch is applied the control-plane changes first, then the UI (patch.ServiceOrder); in a cluster the nodes are updated one by one; open tabs keep working with the old JS.
// For this reason a new control-plane sends only the frozen set below to a client that does not declare that it is forward compatible (does not send forward_compatible=1).
//
// LegacyClientIDs IS FROZEN: it is the set known by the last strictly checking UI (2.0.94). IDs are NOT ADDED here (the old UI does not know them) and
// IDs are NOT REMOVED from here (the old UI locks on a missing ID too); new capabilities go only to forward compatible clients.
// capabilities_test.go checks that the set has not changed and that it is found in the registry.
var LegacyClientIDs = []CapabilityID{
	CapAnalytics, CapPolicies, CapAuditLogs, CapReports, CapTopology, CapIdentity, CapAlerts, CapBackup,
	CapIngestKinesis, CapIngestEventHub, CapIngestFilebeat, CapIngestGuardiumLive, CapIngestGuardiumRestore,
	CapGuardiumManagement, CapEnterpriseAuth, CapAlertDelivery, CapDeadMansSwitch, CapOfflineLicense,
	CapDisasterRecovery, CapHACluster, CapImmutableVault, CapScheduledReports, CapActiveSensitiveScan,
	CapAuditExport, CapAutoUpdate, CapChangeReconciliation,
}

// ForLegacyClient returns a copy of s that carries only LegacyClientIDs (capabilities and modules are filtered to the same set). s is not changed:
// the cached response is shared.
func (s SystemCapabilities) ForLegacyClient() SystemCapabilities {
	keep := make(map[CapabilityID]bool, len(LegacyClientIDs))
	for _, id := range LegacyClientIDs {
		keep[id] = true
	}
	out := s
	out.Capabilities = make(map[CapabilityID]bool, len(LegacyClientIDs))
	for id, on := range s.Capabilities {
		if keep[id] {
			out.Capabilities[id] = on
		}
	}
	out.Modules = make([]CapabilityInfo, 0, len(LegacyClientIDs))
	for _, m := range s.Modules {
		if keep[m.ID] {
			out.Modules = append(out.Modules, m)
		}
	}
	return out
}
