// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/testutil"
)

func managerWithCount(t *testing.T, claims *LicenseClaims, count int) *LicenseManager {
	t.Helper()
	m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.SetMonitoredDatabaseCounter(func(context.Context) (int, error) { return count, nil })
	m.cachedClaims = claims
	return m
}

// License scope overage: when the number of monitored databases exceeds the limit in the license the status becomes "over_entitlement" and Enterprise stays ON (ingest
// does not stop); there is no overage within the limit, with an unlimited license, during the trial and in Community. The test limit only lowers, it never raises.
func TestOverEntitlementWarnsButKeepsEnterprise(t *testing.T) {
	ctx := context.Background()
	azure25 := &LicenseClaims{LicenseID: "az", Edition: "enterprise", Provider: string(ProviderAzure), PlanID: "enterprise-25", MaxMonitoredDatabases: 25}
	m := managerWithCount(t, azure25, 30)
	if !m.IsEnterprise() {
		t.Fatal("aşımda Enterprise kapanmamalı (alım sürer)")
	}
	st, err := m.GetStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	o := st.OverEntitlement
	if st.MessageCode != MessageOverEntitlement || !st.Valid || o == nil || o.Current != 30 || o.Max != 25 || o.PlanID != "enterprise-25" || o.Simulated {
		t.Fatalf("aşım durumu: %+v / %+v", st, o)
	}
	if !strings.Contains(st.Message, "support@fklabs.co") || !strings.Contains(st.Message, "30") {
		t.Fatalf("ileti: %q", st.Message)
	}
	if m.OverEntitlement(ctx) == nil {
		t.Fatal("OverEntitlement aşımı vermeli")
	}
	// Within the limit: no overage, the message is active.
	if st, _ := managerWithCount(t, azure25, 25).GetStatus(ctx); st.OverEntitlement != nil || st.MessageCode != MessageActive {
		t.Fatalf("sınır içinde aşım olmamalı: %+v", st)
	}
	// Unlimited license: no overage; when the test limit lowers it, a simulated overage appears.
	unl := managerWithCount(t, &LicenseClaims{LicenseID: "u", Edition: "enterprise", MaxMonitoredDatabases: -1}, 5)
	if unl.OverEntitlement(ctx) != nil {
		t.Fatal("sınırsız lisansta aşım olmamalı")
	}
	unl.testMaxDB = 3
	if o := unl.OverEntitlement(ctx); o == nil || o.Max != 3 || !o.Simulated || o.Provider != string(ProviderOffline) {
		t.Fatalf("test sınırıyla benzetim: %+v", o)
	}
	// If the test limit is larger than the one in the license it is ignored (it does not raise).
	m.testMaxDB = 50
	if o := m.OverEntitlement(ctx); o == nil || o.Max != 25 || o.Simulated {
		t.Fatalf("test sınırı yükseltmemeli: %+v", o)
	}
	// There is no limit in the trial and in Community.
	trial := managerWithCount(t, nil, 500)
	trial.trial = &Trial{StartedAt: time.Now().Add(-time.Hour), EndsAt: time.Now().Add(time.Hour), Days: 30, Source: "azure-marketplace"}
	trial.testMaxDB = 1
	if st, _ := trial.GetStatus(ctx); trial.OverEntitlement(ctx) != nil || st.OverEntitlement != nil {
		t.Fatal("denemede aşım olmamalı")
	}
	if managerWithCount(t, &LicenseClaims{Edition: "community", MaxMonitoredDatabases: 1}, 9).OverEntitlement(ctx) != nil {
		t.Fatal("Community'de aşım olmamalı")
	}
}

// The test limit and the start of the overage are read from PostgreSQL (system_settings); when the row is deleted the test limit goes away.
func TestOverEntitlementTestLimitFromSettings(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	m := managerWithCount(t, &LicenseClaims{LicenseID: "u", Edition: "enterprise", MaxMonitoredDatabases: 100}, 4)
	m.SetTrialStore(func() *sql.DB { return db })
	if _, err := db.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, '2'::jsonb, NOW()), ($2, jsonb_build_object('since', '2026-11-12T10:00:00Z'), NOW())`,
		SettingTestMaxDatabases, SettingOverEntitlement); err != nil {
		t.Fatal(err)
	}
	m.refreshTrial(ctx)
	o := m.OverEntitlement(ctx)
	if o == nil || o.Max != 2 || o.Current != 4 || !o.Simulated || o.Since == nil || !o.Since.Equal(time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("ayardan test sınırı ve başlangıç: %+v", o)
	}
	if _, err := db.Exec(`DELETE FROM system_settings WHERE key = $1`, SettingTestMaxDatabases); err != nil {
		t.Fatal(err)
	}
	m.refreshTrial(ctx)
	if o := m.OverEntitlement(ctx); o != nil {
		t.Fatalf("test sınırı silinince aşım kalkmalı: %+v", o)
	}
}
