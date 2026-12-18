// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import "context"

// Community build: the HA cluster (nodes, formation, VIP, failover, map, egress, archive host moves) is Enterprise (ha_cluster). A Community install is a single
// server; the routes are the generated 501 stubs (ee_routes_ce.go) and there is no background work of a cluster node.

func (a *Assurance) startClusterJobs(ctx context.Context) {}
