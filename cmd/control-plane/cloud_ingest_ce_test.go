// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// Community build: the cloud ingest routes answer what an unlicensed official build answers: lists read-only (empty), every write and test 501.
func TestCommunityCloudIngestRoutesAnswer501AndEmptyLists(t *testing.T) {
	registerCloudIngestRoutes(capabilities.DefaultRegistry(), nil, nil, nil)
	probe := func(method, path string) (int, string) {
		rec := httptest.NewRecorder()
		http.DefaultServeMux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader("{}")))
		return rec.Code, rec.Body.String()
	}
	for _, p := range []string{"/api/v1/eventhub/integrations", "/api/v1/kinesis/integrations", "/api/v1/cloudwatch-logs/integrations"} {
		code, body := probe(http.MethodGet, p)
		var out struct {
			Integrations []any `json:"integrations"`
			Count        int   `json:"count"`
		}
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil || len(out.Integrations) != 0 || out.Count != 0 {
			t.Fatalf("GET %s = %d %s", p, code, body)
		}
		if code, body := probe(http.MethodPost, p); code != 501 || !strings.Contains(body, "capability_disabled") {
			t.Fatalf("POST %s = %d %s", p, code, body)
		}
	}
	for _, c := range [][2]string{{"POST", "/api/v1/eventhub/test"}, {"POST", "/api/v1/kinesis/test"}, {"POST", "/api/v1/cloudwatch-logs/test"}, {"GET", "/api/v1/cloudwatch-logs/log-groups"},
		{"POST", "/api/v1/cloudwatch-logs/integrations/x/history"}, {"POST", "/api/v1/cloudwatch-logs/integrations/x/history/stop"}, {"POST", "/api/v1/cloudwatch-logs/integrations/x/history/resume"}} {
		if code, body := probe(c[0], c[1]); code != 501 || !strings.Contains(body, "capability_disabled") {
			t.Fatalf("%s %s = %d %s", c[0], c[1], code, body)
		}
	}
}
