// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/qubesight/control-plane/internal/auth"
)

// Community build of the archive move routes. They are Community in the edition manifest because the licence check is inside the request:
// both targets (witness: ha_cluster, company S3: immutable_vault) are Enterprise, so an unlicensed official build answers with the validation
// error, the recommendation and the estimate only. These handlers give the same answers without the move engine (cluster_archive_*_ee.go).
// A move record can only exist from an earlier Enterprise period (stored-data class): it is not shown and cannot be continued here.

func (a *Assurance) registerArchiveMoveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/assurance/cluster/archive/move", a.handleArchiveMoveGet)
	mux.HandleFunc("POST /api/v1/assurance/cluster/archive/move/plan", a.handleArchiveMovePlan)
	mux.HandleFunc("POST /api/v1/assurance/cluster/archive/move", a.handleArchiveMovePost)
	mux.HandleFunc("GET /api/v1/assurance/cluster/archive/estimate", a.handleArchiveEstimate)
}

func (a *Assurance) handleArchiveEstimate(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	cfg, _, _ := a.ColdTier.Config(r.Context())
	eps := 0.0
	fmt.Sscanf(r.URL.Query().Get("eps"), "%f", &eps)
	writeJSON(w, http.StatusOK, a.archiveEstimateFor(r.Context(), cfg, eps))
}

func (a *Assurance) handleArchiveMoveGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, coldReaderRoles...); !ok {
		return
	}
	if a.pg() == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoDB)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"move": nil, "recommendation": a.moveRecommendation(r.Context())})
}

// errArchiveMoveEnterprise: not reachable through the routes (validateMoveRequest refuses both targets without a licence); kept explicit.
var errArchiveMoveEnterprise = errL("arşiv taşıma Enterprise sürümüne aittir", "moving the archive is part of the Enterprise build")

func (a *Assurance) handleArchiveMovePlan(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	var req MoveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	err := a.validateMoveRequest(&req)
	if err == nil {
		err = errArchiveMoveEnterprise
	}
	writeJSONErrorFrom(w, http.StatusBadRequest, err)
}

func (a *Assurance) handleArchiveMovePost(w http.ResponseWriter, r *http.Request) {
	u, ok := requireRole(w, r, auth.RoleAdmin)
	if !ok {
		return
	}
	var req MoveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := a.verifyOwnPassword(r.Context(), u, req.AdminPassword); err != nil {
		a.auditReq(r, AuditCatIntegrity, "archive_move_"+req.Action, "denied", "cold_store_move", req.Target, map[string]any{"reason": "reauth"})
		writeJSONErrorFrom(w, http.StatusForbidden, err)
		return
	}
	if a.pg() == nil {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errNoDB)
		return
	}
	switch req.Action {
	case "start":
		err := a.validateMoveRequest(&req)
		if err == nil {
			err = errArchiveMoveEnterprise
		}
		writeJSONErrorFrom(w, http.StatusBadRequest, err)
	case "cutover", "rollback", "retire", "retry":
		writeJSONErrorLoc(w, http.StatusNotFound, L("taşıma kaydı yok", "no move record"))
	default:
		writeJSONErrorLoc(w, http.StatusBadRequest, L("eylem start, cutover, rollback ya da retire olmalı", "the action must be start, cutover, rollback or retire"))
	}
}

// moveRecommendationCluster: no cluster, no witness recommendation.
func (a *Assurance) moveRecommendationCluster(context.Context, map[string]any) {}

// startMoveResumer / startArchiveProbeLoop: no move engine and no witness archive in a source build.
func (a *Assurance) startMoveResumer(context.Context) {}

func (s *ColdTierService) startArchiveProbeLoop(context.Context) {}
