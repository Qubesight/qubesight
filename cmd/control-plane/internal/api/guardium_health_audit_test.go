// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

// SEC-02 #15: changing the Inspection Engine setting (including turning off monitoring at its source) leaves a detailed self-audit record:
// who, which CM, the requested values, the result per collector. The general record is turned off for the same request (no double record); the password does not enter the record.
func TestGuardiumEngineConfigWritesExplicitSelfAudit(t *testing.T) {
	var mu sync.Mutex
	var events []auth.Event
	auth.SetAuditSink(func(_ context.Context, e auth.Event) { mu.Lock(); events = append(events, e); mu.Unlock() })
	t.Cleanup(func() { auth.SetAuditSink(nil) })

	for _, putFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("put_fails=%t", putFails), func(t *testing.T) {
			mu.Lock()
			events = nil
			mu.Unlock()
			gm := NewGuardiumManager(nil)
			setting := healthTestSettings(t, "")
			gm.healthSettingsLookup = func(_ context.Context, _ string) (*GuardiumFullSettings, error) { return setting, nil }
			gm.healthRESTCall = func(_ context.Context, _, _, endpoint, method string, _ []byte) ([]byte, int, error) {
				switch endpoint + " " + method {
				case "/restAPI/managed_units?verbose=1 GET":
					return []byte(`[{"Type":"collector","Unit Host":"collector-a","IP":"192.0.2.21","online":true}]`), http.StatusOK, nil
				case "/restAPI/engine_config PUT":
					if putFails {
						return []byte(`{"error":"denied"}`), http.StatusForbidden, nil
					}
					return []byte(`{"status":"ok"}`), http.StatusOK, nil
				}
				return nil, http.StatusNotFound, fmt.Errorf("unexpected REST call %s %s", method, endpoint)
			}
			gm.healthSSHCommand = func(_, _, _, _ string) (string, error) { return "ok", nil }

			req := healthAdminRequest(http.MethodPost, `{"cm_ip":"192.0.2.10","enable":false,"cli_password":"action-only-password"}`)
			req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
			w := httptest.NewRecorder()
			gm.GuardiumEngineConfigHandler(w, req)

			mu.Lock()
			got := append([]auth.Event(nil), events...)
			mu.Unlock()
			if len(got) != 1 {
				t.Fatalf("want exactly one explicit audit event, got %d (%d %s)", len(got), w.Code, w.Body.String())
			}
			e := got[0]
			wantOutcome, wantStatus := "success", http.StatusOK
			if putFails {
				wantOutcome, wantStatus = "failure", http.StatusBadGateway
			}
			if w.Code != wantStatus || e.Action != "guardium_engine_config" || e.Category != AuditCatConfig || e.Outcome != wantOutcome || e.Severity != "high" ||
				e.Actor != "health-admin" || e.TargetID != "192.0.2.10" || e.Status != wantStatus || e.Path != "/api/v1/guardium/health/engine-config" {
				t.Fatalf("audit event: %+v (response %d)", e, w.Code)
			}
			if e.Details["log_records"] != false || e.Details["inspect_data"] != false || e.Details["cm_ip"] != "192.0.2.10" {
				t.Fatalf("the requested values must be recorded: %+v", e.Details)
			}
			if !putFails {
				if rs, ok := e.Details["results"].([]map[string]any); !ok || len(rs) != 1 || rs[0]["collector_ip"] != "192.0.2.21" || rs[0]["restart_status"] != "restarted" {
					t.Fatalf("per-collector results must be recorded: %+v", e.Details["results"])
				}
			}
			if strings.Contains(fmt.Sprint(e.Details), "action-only-password") {
				t.Fatal("the CLI password leaked into the audit details")
			}
			if !auth.RequestAuditSuppressed(req) {
				t.Fatal("the generic record must be off for a request that wrote its own")
			}
		})
	}
}

// A request rejected early (e.g. no CLI password) does not touch the device: no detailed record is written, the general hook records it.
func TestGuardiumEngineConfigRefusedEarlyLeavesTheGenericRecord(t *testing.T) {
	var mu sync.Mutex
	var events []auth.Event
	auth.SetAuditSink(func(_ context.Context, e auth.Event) { mu.Lock(); events = append(events, e); mu.Unlock() })
	t.Cleanup(func() { auth.SetAuditSink(nil) })
	gm := NewGuardiumManager(nil)
	setting := healthTestSettings(t, "")
	gm.healthSettingsLookup = func(_ context.Context, _ string) (*GuardiumFullSettings, error) { return setting, nil }
	req := healthAdminRequest(http.MethodPost, `{"cm_ip":"192.0.2.10","enable":false}`)
	req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
	w := httptest.NewRecorder()
	gm.GuardiumEngineConfigHandler(w, req)
	mu.Lock()
	n := len(events)
	mu.Unlock()
	if w.Code != http.StatusConflict || n != 0 || auth.RequestAuditSuppressed(req) {
		t.Fatalf("refused early: code=%d explicit=%d suppressed=%t", w.Code, n, auth.RequestAuditSuppressed(req))
	}
}
