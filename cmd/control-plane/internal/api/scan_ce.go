// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"database/sql"
)

// Community build: the active sensitive-data scan (connecting to monitored databases with stored scan accounts) is an Enterprise feature and is
// not compiled in; only what the Community catalogue, scorecard and health checks read of it stays (scan_shared.go). ScanService is an empty
// value: no job, no targets, nothing to overlay on the catalogue. Its routes are the generated stubs in ee_routes_ce.go.

type ScanService struct{}

func NewScanService(a *Assurance) *ScanService { return &ScanService{} }

func (s *ScanService) Start(ctx context.Context) {}

func (s *ScanService) db() *sql.DB { return nil }

// overlay: no scan findings in the Community build.
func (s *ScanService) overlay(ctx context.Context, inv []inventoryItem) ([]scanOverlayItem, error) {
	return nil, nil
}

// Summary: no scan data; the overview treats errScanNoDB as "no scan data".
func (s *ScanService) Summary(ctx context.Context) (ScanSummary, error) {
	return ScanSummary{}, errScanNoDB
}

// scanHealthDB: the database the "scan failed" health rule reads. The Community build has no scan service; the table is read from the metadata
// database like the rule of an unlicensed official build (which reads it through its scan service) does.
func scanHealthDB(e *AlertEngine) *sql.DB {
	if e == nil || e.gm == nil {
		return nil
	}
	return e.pg()
}
