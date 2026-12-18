// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"strings"
	"time"
)

// EndInfo is when the Enterprise entitlement of this install ends, without touching the database (the alert engine asks every 30 s).
// kind "licence": a real Enterprise licence file; the end is the expiry plus the grace period (the moment IsEnterprise turns false).
// kind "period": a timed Enterprise period (marketplace period) that is the only Enterprise entitlement; the end is Trial.EndsAt.
// Marketplace subscriptions that renew by themselves (AWS License Manager, Azure plan) and installs that never had an Enterprise
// entitlement give ok=false. active says whether Enterprise is on right now (IsEnterprise).
func (m *LicenseManager) EndInfo(now time.Time) (endsAt time.Time, kind string, active bool, ok bool) {
	m.mu.RLock()
	c := m.cachedClaims
	m.mu.RUnlock()
	active = m.IsEnterprise()
	if c != nil && strings.EqualFold(strings.TrimSpace(c.Edition), "enterprise") && c.ExpiresAt > 0 && !strings.HasPrefix(m.rawTokenPrefix(), "marketplace:") &&
		m.MarketplaceStatus() == nil && m.AzurePlanStatus() == nil {
		return time.Unix(c.ExpiresAt, 0).UTC().Add(time.Duration(c.GracePeriodDays) * 24 * time.Hour), "licence", active, true
	}
	if !m.licensedEnterprise() {
		if t := m.Trial(); t != nil {
			return t.EndsAt.UTC(), "period", active, true
		}
	}
	return time.Time{}, "", active, false
}

func (m *LicenseManager) rawTokenPrefix() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cachedRawToken
}
