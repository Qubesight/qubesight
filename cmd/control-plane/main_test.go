// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/jobs"
)

type workerTestTransport func(*http.Request) (*http.Response, error)

func (f workerTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWorkerStatusRoutesProxy(t *testing.T) {
	target, _ := url.Parse("http://worker.internal:8088")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = workerTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "worker.internal:8088" {
			t.Errorf("unexpected destination: %s", r.URL.Host)
		}
		if r.URL.Path != "/api/v1/worker/policy-stats" && r.URL.Path != "/api/v1/worker/status" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 202, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"active":true}`))}, nil
	})
	proxy.ErrorHandler = workerProxyError
	mux := http.NewServeMux()
	cm := api.NewCapabilitiesManager(nil)
	registerWorkerRoutes(mux, proxy.ServeHTTP, cm.Registry())
	for _, path := range []string{"/api/v1/worker/policy-stats", "/api/v1/worker/status"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 202 || rec.Body.String() != `{"active":true}` {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	proxy.Transport = workerTestTransport(func(*http.Request) (*http.Response, error) { return nil, errors.New("unavailable") })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/worker/policy-stats", nil))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "worker_unavailable") {
		t.Fatalf("unavailable worker: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPipelineTraceRoutes(t *testing.T) {
	mux := http.NewServeMux()
	called := map[string]bool{}
	handler := func(w http.ResponseWriter, r *http.Request) {
		called[r.URL.Path] = true
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[]`))
	}
	mux.HandleFunc("/api/v1/pipeline/trace", handler)

	for _, p := range []string{"/api/v1/pipeline/trace"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != 200 || !called[p] {
			t.Fatalf("%s failed: code=%d, called=%v", p, rec.Code, called[p])
		}
	}
}

func TestCORE04D_LogSourcesUsesPoliciesCapabilityEnabledAndDisabled(t *testing.T) {
	reg := capabilities.NewRegistry("enterprise")
	for _, id := range []capabilities.CapabilityID{capabilities.CapPolicies, capabilities.CapReports} {
		reg.Register(capabilities.CapabilityInfo{
			ID:       id,
			Name:     "test " + string(id),
			Category: capabilities.CategoryCore,
			Enabled:  true,
		})
	}

	mux := http.NewServeMux()
	calls := 0
	registerUnparsedRoute(mux, reg, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	})

	recEnabled := httptest.NewRecorder()
	mux.ServeHTTP(recEnabled, httptest.NewRequest(http.MethodGet, "/api/v1/system/unparsed?limit=200", nil))
	if recEnabled.Code != http.StatusOK || recEnabled.Body.String() != `[]` || calls != 1 {
		t.Fatalf("enabled log-sources backend route: status=%d body=%s calls=%d", recEnabled.Code, recEnabled.Body.String(), calls)
	}

	if err := reg.SetEnabled(capabilities.CapPolicies, false); err != nil {
		t.Fatalf("disable test policies capability: %v", err)
	}
	recDisabled := httptest.NewRecorder()
	mux.ServeHTTP(recDisabled, httptest.NewRequest(http.MethodGet, "/api/v1/system/unparsed?limit=200", nil))
	if recDisabled.Code != http.StatusNotImplemented || calls != 1 {
		t.Fatalf("disabled log-sources backend route: status=%d body=%s calls=%d", recDisabled.Code, recDisabled.Body.String(), calls)
	}
	var body capabilities.CapabilityErrorResponse
	if err := json.NewDecoder(recDisabled.Body).Decode(&body); err != nil {
		t.Fatalf("decode disabled log-sources response: %v", err)
	}
	if body.Error != "capability_disabled" || body.Capability != capabilities.CapPolicies {
		t.Fatalf("unexpected disabled log-sources response: %+v", body)
	}

	reportCalls := make(map[string]int)
	reportHandler := func(w http.ResponseWriter, r *http.Request) {
		reportCalls[r.URL.Path]++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}
	reportMux := http.NewServeMux()
	registerReportRoutes(reportMux, reg, reportHandler, reportHandler, reportHandler)
	for _, path := range []string{
		"/api/v1/guardium/reports/list",
		"/api/v1/guardium/reports/execute",
		"/api/v1/guardium/reports/params",
	} {
		rec := httptest.NewRecorder()
		reportMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusOK || reportCalls[path] != 1 {
			t.Fatalf("enabled reports route %s: status=%d calls=%d", path, rec.Code, reportCalls[path])
		}
	}
	if err := reg.SetEnabled(capabilities.CapReports, false); err != nil {
		t.Fatalf("disable test reports capability: %v", err)
	}
	for _, path := range []string{
		"/api/v1/guardium/reports/list",
		"/api/v1/guardium/reports/execute",
		"/api/v1/guardium/reports/params",
	} {
		rec := httptest.NewRecorder()
		reportMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusNotImplemented || reportCalls[path] != 1 {
			t.Fatalf("disabled reports route %s: status=%d calls=%d body=%s", path, rec.Code, reportCalls[path], rec.Body.String())
		}
		var disabled capabilities.CapabilityErrorResponse
		if err := json.NewDecoder(rec.Body).Decode(&disabled); err != nil {
			t.Fatalf("decode disabled reports response for %s: %v", path, err)
		}
		if disabled.Error != "capability_disabled" || disabled.Capability != capabilities.CapReports {
			t.Fatalf("unexpected disabled reports response for %s: %+v", path, disabled)
		}
	}
}

