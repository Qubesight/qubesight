// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import "context"

// Community build: declaring a DR topology, recording drills, probing declared replicas and building the topology from a cluster definition are Enterprise
// (disaster_recovery, ha_cluster): the routes are the generated 501 stubs (ee_routes_ce.go). What stays here is the read-only evaluation that the Community
// Assurance score and the backup overview already show in an unlicensed official build (dr_readiness_shared.go): with no declared topology it describes a
// single-zone installation and answers from the backup evidence.

// drReplicationCheck: no replica can be declared, so none is probed.
func drReplicationCheck(s *DRService) func(ctx context.Context, kind string, rp Replica) (bool, Loc) {
	return nil
}

// syncFromCluster: a Community build has no cluster definition to derive a topology from.
func (s *DRService) syncFromCluster(ctx context.Context, c TopologyConfig, stored bool) TopologyConfig {
	return c
}
