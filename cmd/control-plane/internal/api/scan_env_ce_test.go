// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"database/sql"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/qubesight/control-plane/internal/testutil"
)

// Community build: the fixture of the log-mining, catalogue and monitored-server tests. The Enterprise build has a larger scanEnv in
// assurance_scan_ee_test.go (the active-scan service with a fake database opener); this one carries only what the Community tests use.
type scanEnv struct {
	gm    *GuardiumManager
	conn  clickhouse.Conn
	pg    *sql.DB
	audit *AuditService
	sens  *SensitiveService
	a     *Assurance
	svc   *ScanService
}

func newScanEnv(t *testing.T) scanEnv {
	t.Helper()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	audit := NewAuditService(func() *sql.DB { return pg })
	sens := NewSensitiveService(gm)
	a := &Assurance{GM: gm, Audit: audit, Sensitive: sens}
	svc := NewScanService(a)
	a.Scan = svc
	sens.scan = svc
	return scanEnv{gm: gm, conn: conn, pg: pg, audit: audit, sens: sens, a: a, svc: svc}
}
