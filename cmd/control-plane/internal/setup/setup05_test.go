// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 1. Plan Hash Idempotency and Exclusive Lease
func TestSETUP05_PlanHashIdempotencyAndLease(t *testing.T) {
	tempSecrets := t.TempDir()
	tempConf := filepath.Join(tempSecrets, "qubesight.conf")

	executor := NewPrivilegedExecutor(tempSecrets, tempConf)
	plan1 := DefaultDetailedSetupPlan()
	plan1.AdminPassword = "StrongAdminP@ss!2026"
	if err := plan1.Validate(); err != nil {
		t.Fatal(err)
	}

	// 1.1 First owner acquires lease
	if err := executor.AcquireLease(plan1, "owner-1"); err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}

	// 1.2 Same owner re-acquires with identical plan -> idempotent success
	if err := executor.AcquireLease(plan1, "owner-1"); err != nil {
		t.Fatalf("same owner identical plan re-acquire must be idempotent, got: %v", err)
	}

	// 1.3 Different owner attempts to acquire while running -> conflict error
	if err := executor.AcquireLease(plan1, "owner-2"); err == nil {
		t.Fatal("expected conflict error when different owner attempts to acquire lease")
	}

	// 1.4 Different plan attempted by same owner -> conflict error
	plan2 := DefaultDetailedSetupPlan()
	plan2.AdminPassword = "AnotherPassword!999"
	_ = plan2.Validate()
	if err := executor.AcquireLease(plan2, "owner-1"); err == nil {
		t.Fatal("expected conflict error when attempting different plan")
	}
}

// 2. Setup Lock and Bootstrap Seal Invariant
func TestSETUP05_SetupLockAndBootstrapSealInvariant(t *testing.T) {
	tempSecrets := t.TempDir()
	tempConf := filepath.Join(tempSecrets, "qubesight.conf")

	// Pre-create .setup_locked to simulate completed and sealed installation
	lockPath := filepath.Join(tempSecrets, ".setup_locked")
	if err := os.WriteFile(lockPath, []byte("locked_at=2026-09-14T12:00:00Z\n"), 0600); err != nil {
		t.Fatal(err)
	}

	executor := NewPrivilegedExecutor(tempSecrets, tempConf)
	if !executor.IsLocked() {
		t.Fatal("executor should initialize in StatusLocked when .setup_locked is present")
	}

	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "StrongAdminP@ss!2026"
	_ = plan.Validate()

	// 2.1 Attempting to acquire lease on locked system fails
	if err := executor.AcquireLease(plan, "admin"); err == nil {
		t.Fatal("AcquireLease must fail when wizard is locked")
	}

	// 2.2 Attempting to resume on locked system fails
	if err := executor.ResumePlan(context.Background()); err == nil {
		t.Fatal("ResumePlan must fail when wizard is locked")
	}

	// 2.3 Server initialized with existing lock file rejects apply
	pubKey, _, _ := ed25519.GenerateKey(rand.Reader)
	srv, err := NewSetupServer("", "", tempSecrets, pubKey)
	if err != nil {
		t.Fatal(err)
	}

	planBytes, _ := json.Marshal(plan)
	req := httptest.NewRequest(http.MethodPost, "/api/plan/apply", bytes.NewReader(planBytes))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusLocked {
		t.Fatalf("expected HTTP 423 Locked when system is sealed, got %d: %s", w.Code, w.Body.String())
	}
}

