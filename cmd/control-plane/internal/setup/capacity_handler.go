// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/capacity"
)

// detectHostResources reads this machine's resources (can be replaced in tests).
var detectHostResources = DetectHostResources

func capacityError(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_request", "message": message})
}

// handleCapacityRecommend returns the "expected event rate -> recommended environment" calculation (GET /api/capacity/recommend?eps=5000&path=syslog&sql_mix=simple
// &retention_days=365&deployment=single_host). It saves nothing; the wizard writes the result into the resource fields with "apply the recommendation".
func (s *SetupServer) handleCapacityRecommend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	eps, err := strconv.Atoi(strings.TrimSpace(q.Get("eps")))
	if err != nil || eps < 1 || eps > maxExpectedTPS {
		capacityError(w, "eps must be a whole number between 1 and "+strconv.Itoa(maxExpectedTPS))
		return
	}
	spec := CapacitySpec{ExpectedTPS: eps, IngestPath: q.Get("path"), SQLProfile: q.Get("sql_mix")}
	if err := spec.normalize(); err != nil {
		capacityError(w, err.Error())
		return
	}
	retention := 365
	if v := strings.TrimSpace(q.Get("retention_days")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 3650 {
			capacityError(w, "retention_days must be between 1 and 3650")
			return
		}
		retention = n
	}
	var host *HostResources
	if q.Get("deployment") != string(DeploymentDistributed) {
		h := detectHostResources()
		host = &h
	}
	suggestion := BuildCapacitySuggestion(capacity.Input{EPS: float64(eps), Path: spec.IngestPath, SQLMix: spec.SQLProfile, RetentionDays: retention}, host)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(suggestion)
}
