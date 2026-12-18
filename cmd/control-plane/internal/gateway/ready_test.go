// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// controlPlaneStub answers /healthz (pool health) and /readyz?scope=serving with the code the test sets.
func controlPlaneStub(t *testing.T, serving *atomic.Int64, sawQuery *atomic.Value) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if sawQuery != nil {
			sawQuery.Store(r.URL.RawQuery)
		}
		w.WriteHeader(int(serving.Load()))
		_, _ = io.WriteString(w, `{"status":"x","checks":{"clickhouse":"unreachable"},"version":"secret"}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// /_qs/ready is public, follows the control plane's serving readiness and says nothing but a code and one word.
func TestReadyFollowsControlPlaneServingReadiness(t *testing.T) {
	ui := replica(t, "ui", nil)
	var code atomic.Int64
	code.Store(200)
	var q atomic.Value
	cp := controlPlaneStub(t, &code, &q)
	_, srv, _ := newGW(t, ui.URL, cp.URL, "", "")

	status, body, h := get(t, srv.URL+"/_qs/ready")
	if status != 200 || body != "ready\n" || !strings.Contains(h.Get("Cache-Control"), "no-store") {
		t.Fatalf("ready: %d %q %v", status, body, h)
	}
	if q.Load() != "scope=serving" {
		t.Fatalf("the gateway must ask /readyz?scope=serving, asked %v", q.Load())
	}

	code.Store(503)
	status, body, _ = get(t, srv.URL+"/_qs/ready")
	if status != 503 || body != "not ready\n" {
		t.Fatalf("control plane not ready must give 503, got %d %q", status, body)
	}
	for _, leak := range []string{"clickhouse", "secret", "version", "checks"} {
		if strings.Contains(body, leak) {
			t.Fatalf("the public answer must not carry %q: %q", leak, body)
		}
	}
}

func TestReadyIsUnavailableWhenControlPlaneIsDown(t *testing.T) {
	ui := replica(t, "ui", nil)
	var code atomic.Int64
	code.Store(200)
	cp := controlPlaneStub(t, &code, nil)
	_, srv, _ := newGW(t, ui.URL, cp.URL, "", "")
	if status, _, _ := get(t, srv.URL+"/_qs/ready"); status != 200 {
		t.Fatalf("want 200 first, got %d", status)
	}
	cp.Close()
	if status, body, _ := get(t, srv.URL+"/_qs/ready"); status != 503 || body != "not ready\n" {
		t.Fatalf("a dead control plane must give 503, got %d %q", status, body)
	}
	// the gateway's own liveness is independent of the control plane
	if status, body, _ := get(t, srv.URL+"/_qs/healthz"); status != 200 || !strings.Contains(body, "ok") {
		t.Fatalf("liveness: %d %q", status, body)
	}
}

func TestReadyRejectsOtherMethods(t *testing.T) {
	ui := replica(t, "ui", nil)
	var code atomic.Int64
	code.Store(200)
	cp := controlPlaneStub(t, &code, nil)
	_, srv, _ := newGW(t, ui.URL, cp.URL, "", "")
	resp, err := http.Post(srv.URL+"/_qs/ready", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", resp.StatusCode)
	}
}