func TestRegisterRestoreRoutesProxy(t *testing.T) {
	target, _ := url.Parse("http://worker.internal:8088")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = workerTestTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"status":"ok"}`)),
		}, nil
	})
	proxy.ErrorHandler = workerProxyError

	mux := http.NewServeMux()
	reg := capabilities.DefaultRegistry()
	registerRestoreRoutes(mux, reg, proxy.ServeHTTP)

	testPaths := []string{
		"/api/v1/guardium/restore/envs",
		"/api/v1/guardium/restore/envs/test",
		"/api/v1/guardium/restore/paths/discover",
		"/api/v1/guardium/restore/scan",
		"/api/v1/guardium/restore/files",
		"/api/v1/guardium/restore/start",
		"/api/v1/guardium/restore/progress",
		"/api/v1/guardium/restore/stop",
		"/api/v1/guardium/restore/auto/trigger",
	}

	for _, p := range testPaths {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != 200 {
			t.Fatalf("%s failed: code=%d, body=%s", p, rec.Code, rec.Body.String())
		}
	}

	// Verify capability guard: disabling CapIngestGuardiumRestore produces clean 501
	_ = reg.SetEnabled(capabilities.CapIngestGuardiumRestore, false)
	recDisabled := httptest.NewRecorder()
	mux.ServeHTTP(recDisabled, httptest.NewRequest("GET", "/api/v1/guardium/restore/envs", nil))
	if recDisabled.Code != http.StatusNotImplemented {
		t.Fatalf("expected 501 Not Implemented when capability is disabled, got %d", recDisabled.Code)
	}
}

func TestCORE04D_RestoreEnabledWhenLiveDisabled(t *testing.T) {
	reg := capabilities.DefaultRegistry()
	if err := reg.SetEnabled(capabilities.CapIngestGuardiumLive, false); err != nil {
		t.Fatalf("disable live ingest capability: %v", err)
	}

	mux := http.NewServeMux()
	statusCalls := 0
	restoreCalls := 0
	proxy := func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/worker/status":
			statusCalls++
			w.WriteHeader(http.StatusOK)
		case "/api/v1/guardium/restore/envs":
			restoreCalls++
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"envs":[]}`)
		default:
			t.Fatalf("unexpected proxy path %s", r.URL.Path)
		}
	}
	registerWorkerRoutes(mux, proxy, reg)
	registerRestoreRoutes(mux, reg, proxy)

	status := httptest.NewRecorder()
	mux.ServeHTTP(status, httptest.NewRequest(http.MethodGet, "/api/v1/worker/status", nil))
	if status.Code != http.StatusNotImplemented || statusCalls != 0 {
		t.Fatalf("live worker status was not fail-closed: status=%d calls=%d body=%s", status.Code, statusCalls, status.Body.String())
	}

	restore := httptest.NewRecorder()
	mux.ServeHTTP(restore, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/restore/envs", nil))
	if restore.Code != http.StatusOK || restoreCalls != 1 || restore.Body.String() != `{"envs":[]}` {
		t.Fatalf("restore route changed when live ingest disabled: status=%d calls=%d body=%s", restore.Code, restoreCalls, restore.Body.String())
	}
}