// 3. Safe Rollback Limited Strictly to Owned Resources (Preserving Customer Data)
func TestSETUP05_SafeRollbackPreservesCustomerData(t *testing.T) {
	tempSecrets := t.TempDir()
	tempConf := filepath.Join(tempSecrets, "qubesight.conf")

	// Simulate existing customer data volume with sensitive tables
	customerDataDir := t.TempDir()
	customerTable := filepath.Join(customerDataDir, "customer_records.db")
	initialContent := "CRITICAL_CUSTOMER_AUDIT_LOG_2026"
	if err := os.WriteFile(customerTable, []byte(initialContent), 0600); err != nil {
		t.Fatal(err)
	}

	executor := NewPrivilegedExecutor(tempSecrets, tempConf)

	// Inject a staging directory representing unverified temporary state
	stagingDir := filepath.Join(tempSecrets, "staging")
	_ = os.MkdirAll(stagingDir, 0700)
	_ = os.WriteFile(filepath.Join(stagingDir, "temp_service.yml"), []byte("temp"), 0600)

	plan := DefaultDetailedSetupPlan()
	plan.AdminPassword = "StrongAdminP@ss!2026"
	_ = plan.Validate()

	// Execute SafeRollback for a failed step
	err := executor.SafeRollback(context.Background(), plan, "deploy_services")
	if err != nil {
		t.Fatalf("SafeRollback failed: %v", err)
	}

	// Verify temporary staging directory was cleaned up
	if _, err := os.Stat(stagingDir); !os.IsNotExist(err) {
		t.Fatal("expected staging directory to be cleaned up during rollback")
	}

	// INVARIANT VERIFICATION: Customer data file must NOT have been touched or deleted
	data, err := os.ReadFile(customerTable)
	if err != nil {
		t.Fatalf("customer data file missing after rollback: %v", err)
	}
	if string(data) != initialContent {
		t.Fatalf("customer data altered during rollback: got %q, expected %q", string(data), initialContent)
	}

	// Verify rollback recorded in executor events
	_, _, _, events := executor.GetProgress()
	foundRollback := false
	for _, ev := range events {
		if ev.Status == "rolled_back" {
			foundRollback = true
			break
		}
	}
	if !foundRollback {
		t.Fatal("expected 'rolled_back' event recorded in progress")
	}
}

// 4. Diagnostic Bundle Secret Redaction Audit (Zero Secret Leakage)
func TestSETUP05_DiagnosticBundleRedaction(t *testing.T) {
	tempSecrets := t.TempDir()
	tempConf := filepath.Join(tempSecrets, "qubesight.conf")

	// Raw sample containing multiple classes of sensitive secrets
	rawConfig := `# Qubesight Production Configuration
DB_URL="postgres://qs_admin:SuperSecretP@ssword123@10.0.0.1:5432/qubesight"
CLICKHOUSE_PASSWORD="ChSecureP@ss!999"
SSH_KEY="-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW
QyNTUxOQAAACAC5N1497Fh8s5s4N+5Z+QOQk=
-----END OPENSSH PRIVATE KEY-----"
AWS_SECRET_ACCESS_KEY="wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
AUTH_HEADER="Bearer eyJhbGciOiJFUzI1NiIsImtpZCI6IjEifQ.eyJzdWIiOiJhZG1pbiJ9.dGVzdHNpZ25hdHVyZXZhbHVlMTIzNDU2Nzg"
`
	if err := os.WriteFile(tempConf, []byte(rawConfig), 0600); err != nil {
		t.Fatal(err)
	}

	executor := NewPrivilegedExecutor(tempSecrets, tempConf)
	bundle, err := GenerateDiagnosticBundle(context.Background(), tempSecrets, tempConf, executor)
	if err != nil {
		t.Fatalf("GenerateDiagnosticBundle failed: %v", err)
	}

	bundleBytes, _ := json.Marshal(bundle)
	bundleStr := string(bundleBytes)

	// Verify none of the cleartext secrets exist in the diagnostic output
	forbiddenSubstrings := []string{
		"SuperSecretP@ssword123",
		"ChSecureP@ss!999",
		"b3BlbnNzaC1rZXktdjEAAAAABG5vbmU",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"dGVzdHNpZ25hdHVyZXZhbHVlMTIzNDU2Nzg",
	}

	for _, forbidden := range forbiddenSubstrings {
		if strings.Contains(bundleStr, forbidden) {
			t.Fatalf("SECURITY VIOLATION: Diagnostic bundle leaked cleartext secret %q", forbidden)
		}
	}

	// Verify redaction indicators exist
	if !strings.Contains(bundleStr, "[REDACTED") {
		t.Fatal("expected '[REDACTED' markers in sanitized diagnostic output")
	}
}

