// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

func healthTestSettings(t *testing.T, cliPasswordEnc string) *GuardiumFullSettings {
	t.Helper()
	token, err := encryptPassword("health-test-token")
	if err != nil {
		t.Fatal(err)
	}
	return &GuardiumFullSettings{
		CmIP:           "192.0.2.10",
		CliUsername:    "cli",
		CliPasswordEnc: cliPasswordEnc,
		Status:         GuardiumStatusConnected,
		APITokenEnc:    token,
	}
}

func healthAdminRequest(method, body string) *http.Request {
	req := httptest.NewRequest(method, "/api/v1/guardium/health/engine-config", bytes.NewBufferString(body))
	return req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "health-admin", Role: auth.RoleAdmin}))
}

func TestGuardiumEngineConfigRequiresTransientCLIPasswordBeforeUpdate(t *testing.T) {
	gm := NewGuardiumManager(nil)
	setting := healthTestSettings(t, "")
	gm.healthSettingsLookup = func(_ context.Context, cmIP string) (*GuardiumFullSettings, error) {
		if cmIP != setting.CmIP {
			return nil, fmt.Errorf("unexpected CM %s", cmIP)
		}
		return setting, nil
	}
	restCalled := false
	gm.healthRESTCall = func(_ context.Context, _, _, _, _ string, _ []byte) ([]byte, int, error) {
		restCalled = true
		return nil, 0, nil
	}

	w := httptest.NewRecorder()
	gm.GuardiumEngineConfigHandler(w, healthAdminRequest(http.MethodPost, `{"cm_ip":"192.0.2.10","enable":true}`))
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusConflict, w.Body.String())
	}
	if restCalled {
		t.Fatal("engine configuration was changed before the action-only CLI password was supplied")
	}
	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if response["requires_cli_password"] != true || response["status"] != "cli_password_required" {
		t.Fatalf("unexpected password response: %#v", response)
	}
}

func TestGuardiumEngineConfigUpdatesBothDirectionsAndRestartsCollectorsSequentially(t *testing.T) {
	for _, enable := range []bool{true, false} {
		t.Run(fmt.Sprintf("enable=%t", enable), func(t *testing.T) {
			gm := NewGuardiumManager(nil)
			setting := healthTestSettings(t, "")
			gm.healthSettingsLookup = func(_ context.Context, cmIP string) (*GuardiumFullSettings, error) {
				if cmIP != setting.CmIP {
					return nil, fmt.Errorf("unexpected CM %s", cmIP)
				}
				return setting, nil
			}

			var endpoints []string
			gm.healthRESTCall = func(_ context.Context, _, _, endpoint, method string, body []byte) ([]byte, int, error) {
				endpoints = append(endpoints, method+" "+endpoint)
				switch {
				case endpoint == "/restAPI/managed_units?verbose=1" && method == http.MethodGet:
					return []byte(`[{"Type":"collector","Unit Host":"collector-b","IP":"192.0.2.22","online":true},{"Type":"collector","Unit Host":"collector-a","IP":"192.0.2.21","online":true}]`), http.StatusOK, nil
				case endpoint == "/restAPI/engine_config" && method == http.MethodPut:
					var payload map[string]interface{}
					if err := json.Unmarshal(body, &payload); err != nil {
						t.Fatal(err)
					}
					if payload["api_target_host"] != "all_managed" || payload["logRecords"] != enable || payload["inspectData"] != enable {
						t.Fatalf("unexpected update payload: %#v", payload)
					}
					return []byte(`{"status":"ok"}`), http.StatusOK, nil
				default:
					return nil, http.StatusNotFound, fmt.Errorf("unexpected REST call %s %s", method, endpoint)
				}
			}

			var sshHosts []string
			var sshMu sync.Mutex
			sshInFlight := 0
			gm.healthSSHCommand = func(host, username, password, command string) (string, error) {
				if username != "cli" || password != "action-only-password" || command != "restart inspection-core" {
					t.Fatal("CLI command did not use the expected transient credentials and command")
				}
				sshMu.Lock()
				sshInFlight++
				if sshInFlight != 1 {
					sshMu.Unlock()
					t.Fatal("collector restart calls must be serial")
				}
				sshHosts = append(sshHosts, host)
				sshInFlight--
				sshMu.Unlock()
				return "ok", nil
			}

			body := fmt.Sprintf(`{"cm_ip":"192.0.2.10","enable":%t,"cli_password":"action-only-password"}`, enable)
			w := httptest.NewRecorder()
			gm.GuardiumEngineConfigHandler(w, healthAdminRequest(http.MethodPost, body))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
			}
			if want := []string{"GET /restAPI/managed_units?verbose=1", "PUT /restAPI/engine_config"}; !reflect.DeepEqual(endpoints, want) {
				t.Fatalf("REST calls = %#v, want %#v", endpoints, want)
			}
			if want := []string{"192.0.2.21", "192.0.2.22"}; !reflect.DeepEqual(sshHosts, want) {
				t.Fatalf("CLI restart order = %#v, want %#v", sshHosts, want)
			}
			if setting.CliPasswordEnc != "" {
				t.Fatal("action-only CLI password was persisted")
			}
		})
	}
}

