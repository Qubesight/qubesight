// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
)

// The monitored database count counted in the license comes from the supplied counter (in the product: servers seen in the logs in the last 30 days), not from the registered asset
// inventory: in the lab, while the inventory had a single test record the screen said "1", although 6 servers are actually monitored.
func TestMonitoredDatabaseCounterDrivesStatusAndLimit(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	_ = repo.RegisterAsset(ctx, &metadata.Asset{ID: "fixture", Name: "Fixture", SourceType: metadata.SourceTypeKinesis, SourceID: "k", Engine: "postgres",
		Host: "10.0.0.1", Port: 5432, DBName: "x", Status: "active"})
	keyStore := NewTrustedKeyStore()
	mgr := NewLicenseManager(repo, keyStore, "deploy-1", "node-1")
	if err := mgr.Init(ctx); err != nil {
		t.Fatal(err)
	}

	// With no counter, the old behavior: the inventory is counted.
	st, err := mgr.GetStatus(ctx)
	if err != nil || st.CurrentMonitoredDatabases != 1 {
		t.Fatalf("sayaçsız durum = %+v, %v", st, err)
	}
	if st.MessageCode != MessageCommunity || st.MonitoredWindowDays != MonitoredWindowDays {
		t.Fatalf("topluluk sürümü kodu/penceresi = %q/%d", st.MessageCode, st.MonitoredWindowDays)
	}

	mgr.SetMonitoredDatabaseCounter(func(context.Context) (int, error) { return 6, nil })
	if st, _ = mgr.GetStatus(ctx); st.CurrentMonitoredDatabases != 6 {
		t.Fatalf("sayaçlı durum = %d, 6 beklenirdi", st.CurrentMonitoredDatabases)
	}

	// The limit check uses the same count: while 6 servers are monitored a 5-seat license is accepted but gives an overage (6/5) warning; a 10-seat one has no overage.
	now := time.Now().UTC()
	tok5, priv := generateES256Token(t, LicenseClaims{LicenseID: "lic-5", CustomerID: "c", Edition: "enterprise", MaxMonitoredDatabases: 5,
		ExpiresAt: now.Add(24 * time.Hour).Unix()}, "k1")
	_ = keyStore.AddPublicKey("k1", &priv.PublicKey)
	if st5, err := mgr.UploadLicense(ctx, tok5, "admin"); err != nil || st5.OverEntitlement == nil || st5.OverEntitlement.Current != 6 || st5.OverEntitlement.Max != 5 {
		t.Fatalf("5'lik lisans aşım uyarısıyla kabul edilmeliydi: %+v, %v", st5, err)
	}
	tok10 := signES256Token(t, priv, LicenseClaims{LicenseID: "lic-10", CustomerID: "c", Edition: "enterprise", MaxMonitoredDatabases: 10,
		ExpiresAt: now.Add(24 * time.Hour).Unix(), GracePeriodDays: 7}, "k1")
	st, err = mgr.UploadLicense(ctx, tok10, "admin")
	if err != nil || st.CurrentMonitoredDatabases != 6 || st.MessageCode != MessageActive || st.GracePeriodDays != 7 {
		t.Fatalf("10'luk lisans = %+v, %v", st, err)
	}
	if err := mgr.CheckAssetLimit(ctx, 5); !errors.Is(err, ErrAssetLimitExceeded) {
		t.Fatalf("6+5 > 10 reddedilmeliydi: %v", err)
	}

	// A counter error stops activation (a limit that cannot be counted is not treated as exceeded, but it is not silently counted as 0 either).
	mgr.SetMonitoredDatabaseCounter(func(context.Context) (int, error) { return 0, errors.New("db down") })
	if _, err := mgr.UploadLicense(ctx, tok10, "admin"); err == nil {
		t.Fatal("sayaç hatasında yükleme başarılı olmamalı")
	}
}
