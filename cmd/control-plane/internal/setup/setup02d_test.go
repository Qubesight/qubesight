// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type setup02dProbeFixture struct {
	server   *SetupServer
	endpoint string
	port     int
	close    func()
}

func setup02dExternalProbeFixture(t *testing.T, envName string) (setup02dProbeFixture, bool) {
	t.Helper()
	address := strings.TrimSpace(os.Getenv(envName))
	if address == "" {
		return setup02dProbeFixture{}, false
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil || host == "" {
		t.Fatalf("%s must be a host:port address, got %q", envName, address)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		t.Fatalf("%s must contain a valid TCP port, got %q", envName, portText)
	}
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return setup02dProbeFixture{
		server:   server,
		endpoint: host,
		port:     port,
		close:    func() {},
	}, true
}

func setup02dProbeFixtureFor(t *testing.T, acceptsHTTP bool) setup02dProbeFixture {
	t.Helper()
	externalEnv := "SETUP02D_TCP_ONLY_FIXTURE"
	if acceptsHTTP {
		externalEnv = "SETUP02D_HTTP_PING_FIXTURE"
	}
	if fixture, ok := setup02dExternalProbeFixture(t, externalEnv); ok {
		return fixture
	}

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err == nil {
		port := listener.Addr().(*net.TCPAddr).Port
		if acceptsHTTP {
			fixture := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ping" {
					t.Errorf("probe path = %q, want /ping", r.URL.Path)
				}
				w.WriteHeader(http.StatusOK)
			})}
			go func() { _ = fixture.Serve(listener) }()
			server, serverErr := NewSetupServer("", "", t.TempDir(), nil)
			if serverErr != nil {
				t.Fatal(serverErr)
			}
			return setup02dProbeFixture{server: server, endpoint: "127.0.0.1", port: port, close: func() { _ = fixture.Close() }}
		}
		accepted := make(chan struct{})
		go func() {
			conn, acceptErr := listener.Accept()
			if acceptErr == nil {
				_ = conn.Close()
			}
			close(accepted)
		}()
		server, serverErr := NewSetupServer("", "", t.TempDir(), nil)
		if serverErr != nil {
			t.Fatal(serverErr)
		}
		return setup02dProbeFixture{server: server, endpoint: "127.0.0.1", port: port, close: func() { <-accepted; _ = listener.Close() }}
	}
	t.Fatalf("real loopback fixture unavailable: %v; provide %s as host:port only when a real fixture is available", err, externalEnv)
	return setup02dProbeFixture{}
}