func TestGuardiumEngineConfigUsesSavedCLIPassword(t *testing.T) {
	storedPassword, err := encryptPassword("stored-cli-password")
	if err != nil {
		t.Fatal(err)
	}
	gm := NewGuardiumManager(nil)
	setting := healthTestSettings(t, storedPassword)
	gm.healthSettingsLookup = func(_ context.Context, _ string) (*GuardiumFullSettings, error) { return setting, nil }
	gm.healthRESTCall = func(_ context.Context, _, _, endpoint, method string, _ []byte) ([]byte, int, error) {
		switch endpoint + " " + method {
		case "/restAPI/managed_units?verbose=1 GET":
			return []byte(`[{"Type":"collector","Unit Host":"collector-a","IP":"192.0.2.21","online":true}]`), http.StatusOK, nil
		case "/restAPI/engine_config PUT":
			return []byte(`{"status":"ok"}`), http.StatusOK, nil
		default:
			return nil, http.StatusNotFound, fmt.Errorf("unexpected REST call %s %s", method, endpoint)
		}
	}
	gm.healthSSHCommand = func(_ string, username, password, command string) (string, error) {
		if username != "cli" || password != "stored-cli-password" || command != "restart inspection-core" {
			t.Fatalf("stored CLI credentials were not used: username=%q password=%q command=%q", username, password, command)
		}
		return "ok", nil
	}

	w := httptest.NewRecorder()
	gm.GuardiumEngineConfigHandler(w, healthAdminRequest(http.MethodPost, `{"cm_ip":"192.0.2.10","enable":true}`))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
}

func TestCollectCMHealthUsesOnlyAlerterAndEngineEndpoints(t *testing.T) {
	gm := NewGuardiumManager(nil)
	setting := healthTestSettings(t, "")
	var endpoints []string
	alerterHosts := map[string]bool{}
	var callsMu sync.Mutex
	gm.healthRESTCall = func(_ context.Context, host, _, endpoint, method string, _ []byte) ([]byte, int, error) {
		callsMu.Lock()
		endpoints = append(endpoints, method+" "+endpoint)
		if endpoint == "/restAPI/alerter" {
			alerterHosts[host] = true
		}
		callsMu.Unlock()
		switch {
		case endpoint == "/restAPI/alerter_settings":
			return []byte(`{"enabled":true}`), http.StatusOK, nil
		case endpoint == "/restAPI/alerter_snmp":
			return []byte(`{"version":"v2c"}`), http.StatusOK, nil
		case endpoint == "/restAPI/alerter_smtp":
			return []byte(`{"host":"mail.example.test","port":2525}`), http.StatusOK, nil
		case endpoint == "/restAPI/alerter":
			return []byte(`{"status":"running"}`), http.StatusOK, nil
		case endpoint == "/restAPI/managed_units?verbose=1":
			return []byte(`[{"Type":"Collector","Unit Host":"collector-1","IP":"192.0.2.31","online":true}]`), http.StatusOK, nil
		case endpoint == "/restAPI/engine_config":
			if host != "192.0.2.31" {
				t.Fatalf("engine config must be read directly from collector IP, got host %q", host)
			}
			return []byte(`{"logRecords":true,"inspectData":false}`), http.StatusOK, nil
		default:
			return nil, http.StatusNotFound, fmt.Errorf("unexpected endpoint %s", endpoint)
		}
	}

	collectors, alerters, _ := gm.collectCMHealthDetailed(context.Background(), *setting)
	if len(alerters) != 2 || alerters[0].Host != "192.0.2.10" || alerters[1].Host != "collector-1" {
		t.Fatalf("expected an alerter record per appliance, got %#v", alerters)
	}
	if !alerterHosts["192.0.2.10"] || !alerterHosts["192.0.2.31"] {
		t.Fatalf("alerter endpoints must be called directly on each appliance: %#v", alerterHosts)
	}
	for _, alerter := range alerters {
		if alerter.Status != "healthy" {
			t.Fatalf("alerter status = %q, want healthy (%s)", alerter.Status, alerter.Error)
		}
	}
	if len(collectors) != 1 || collectors[0].LogRecords.State != "enabled" || collectors[0].InspectData.State != "disabled" {
		t.Fatalf("unexpected collector health: %#v", collectors)
	}
	for _, endpoint := range endpoints {
		if strings.Contains(strings.ToLower(endpoint), "/stap") {
			t.Fatalf("alerter health must not request S-TAP status: %s", endpoint)
		}
	}
}

