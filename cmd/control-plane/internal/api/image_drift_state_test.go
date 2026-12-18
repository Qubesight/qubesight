// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestImageDriftMatchesPerNodeFreshOnly(t *testing.T) {
	now := time.Date(2026, 11, 18, 16, 0, 0, 0, time.UTC)
	d := []imageDriftItem{{Service: "assistant", Container: "qubesight-assistant-1", Running: "docker.io/qubesight/control-plane:2.0.80", Configured: "qubesight/control-plane:2.0.103"}}
	ms := imageDriftMatches([]imageDriftState{
		{Node: "lab10", At: now.Add(-time.Minute), Drift: d},
		{Node: "node-2", At: now.Add(-time.Minute)},      // no drift
		{Node: "old", At: now.Add(-time.Hour), Drift: d}, // stale record: no decision
	}, now)
	if len(ms) != 1 || ms[0].Fingerprint != "component|image-drift@lab10" || ms[0].Severity != "medium" {
		t.Fatalf("matches = %+v", ms)
	}
	if !strings.Contains(ms[0].Summary, "control-plane:2.0.80") || !strings.Contains(ms[0].SummaryEN, "the configuration says qubesight/control-plane:2.0.103") {
		t.Fatalf("summary = %q / %q", ms[0].Summary, ms[0].SummaryEN)
	}
}

func TestFetchUpdaterDrift(t *testing.T) {
	body := map[string]any{"current_run": nil, "image_drift": []map[string]string{{"service": "assistant", "container": "c", "running": "a:1", "configured": "a:2"}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/v1/state" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	t.Setenv("UPDATER_URL", srv.URL)
	t.Setenv("UPDATER_API_TOKEN", "tok")
	d, ok := fetchUpdaterDrift(context.Background())
	if !ok || len(d) != 1 || d[0].Service != "assistant" || d[0].Configured != "a:2" {
		t.Fatalf("drift = %+v ok=%v", d, ok)
	}
	// A run in progress: blue/green runs two images on purpose, so no drift is reported.
	body["current_run"] = map[string]string{"id": "r-1"}
	if d, ok := fetchUpdaterDrift(context.Background()); !ok || len(d) != 0 {
		t.Fatalf("during a run = %+v ok=%v", d, ok)
	}
	t.Setenv("UPDATER_URL", "")
	if _, ok := fetchUpdaterDrift(context.Background()); ok {
		t.Fatal("no updater must report ok=false")
	}
}
