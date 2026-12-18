// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"net/http"
)

// Community build: data masking (preview, apply, roll back, drift tracking through the database's own mask) is an Enterprise feature and is not
// compiled in. The suggestion LIST is a Community route (docs/EDITIONS.md: "the value of the discovery must be visible"); it is answered by
// ceMaskSuggestions below with exactly what an unlicensed official build answers for a database that holds no active-scan findings (the active
// scan is Enterprise, so a source build never has any): no suggestion, no capable data source, the verified engines, and the two counters the
// availability reads. MaskingService is an empty value with no job.

type MaskingService struct{}

func NewMaskingService(a *Assurance) *MaskingService { return &MaskingService{} }

func (s *MaskingService) Start(ctx context.Context) {}

// aiHubMaskingDeps: the hub's masking counter. A source build holds no active-scan finding, so the suggestion list (ceMaskSuggestions) is always
// empty and the counter is 0: the same "clear" row an unlicensed official build shows on a database without scan findings.
func (a *Assurance) aiHubMaskingDeps(d *aiHubDeps) {
	if a.GM != nil && a.pg() != nil {
		d.masking = func(ctx context.Context) (int, error) { return 0, nil }
	}
}

// maskVerifiedEngines: the engines whose masking has been run for real (ee/masking.VerifiedEngines, sorted). TestMaskVerifiedEnginesMatchDrivers
// (Enterprise build) pins it to the driver registry.
var maskVerifiedEngines = []string{"mongodb", "mysql", "oracle", "postgresql", "sqlserver"}

// ceMaskSuggestions: GET /api/v1/assurance/masking/suggestions. Same body as the unlicensed official build (items, engines, availability).
func (a *Assurance) ceMaskSuggestions(w http.ResponseWriter, r *http.Request) {
	db := a.pg()
	if db == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoDB)
		return
	}
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	var scanFindings, logOnly int64
	_ = db.QueryRowContext(r.Context(), `SELECT COUNT(DISTINCT (target_id, db_name, schema_name, table_name, column_name)) FROM scan_findings WHERE column_name <> ''`).Scan(&scanFindings)
	_ = db.QueryRowContext(r.Context(), `SELECT COUNT(DISTINCT (db_name, obj, column_name)) FROM log_findings WHERE column_name <> ''`).Scan(&logOnly)
	av := map[string]any{"engines": []string{}, "needs_setup": 0, "unreachable": 0, "hidden": 0, "log_only_columns": logOnly, "scan_findings": scanFindings,
		"capabilities": []any{}}
	writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "engines": maskVerifiedEngines, "availability": av})
}
