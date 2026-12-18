// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestSETUP02_DetailedPlanValidation(t *testing.T) {
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SecurePassword!2026"

	// 1. Positive: Default valid plan
	if err := plan.Validate(); err != nil {
		t.Fatalf("expected valid plan to pass validation: %v", err)
	}
	if plan.AdminPassword != "" {
		t.Fatal("expected plaintext admin password to be cleared after validation")
	}
	if plan.AdminPasswordHash == "" {
		t.Fatal("expected admin password hash to be populated")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(plan.AdminPasswordHash), []byte("SecurePassword!2026")); err != nil {
		t.Fatalf("bcrypt hash mismatch: %v", err)
	}
	if plan.PlanHash == "" {
		t.Fatal("expected plan hash digest to be populated")
	}

	// 2. Negative: Short or weak password
	weakPlan := DefaultDetailedSetupPlan()
	weakPlan.AdminPassword = "short"
	if err := weakPlan.Validate(); err == nil {
		t.Fatal("expected weak password to be rejected")
	}

	// 3. Negative: Distributed mode without control plane
	distPlan := DefaultDetailedSetupPlan()
	distPlan.AdminPassword = "SecurePassword!2026"
	distPlan.DeploymentMode = DeploymentDistributed
	distPlan.Hosts = []HostSpec{
		{ID: "worker-1", IPAddress: "10.0.0.2", Roles: []string{"worker"}},
		{ID: "worker-2", IPAddress: "10.0.0.3", Roles: []string{"worker"}},
	}
	if err := distPlan.Validate(); err == nil {
		t.Fatal("distributed plan without control-plane host should be rejected")
	}

	// 4. Positive: Distributed mode with control plane
	distPlan.Hosts = append(distPlan.Hosts, HostSpec{
		ID:        "cp-1",
		IPAddress: "10.0.0.1",
		Roles:     []string{"control-plane", "metadata"},
	})
	if err := distPlan.Validate(); err != nil {
		t.Fatalf("distributed plan with control-plane should be valid: %v", err)
	}

	// 5. Negative: Existing ClickHouse without endpoint
	existingCHPlan := DefaultDetailedSetupPlan()
	existingCHPlan.AdminPassword = "SecurePassword!2026"
	existingCHPlan.ClickHouse.Mode = ClickHouseExisting
	existingCHPlan.ClickHouse.Endpoint = ""
	if err := existingCHPlan.Validate(); err == nil {
		t.Fatal("existing ClickHouse without endpoint should fail")
	}

	// 6. Positive: Arbitrary unconstrained storage
	for _, size := range []string{"500Gi", "2Ti", "10Ti", "50Ti", "100Ti"} {
		sizePlan := DefaultDetailedSetupPlan()
		sizePlan.AdminPassword = "SecurePassword!2026"
		sizePlan.Resources.ClickHouseStorageSize = size
		if err := sizePlan.Validate(); err != nil {
			t.Fatalf("unconstrained storage size %s should be accepted: %v", size, err)
		}
	}
}

func TestSETUP02_MaskedPreview(t *testing.T) {
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SuperSecretPassword#2026"
	plan.ClickHouse.Password = "SuperSecretCHPass#2026"

	if err := plan.Validate(); err != nil {
		t.Fatalf("validation failed: %v", err)
	}

	preview := plan.SanitizedPreview()
	previewBytes, _ := json.Marshal(preview)
	previewStr := string(previewBytes)

	if strings.Contains(previewStr, "SuperSecretPassword#2026") {
		t.Fatal("Plaintext admin password leaked in preview JSON!")
	}
	if strings.Contains(previewStr, "SuperSecretCHPass#2026") {
		t.Fatal("Plaintext ClickHouse password leaked in preview JSON!")
	}
	if preview["admin_password"] != "********" {
		t.Fatalf("expected admin_password to be masked as ********, got: %v", preview["admin_password"])
	}
}

