// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package main

import (
	"encoding/json"
	"net/http"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/db"
)

// registerCloudIngestRoutes (Community build): the cloud ingest sources (Azure Event Hubs, AWS Kinesis, AWS CloudWatch Logs) are Enterprise features
// and are not compiled in. Every route keeps answering what an unlicensed official build answers: 501 capability_disabled with the capability id
// the UI keys its lock cards on; the integration lists, which an unlicensed build serves read-only, answer an empty list (a Community database has
// no integration).
func registerCloudIngestRoutes(reg *capabilities.Registry, repo *db.ClickHouseRepo, gm *api.GuardiumManager, assurance *api.Assurance) {
	emptyList := func(capID capabilities.CapabilityID) http.HandlerFunc {
		disabled := capabilities.AlwaysDisabled(capID)
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				w.Header().Set(capabilities.HeaderCapabilityDisabled, string(capID))
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"integrations": []any{}, "count": 0})
				return
			}
			disabled(w, r)
		}
	}
	disabled := func(capID capabilities.CapabilityID) http.HandlerFunc { return capabilities.AlwaysDisabled(capID) }
	http.HandleFunc("/api/v1/eventhub/integrations", emptyList(capabilities.CapIngestEventHub))
	http.HandleFunc("/api/v1/eventhub/test", disabled(capabilities.CapIngestEventHub))
	http.HandleFunc("/api/v1/kinesis/integrations", emptyList(capabilities.CapIngestKinesis))
	http.HandleFunc("/api/v1/kinesis/test", disabled(capabilities.CapIngestKinesis))
	http.HandleFunc("/api/v1/cloudwatch-logs/integrations", emptyList(capabilities.CapIngestKinesis))
	http.HandleFunc("/api/v1/cloudwatch-logs/test", disabled(capabilities.CapIngestKinesis))
	http.HandleFunc("/api/v1/cloudwatch-logs/log-groups", disabled(capabilities.CapIngestKinesis))
	http.HandleFunc("GET /api/v1/cloudwatch-logs/integrations/{id}/history", disabled(capabilities.CapIngestKinesis))
	http.HandleFunc("POST /api/v1/cloudwatch-logs/integrations/{id}/history", disabled(capabilities.CapIngestKinesis))
	http.HandleFunc("POST /api/v1/cloudwatch-logs/integrations/{id}/history/stop", disabled(capabilities.CapIngestKinesis))
	http.HandleFunc("POST /api/v1/cloudwatch-logs/integrations/{id}/history/resume", disabled(capabilities.CapIngestKinesis))
}
