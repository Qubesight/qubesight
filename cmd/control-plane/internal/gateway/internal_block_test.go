// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// The service-to-service /api/v1/internal/* paths are never forwarded from the user-facing listeners (the UI :3000, the management API :8085) to the control-plane
// or the UI; the worker/scheduler connect to the control-plane directly.
func TestInternalAPIIsNotReachableThroughPublicListeners(t *testing.T) {
	// Health probes (/healthz) do not count; only whether the internal path reaches the backend is observed.
	var uiHits, apiHits atomic.Int64
	counting := func(name string, hits *atomic.Int64) *httptest.Server {
		inner := replica(t, name, nil)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(strings.ToLower(r.URL.Path), "internal") {
				hits.Add(1)
			}
			proxyTo(t, inner.URL).ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	ui, api := counting("ui", &uiHits), counting("api", &apiHits)
	g, pub, _ := newGW(t, ui.URL, api.URL, "", "")
	adm := httptest.NewServer(g.APIHandler())
	t.Cleanup(adm.Close)

	blocked := []string{
		"/api/v1/internal/jobs",
		"/api/v1/internal/jobs/lease/acquire",
		"/api/v1/internal",
		"/API/V1/Internal/jobs",
		"/api/v1//internal/checkpoints",
		"/api/v1/./internal/quarantine",
		"/api/v1/x/../internal/jobs",
		"/api/v1/internal%2Fjobs",
	}
	for _, base := range []string{pub.URL, adm.URL} {
		for _, p := range blocked {
			uiBefore, apiBefore := uiHits.Load(), apiHits.Load()
			code, body, _ := get(t, base+p)
			if code != 404 {
				t.Errorf("%s%s: 404 bekleniyordu, %d %q", base, p, code, body)
			}
			if uiHits.Load() != uiBefore || apiHits.Load() != apiBefore {
				t.Errorf("%s%s: istek arka uca ulaşmamalıydı", base, p)
			}
		}
	}

	// Neighboring paths are not affected.
	for _, p := range []string{"/api/v1/internals", "/api/v1/system/internal/x", "/api/v1/guardium/restore/progress"} {
		if code, body, _ := get(t, pub.URL+p); code != 200 || !strings.HasPrefix(body, "api GET") {
			t.Errorf("%s control-plane'e ulaşmalıydı: %d %q", p, code, body)
		}
		if code, body, _ := get(t, adm.URL+p); code != 200 || !strings.HasPrefix(body, "api GET") {
			t.Errorf("%s yönetim API'sinden control-plane'e ulaşmalıydı: %d %q", p, code, body)
		}
	}
	if code, body, _ := get(t, adm.URL+"/readyz"); code != 200 || !strings.HasPrefix(body, "api GET /readyz") {
		t.Errorf("küme yoklaması /readyz yönetim API'sinden geçmeli: %d %q", code, body)
	}
}

func proxyTo(t *testing.T, raw string) http.Handler {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return httputil.NewSingleHostReverseProxy(u)
}