// 5. Offline Upgrade Verification and Semver Checking
func TestSETUP05_OfflineUpgradeVerificationAndSemver(t *testing.T) {
	// Tests the bundle verification flow, not host compatibility (that is in bundle_test.go): the runner's own /etc/os-release (CI: Ubuntu 26.04) must not change the result.
	t.Setenv("ALLOW_TEST_OS", "1")
	// 5.1 Semver Upgrade Validation
	if err := CheckSemverUpgrade("2.0.0", "2.1.0"); err != nil {
		t.Fatalf("2.0.0 -> 2.1.0 should be valid upgrade: %v", err)
	}
	if err := CheckSemverUpgrade("2.0.0", "3.0.0"); err != nil {
		t.Fatalf("2.0.0 -> 3.0.0 should be valid upgrade: %v", err)
	}
	if err := CheckSemverUpgrade("2.0.0", "2.0.1"); err != nil {
		t.Fatalf("2.0.0 -> 2.0.1 should be valid upgrade: %v", err)
	}

	// Downgrade and same-version rejected
	if err := CheckSemverUpgrade("2.1.0", "2.0.0"); !errors.Is(err, ErrDowngradeNotAllowed) {
		t.Fatalf("expected ErrDowngradeNotAllowed on downgrade, got: %v", err)
	}
	if err := CheckSemverUpgrade("2.0.0", "2.0.0"); !errors.Is(err, ErrDowngradeNotAllowed) {
		t.Fatalf("expected ErrDowngradeNotAllowed on identical version, got: %v", err)
	}

	// 5.2 Bundle Manifest Cryptographic Verification
	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	bundleDir := t.TempDir()
	manifest := &BundleManifest{
		FormatVersion: "1.0.0",
		Release:       "2.1.0",
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Target: TargetSpec{
			OS:                "ubuntu",
			SupportedReleases: []string{"24.04", "22.04"},
			Architecture:      "amd64",
			MinKernel:         "5.15.0",
		},
		Packages: []PackageEntry{},
		Images:   []ImageEntry{},
	}

	if err := SignManifest(manifest, "release-2026", privKey); err != nil {
		t.Fatalf("failed to sign manifest: %v", err)
	}

	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(bundleDir, "manifest.json"), manifestBytes, 0600); err != nil {
		t.Fatal(err)
	}

	tempSecrets := t.TempDir()
	upgradeMgr := NewUpgradeManager(tempSecrets, "2.0.0", pubKey, nil)

	// Valid bundle verification
	verifiedManifest, err := upgradeMgr.VerifyUpgradePackage(bundleDir)
	if err != nil {
		t.Fatalf("expected upgrade package to verify successfully: %v", err)
	}
	if verifiedManifest.Release != "2.1.0" {
		t.Fatalf("expected release 2.1.0, got %s", verifiedManifest.Release)
	}

	// Corrupted signature verification rejection
	manifest.Signature.Value = hex.EncodeToString([]byte("invalid-signature-bytes-which-fail"))
	corruptBytes, _ := json.Marshal(manifest)
	_ = os.WriteFile(filepath.Join(bundleDir, "manifest.json"), corruptBytes, 0600)

	if _, err := upgradeMgr.VerifyUpgradePackage(bundleDir); err == nil {
		t.Fatal("expected verification failure for corrupted manifest signature")
	}
}

// 6. Offline Upgrade Pre-Backup and Automatic Rollback on Failure
func TestSETUP05_OfflineUpgradeAutomaticRollbackOnFailure(t *testing.T) {
	// Tests the bundle verification flow, not host compatibility (that is in bundle_test.go): the runner's own /etc/os-release (CI: Ubuntu 26.04) must not change the result.
	t.Setenv("ALLOW_TEST_OS", "1")
	tempSecrets := t.TempDir()
	pubKey, privKey, _ := ed25519.GenerateKey(rand.Reader)

	// Seed existing configuration
	initialConfig := "INSTALLED_VERSION=2.0.0\nSECRET_SEED=abcdef123456\n"
	configFile := filepath.Join(tempSecrets, "installed_config.env")
	_ = os.WriteFile(configFile, []byte(initialConfig), 0600)
	_ = os.WriteFile(filepath.Join(tempSecrets, "installed_version"), []byte("2.0.0\n"), 0600)

	// Create valid signed bundle directory for version 2.1.0
	bundleDir := t.TempDir()
	manifest := &BundleManifest{
		FormatVersion: "1.0.0",
		Release:       "2.1.0",
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Target: TargetSpec{
			OS:                "ubuntu",
			SupportedReleases: []string{"24.04", "22.04"},
			Architecture:      "amd64",
			MinKernel:         "5.15.0",
		},
		Packages: []PackageEntry{},
		Images:   []ImageEntry{},
	}
	_ = SignManifest(manifest, "key-1", privKey)
	mBytes, _ := json.Marshal(manifest)
	_ = os.WriteFile(filepath.Join(bundleDir, "manifest.json"), mBytes, 0600)

	upgradeMgr := NewUpgradeManager(tempSecrets, "2.0.0", pubKey, nil)

	// 6.1 Simulate migration error during upgrade
	migrationErr := errors.New("simulated migration syntax error in 003_breaking.sql")
	upgradeMgr.SetMigrator(func(ctx context.Context, bDir string) ([]string, error) {
		// Simulate partial change before failure
		_ = os.WriteFile(configFile, []byte("CORRUPTED_CONFIG_STATE"), 0600)
		return nil, migrationErr
	})

	spec := UpgradeSpec{
		BundleDir:     bundleDir,
		TargetVersion: "2.1.0",
	}

	result, err := upgradeMgr.ApplyUpgrade(context.Background(), spec)
	if err == nil {
		t.Fatal("expected ApplyUpgrade to return error on migration failure")
	}
	if !result.RolledBack {
		t.Fatal("expected result.RolledBack to be true")
	}

	// Verify automatic rollback restored previous configuration
	restoredData, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatalf("failed to read restored config: %v", err)
	}
	if string(restoredData) != initialConfig {
		t.Fatalf("expected config to be restored to original state, got: %s", string(restoredData))
	}

	// Verify installed version remained 2.0.0
	if upgradeMgr.GetCurrentVersion() != "2.0.0" {
		t.Fatalf("expected version to remain 2.0.0 after rollback, got: %s", upgradeMgr.GetCurrentVersion())
	}

	// 6.2 Simulate successful upgrade when migration succeeds
	upgradeMgr.SetMigrator(func(ctx context.Context, bDir string) ([]string, error) {
		return []string{"003_analytics_view.sql"}, nil
	})

	successResult, err := upgradeMgr.ApplyUpgrade(context.Background(), spec)
	if err != nil {
		t.Fatalf("expected successful upgrade, got: %v", err)
	}
	if !successResult.Success || successResult.RolledBack {
		t.Fatalf("unexpected result state: %+v", successResult)
	}
	if upgradeMgr.GetCurrentVersion() != "2.1.0" {
		t.Fatalf("expected version to be updated to 2.1.0, got: %s", upgradeMgr.GetCurrentVersion())
	}
}

