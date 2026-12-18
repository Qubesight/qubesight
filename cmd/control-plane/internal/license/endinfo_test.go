// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
)

func TestEndInfo(t *testing.T) {
	now := time.Now().UTC()
	m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	if _, _, _, ok := m.EndInfo(now); ok {
		t.Fatal("never licensed: nothing ends")
	}
	exp := now.Add(10 * 24 * time.Hour)
	m.cachedClaims = &LicenseClaims{Edition: "enterprise", ExpiresAt: exp.Unix(), GracePeriodDays: 14}
	end, kind, active, ok := m.EndInfo(now)
	if !ok || kind != "licence" || !active || !end.Equal(time.Unix(exp.Unix(), 0).UTC().Add(14*24*time.Hour)) {
		t.Fatalf("licence: %v %s %v %v", end, kind, active, ok)
	}
	// expired beyond grace: still reports the (past) end, not active -> the warning phase is "paused"
	m.cachedClaims = &LicenseClaims{Edition: "enterprise", ExpiresAt: now.Add(-40 * 24 * time.Hour).Unix(), GracePeriodDays: 14}
	if _, kind, active, ok = m.EndInfo(now); !ok || kind != "licence" || active {
		t.Fatalf("expired: %s %v %v", kind, active, ok)
	}
	// timed period only
	m.cachedClaims = nil
	m.trial = &Trial{StartedAt: now.Add(-time.Hour), EndsAt: now.Add(5 * 24 * time.Hour), Source: "azure-marketplace"}
	end, kind, active, ok = m.EndInfo(now)
	if !ok || kind != "period" || !active || !end.Equal(m.trial.EndsAt.UTC()) {
		t.Fatalf("period: %v %s %v %v", end, kind, active, ok)
	}
	// a licence that is valid wins over a trial record
	m.cachedClaims = &LicenseClaims{Edition: "enterprise", ExpiresAt: now.Add(100 * 24 * time.Hour).Unix()}
	if _, kind, _, _ = m.EndInfo(now); kind != "licence" {
		t.Fatalf("licence over trial: %s", kind)
	}
}
