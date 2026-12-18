// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSetupServer_UnauthenticatedRejection(t *testing.T) {
	srv, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("failed to create setup server: %v", err)
	}

	router := srv.Router()

	// 1. Healthz should succeed without auth
	reqHealth := httptest.NewRequest("GET", "/healthz", nil)
	wHealth := httptest.NewRecorder()
	router.ServeHTTP(wHealth, reqHealth)
	if wHealth.Code != http.StatusOK {
		t.Fatalf("expected /healthz to return 200, got %d", wHealth.Code)
	}

	// 2. Index HTML page should succeed without auth (renders bootstrap UI)
	reqIndex := httptest.NewRequest("GET", "/", nil)
	wIndex := httptest.NewRecorder()
	router.ServeHTTP(wIndex, reqIndex)
	if wIndex.Code != http.StatusOK {
		t.Fatalf("expected / to return 200, got %d", wIndex.Code)
	}
	if !bytes.Contains(wIndex.Body.Bytes(), []byte("Qubesight Enterprise")) {
		t.Fatal("expected index HTML to contain brand title")
	}

	// 3. API endpoint without token should return 401 Unauthorized
	reqPreflight := httptest.NewRequest("GET", "/api/preflight", nil)
	wPreflight := httptest.NewRecorder()
	router.ServeHTTP(wPreflight, reqPreflight)
	if wPreflight.Code != http.StatusUnauthorized {
		t.Fatalf("expected /api/preflight without token to return 401, got %d", wPreflight.Code)
	}

	// 4. API endpoint with invalid token should return 401 Unauthorized
	reqInvalid := httptest.NewRequest("GET", "/api/preflight", nil)
	reqInvalid.Header.Set("X-Setup-Token", "wrong-token-value")
	wInvalid := httptest.NewRecorder()
	router.ServeHTTP(wInvalid, reqInvalid)
	if wInvalid.Code != http.StatusUnauthorized {
		t.Fatalf("expected invalid token to return 401, got %d", wInvalid.Code)
	}
}

func TestSetupServer_AuthenticatedFlow(t *testing.T) {
	srv, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("failed to create setup server: %v", err)
	}

	router := srv.Router()
	authCookie := issueSetupSession(t, srv, router)

	// 1. Authenticated Preflight via Header
	reqPre := httptest.NewRequest("GET", "/api/preflight", nil)
	reqPre.AddCookie(authCookie)
	wPre := httptest.NewRecorder()
	router.ServeHTTP(wPre, reqPre)
	if wPre.Code != http.StatusOK {
		t.Fatalf("expected preflight to succeed with token, got %d", wPre.Code)
	}

	var preResp map[string]interface{}
	if err := json.NewDecoder(wPre.Body).Decode(&preResp); err != nil {
		t.Fatalf("failed to decode preflight json: %v", err)
	}
	if _, ok := preResp["checks"]; !ok {
		t.Fatal("expected checks array in preflight response")
	}

	// 2. Authenticated Status via Query Param
	reqStatus := httptest.NewRequest("GET", "/api/status", nil)
	reqStatus.AddCookie(authCookie)
	wStatus := httptest.NewRecorder()
	router.ServeHTTP(wStatus, reqStatus)
	if wStatus.Code != http.StatusOK {
		t.Fatalf("expected status to return 200, got %d", wStatus.Code)
	}

	var statusResp map[string]interface{}
	if err := json.NewDecoder(wStatus.Body).Decode(&statusResp); err != nil {
		t.Fatalf("failed to decode status json: %v", err)
	}
	if statusResp["state"] != "ready" {
		t.Fatalf("expected initial state 'ready', got %v", statusResp["state"])
	}
}