func probeDBForTest(t *testing.T, server *SetupServer, router http.Handler, endpoint string, port int) map[string]interface{} {
	t.Helper()
	body, err := json.Marshal(map[string]interface{}{"endpoint": endpoint, "port": port})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/plan/probe-db", bytes.NewReader(body))
	request.AddCookie(issueSetupSession(t, server, router))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("probe status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func TestSETUP02D_ProbeDBRejectsTCPOnlyListener(t *testing.T) {
	fixture := setup02dProbeFixtureFor(t, false)
	defer fixture.close()
	payload := probeDBForTest(t, fixture.server, fixture.server.Router(), fixture.endpoint, fixture.port)
	if payload["connected"] != false {
		t.Fatalf("TCP-only listener must be rejected, got %v", payload["connected"])
	}
}

func TestSETUP02D_ProbeDBAcceptsHTTPPing200(t *testing.T) {
	fixture := setup02dProbeFixtureFor(t, true)
	defer fixture.close()
	payload := probeDBForTest(t, fixture.server, fixture.server.Router(), fixture.endpoint, fixture.port)
	if payload["connected"] != true {
		t.Fatalf("HTTP /ping 200 must be accepted, got %v", payload["connected"])
	}
}

func TestSETUP02D_StatusRestoresOnlyRedactedPlan(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)
	plan := DefaultDetailedSetupPlan()
	plan.AdminUser = "setup-admin"
	plan.AdminPassword = "StrongAdmin!2026"
	plan.ClickHouse.Password = "ClickHouseSecret!2026"
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	previewRequest := httptest.NewRequest(http.MethodPost, "/api/plan/preview", bytes.NewReader(body))
	previewRequest.AddCookie(cookie)
	preview := httptest.NewRecorder()
	router.ServeHTTP(preview, previewRequest)
	if preview.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body = %s", preview.Code, preview.Body.String())
	}

	statusRequest := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	statusRequest.AddCookie(cookie)
	status := httptest.NewRecorder()
	router.ServeHTTP(status, statusRequest)
	if status.Code != http.StatusOK {
		t.Fatalf("status code = %d, body = %s", status.Code, status.Body.String())
	}
	statusText := status.Body.String()
	if strings.Contains(statusText, "StrongAdmin!2026") || strings.Contains(statusText, "ClickHouseSecret!2026") {
		t.Fatal("status response leaked a credential")
	}
	var response struct {
		State       string                 `json:"state"`
		PlanPreview map[string]interface{} `json:"plan_preview"`
		Progress    map[string]interface{} `json:"progress"`
	}
	if err := json.Unmarshal(status.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.State != "plan_validated" {
		t.Fatalf("state = %q, want plan_validated", response.State)
	}
	if response.PlanPreview["admin_password"] != "********" {
		t.Fatalf("admin password preview = %v, want mask", response.PlanPreview["admin_password"])
	}
	clickhouse, ok := response.PlanPreview["clickhouse"].(map[string]interface{})
	if !ok || clickhouse["password"] != "********" {
		t.Fatalf("clickhouse password preview was not masked: %#v", response.PlanPreview["clickhouse"])
	}
	if response.Progress["status"] != string(StatusIdle) {
		t.Fatalf("progress status = %v, want idle", response.Progress["status"])
	}

	// A refresh uses /api/status rather than /api/plan/progress. Keep a
	// redacted event in the executor snapshot and prove that status carries it
	// through without exposing either credential.
	server.Executor.mu.Lock()
	server.Executor.currentStep = "validate_environment"
	server.Executor.percent = 15
	server.Executor.appendEventLocked("validate_environment", "done", `validated password="ClickHouseSecret!2026"`, 15)
	server.Executor.mu.Unlock()

	statusAfterEventRequest := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	statusAfterEventRequest.AddCookie(cookie)
	statusAfterEvent := httptest.NewRecorder()
	router.ServeHTTP(statusAfterEvent, statusAfterEventRequest)
	if statusAfterEvent.Code != http.StatusOK {
		t.Fatalf("status with progress event code = %d, body = %s", statusAfterEvent.Code, statusAfterEvent.Body.String())
	}
	var eventResponse struct {
		Progress struct {
			Events []JournalEvent `json:"events"`
		} `json:"progress"`
	}
	if err := json.Unmarshal(statusAfterEvent.Body.Bytes(), &eventResponse); err != nil {
		t.Fatal(err)
	}
	if len(eventResponse.Progress.Events) != 1 || eventResponse.Progress.Events[0].Message != `validated password="[REDACTED]"` {
		t.Fatalf("status did not preserve the redacted progress event: %#v", eventResponse.Progress.Events)
	}
}

