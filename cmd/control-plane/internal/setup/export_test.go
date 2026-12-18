// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"crypto/ed25519"
)

// Hooks and shortcuts used only by tests (production code does not call them).

// SetRemoteExecutorFactory configures custom executor creation (used for test fixtures / mock SSH).
func (e *PrivilegedExecutor) SetRemoteExecutorFactory(f RemoteExecutorFactory) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.execFactory = f
}

// SetHealthChecker configures custom inter-service health verification (used for test fixtures).
func (e *PrivilegedExecutor) SetHealthChecker(fn func(ctx context.Context, plan *DetailedSetupPlan) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.healthChecker = fn
}

// AcquireLease attempts to acquire the single active execution lease for a plan.
// It implements strict plan-hash idempotency: re-applying the identical plan hash
// is permitted without conflict, while conflicting or concurrent plans are rejected.
func (e *PrivilegedExecutor) AcquireLease(plan *DetailedSetupPlan, ownerID string) error {
	_, err := e.acquireLease(plan, ownerID)
	return err
}

// ResumePlan resumes execution from the last successful checkpoint in the durable journal.
func (e *PrivilegedExecutor) ResumePlan(ctx context.Context) error {
	if err := e.PrepareResume(); err != nil {
		return err
	}
	return e.ExecutePlan(ctx)
}

// NewSetupServer creates a new offline setup server with a CSPRNG token and bounded executor.
func NewSetupServer(bundleDir, manifestPath, secretsDir string, trustedPubKey ed25519.PublicKey) (*SetupServer, error) {
	return NewSetupServerWithOptions(bundleDir, manifestPath, secretsDir, trustedPubKey, SetupServerOptions{})
}

// SetMigrator configures a custom schema migration runner (used for tests and custom hooks).
func (u *UpgradeManager) SetMigrator(fn func(ctx context.Context, bundleDir string) ([]string, error)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.migrator = fn
}

// NormalizeDetailedSetupPlan returns the normalized representation without
// mutating the caller's value. Preview and apply can use this same operation.
func NormalizeDetailedSetupPlan(input DetailedSetupPlan) (DetailedSetupPlan, error) {
	plan := input
	if input.Hosts != nil {
		plan.Hosts = append([]HostSpec(nil), input.Hosts...)
		for i := range plan.Hosts {
			plan.Hosts[i].Roles = append([]string(nil), input.Hosts[i].Roles...)
		}
	}
	if err := plan.Normalize(); err != nil {
		return DetailedSetupPlan{}, err
	}
	return plan, nil
}
