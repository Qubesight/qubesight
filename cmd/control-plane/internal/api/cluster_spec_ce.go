// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"database/sql"
)

// loadClusterSpec: a Community source build has no cluster definition (it cannot form a cluster); a definition stored during an earlier
// Enterprise period is not read. Readers take their single-server path. Enterprise: cluster_spec_store_ee.go.
func loadClusterSpec(context.Context, *sql.DB) (*clusterSpec, bool, error) { return nil, false, nil }
