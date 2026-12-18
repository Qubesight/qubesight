// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
)

// 1. Direct offline license works with zero marketplace connection or network egress.
func TestMKT04_OfflineLicenseWithoutNetwork(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := NewTrustedKeyStore()
	now := time.Now().UTC()

	mgr := NewLicenseManager(repo, keyStore, "deploy-airgap-01", "node-main")
	if err := mgr.Init(ctx); err != nil {
		t.Fatalf("failed to init mgr: %v", err)
	}

	claims := LicenseClaims{
		LicenseID:             "lic-offline-001",
		CustomerID:            "cust-airgap-defense",
		Edition:               "enterprise",
		Provider:              string(ProviderOffline),
		OfferType:             string(OfferBYOL),
		Entitlements:          []string{"all"},
		IssuedAt:              now.Unix(),
		ExpiresAt:             now.Add(365 * 24 * time.Hour).Unix(),
		DeploymentID:          "deploy-airgap-01",
		NodeBindings:          []string{"*"},
		MaxMonitoredDatabases: 100,
	}

	token, priv := generateES256Token(t, claims, "offline-key-1")
	_ = keyStore.AddPublicKey("offline-key-1", &priv.PublicKey)

	status, err := mgr.UploadLicense(ctx, token, "secops@airgap.internal")
	if err != nil {
		t.Fatalf("expected offline upload to succeed without network: %v", err)
	}

	if !status.Valid || !status.Active {
		t.Fatalf("expected license to be active: %+v", status)
	}
	if status.Provider != string(ProviderOffline) {
		t.Fatalf("expected provider %s, got: %s", ProviderOffline, status.Provider)
	}

	// Metering for offline licenses must produce zero outbox records
	rec, err := mgr.RecordHourlyUsage(ctx, now)
	if err != nil {
		t.Fatalf("unexpected error recording usage for offline license: %v", err)
	}
	if rec != nil {
		t.Fatalf("offline license must not create cloud metering records: %+v", rec)
	}

	undelivered, err := repo.ListUndeliveredMeteringRecords(ctx, 100)
	if err != nil {
		t.Fatalf("failed to list metering outbox: %v", err)
	}
	if len(undelivered) != 0 {
		t.Fatalf("expected 0 undelivered outbox records for offline, got: %d", len(undelivered))
	}
}

// 2. Cloud plan validation succeeds for approved plans across AWS, Azure, GCP.
func TestMKT04_CloudMarketplaceValidPlans(t *testing.T) {
	ctx := context.Background()

	testCases := []struct {
		provider  LicenseProvider
		subID     string
		planID    string
		wantOffer OfferType
		wantMaxDB int
	}{
		{
			provider:  ProviderAWS,
			subID:     "sub-aws-prod-100",
			planID:    "qubesight-ee-contract",
			wantOffer: OfferContract,
			wantMaxDB: 50,
		},
		{
			provider:  ProviderAWS,
			subID:     "sub-aws-prod-101",
			planID:    "qubesight-ee-metered",
			wantOffer: OfferMetered,
			wantMaxDB: -1,
		},
		{
			provider:  ProviderAzure,
			subID:     "sub-azure-prod-200",
			planID:    "qubesight-azure-contract",
			wantOffer: OfferContract,
			wantMaxDB: 50,
		},
		{
			provider:  ProviderAzure,
			subID:     "sub-azure-prod-201",
			planID:    "qubesight-azure-metered",
			wantOffer: OfferMetered,
			wantMaxDB: -1,
		},
		{
			provider:  ProviderGCP,
			subID:     "sub-gcp-prod-300",
			planID:    "qubesight-gcp-contract",
			wantOffer: OfferContract,
			wantMaxDB: 50,
		},
	}

	for _, tc := range testCases {
		t.Run(fmt.Sprintf("%s_%s", tc.provider, tc.planID), func(t *testing.T) {
			repo := metadata.NewMemoryRepository()
			keyStore := NewTrustedKeyStore()
			mgr := withMarketplaceSimulators(NewLicenseManager(repo, keyStore, "deploy-cloud-01", "node-master"))

			status, err := mgr.ActivateMarketplace(ctx, tc.provider, tc.subID, tc.planID, "cloud-admin")
			if err != nil {
				t.Fatalf("expected valid marketplace activation to succeed: %v", err)
			}

			if !status.Valid || !status.Active {
				t.Fatalf("expected active status: %+v", status)
			}
			if status.Provider != string(tc.provider) {
				t.Errorf("expected provider %s, got %s", tc.provider, status.Provider)
			}
			if status.OfferType != string(tc.wantOffer) {
				t.Errorf("expected offer type %s, got %s", tc.wantOffer, status.OfferType)
			}
			if status.MaxMonitoredDatabases != tc.wantMaxDB {
				t.Errorf("expected max DB %d, got %d", tc.wantMaxDB, status.MaxMonitoredDatabases)
			}
			if status.SubscriptionID != tc.subID {
				t.Errorf("expected subscription ID %s, got %s", tc.subID, status.SubscriptionID)
			}
			if status.PlanID != tc.planID {
				t.Errorf("expected plan ID %s, got %s", tc.planID, status.PlanID)
			}
		})
	}
}