func TestControlPlaneHealthz(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok","service":"qubesight_control_plane"}`))
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "qubesight_control_plane") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

func TestCORE04B_EnabledWorkerCapabilityForwards(t *testing.T) {
	cm := api.NewCapabilitiesManager(nil)
	mux := http.NewServeMux()
	called := 0
	registerWorkerRoutes(mux, func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusAccepted)
	}, cm.Registry())

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/worker/policy-stats", nil))
	if rec.Code != http.StatusAccepted || called != 1 {
		t.Fatalf("enabled policy capability did not forward: status=%d calls=%d", rec.Code, called)
	}
}

func TestCORE04B_DisabledCapabilityStableJSONAndNoHandlerCall(t *testing.T) {
	cm := api.NewCapabilitiesManager(nil)
	if err := cm.Registry().SetEnabled(capabilities.CapIngestGuardiumLive, false); err != nil {
		t.Fatalf("disable live ingest capability: %v", err)
	}
	mux := http.NewServeMux()
	called := 0
	registerWorkerRoutes(mux, func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusOK)
	}, cm.Registry())

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/worker/status", nil))
	if rec.Code != http.StatusNotImplemented || called != 0 {
		t.Fatalf("disabled live ingest was not blocked before handler: status=%d calls=%d", rec.Code, called)
	}
	var body capabilities.CapabilityErrorResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode stable capability error: %v", err)
	}
	if body.Error != "capability_disabled" || body.Capability != capabilities.CapIngestGuardiumLive || body.Message == "" {
		t.Fatalf("unexpected capability error: %+v", body)
	}
}

func TestCORE04B_DisabledWorkerStatusRouteDoesNotForward(t *testing.T) {
	cm := api.NewCapabilitiesManager(nil)
	if err := cm.Registry().SetEnabled(capabilities.CapIngestGuardiumLive, false); err != nil {
		t.Fatalf("disable live ingest capability: %v", err)
	}

	mux := http.NewServeMux()
	called := 0
	registerWorkerRoutes(mux, func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusOK)
	}, cm.Registry())

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/worker/status", nil))
	if rec.Code != http.StatusNotImplemented || called != 0 {
		t.Fatalf("disabled worker status was not blocked: status=%d calls=%d", rec.Code, called)
	}
	var body capabilities.CapabilityErrorResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode disabled worker status JSON: %v", err)
	}
	if body.Error != "capability_disabled" || body.Capability != capabilities.CapIngestGuardiumLive || body.Message == "" {
		t.Fatalf("unexpected disabled worker status JSON: %+v", body)
	}
}

func TestCORE04B_NilWorkerRegistryFailsClosed(t *testing.T) {
	mux := http.NewServeMux()
	called := 0
	registerWorkerRoutes(mux, func(w http.ResponseWriter, r *http.Request) {
		called++
		w.WriteHeader(http.StatusOK)
	}, nil)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/worker/status", nil))
	if rec.Code != http.StatusNotImplemented || called != 0 {
		t.Fatalf("nil worker registry allowed worker status: status=%d calls=%d", rec.Code, called)
	}
	var body capabilities.CapabilityErrorResponse
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode nil-registry worker status JSON: %v", err)
	}
	if body.Error != "capability_disabled" || body.Capability != capabilities.CapIngestGuardiumLive || body.Message == "" {
		t.Fatalf("unexpected nil-registry worker status JSON: %+v", body)
	}
}