func TestSetupServer_PlanValidation(t *testing.T) {
	srv, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("failed to create setup server: %v", err)
	}
	router := srv.Router()
	authCookie := issueSetupSession(t, srv, router)

	// 1. Positive: Valid Setup Plan (Single Node, Internal ClickHouse, 50Ti storage)
	validPlan := SetupPlan{
		AdminUser:      "admin",
		AdminPassword:  "SecureP@ssw0rd!2026",
		DeploymentMode: "single_host",
		ClickHouseMode: "new",
		StorageSize:    "50Ti", // Unconstrained customer storage (no hardcoded TB ceiling)
	}
	body, _ := json.Marshal(validPlan)
	reqValid := httptest.NewRequest("POST", "/api/plan/validate", bytes.NewReader(body))
	reqValid.AddCookie(authCookie)
	wValid := httptest.NewRecorder()
	router.ServeHTTP(wValid, reqValid)
	if wValid.Code != http.StatusOK {
		t.Fatalf("expected valid plan to return 200, got %d: %s", wValid.Code, wValid.Body.String())
	}

	// 2. Negative: Weak Password
	weakPlan := validPlan
	weakPlan.AdminPassword = "short"
	weakBody, _ := json.Marshal(weakPlan)
	reqWeak := httptest.NewRequest("POST", "/api/plan/validate", bytes.NewReader(weakBody))
	reqWeak.AddCookie(authCookie)
	wWeak := httptest.NewRecorder()
	router.ServeHTTP(wWeak, reqWeak)
	if wWeak.Code != http.StatusBadRequest {
		t.Fatalf("expected weak password to return 400, got %d", wWeak.Code)
	}

	// 3. Negative: Invalid Deployment Mode
	invalidModePlan := validPlan
	invalidModePlan.DeploymentMode = "invalid_topology"
	invBody, _ := json.Marshal(invalidModePlan)
	reqInv := httptest.NewRequest("POST", "/api/plan/validate", bytes.NewReader(invBody))
	reqInv.AddCookie(authCookie)
	wInv := httptest.NewRecorder()
	router.ServeHTTP(wInv, reqInv)
	if wInv.Code != http.StatusBadRequest {
		t.Fatalf("expected invalid deployment mode to return 400, got %d", wInv.Code)
	}

	// 4. Negative: Invalid Storage Size Regex
	badStoragePlan := validPlan
	badStoragePlan.StorageSize = "500Invalid"
	badStorageBody, _ := json.Marshal(badStoragePlan)
	reqBadStorage := httptest.NewRequest("POST", "/api/plan/validate", bytes.NewReader(badStorageBody))
	reqBadStorage.AddCookie(authCookie)
	wBadStorage := httptest.NewRecorder()
	router.ServeHTTP(wBadStorage, reqBadStorage)
	if wBadStorage.Code != http.StatusBadRequest {
		t.Fatalf("expected invalid storage regex to return 400, got %d", wBadStorage.Code)
	}
}

func TestSetupServer_LockEnforcement(t *testing.T) {
	srv, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("failed to create setup server: %v", err)
	}
	router := srv.Router()
	authCookie := issueSetupSession(t, srv, router)

	// 1. Lock setup
	reqLock := httptest.NewRequest("POST", "/api/setup/lock", nil)
	reqLock.AddCookie(authCookie)
	wLock := httptest.NewRecorder()
	router.ServeHTTP(wLock, reqLock)
	if wLock.Code != http.StatusOK {
		t.Fatalf("expected lock to return 200, got %d", wLock.Code)
	}

	// 2. Status should reflect locked state
	reqStatus := httptest.NewRequest("GET", "/api/status", nil)
	reqStatus.AddCookie(authCookie)
	wStatus := httptest.NewRecorder()
	router.ServeHTTP(wStatus, reqStatus)
	var statusResp map[string]interface{}
	_ = json.NewDecoder(wStatus.Body).Decode(&statusResp)
	if statusResp["state"] != "locked" {
		t.Fatalf("expected state 'locked', got %v", statusResp["state"])
	}

	// 3. Attempting to validate plan while locked must return 423 Locked
	plan := SetupPlan{
		AdminUser:      "admin",
		AdminPassword:  "SecureP@ssw0rd!2026",
		DeploymentMode: "single_host",
		ClickHouseMode: "new",
	}
	body, _ := json.Marshal(plan)
	reqPlan := httptest.NewRequest("POST", "/api/plan/validate", bytes.NewReader(body))
	reqPlan.AddCookie(authCookie)
	wPlan := httptest.NewRecorder()
	router.ServeHTTP(wPlan, reqPlan)
	if wPlan.Code != http.StatusLocked {
		t.Fatalf("expected locked setup to return 423 Locked, got %d", wPlan.Code)
	}
}
