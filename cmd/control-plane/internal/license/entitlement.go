// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// License scope overage: when the number of monitored databases exceeds the limit in the license (offline license file, AWS License Manager entitlement, Azure
// enterprise-N plan) ingest does NOT stop; a persistent warning is given while the overage lasts (license status, a critical item in the Assurance Center, a
// banner on every page that cannot be dismissed, a notification at startup and once a day). The warning goes away on its own when a new/larger license is loaded or the count drops below the limit.
// Upgrade: support@fklabs.co (license file / custom offer; the plan of an existing Azure VM cannot be changed).

// SettingOverEntitlement is the state of the overage warning (start, last notification); the notification loop writes it, and it is deleted when the overage ends.
const SettingOverEntitlement = "license_over_entitlement"

// SettingTestMaxDatabases is for TRIAL/TEST ONLY: it LOWERS the limit used by the overage warning below the one in the license (it never
// raises it, does not turn on Enterprise, does not change the license). It lets the lab show the warning without touching the real license; it ends when the row is deleted.
const SettingTestMaxDatabases = "license_test_max_databases"

// OverEntitlement is the license scope overage.
type OverEntitlement struct {
	Current  int        `json:"current"`
	Max      int        `json:"max"`
	Provider string     `json:"provider"`
	PlanID   string     `json:"plan_id,omitempty"`
	Since    *time.Time `json:"since,omitempty"`
	// Simulated: the limit was lowered by the test setting (license_test_max_databases); the real license is larger or unlimited.
	Simulated bool `json:"simulated,omitempty"`
}

// overEntitlementOf computes the overage against the license's limit (nil for an unlimited license or while within the limit). testMax only lowers.
func overEntitlementOf(claims *LicenseClaims, current, testMax int) *OverEntitlement {
	if claims == nil {
		return nil
	}
	limit, simulated := claims.MaxMonitoredDatabases, false
	if testMax > 0 && (limit <= 0 || testMax < limit) {
		limit, simulated = testMax, true
	}
	if limit <= 0 || current <= limit {
		return nil
	}
	provider := strings.TrimSpace(claims.Provider)
	if provider == "" {
		provider = string(ProviderOffline)
	}
	return &OverEntitlement{Current: current, Max: limit, Provider: provider, PlanID: claims.PlanID, Simulated: simulated}
}

// overEntitlementFor gives the overage for a valid Enterprise license (there is no limit for the trial and Community).
func (m *LicenseManager) overEntitlementFor(ctx context.Context, current int) *OverEntitlement {
	if !m.licensedEnterprise() {
		return nil
	}
	m.mu.RLock()
	claims, testMax := m.cachedClaims, m.testMaxDB
	m.mu.RUnlock()
	o := overEntitlementOf(claims, current, testMax)
	if o != nil {
		o.Since = m.overSince(ctx)
	}
	return o
}

// OverEntitlement is the current license scope overage (nil if none). nil if the monitored database count cannot be read (no false alarm is given).
func (m *LicenseManager) OverEntitlement(ctx context.Context) *OverEntitlement {
	if !m.licensedEnterprise() {
		return nil
	}
	n, err := m.monitoredCount(ctx)
	if err != nil {
		return nil
	}
	return m.overEntitlementFor(ctx, n)
}

func (m *LicenseManager) overSince(ctx context.Context) *time.Time {
	db := m.settingsDB()
	if db == nil {
		return nil
	}
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT value::text FROM system_settings WHERE key = $1`, SettingOverEntitlement).Scan(&raw); err != nil {
		return nil
	}
	var v struct {
		Since time.Time `json:"since"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil || v.Since.IsZero() {
		return nil
	}
	s := v.Since.UTC()
	return &s
}

func (m *LicenseManager) settingsDB() *sql.DB {
	m.mu.RLock()
	f := m.trialDB
	m.mu.RUnlock()
	if f == nil {
		return nil
	}
	return f()
}

// loadTestMaxDatabases reads the test limit (0 = none if absent or unreadable).
func loadTestMaxDatabases(ctx context.Context, db *sql.DB) (int, error) {
	if db == nil {
		return 0, nil
	}
	var raw string
	err := db.QueryRowContext(ctx, `SELECT value #>> '{}' FROM system_settings WHERE key = $1`, SettingTestMaxDatabases).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 0 {
		return 0, nil
	}
	return n, nil
}