func TestGuardiumHealthHandlerServesCachedSnapshotWithoutApplianceCalls(t *testing.T) {
	gm := NewGuardiumManager(nil)
	gm.healthRESTCall = func(context.Context, string, string, string, string, []byte) ([]byte, int, error) {
		t.Fatal("page refresh must serve the cached snapshot without calling Guardium")
		return nil, http.StatusInternalServerError, nil
	}
	gm.healthSnapshot = &GuardiumHealthResponse{
		CollectedAt: time.Now().UTC(),
		BufferUsageHistory: []GuardiumBufferUsageHistory{
			{CMIP: "192.0.2.10", CollectorHost: "c1"},
			{CMIP: "192.0.2.10", CollectorHost: "c2"},
		},
	}
	gm.healthSnapshotAt = time.Now().UTC()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/guardium/health?history_limit=1", nil)
	res := httptest.NewRecorder()
	gm.GuardiumHealthHandler(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
	}
	var got GuardiumHealthResponse
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.BufferUsageHistory) != 1 {
		t.Fatalf("history length=%d, want response capped to requested 1", len(got.BufferUsageHistory))
	}
}

func TestCollectCMHealthKeepsAlerterUnknownOnHTTP404(t *testing.T) {
	gm := NewGuardiumManager(nil)
	setting := healthTestSettings(t, "")
	gm.healthRESTCall = func(_ context.Context, _, _, endpoint, _ string, _ []byte) ([]byte, int, error) {
		switch {
		case endpoint == "/restAPI/alerter_settings", endpoint == "/restAPI/alerter_snmp", endpoint == "/restAPI/alerter_smtp", endpoint == "/restAPI/alerter":
			return []byte("<html>not found</html>"), http.StatusNotFound, nil
		case endpoint == "/restAPI/managed_units?verbose=1":
			return []byte(`[{"Type":"collector","Unit Host":"collector-1","IP":"192.0.2.31","online":true}]`), http.StatusOK, nil
		case endpoint == "/restAPI/engine_config":
			return []byte(`{"logRecords":true,"inspectData":true}`), http.StatusOK, nil
		default:
			return nil, http.StatusNotFound, fmt.Errorf("unexpected endpoint %s", endpoint)
		}
	}

	_, alerters, _ := gm.collectCMHealthDetailed(context.Background(), *setting)
	if len(alerters) == 0 || alerters[0].Status != "unknown" {
		t.Fatalf("unexpected unsupported alerter result: %#v", alerters)
	}
}

func TestEngineConfigToggleReadsGuardiumListEngineConfigMessage(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		message     string
		logRecords  string
		inspectData string
	}{
		{
			name:        "enabled",
			message:     `collector ID=0 Log Records Affected ON Inspect Returned Data ON`,
			logRecords:  "enabled",
			inspectData: "enabled",
		},
		{
			name:        "disabled",
			message:     `collector ID=0 Log Records Affected OFF Inspect Returned Data OFF`,
			logRecords:  "disabled",
			inspectData: "disabled",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			data, err := json.Marshal(map[string]string{"Message": testCase.message})
			if err != nil {
				t.Fatal(err)
			}
			if got := engineConfigToggle(data, "logRecords", "log_records"); got.State != testCase.logRecords || !got.Known {
				t.Fatalf("logRecords = %#v, want %s", got, testCase.logRecords)
			}
			if got := engineConfigToggle(data, "inspectData", "inspect_data"); got.State != testCase.inspectData || !got.Known {
				t.Fatalf("inspectData = %#v, want %s", got, testCase.inspectData)
			}
		})
	}
}

