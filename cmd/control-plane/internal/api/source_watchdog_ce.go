// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import "context"

// Community build: removing sources from monitoring (source silence watchdog, Enterprise dead_mans_switch) is not compiled in: no source is ever
// hidden as removed. The routes are the generated 501 stubs (ee_routes_ce.go). The audit-path heartbeat evaluation is NOT here: an unlicensed official
// build runs it, so it is Community code (source_heartbeat_shared.go).

type removedSource struct{}

func loadRemovedSources(ctx context.Context, db any) (map[string]removedSource, error) {
	return nil, nil
}

func hideRemovedSources(assets []AssetHealth, removed map[string]removedSource) ([]AssetHealth, int) {
	return assets, 0
}

// startLoginHeartbeat: the login-heartbeat probe job (QubeSight's own failed login against a monitored server) is Enterprise; a Community build has no
// target to probe because the routes that create targets are the 501 stubs. Only targets stored during an earlier Enterprise period are not probed.
func (a *Assurance) startLoginHeartbeat(ctx context.Context) {}
