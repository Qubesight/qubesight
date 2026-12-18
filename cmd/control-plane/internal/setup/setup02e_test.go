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
)

func setup02EPlan(t *testing.T) *DetailedSetupPlan {
	t.Helper()
	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "Setup02E-Strong!2026"
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	return plan
}

func executeSETUP02EPlan(t *testing.T, executor *PrivilegedExecutor, plan *DetailedSetupPlan) {
	t.Helper()
	t.Setenv("ALLOW_TEST_OS", "1")
	if err := executor.AcquireLease(plan, "setup02e-owner"); err != nil {
		t.Fatalf("acquire lease: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := executor.ExecutePlan(ctx); err != nil {
		t.Fatalf("execute plan: %v", err)
	}
}

func TestSETUP02E_ConcurrentApplyRejected(t *testing.T) {
	dir := t.TempDir()
	executor := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	plan := setup02EPlan(t)
	started, err := executor.AcquireLeaseIfNeeded(plan, "owner-one")
	if err != nil || !started {
		t.Fatalf("first lease = %t, %v", started, err)
	}
	if _, err := executor.AcquireLeaseIfNeeded(plan, "owner-two"); err == nil {
		t.Fatal("concurrent apply from another owner must be rejected")
	}
}

func TestSETUP02E_CrashRestartResumesCompletedSteps(t *testing.T) {
	dir := t.TempDir()
	plan := setup02EPlan(t)
	first := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	if err := first.AcquireLease(plan, "before-crash"); err != nil {
		t.Fatal(err)
	}
	preservedHash := []byte("preserved-completed-step-output")
	if err := os.WriteFile(filepath.Join(dir, "admin_password_hash"), preservedHash, 0600); err != nil {
		t.Fatal(err)
	}
	// A completed generate_secrets checkpoint includes both ClickHouse
	// credentials. Recovery must reuse them rather than rotate them.
	if err := os.WriteFile(filepath.Join(dir, "clickhouse_admin_password"), []byte("preserved-clickhouse-admin-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "clickhouse_runtime_password"), []byte("preserved-clickhouse-runtime-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"metadata_db_password":     "preserved-metadata-admin-secret",
		"metadata_db_app_password": "preserved-metadata-runtime-secret",
		"cluster_secret":           "preserved-cluster-secret",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []string{"validate_environment", "generate_secrets"} {
		if err := first.journal.RecordStep(plan.PlanHash, "cluster", step, "completed", "before simulated crash"); err != nil {
			t.Fatal(err)
		}
	}

	restarted := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := restarted.ResumePlan(ctx); err != nil {
		t.Fatalf("resume after restart: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "admin_password_hash"))
	if err != nil || !bytes.Equal(got, preservedHash) {
		t.Fatalf("completed secret step was re-executed: %q, %v", got, err)
	}
	if !restarted.IsLocked() {
		t.Fatal("resumed execution did not finish in locked state")
	}

	corruptDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(corruptDir, "deployment_journal.json"), []byte("not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	corruptExecutor := NewPrivilegedExecutor(corruptDir, filepath.Join(corruptDir, "qubesight.conf"))
	if err := corruptExecutor.AcquireLease(setup02EPlan(t), "corrupt-journal"); err == nil || !strings.Contains(err.Error(), "deployment journal") {
		t.Fatalf("corrupt journal did not fail closed: %v", err)
	}
}

func TestSETUP02E_IdenticalSecondApplyIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	executor := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	plan := setup02EPlan(t)
	started, err := executor.AcquireLeaseIfNeeded(plan, "same-owner")
	if err != nil || !started {
		t.Fatalf("first apply = %t, %v", started, err)
	}
	started, err = executor.AcquireLeaseIfNeeded(plan.Clone(), "same-owner")
	if err != nil || started {
		t.Fatalf("second identical apply = %t, %v; want idempotent no-op", started, err)
	}
	_, _, _, events := executor.GetProgress()
	if len(events) != 1 {
		t.Fatalf("idempotent replay created duplicate execution events: %d", len(events))
	}

	server, err := NewSetupServer("", "", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cookie := issueSetupSession(t, server, server.Router())
	request := httptest.NewRequest(http.MethodPost, "/api/plan/resume", nil)
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"error":"resume_unavailable"`) {
		t.Fatalf("resume without durable plan = %d %s", response.Code, response.Body.String())
	}
}

func TestSETUP02E_SuccessLockSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	plan := setup02EPlan(t)
	plan.ClickHouse.Password = "clickhouse-secret-after-validation"
	plan.LicenseKey = "offline-license-secret"
	if err := plan.Normalize(); err != nil {
		t.Fatal(err)
	}
	executor := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	executeSETUP02EPlan(t, executor, plan)
	if !fileExists(filepath.Join(dir, ".setup_locked")) {
		t.Fatal("successful apply did not persist setup lock")
	}
	if fileExists(filepath.Join(dir, setupExecutionPlanFileName)) {
		t.Fatal("credential-bearing resumable plan remains after completion")
	}
	executor.mu.RLock()
	retainedPlan := executor.plan
	if retainedPlan == nil || retainedPlan.AdminPasswordHash != "" || retainedPlan.ClickHouse.Password != "" || retainedPlan.LicenseKey != "" {
		executor.mu.RUnlock()
		t.Fatal("completed executor retained setup credentials")
	}
	executor.mu.RUnlock()
	restarted := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	if !restarted.IsLocked() {
		t.Fatal("executor restart did not restore permanent lock")
	}
	if err := restarted.AcquireLease(plan, "after-restart"); err == nil {
		t.Fatal("locked executor accepted a new apply after restart")
	}
}

func TestSETUP02E_OldBootstrapTokenRejectedAfterLock(t *testing.T) {
	dir := t.TempDir()
	server, err := NewSetupServer("", "", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldToken := server.Token
	if err := server.Executor.PermanentLock(); err != nil {
		t.Fatal(err)
	}
	if fileExists(BootstrapTokenPath(dir)) {
		t.Fatal("bootstrap token file remains after permanent lock")
	}
	restarted, err := NewSetupServer("", "", dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/setup/session", nil)
	req.Header.Set("X-Setup-Token", oldToken)
	resp := httptest.NewRecorder()
	restarted.Router().ServeHTTP(resp, req)
	if resp.Code != http.StatusLocked || !strings.Contains(resp.Body.String(), `"error":"setup_locked"`) {
		t.Fatalf("old token after lock = %d %s", resp.Code, resp.Body.String())
	}
}

func TestSETUP02E_PrivilegedExecutorDisabledAfterLock(t *testing.T) {
	dir := t.TempDir()
	executor := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	plan := setup02EPlan(t)
	if err := executor.PermanentLock(); err != nil {
		t.Fatal(err)
	}
	if err := executor.AcquireLease(plan, "locked-owner"); err == nil {
		t.Fatal("locked executor acquired a lease")
	}
	if err := executor.ResumePlan(context.Background()); err == nil {
		t.Fatal("locked executor resumed")
	}
	if err := executor.ExecutePlan(context.Background()); err == nil {
		t.Fatal("locked executor executed directly")
	}
}

func TestSETUP02E_ExistingDataPreserved(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "metadata_init")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	sentinelPath := filepath.Join(dataDir, "existing-customer-data")
	sentinel := []byte("preserve-this-existing-data")
	if err := os.WriteFile(sentinelPath, sentinel, 0600); err != nil {
		t.Fatal(err)
	}
	plan := setup02EPlan(t)
	executor := NewPrivilegedExecutor(dir, filepath.Join(dir, "qubesight.conf"))
	executeSETUP02EPlan(t, executor, plan)
	got, err := os.ReadFile(sentinelPath)
	if err != nil || !bytes.Equal(got, sentinel) {
		t.Fatalf("existing data changed during apply: %q, %v", got, err)
	}
	planJSON, _ := json.Marshal(plan.SanitizedPreview())
	if bytes.Contains(planJSON, []byte("Setup02E-Strong!2026")) {
		t.Fatal("test plan preview leaked administrator password")
	}
}