func TestSafeAlerterPayloadRedactsSecretsInsideGuardiumMessage(t *testing.T) {
	got := string(safeAlerterPayload([]byte(`{"ID":"0","Message":"{\"hostName\":\"192.0.2.1\",\"Snmp Authentication password\":\"private\",\"Snmp encryption password\":\"private-too\"}"}`)))
	if strings.Contains(got, "private") || !strings.Contains(got, "[redacted]") || !strings.Contains(got, "192.0.2.1") {
		t.Fatalf("SNMP response wasn't safely redacted: %s", got)
	}
}

func TestNormalizeBufferUsageRowPreservesTheReportContract(t *testing.T) {
	sample := normalizeBufferUsageRow("192.0.2.10", "collector-1", map[string]interface{}{
		"timestamp":          "2026-09-23 10:00:00",
		"% CPU Sniffer":      42.5,
		"free_buffer_space":  "8192",
		"A Future IBM Field": "preserved",
	})
	if sample.Status != "success" || sample.ReportAt != "2026-09-23 10:00:00" {
		t.Fatalf("unexpected normalized sample: %#v", sample)
	}
	if sample.Fields["Free Buffer Space"] != "8192" || sample.Fields["% CPU Sniffer"] != "42.5" {
		t.Fatalf("expected canonical Buffer Usage fields, got %#v", sample.Fields)
	}
	if sample.Fields["A Future IBM Field"] != "preserved" {
		t.Fatal("unknown future report fields must remain in the persisted JSON")
	}
	for _, column := range bufferUsageColumns {
		if _, ok := sample.Fields[column]; !ok {
			t.Fatalf("report contract field %q was dropped", column)
		}
	}
}

func TestGuardiumHealthLeasePreventsOverlappingBufferCollection(t *testing.T) {
	gm := NewGuardiumManager(nil)
	acquire := func(owner string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/guardium-health/lease", strings.NewReader(fmt.Sprintf(`{"owner":%q,"ttl_seconds":540}`, owner)))
		gm.GuardiumHealthLeaseHandler(w, req)
		return w
	}

	first := acquire("worker-one")
	if first.Code != http.StatusOK {
		t.Fatalf("first lease status = %d: %s", first.Code, first.Body.String())
	}
	var firstResponse struct {
		LeaseID string `json:"lease_id"`
	}
	if err := json.NewDecoder(first.Body).Decode(&firstResponse); err != nil || firstResponse.LeaseID == "" {
		t.Fatalf("first lease response invalid: %v, %q", err, first.Body.String())
	}
	if second := acquire("worker-two"); second.Code != http.StatusConflict {
		t.Fatalf("second concurrent lease status = %d, want 409: %s", second.Code, second.Body.String())
	}

	release := httptest.NewRecorder()
	releaseReq := httptest.NewRequest(http.MethodDelete, "/api/v1/internal/guardium-health/lease", strings.NewReader(fmt.Sprintf(`{"lease_id":%q}`, firstResponse.LeaseID)))
	gm.GuardiumHealthLeaseHandler(release, releaseReq)
	if release.Code != http.StatusOK {
		t.Fatalf("release status = %d: %s", release.Code, release.Body.String())
	}
	if third := acquire("worker-two"); third.Code != http.StatusOK {
		t.Fatalf("lease after release status = %d: %s", third.Code, third.Body.String())
	}
}

func TestRecentBufferUsageHistoryKeepsNewestSamples(t *testing.T) {
	samples := []GuardiumBufferUsageHistory{
		{CollectorHost: "old"}, {CollectorHost: "middle"}, {CollectorHost: "latest"},
	}
	got := recentBufferUsageHistory(samples, 2)
	if len(got) != 2 || got[0].CollectorHost != "middle" || got[1].CollectorHost != "latest" {
		t.Fatalf("recent history = %#v", got)
	}
}
