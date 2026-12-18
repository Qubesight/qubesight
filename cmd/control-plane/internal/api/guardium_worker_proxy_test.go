// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// The worker's /api/v1/worker/* endpoints reject a tokenless request with 401; the four SNMP-related control-plane calls (listener state, raw packets,
// sample trap, reload) must carry the internal service token.
func TestSNMPWorkerCallsCarryTheInternalToken(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(auth.HeaderInternalToken) != "tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized","message":"Valid internal service token required"}`))
			return
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","running":true,"packets":[]}`))
	}))
	defer worker.Close()
	t.Setenv("WORKER_URL", worker.URL)
	t.Setenv("INTERNAL_API_TOKEN", "tok-123")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if stats := fetchWorkerStats(ctx, "snmp-stats"); stats == nil || stats["running"] != true {
		t.Fatalf("dinleyici durumu alınamadı (belirteç gönderilmiyor olabilir): %v", stats)
	}

	gm := &GuardiumManager{}
	rec := httptest.NewRecorder()
	gm.SNMPRawPacketsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/snmp/raw-packets?limit=7", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ham paketler: HTTP %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	gm.SNMPTestHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/snmp/test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("örnek trap: HTTP %d %s", rec.Code, rec.Body.String())
	}
	notifyWorkerSNMPReload()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		joined := strings.Join(seen, "|")
		mu.Unlock()
		if strings.Contains(joined, "POST /api/v1/worker/snmp-reload") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	mu.Lock()
	joined := strings.Join(seen, "|")
	mu.Unlock()
	for _, want := range []string{"GET /api/v1/worker/snmp-stats", "GET /api/v1/worker/snmp-raw-packets?limit=7", "POST /api/v1/worker/snmp-test", "POST /api/v1/worker/snmp-reload"} {
		if !strings.Contains(joined, want) {
			t.Errorf("worker %q isteğini almadı; gelenler: %s", want, joined)
		}
	}
}

func TestSNMPWorkerCallsReportAMissingWorkerURL(t *testing.T) {
	t.Setenv("WORKER_URL", "")
	gm := &GuardiumManager{}
	rec := httptest.NewRecorder()
	gm.SNMPRawPacketsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/snmp/raw-packets", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("WORKER_URL yokken 502 beklenirdi, %d geldi", rec.Code)
	}
}