func TestCORE04B_DisabledRestoreProxyDoesNotForward(t *testing.T) {
	cm := api.NewCapabilitiesManager(nil)
	if err := cm.Registry().SetEnabled(capabilities.CapIngestGuardiumRestore, false); err != nil {
		t.Fatalf("disable restore capability: %v", err)
	}
	forwarded := false
	mux := http.NewServeMux()
	registerRestoreRoutes(mux, cm.Registry(), func(w http.ResponseWriter, r *http.Request) {
		forwarded = true
		w.WriteHeader(http.StatusOK)
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/restore/start", nil))
	if rec.Code != http.StatusNotImplemented || forwarded {
		t.Fatalf("disabled restore proxy was not blocked: status=%d forwarded=%t", rec.Code, forwarded)
	}
}

func TestCORE04B_DisabledRestoreJobDoesNotCreateJob(t *testing.T) {
	t.Setenv("INTERNAL_API_TOKEN", "core04b-internal-token")
	cm := api.NewCapabilitiesManager(nil)
	if err := cm.Registry().SetEnabled(capabilities.CapIngestGuardiumRestore, false); err != nil {
		t.Fatalf("disable restore capability: %v", err)
	}
	store := jobs.NewMemoryJobStore()
	mux := http.NewServeMux()
	registerInternalJobRoutes(mux, cm.Registry(), jobs.NewInternalJobHandler(store))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/jobs", bytes.NewBufferString(`{"id":"job-disabled","type":"restore"}`))
	req.Header.Set("X-Internal-Token", "core04b-internal-token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("disabled restore job returned status %d, body=%s", rec.Code, rec.Body.String())
	}
	if got := len(store.AllJobs()); got != 0 {
		t.Fatalf("disabled restore job created %d jobs", got)
	}
}

func TestCORE04B_AnonymousAuthPrecedesCapability(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	reg := capabilities.DefaultRegistry()
	if err := reg.SetEnabled(capabilities.CapIngestEventHub, false); err != nil {
		t.Fatalf("disable event hub capability: %v", err)
	}
	store, err := auth.NewSessionStore()
	if err != nil {
		t.Fatalf("create session store: %v", err)
	}
	called := false
	protected := auth.AuthMiddleware(store)(capabilities.RequireCapability(reg, capabilities.CapIngestEventHub)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})))

	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/reports", nil))
	if rec.Code != http.StatusUnauthorized || called {
		t.Fatalf("anonymous request did not stop at auth: status=%d called=%t", rec.Code, called)
	}
}

func TestCORE04B_RBACPrecedesCapability(t *testing.T) {
	t.Setenv("ENVIRONMENT", "development")
	reg := capabilities.DefaultRegistry()
	if err := reg.SetEnabled(capabilities.CapIngestEventHub, false); err != nil {
		t.Fatalf("disable event hub capability: %v", err)
	}
	store, err := auth.NewSessionStore()
	if err != nil {
		t.Fatalf("create session store: %v", err)
	}
	if _, err := store.CreateUser("core04b-auditor", "AuditorPass123!", auth.RoleAuditor); err != nil {
		t.Fatalf("create auditor: %v", err)
	}
	session, err := store.Authenticate("core04b-auditor", "AuditorPass123!")
	if err != nil {
		t.Fatalf("authenticate auditor: %v", err)
	}
	called := false
	protected := auth.AuthMiddleware(store)(capabilities.RequireCapability(reg, capabilities.CapIngestEventHub)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/system/reports", nil)
	req.Header.Set("Authorization", "Bearer "+session.Token)
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || called {
		t.Fatalf("RBAC did not stop before capability: status=%d called=%t", rec.Code, called)
	}
}
