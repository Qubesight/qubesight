// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"

	"github.com/qubesight/control-plane/internal/db"
)

type TraceHandler struct {
	repo *db.ClickHouseRepo
}

func NewTraceHandler(repo *db.ClickHouseRepo) *TraceHandler {
	return &TraceHandler{repo: repo}
}

func (h *TraceHandler) GetTraces(w http.ResponseWriter, r *http.Request) {
	traces, err := h.repo.GetPipelineTraces(r.Context())
	if err != nil {
		writeJSONErrorFrom(w, http.StatusInternalServerError, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(traces)
}