func TestSETUP02D_ExistingClickHousePreviewRedactsCredentials(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)
	plan := DefaultDetailedSetupPlan()
	plan.AdminUser = "setup-admin"
	plan.AdminPassword = "StrongAdmin!2026"
	plan.ClickHouse.Mode = ClickHouseExisting
	plan.ClickHouse.Endpoint = "clickhouse.internal"
	plan.ClickHouse.Database = "audit"
	plan.ClickHouse.Username = "qubesight"
	plan.ClickHouse.Password = "ExistingClickHouse!2026"
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/plan/preview", bytes.NewReader(body))
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("existing ClickHouse preview status = %d, body = %s", response.Code, response.Body.String())
	}

	previewText := response.Body.String()
	if strings.Contains(previewText, "StrongAdmin!2026") || strings.Contains(previewText, "ExistingClickHouse!2026") {
		t.Fatalf("existing ClickHouse preview leaked a credential: %s", previewText)
	}
	var payload struct {
		Preview map[string]interface{} `json:"preview"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	clickhouse, ok := payload.Preview["clickhouse"].(map[string]interface{})
	if !ok {
		t.Fatalf("preview clickhouse object missing: %#v", payload.Preview)
	}
	if clickhouse["mode"] != string(ClickHouseExisting) || clickhouse["password"] != "********" {
		t.Fatalf("existing ClickHouse preview was not preserved/redacted: %#v", clickhouse)
	}
}

func TestSETUP02D_PreviewRejectsLockedSetup(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "StrongAdmin!2026"
	plan.ClickHouse.Password = "ClickHouseSecret!2026"
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	lockRequest := httptest.NewRequest(http.MethodPost, "/api/setup/lock", nil)
	lockRequest.AddCookie(cookie)
	lockResponse := httptest.NewRecorder()
	router.ServeHTTP(lockResponse, lockRequest)
	if lockResponse.Code != http.StatusOK {
		t.Fatalf("lock status = %d, body = %s", lockResponse.Code, lockResponse.Body.String())
	}

	previewRequest := httptest.NewRequest(http.MethodPost, "/api/plan/preview", bytes.NewReader(body))
	previewRequest.AddCookie(cookie)
	previewResponse := httptest.NewRecorder()
	router.ServeHTTP(previewResponse, previewRequest)
	if previewResponse.Code != http.StatusLocked {
		t.Fatalf("locked preview status = %d, body = %s", previewResponse.Code, previewResponse.Body.String())
	}
	if strings.Contains(previewResponse.Body.String(), "StrongAdmin!2026") || strings.Contains(previewResponse.Body.String(), "ClickHouseSecret!2026") {
		t.Fatal("locked preview response leaked a credential")
	}
	server.mu.RLock()
	deferredPlan := server.validatedPlan
	server.mu.RUnlock()
	if deferredPlan != nil {
		t.Fatal("locked preview must not retain a validated plan")
	}
}

func TestSETUP02D_ResumeRejectsHTTPSetupLock(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)

	lockRequest := httptest.NewRequest(http.MethodPost, "/api/setup/lock", nil)
	lockRequest.AddCookie(cookie)
	lockResponse := httptest.NewRecorder()
	router.ServeHTTP(lockResponse, lockRequest)
	if lockResponse.Code != http.StatusOK {
		t.Fatalf("lock status = %d, body = %s", lockResponse.Code, lockResponse.Body.String())
	}

	resumeRequest := httptest.NewRequest(http.MethodPost, "/api/plan/resume", nil)
	resumeRequest.AddCookie(cookie)
	resumeResponse := httptest.NewRecorder()
	router.ServeHTTP(resumeResponse, resumeRequest)
	if resumeResponse.Code != http.StatusLocked {
		t.Fatalf("resume after HTTP setup lock status = %d, want %d, body = %s", resumeResponse.Code, http.StatusLocked, resumeResponse.Body.String())
	}
	if !strings.Contains(resumeResponse.Body.String(), `"error":"setup_locked"`) {
		t.Fatalf("resume after HTTP setup lock did not return locked error: %s", resumeResponse.Body.String())
	}
}

func TestSETUP02D_PreviewPreservesFormResourceValues(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "StrongAdmin!2026"
	plan.Resources.ControlPlaneCPU = "500m"
	plan.Resources.ControlPlaneMemory = "3Gi"
	plan.Resources.WorkerCPU = "4"
	plan.Resources.WorkerMemory = "8Gi"
	plan.Resources.MetadataDBStorageSize = "50Gi"
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/plan/preview", bytes.NewReader(body))
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("resource preview status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload struct {
		Preview map[string]interface{} `json:"preview"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	resources, ok := payload.Preview["resources"].(map[string]interface{})
	if !ok {
		t.Fatalf("preview resources missing: %#v", payload.Preview)
	}
	for key, want := range map[string]string{
		"control_plane_cpu":    "500m",
		"control_plane_memory": "3Gi",
		"worker_cpu":           "4",
		"worker_memory":        "8Gi",
		"metadata_db_storage":  "50Gi",
	} {
		if resources[key] != want {
			t.Fatalf("preview resource %s = %v, want %s", key, resources[key], want)
		}
	}
}

