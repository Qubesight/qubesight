// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package db

import "github.com/ClickHouse/clickhouse-go/v2/lib/driver"

// clusterWrap: a Community build is a single server, ClickHouse tables are never replicated (clickhouse_cluster_ee.go).
func clusterWrap(conn driver.Conn, _ string) driver.Conn { return conn }