// 7. Server Diagnostics and Upgrade HTTP Endpoints
func TestSETUP05_ServerEndpoints(t *testing.T) {
	// Tests the bundle verification flow, not host compatibility (that is in bundle_test.go): the runner's own /etc/os-release (CI: Ubuntu 26.04) must not change the result.
	t.Setenv("ALLOW_TEST_OS", "1")
	tempSecrets := t.TempDir()
	pubKey, privKey, _ := ed25519.GenerateKey(rand.Reader)

	bundleDir := t.TempDir()
	manifest := &BundleManifest{
		FormatVersion: "1.0.0",
		Release:       "2.1.0",
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		Target: TargetSpec{
			OS:                "ubuntu",
			SupportedReleases: []string{"24.04", "22.04"},
			Architecture:      "amd64",
			MinKernel:         "5.15.0",
		},
		Packages: []PackageEntry{},
		Images:   []ImageEntry{},
	}
	_ = SignManifest(manifest, "k1", privKey)
	mBytes, _ := json.Marshal(manifest)
	_ = os.WriteFile(filepath.Join(bundleDir, "manifest.json"), mBytes, 0600)

	srv, err := NewSetupServer(bundleDir, filepath.Join(bundleDir, "manifest.json"), tempSecrets, pubKey)
	if err != nil {
		t.Fatal(err)
	}
	router := srv.Router()
	authCookie := issueSetupSession(t, srv, router)

	// 7.1 Diagnostics endpoint
	diagReq := httptest.NewRequest(http.MethodGet, "/api/setup/diagnostics", nil)
	diagReq.AddCookie(authCookie)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, diagReq)
	if w.Code != http.StatusOK {
		t.Fatalf("diagnostics expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var bundle DiagnosticBundle
	if err := json.NewDecoder(w.Body).Decode(&bundle); err != nil {
		t.Fatalf("failed to decode diagnostics JSON: %v", err)
	}
	if bundle.System.OS == "" {
		t.Fatal("expected system OS in diagnostic bundle")
	}

	// 7.2 Upgrade verify endpoint
	verifyBody, _ := json.Marshal(map[string]string{"bundle_dir": bundleDir})
	verifyReq := httptest.NewRequest(http.MethodPost, "/api/upgrade/verify", bytes.NewReader(verifyBody))
	verifyReq.AddCookie(authCookie)
	verifyReq.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, verifyReq)
	if w.Code != http.StatusOK {
		t.Fatalf("upgrade verify expected 200, got %d: %s", w.Code, w.Body.String())
	}

	// 7.3 Upgrade status endpoint
	statusReq := httptest.NewRequest(http.MethodGet, "/api/upgrade/status", nil)
	statusReq.AddCookie(authCookie)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, statusReq)
	if w.Code != http.StatusOK {
		t.Fatalf("upgrade status expected 200, got %d", w.Code)
	}
}
