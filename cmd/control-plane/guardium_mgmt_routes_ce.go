// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package main

import (
	"net/http"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// guardiumManagementPaths: the Guardium management routes of the Enterprise build (guardium_mgmt_routes_ee.go); TestGuardiumManagementPathsMatch pins the list.
var guardiumManagementPaths = []string{
	"/api/v1/guardium/groups",
	"/api/v1/guardium/groups/sync",
	"/api/v1/guardium/groups/members",
	"/api/v1/guardium/groups/members/import",
	"/api/v1/guardium/policies",
	"/api/v1/guardium/policies/sync",
	"/api/v1/guardium/policies/drift",
	"/api/v1/guardium/policies/resolve",
	"/api/v1/guardium/policies/rules",
	"/api/v1/guardium/policies/rules/reorder",
	"/api/v1/guardium/policies/rules/update",
	"/api/v1/guardium/policies/rules/create",
	"/api/v1/guardium/policies/rules/delete",
	"/api/v1/guardium/policies/rules/actions/add",
	"/api/v1/guardium/policies/rules/actions/update",
	"/api/v1/guardium/policies/rules/actions/delete",
	"/api/v1/guardium/policies/reinstall",
	"/api/v1/guardium/snapshots",
	"/api/v1/guardium/rollback",
	"/api/v1/guardium/diff",
	"/api/v1/guardium/audit",
}

// registerGuardiumManagementHTTP (Community build): Guardium management (groups, policies, snapshots, rollback, diff, audit) is not compiled in;
// every path answers what an unlicensed official build answers: 501 capability_disabled with the capability id the UI keys its lock card on.
func registerGuardiumManagementHTTP(_ *api.GuardiumManager, _ func(capabilities.CapabilityID, http.HandlerFunc) http.HandlerFunc) {
	for _, p := range guardiumManagementPaths {
		http.HandleFunc(p, capabilities.AlwaysDisabled(capabilities.CapGuardiumManagement))
	}
}
