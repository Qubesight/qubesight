// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// A Community build has no cluster: "Update infrastructure" always takes the single-server path through the update service.

func (a *Assurance) infraClusterState(ctx context.Context) (map[string]any, bool) { return nil, false }

func (a *Assurance) infraClusterPreview(ctx context.Context, services, confirm []string) (any, bool, error) {
	return nil, false, nil
}

func (a *Assurance) infraClusterStart(by, role, hash string, services, confirm []string) (started, handled bool, err error) {
	return false, false, nil
}

// infraClusterNotice: a Community build has no cluster; the standing notice comes from the update service of this server.
func (a *Assurance) infraClusterNotice(ctx context.Context) (infraupg.Notice, bool) {
	return infraupg.Notice{}, false
}

// infraClusterUnfinished: a Community build has no cluster record of infrastructure runs; the update service of this server reads its own.
func (a *Assurance) infraClusterUnfinished(ctx context.Context) []string { return nil }

// clusterContinuingRefusal: a Community build has no cluster job to continue.
func (a *Assurance) clusterContinuingRefusal(ctx context.Context) (Loc, bool) { return Loc{}, false }
