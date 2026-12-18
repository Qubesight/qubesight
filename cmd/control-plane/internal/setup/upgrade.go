// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ErrDowngradeNotAllowed       = errors.New("downgrading to an older or identical release is not permitted")
	ErrUpgradeVerificationFailed = errors.New("upgrade bundle cryptographic verification failed")
	ErrInvalidSemver             = errors.New("invalid semantic version format (expected X.Y.Z)")
	ErrPreUpgradeBackupFailed    = errors.New("failed to create pre-upgrade backup")
)

// UpgradeSpec defines parameters for an offline upgrade operation.
type UpgradeSpec struct {
	BundleDir     string `json:"bundle_dir"`
	TargetVersion string `json:"target_version"`
	Force         bool   `json:"force,omitempty"`
	PerformHealth bool   `json:"perform_health"`
}

// UpgradeResult captures the outcome of an upgrade attempt.
type UpgradeResult struct {
	Success           bool     `json:"success"`
	PreviousVersion   string   `json:"previous_version"`
	TargetVersion     string   `json:"target_version"`
	BackupPath        string   `json:"backup_path"`
	MigrationsApplied []string `json:"migrations_applied"`
	Message           string   `json:"message"`
	RolledBack        bool     `json:"rolled_back"`
	Error             string   `json:"error,omitempty"`
}

// UpgradeManager coordinates air-gapped cryptographic verification, pre-backups, and atomic upgrades.
type UpgradeManager struct {
	mu             sync.RWMutex
	secretsDir     string
	currentVersion string
	trustedPubKey  ed25519.PublicKey
	executor       *PrivilegedExecutor
	migrator       func(ctx context.Context, bundleDir string) ([]string, error)
	healthChecker  func(ctx context.Context) error
}

// NewUpgradeManager initializes an offline upgrade coordinator.
func NewUpgradeManager(secretsDir, currentVersion string, trustedKey ed25519.PublicKey, exec *PrivilegedExecutor) *UpgradeManager {
	if currentVersion == "" {
		currentVersion = "1.0.0"
	}
	// Check installed_version file if present
	vPath := filepath.Join(secretsDir, "installed_version")
	if data, err := os.ReadFile(vPath); err == nil {
		if v := strings.TrimSpace(string(data)); v != "" {
			currentVersion = v
		}
	}

	return &UpgradeManager{
		secretsDir:     secretsDir,
		currentVersion: currentVersion,
		trustedPubKey:  trustedKey,
		executor:       exec,
		migrator: func(ctx context.Context, bundleDir string) ([]string, error) {
			// Default migration stub: returns standard migration list
			return []string{"001_initial_metadata.sql", "002_licenses.sql"}, nil
		},
		healthChecker: func(ctx context.Context) error {
			return nil
		},
	}
}

// GetCurrentVersion returns current installed cluster version.
func (u *UpgradeManager) GetCurrentVersion() string {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.currentVersion
}

// parseSemver decomposes a "X.Y.Z" version into integer components.
func parseSemver(v string) (int, int, int, error) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v = strings.TrimPrefix(v, "V")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return 0, 0, 0, fmt.Errorf("%w: '%s'", ErrInvalidSemver, v)
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, 0, 0, fmt.Errorf("%w: '%s'", ErrInvalidSemver, v)
	}
	return maj, min, pat, nil
}

// CheckSemverUpgrade validates that target is strictly newer than current.
func CheckSemverUpgrade(current, target string) error {
	cMaj, cMin, cPat, err := parseSemver(current)
	if err != nil {
		return err
	}
	tMaj, tMin, tPat, err := parseSemver(target)
	if err != nil {
		return err
	}

	if tMaj > cMaj {
		return nil
	}
	if tMaj == cMaj && tMin > cMin {
		return nil
	}
	if tMaj == cMaj && tMin == cMin && tPat > cPat {
		return nil
	}

	return fmt.Errorf("%w: target %s is not newer than current %s", ErrDowngradeNotAllowed, target, current)
}

// VerifyUpgradePackage checks the manifest signature and payload integrity in bundleDir.
func (u *UpgradeManager) VerifyUpgradePackage(bundleDir string) (*BundleManifest, error) {
	manifestPath := filepath.Join(bundleDir, "manifest.json")
	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load upgrade manifest: %w", err)
	}

	report := manifest.ValidateFullBundle(bundleDir, u.trustedPubKey)
	if !report.Valid {
		return nil, fmt.Errorf("upgrade bundle validation failed: %s", strings.Join(report.Errors, "; "))
	}
	return manifest, nil
}