// 3. Fake plan ID rejection and preservation of existing active license.
func TestMKT04_FakePlanIDRejection(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := NewTrustedKeyStore()
	mgr := withMarketplaceSimulators(NewLicenseManager(repo, keyStore, "deploy-01", "node-01"))

	// First activate a valid AWS contract plan
	_, err := mgr.ActivateMarketplace(ctx, ProviderAWS, "sub-valid-1", "qubesight-ee-contract", "admin")
	if err != nil {
		t.Fatalf("setup valid activation failed: %v", err)
	}

	// Attempt to activate with fake plain-text plan IDs
	fakePlans := []string{
		"qubesight-free-hacked",
		"fake-enterprise-plan",
		"admin-bypass-tier",
		"",
	}

	for _, fakePlan := range fakePlans {
		_, err := mgr.ActivateMarketplace(ctx, ProviderAWS, "sub-fake", fakePlan, "attacker")
		if !errors.Is(err, ErrInvalidMarketplacePlan) && !errors.Is(err, ErrMarketplaceAuthFailed) {
			t.Fatalf("expected ErrInvalidMarketplacePlan or ErrMarketplaceAuthFailed for fake plan '%s', got: %v", fakePlan, err)
		}
	}

	// Verify that the existing active license is preserved completely intact!
	status, err := mgr.GetStatus(ctx)
	if err != nil {
		t.Fatalf("failed to get status: %v", err)
	}
	if status.PlanID != "qubesight-ee-contract" || !status.Active {
		t.Fatalf("expected active license to remain 'qubesight-ee-contract', got: %+v", status)
	}

	// Verify audit logs show rejection
	auditLogs, err := mgr.GetAuditLogs(ctx, 10)
	if err != nil {
		t.Fatalf("failed to get audit logs: %v", err)
	}
	foundReject := false
	for _, entry := range auditLogs {
		if entry.Action == "reject" {
			foundReject = true
			break
		}
	}
	if !foundReject {
		t.Fatal("expected audit log to record rejection of fake marketplace plan")
	}
}

// 4. Deduplication prevents double billing within the same hour.
func TestMKT04_DeduplicationPreventsDoubleBilling(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := NewTrustedKeyStore()
	mgr := withMarketplaceSimulators(NewLicenseManager(repo, keyStore, "deploy-metered-01", "node-01"))

	// Register 5 active database assets
	for i := 1; i <= 5; i++ {
		_ = repo.RegisterAsset(ctx, &metadata.Asset{
			ID:         fmt.Sprintf("asset-%d", i),
			Name:       fmt.Sprintf("DB %d", i),
			SourceType: metadata.SourceTypeKinesis,
			SourceID:   "k1",
			Status:     "active",
		})
	}

	// Activate metered AWS subscription
	_, err := mgr.ActivateMarketplace(ctx, ProviderAWS, "sub-metered-888", "qubesight-ee-metered", "admin")
	if err != nil {
		t.Fatalf("failed to activate metered subscription: %v", err)
	}

	fixedHour := time.Date(2026, 9, 14, 15, 30, 0, 0, time.UTC)

	// 1st recording at 15:30 -> succeeds
	rec1, err := mgr.RecordHourlyUsage(ctx, fixedHour)
	if err != nil {
		t.Fatalf("first hourly record must succeed: %v", err)
	}
	if rec1 == nil || rec1.Quantity != 5 {
		t.Fatalf("unexpected record: %+v", rec1)
	}

	// 2nd recording at 15:45 (same hour) -> deduplicated! Returns ErrDuplicateMeteringRecord
	sameHourLater := time.Date(2026, 9, 14, 15, 45, 0, 0, time.UTC)
	rec2, err := mgr.RecordHourlyUsage(ctx, sameHourLater)
	if !errors.Is(err, ErrDuplicateMeteringRecord) {
		t.Fatalf("expected ErrDuplicateMeteringRecord on duplicate hourly call, got: %v", err)
	}
	if rec2.RecordID != rec1.RecordID {
		t.Fatalf("expected same record ID for duplicate check: %s vs %s", rec2.RecordID, rec1.RecordID)
	}

	// 3rd recording at 16:05 (next hour) -> succeeds as distinct billing record
	nextHour := time.Date(2026, 9, 14, 16, 5, 0, 0, time.UTC)
	rec3, err := mgr.RecordHourlyUsage(ctx, nextHour)
	if err != nil {
		t.Fatalf("next hour recording must succeed: %v", err)
	}
	if rec3.RecordID == rec1.RecordID {
		t.Fatalf("record IDs must differ for different hours")
	}
}

