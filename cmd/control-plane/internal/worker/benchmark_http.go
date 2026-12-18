// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
)

// Worker HTTP endpoints: the control-plane (Settings -> Benchmark) calls them with the internal service token (auth.WorkerAuthMiddleware protects all of the worker's endpoints);
// user identity and authorization checks are in the control-plane, here only the shape of the request is validated.

const benchMaxBody = 2 << 20 // 1 MiB SQL + JSON envelope

// benchStartBody: the start request; requested_by is filled by the control-plane from the administrator in the session.
type benchStartBody struct {
	BenchRequest
	RequestedBy string `json:"requested_by"`
}

func writeBenchJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeBenchError(w http.ResponseWriter, err error) {
	var be *BenchError
	if errors.As(err, &be) {
		status := http.StatusInternalServerError
		switch be.Code {
		case "invalid_request":
			status = http.StatusBadRequest
		case "already_running":
			status = http.StatusConflict
		}
		writeBenchJSON(w, status, map[string]any{"error": be.Code, "message": be.Message})
		return
	}
	writeBenchJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal", "message": err.Error()})
}

// RegisterRoutes adds the benchmark endpoints to the mux.
func (m *BenchmarkManager) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/worker/benchmark/start", m.handleStart)
	mux.HandleFunc("GET /api/v1/worker/benchmark/status", m.handleStatus)
	mux.HandleFunc("POST /api/v1/worker/benchmark/cancel", m.handleCancel)
	mux.HandleFunc("GET /api/v1/worker/benchmark/history", m.handleHistory)
}

func (m *BenchmarkManager) handleStart(w http.ResponseWriter, r *http.Request) {
	var body benchStartBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, benchMaxBody))
	if err := dec.Decode(&body); err != nil {
		writeBenchError(w, benchErr("invalid_request", "istek gövdesi çözülemedi: %v", err))
		return
	}
	st, err := m.Start(body.BenchRequest, body.RequestedBy)
	if err != nil {
		var be *BenchError
		if errors.As(err, &be) && be.Code == "already_running" {
			// The status of the running run is also returned: the UI attaches to it instead of starting a new one.
			writeBenchJSON(w, http.StatusConflict, map[string]any{"error": be.Code, "message": be.Message, "status": st})
			return
		}
		writeBenchError(w, err)
		return
	}
	writeBenchJSON(w, http.StatusAccepted, st)
}

func (m *BenchmarkManager) handleStatus(w http.ResponseWriter, _ *http.Request) {
	writeBenchJSON(w, http.StatusOK, m.Status())
}

func (m *BenchmarkManager) handleCancel(w http.ResponseWriter, _ *http.Request) {
	writeBenchJSON(w, http.StatusOK, map[string]any{"cancelled": m.Cancel()})
}

func (m *BenchmarkManager) handleHistory(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	runs, err := m.History(ctx, limit)
	if err != nil {
		writeBenchJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "clickhouse_unavailable", "message": "benchmark geçmişi okunamadı", "message_en": "the benchmark history could not be read"})
		return
	}
	writeBenchJSON(w, http.StatusOK, map[string]any{"runs": runs})
}
