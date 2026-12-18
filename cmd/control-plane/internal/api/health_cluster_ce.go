// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"database/sql"
	"time"

	"github.com/qubesight/control-plane/internal/hostres"
)

// Community build: the cluster parts of the component health rule and the worker heartbeat check have nothing to look at (a source build is
// a single server). Enterprise: health_node_down_ee.go, worker_beat_cluster_ee.go.

func clusterNodesDown(context.Context, *sql.DB, int, time.Time) (map[string]time.Time, *clusterSpec) {
	return nil, nil
}

func nodeDownMatches(map[string]time.Time, *clusterSpec, map[string][]string) []Match { return nil }

func clusterReplicationMatch(context.Context, *sql.DB) (Match, bool) { return Match{}, false }

// clickhouseReplicationMatches: no replicated ClickHouse in a source build.
func (a *Assurance) clickhouseReplicationMatches(context.Context, int) []Match { return nil }

func (a *Assurance) clusterStaleWorkers(context.Context) []staleWorker { return nil }

func (a *Assurance) addClusterHostNodes(context.Context, *hostResourcesView, *clusterSpec, map[string]workerBeat, map[string][]hostres.Disk, string, time.Time) {
}

// StartWitnessRefresh: no witness node to measure.
func (a *Assurance) StartWitnessRefresh(context.Context) {}
