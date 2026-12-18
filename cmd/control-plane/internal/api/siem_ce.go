// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/qubesight/control-plane/internal/auth"
)

// Community build: SIEM forwarding (DB activity events to Splunk HEC / syslog CEF) is an Enterprise feature and is not compiled in. SIEMService is
// an empty value with no job. Saving and testing are the generated 501 stubs (ee_routes_ce.go); listing and deleting stay answerable in every build
// and answer what the Enterprise handlers answer for a database without forwarders.

type SIEMService struct{}

func NewSIEMService(a *Assurance) *SIEMService { return &SIEMService{} }

func (s *SIEMService) Start(ctx context.Context) {}

// ceSIEMList: GET /api/v1/assurance/siem/forwarders.
func (a *Assurance) ceSIEMList(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin, auth.RoleAuditor); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"forwarders": []any{}, "safety_lag_seconds": int(siemSafetyLag.Seconds())})
}

// ceSIEMDelete: DELETE /api/v1/assurance/siem/forwarders/{id}: no forwarder exists.
func (a *Assurance) ceSIEMDelete(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, auth.RoleAdmin); !ok {
		return
	}
	writeJSONErrorFrom(w, http.StatusNotFound, sql.ErrNoRows)
}