func TestSETUP02D_StatusSnapshotConcurrentWithCredentialZeroization(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "StrongAdmin!2026"
	plan.ClickHouse.Password = "ClickHouseSecret!2026"
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}

	// Model the apply hand-off: executor receives an owned clone, while the
	// server-side plan is immediately scrubbed after the lease is acquired.
	server.mu.Lock()
	server.validatedPlan = plan
	if err := server.Executor.AcquireLease(plan, "race-test"); err != nil {
		server.mu.Unlock()
		t.Fatal(err)
	}
	plan.ZeroizeCredentials()
	server.mu.Unlock()

	var wg sync.WaitGroup
	errors := make(chan error, 64)
	start := make(chan struct{})
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			request := httptest.NewRequest(http.MethodGet, "/api/status", nil)
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				errors <- fmt.Errorf("status code = %d", response.Code)
			}
			if strings.Contains(response.Body.String(), "ClickHouseSecret!2026") {
				errors <- fmt.Errorf("status response leaked ClickHouse credential")
			}
		}()
	}
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			server.Executor.zeroizePlanCredentials()
		}()
	}
	close(start)
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
}

func TestSETUP02D_PreviewApplyHandlerRace(t *testing.T) {
	t.Setenv("ALLOW_TEST_OS", "1")
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "StrongAdmin!2026"
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	previewRequest := httptest.NewRequest(http.MethodPost, "/api/plan/preview", bytes.NewReader(body))
	previewRequest.AddCookie(cookie)
	previewResponse := httptest.NewRecorder()
	router.ServeHTTP(previewResponse, previewRequest)
	if previewResponse.Code != http.StatusOK {
		t.Fatalf("initial preview status = %d, body = %s", previewResponse.Code, previewResponse.Body.String())
	}

	var wg sync.WaitGroup
	errorsCh := make(chan error, 64)
	start := make(chan struct{})
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			request := httptest.NewRequest(http.MethodPost, "/api/plan/preview", bytes.NewReader(body))
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK && response.Code != http.StatusLocked {
				errorsCh <- fmt.Errorf("preview status = %d", response.Code)
			}
		}()
	}
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			request := httptest.NewRequest(http.MethodPost, "/api/plan/apply", nil)
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK && response.Code != http.StatusConflict && response.Code != http.StatusLocked && response.Code != http.StatusBadRequest {
				errorsCh <- fmt.Errorf("apply status = %d, body = %s", response.Code, response.Body.String())
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Error(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, _, _, _, _ := server.Executor.Snapshot()
		if status != StatusRunning {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("setup execution did not finish after concurrent preview/apply requests")
}

func TestSETUP02D_ProgressAndLockHandlerRace(t *testing.T) {
	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	cookie := issueSetupSession(t, server, router)

	var wg sync.WaitGroup
	errorsCh := make(chan error, 128)
	start := make(chan struct{})
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			request := httptest.NewRequest(http.MethodGet, "/api/plan/progress", nil)
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				errorsCh <- fmt.Errorf("progress status = %d, body = %s", response.Code, response.Body.String())
			}
		}()
	}
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			request := httptest.NewRequest(http.MethodPost, "/api/setup/lock", nil)
			request.AddCookie(cookie)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				errorsCh <- fmt.Errorf("lock status = %d, body = %s", response.Code, response.Body.String())
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Error(err)
	}

	server.mu.RLock()
	locked := server.isLocked
	server.mu.RUnlock()
	if !locked {
		t.Fatal("concurrent lock requests did not leave setup locked")
	}
}