// 5. Pod and node horizontal scaling does not invalidate marketplace licenses.
func TestMKT04_PodAndNodeScalingTolerance(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := NewTrustedKeyStore()

	// Marketplace deployment ID is fixed cluster-wide
	deploymentID := "k8s-prod-cluster-east"

	mgr := withMarketplaceSimulators(NewLicenseManager(repo, keyStore, deploymentID, "worker-pod-1"))
	_, err := mgr.ActivateMarketplace(ctx, ProviderAWS, "sub-scale-1", "qubesight-ee-contract", "admin")
	if err != nil {
		t.Fatalf("activation failed: %v", err)
	}

	// Simulate horizontal pod autoscaling: 10 different worker pod IDs and dynamic node names
	podNames := []string{
		"worker-deployment-7f89b-xjk2a",
		"worker-deployment-7f89b-m91ar",
		"worker-deployment-7f89b-pq441",
		"clickhouse-shard-0-replica-1",
		"clickhouse-shard-1-replica-0",
	}

	for _, pod := range podNames {
		// New manager instance simulating worker pod booting up with its own pod hostname
		podMgr := withMarketplaceSimulators(NewLicenseManager(repo, keyStore, deploymentID, pod))
		if err := podMgr.Init(ctx); err != nil {
			t.Fatalf("pod %s failed to init license manager: %v", pod, err)
		}

		st, err := podMgr.GetStatus(ctx)
		if err != nil {
			t.Fatalf("pod %s failed to get license status: %v", pod, err)
		}
		if !st.Valid || !st.Active {
			t.Fatalf("pod %s saw invalid license: %+v", pod, st)
		}
		if st.DeploymentID != deploymentID {
			t.Fatalf("pod %s deployment ID mismatch: %s", pod, st.DeploymentID)
		}
	}
}

// 6. Outbox persistence, network retry and graceful offline recovery.
func TestMKT04_OutboxQueuingAndNetworkRetry(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	keyStore := NewTrustedKeyStore()
	mgr := withMarketplaceSimulators(NewLicenseManager(repo, keyStore, "deploy-retry-01", "node-01"))

	// Get AWS adapter and simulate network offline
	awsAdapter := NewAWSMarketplaceAdapter()
	awsAdapter.SetOfflineSimulation(true)
	mgr.RegisterMarketplaceAdapter(awsAdapter)

	// Activate while network is online briefly
	awsAdapter.SetOfflineSimulation(false)
	_, err := mgr.ActivateMarketplace(ctx, ProviderAWS, "sub-retry-99", "qubesight-ee-metered", "admin")
	if err != nil {
		t.Fatalf("activation failed: %v", err)
	}

	// Register 3 active databases
	for i := 1; i <= 3; i++ {
		_ = repo.RegisterAsset(ctx, &metadata.Asset{
			ID:         fmt.Sprintf("db-retry-%d", i),
			Name:       fmt.Sprintf("DB %d", i),
			SourceType: metadata.SourceTypeKinesis,
			SourceID:   "k1",
			Status:     "active",
		})
	}

	// Record usage
	fixedTime := time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)
	_, err = mgr.RecordHourlyUsage(ctx, fixedTime)
	if err != nil {
		t.Fatalf("failed to record hourly usage: %v", err)
	}

	// Simulate network disconnection before flush
	awsAdapter.SetOfflineSimulation(true)

	// Flush outbox during network outage
	delivered, flushErr := mgr.FlushMeteringOutbox(ctx)
	if !errors.Is(flushErr, ErrMarketplaceNetworkOffline) {
		t.Fatalf("expected ErrMarketplaceNetworkOffline during outage, got: %v", flushErr)
	}
	if delivered != 0 {
		t.Fatalf("expected 0 delivered records during outage, got: %d", delivered)
	}

	// Verify record is preserved in outbox with attempt count incremented
	undelivered, err := repo.ListUndeliveredMeteringRecords(ctx, 100)
	if err != nil {
		t.Fatalf("failed to list outbox: %v", err)
	}
	if len(undelivered) != 1 {
		t.Fatalf("expected 1 queued record in outbox, got %d", len(undelivered))
	}
	if undelivered[0].Attempts != 1 {
		t.Errorf("expected attempts to be 1, got %d", undelivered[0].Attempts)
	}
	if undelivered[0].LastError == "" {
		t.Errorf("expected last_error to be populated")
	}

	// Network recovers
	awsAdapter.SetOfflineSimulation(false)

	// Flush again
	delivered2, err := mgr.FlushMeteringOutbox(ctx)
	if err != nil {
		t.Fatalf("expected successful flush after network recovery: %v", err)
	}
	if delivered2 != 1 {
		t.Fatalf("expected 1 delivered record, got: %d", delivered2)
	}

	// Verify outbox is now empty (delivered: true)
	undeliveredAfter, err := repo.ListUndeliveredMeteringRecords(ctx, 100)
	if err != nil {
		t.Fatalf("failed to list outbox after delivery: %v", err)
	}
	if len(undeliveredAfter) != 0 {
		t.Fatalf("expected 0 undelivered records after successful flush, got: %d", len(undeliveredAfter))
	}

	// Verify adapter received usage
	emitted := awsAdapter.GetEmittedUsage()
	if len(emitted) != 1 || emitted[0].Quantity != 3 {
		t.Fatalf("unexpected emitted usage in adapter: %+v", emitted)
	}
}