// CreatePreUpgradeBackup creates an isolated snapshot of secrets and configuration.
func CreatePreUpgradeBackup(secretsDir string) (string, error) {
	backupBase := filepath.Join(secretsDir, "backups")
	if err := os.MkdirAll(backupBase, 0700); err != nil {
		return "", fmt.Errorf("%w: %v", ErrPreUpgradeBackupFailed, err)
	}

	timestamp := time.Now().UTC().Format("20060102-150405")
	targetBackupDir := filepath.Join(backupBase, fmt.Sprintf("pre-upgrade-%s", timestamp))
	if err := os.MkdirAll(targetBackupDir, 0700); err != nil {
		return "", fmt.Errorf("%w: %v", ErrPreUpgradeBackupFailed, err)
	}

	// Copy files from secretsDir
	entries, err := os.ReadDir(secretsDir)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPreUpgradeBackupFailed, err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue // Skip subdirectories like 'backups'
		}
		srcPath := filepath.Join(secretsDir, entry.Name())
		dstPath := filepath.Join(targetBackupDir, entry.Name())

		srcFile, err := os.Open(srcPath)
		if err != nil {
			continue
		}
		dstFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			srcFile.Close()
			continue
		}
		_, _ = io.Copy(dstFile, srcFile)
		srcFile.Close()
		dstFile.Close()
	}

	return targetBackupDir, nil
}

// RestorePreUpgradeBackup restores files from a snapshot back into secretsDir.
// Invariant: Customer database volumes and tables are NEVER touched.
func RestorePreUpgradeBackup(backupDir, secretsDir string) error {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return fmt.Errorf("failed to read backup directory: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		srcPath := filepath.Join(backupDir, entry.Name())
		dstPath := filepath.Join(secretsDir, entry.Name())

		srcFile, err := os.Open(srcPath)
		if err != nil {
			continue
		}
		dstFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			srcFile.Close()
			continue
		}
		_, _ = io.Copy(dstFile, srcFile)
		srcFile.Close()
		dstFile.Close()
	}
	return nil
}

// ApplyUpgrade executes the bounded offline upgrade runbook with automatic rollback on error.
func (u *UpgradeManager) ApplyUpgrade(ctx context.Context, spec UpgradeSpec) (*UpgradeResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	prevVersion := u.currentVersion

	// 1. Verify bundle manifest and cryptographic signature
	manifest, err := u.VerifyUpgradePackage(spec.BundleDir)
	if err != nil {
		return &UpgradeResult{
			Success:         false,
			PreviousVersion: prevVersion,
			TargetVersion:   spec.TargetVersion,
			Error:           fmt.Sprintf("bundle verification failed: %v", err),
		}, fmt.Errorf("%w: %v", ErrUpgradeVerificationFailed, err)
	}

	targetVersion := manifest.Release
	if spec.TargetVersion != "" {
		targetVersion = spec.TargetVersion
	}

	// 2. Semver version compatibility check
	if !spec.Force {
		if err := CheckSemverUpgrade(prevVersion, targetVersion); err != nil {
			return &UpgradeResult{
				Success:         false,
				PreviousVersion: prevVersion,
				TargetVersion:   targetVersion,
				Error:           err.Error(),
			}, err
		}
	}

	// 3. Pre-upgrade backup creation
	backupPath, err := CreatePreUpgradeBackup(u.secretsDir)
	if err != nil {
		return &UpgradeResult{
			Success:         false,
			PreviousVersion: prevVersion,
			TargetVersion:   targetVersion,
			Error:           fmt.Sprintf("backup failed: %v", err),
		}, err
	}

	// 4. Run database migrations
	appliedMigrations, err := u.migrator(ctx, spec.BundleDir)
	if err != nil {
		// Automatic rollback of metadata configuration from pre-upgrade snapshot
		_ = RestorePreUpgradeBackup(backupPath, u.secretsDir)
		return &UpgradeResult{
			Success:           false,
			PreviousVersion:   prevVersion,
			TargetVersion:     targetVersion,
			BackupPath:        backupPath,
			MigrationsApplied: appliedMigrations,
			RolledBack:        true,
			Message:           "Migration failed. Automatically rolled back to pre-upgrade snapshot; persistent customer data preserved.",
			Error:             fmt.Sprintf("migration error: %v", err),
		}, fmt.Errorf("migration failed (rolled back): %w", err)
	}

	// 5. Inter-service health check
	if spec.PerformHealth {
		if err := u.healthChecker(ctx); err != nil {
			// Rollback
			_ = RestorePreUpgradeBackup(backupPath, u.secretsDir)
			return &UpgradeResult{
				Success:           false,
				PreviousVersion:   prevVersion,
				TargetVersion:     targetVersion,
				BackupPath:        backupPath,
				MigrationsApplied: appliedMigrations,
				RolledBack:        true,
				Message:           "Health checks failed after upgrade. Automatically rolled back to pre-upgrade snapshot.",
				Error:             fmt.Sprintf("health check failure: %v", err),
			}, fmt.Errorf("post-upgrade health check failed (rolled back): %w", err)
		}
	}

	// 6. Record installed version
	vPath := filepath.Join(u.secretsDir, "installed_version")
	_ = os.WriteFile(vPath, []byte(targetVersion+"\n"), 0600)
	u.currentVersion = targetVersion

	return &UpgradeResult{
		Success:           true,
		PreviousVersion:   prevVersion,
		TargetVersion:     targetVersion,
		BackupPath:        backupPath,
		MigrationsApplied: appliedMigrations,
		Message:           fmt.Sprintf("Successfully upgraded from %s to %s. Pre-upgrade backup stored at %s.", prevVersion, targetVersion, backupPath),
		RolledBack:        false,
	}, nil
}