func TestSETUP02_PrivilegedExecutorWorkflow(t *testing.T) {
	tempSecrets := t.TempDir()
	tempConf := filepath.Join(tempSecrets, "qubesight.conf")

	executor := NewPrivilegedExecutor(tempSecrets, tempConf)
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "StrongAdminP@ss!2026"
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}

	// 1. Acquire Lease
	if err := executor.AcquireLease(plan, "127.0.0.1"); err != nil {
		t.Fatalf("failed to acquire lease: %v", err)
	}

	// 2. Reject concurrent lease attempt
	if err := executor.AcquireLease(plan, "10.0.0.5"); err == nil {
		t.Fatal("concurrent lease acquisition should fail while job is running")
	}

	// 3. Execute Plan
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := executor.ExecutePlan(ctx); err != nil {
		t.Fatalf("ExecutePlan failed: %v", err)
	}

	// 4. Verify Secret Artifacts on Disk
	adminSecFile := filepath.Join(tempSecrets, "metadata_db_password")
	if _, err := os.Stat(adminSecFile); os.IsNotExist(err) {
		t.Fatalf("expected metadata admin secret file at %s", adminSecFile)
	}

	adminHashFile := filepath.Join(tempSecrets, "admin_password_hash")
	hashData, err := os.ReadFile(adminHashFile)
	if err != nil {
		t.Fatalf("failed to read admin password hash: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword(hashData, []byte("StrongAdminP@ss!2026")); err != nil {
		t.Fatalf("saved admin password hash does not match: %v", err)
	}

	lockFile := filepath.Join(tempSecrets, ".setup_locked")
	if _, err := os.Stat(lockFile); os.IsNotExist(err) {
		t.Fatal("expected .setup_locked file to exist after completion")
	}

	// 5. Verify Configuration File Emitted
	confData, err := os.ReadFile(tempConf)
	if err != nil {
		t.Fatalf("failed to read emitted config: %v", err)
	}
	if !strings.Contains(string(confData), "SETUP_LOCKED=true") {
		t.Fatal("emitted config missing SETUP_LOCKED=true")
	}
	if strings.Contains(string(confData), "StrongAdminP@ss!2026") {
		t.Fatal("plaintext admin password leaked in emitted config file!")
	}

	// 6. Verify Locked State Prevents Re-execution
	if !executor.IsLocked() {
		t.Fatal("executor should be in locked state")
	}
	if err := executor.AcquireLease(plan, "127.0.0.1"); err == nil {
		t.Fatal("acquire lease must fail when executor is locked")
	}
}

func TestSETUP02_ServerEndpoints(t *testing.T) {
	tempSecrets := t.TempDir()
	server, err := NewSetupServer("", "", tempSecrets, nil)
	if err != nil {
		t.Fatalf("failed to create setup server: %v", err)
	}
	router := server.Router()
	authCookie := issueSetupSession(t, server, router)

	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "SecurePassword!2026"

	// 1. POST /api/plan/preview (Positive)
	body, _ := json.Marshal(plan)
	reqPreview := httptest.NewRequest("POST", "/api/plan/preview", bytes.NewReader(body))
	reqPreview.AddCookie(authCookie)
	wPreview := httptest.NewRecorder()
	router.ServeHTTP(wPreview, reqPreview)
	if wPreview.Code != http.StatusOK {
		t.Fatalf("expected /api/plan/preview to return 200, got %d: %s", wPreview.Code, wPreview.Body.String())
	}

	var previewResp map[string]interface{}
	_ = json.NewDecoder(wPreview.Body).Decode(&previewResp)
	if previewResp["valid"] != true {
		t.Fatal("expected preview valid to be true")
	}

	// 2. POST /api/plan/apply (Positive)
	reqApply := httptest.NewRequest("POST", "/api/plan/apply", bytes.NewReader(body))
	reqApply.AddCookie(authCookie)
	wApply := httptest.NewRecorder()
	router.ServeHTTP(wApply, reqApply)
	if wApply.Code != http.StatusOK {
		t.Fatalf("expected /api/plan/apply to return 200, got %d: %s", wApply.Code, wApply.Body.String())
	}

	// Wait briefly for background execution
	time.Sleep(100 * time.Millisecond)

	// 3. GET /api/plan/progress
	reqProgress := httptest.NewRequest("GET", "/api/plan/progress", nil)
	reqProgress.AddCookie(authCookie)
	wProgress := httptest.NewRecorder()
	router.ServeHTTP(wProgress, reqProgress)
	if wProgress.Code != http.StatusOK {
		t.Fatalf("expected /api/plan/progress to return 200, got %d", wProgress.Code)
	}

	var progressResp map[string]interface{}
	_ = json.NewDecoder(wProgress.Body).Decode(&progressResp)
	if _, ok := progressResp["progress_percent"]; !ok {
		t.Fatal("expected progress_percent in response")
	}

	// 4. POST /api/plan/probe-db
	probeBody, _ := json.Marshal(map[string]interface{}{
		"endpoint": "127.0.0.1",
		"port":     64999, // Unused port, should safely report connected=false without crashing
	})
	reqProbe := httptest.NewRequest("POST", "/api/plan/probe-db", bytes.NewReader(probeBody))
	reqProbe.AddCookie(authCookie)
	wProbe := httptest.NewRecorder()
	router.ServeHTTP(wProbe, reqProbe)
	if wProbe.Code != http.StatusLocked {
		t.Fatalf("expected completed setup to lock probe-db with 423, got %d", wProbe.Code)
	}

	// 5. Permanent lock is checked before authentication so a completed setup
	// cannot be reopened by any credential state.
	reqUnauth := httptest.NewRequest("POST", "/api/plan/apply", bytes.NewReader(body))
	wUnauth := httptest.NewRecorder()
	router.ServeHTTP(wUnauth, reqUnauth)
	if wUnauth.Code != http.StatusLocked {
		t.Fatalf("expected completed setup to return 423, got %d", wUnauth.Code)
	}
}
