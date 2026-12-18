// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
)

// MarketplaceSubscriptionInfo represents verified subscription state returned by a cloud marketplace adapter.
type MarketplaceSubscriptionInfo struct {
	Provider       LicenseProvider `json:"provider"`
	SubscriptionID string          `json:"subscription_id"`
	CustomerID     string          `json:"customer_id"`
	PlanID         string          `json:"plan_id"`
	OfferType      OfferType       `json:"offer_type"`
	Status         string          `json:"status"` // "active", "suspended", "cancelled"
	MaxDatabases   int             `json:"max_databases"`
	Entitlements   []string        `json:"entitlements"`
	ExpiresAt      time.Time       `json:"expires_at"`
}

// MarketplaceAdapter abstracts provider-specific entitlement resolution and metered usage emission.
type MarketplaceAdapter interface {
	Provider() LicenseProvider
	ValidateSubscription(ctx context.Context, subID, planID string) (*MarketplaceSubscriptionInfo, error)
	EmitUsage(ctx context.Context, record *metadata.MarketplaceMeteringRecord) error
}

// Standard enterprise entitlements granted to commercial marketplace subscriptions.
var defaultMarketplaceEntitlements = []string{
	"all",
	"guardium_sync",
	"sso",
	"restore_analysis",
	"compliance_reporting",
}

// =========================================================================
// Marketplace SIMULATORS (AWS / Azure / GCP)
//
// The three adapters below do NOT go to a real marketplace API: they treat every non-empty subscription ID as "active" according to a fixed plan list,
// and write usage to memory only. They are for tests only; NewMarketplaceMeteringManager does NOT REGISTER them (in production, marketplace activation is rejected with
// ErrUnsupportedProvider). It stays this way until a real integration is written.
// =========================================================================

// =========================================================================
// AWS Marketplace Adapter (simulator)
// =========================================================================

type AWSMarketplaceAdapter struct {
	mu           sync.RWMutex
	offlineSim   bool
	plans        map[string]OfferType
	emittedUsage []*metadata.MarketplaceMeteringRecord
}

func NewAWSMarketplaceAdapter() *AWSMarketplaceAdapter {
	return &AWSMarketplaceAdapter{
		plans: map[string]OfferType{
			"qubesight-ee-contract": OfferContract,
			"qubesight-ee-metered":  OfferMetered,
			"qubesight-ee-byol":     OfferBYOL,
		},
		emittedUsage: make([]*metadata.MarketplaceMeteringRecord, 0),
	}
}

func (a *AWSMarketplaceAdapter) SetOfflineSimulation(offline bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.offlineSim = offline
}

func (a *AWSMarketplaceAdapter) Provider() LicenseProvider {
	return ProviderAWS
}

func (a *AWSMarketplaceAdapter) ValidateSubscription(ctx context.Context, subID, planID string) (*MarketplaceSubscriptionInfo, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.offlineSim {
		return nil, ErrMarketplaceNetworkOffline
	}

	subID = strings.TrimSpace(subID)
	planID = strings.TrimSpace(planID)
	if subID == "" {
		return nil, fmt.Errorf("%w: missing subscription_id", ErrMarketplaceAuthFailed)
	}

	offerType, ok := a.plans[planID]
	if !ok {
		return nil, fmt.Errorf("%w: unrecognized AWS plan '%s'", ErrInvalidMarketplacePlan, planID)
	}

	maxDB := 50
	if offerType == OfferMetered || offerType == OfferBYOL {
		maxDB = -1 // unconstrained, metered per active db
	}

	return &MarketplaceSubscriptionInfo{
		Provider:       ProviderAWS,
		SubscriptionID: subID,
		CustomerID:     fmt.Sprintf("aws-cust-%s", subID),
		PlanID:         planID,
		OfferType:      offerType,
		Status:         "active",
		MaxDatabases:   maxDB,
		Entitlements:   defaultMarketplaceEntitlements,
		ExpiresAt:      time.Now().UTC().Add(365 * 24 * time.Hour),
	}, nil
}

func (a *AWSMarketplaceAdapter) EmitUsage(ctx context.Context, record *metadata.MarketplaceMeteringRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.offlineSim {
		return ErrMarketplaceNetworkOffline
	}

	if record.Provider != string(ProviderAWS) {
		return fmt.Errorf("provider mismatch: expected %s, got %s", ProviderAWS, record.Provider)
	}

	a.emittedUsage = append(a.emittedUsage, record)
	return nil
}

func (a *AWSMarketplaceAdapter) GetEmittedUsage() []*metadata.MarketplaceMeteringRecord {
	a.mu.RLock()
	defer a.mu.RUnlock()
	copied := make([]*metadata.MarketplaceMeteringRecord, len(a.emittedUsage))
	copy(copied, a.emittedUsage)
	return copied
}

// =========================================================================
// Azure Marketplace Adapter
// =========================================================================

type AzureMarketplaceAdapter struct {
	mu           sync.RWMutex
	offlineSim   bool
	plans        map[string]OfferType
	emittedUsage []*metadata.MarketplaceMeteringRecord
}

func NewAzureMarketplaceAdapter() *AzureMarketplaceAdapter {
	return &AzureMarketplaceAdapter{
		plans: map[string]OfferType{
			"qubesight-azure-contract": OfferContract,
			"qubesight-azure-metered":  OfferMetered,
			"qubesight-azure-byol":     OfferBYOL,
		},
		emittedUsage: make([]*metadata.MarketplaceMeteringRecord, 0),
	}
}

func (a *AzureMarketplaceAdapter) SetOfflineSimulation(offline bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.offlineSim = offline
}

func (a *AzureMarketplaceAdapter) Provider() LicenseProvider {
	return ProviderAzure
}

func (a *AzureMarketplaceAdapter) ValidateSubscription(ctx context.Context, subID, planID string) (*MarketplaceSubscriptionInfo, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.offlineSim {
		return nil, ErrMarketplaceNetworkOffline
	}

	subID = strings.TrimSpace(subID)
	planID = strings.TrimSpace(planID)
	if subID == "" {
		return nil, fmt.Errorf("%w: missing subscription_id", ErrMarketplaceAuthFailed)
	}

	offerType, ok := a.plans[planID]
	if !ok {
		return nil, fmt.Errorf("%w: unrecognized Azure plan '%s'", ErrInvalidMarketplacePlan, planID)
	}

	maxDB := 50
	if offerType == OfferMetered || offerType == OfferBYOL {
		maxDB = -1
	}

	return &MarketplaceSubscriptionInfo{
		Provider:       ProviderAzure,
		SubscriptionID: subID,
		CustomerID:     fmt.Sprintf("azure-sub-%s", subID),
		PlanID:         planID,
		OfferType:      offerType,
		Status:         "active",
		MaxDatabases:   maxDB,
		Entitlements:   defaultMarketplaceEntitlements,
		ExpiresAt:      time.Now().UTC().Add(365 * 24 * time.Hour),
	}, nil
}

func (a *AzureMarketplaceAdapter) EmitUsage(ctx context.Context, record *metadata.MarketplaceMeteringRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.offlineSim {
		return ErrMarketplaceNetworkOffline
	}

	if record.Provider != string(ProviderAzure) {
		return fmt.Errorf("provider mismatch: expected %s, got %s", ProviderAzure, record.Provider)
	}

	a.emittedUsage = append(a.emittedUsage, record)
	return nil
}

// =========================================================================
// GCP Marketplace Adapter
// =========================================================================

type GCPMarketplaceAdapter struct {
	mu           sync.RWMutex
	offlineSim   bool
	plans        map[string]OfferType
	emittedUsage []*metadata.MarketplaceMeteringRecord
}

func NewGCPMarketplaceAdapter() *GCPMarketplaceAdapter {
	return &GCPMarketplaceAdapter{
		plans: map[string]OfferType{
			"qubesight-gcp-contract": OfferContract,
			"qubesight-gcp-metered":  OfferMetered,
			"qubesight-gcp-byol":     OfferBYOL,
		},
		emittedUsage: make([]*metadata.MarketplaceMeteringRecord, 0),
	}
}

func (a *GCPMarketplaceAdapter) SetOfflineSimulation(offline bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.offlineSim = offline
}

func (a *GCPMarketplaceAdapter) Provider() LicenseProvider {
	return ProviderGCP
}

func (a *GCPMarketplaceAdapter) ValidateSubscription(ctx context.Context, subID, planID string) (*MarketplaceSubscriptionInfo, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if a.offlineSim {
		return nil, ErrMarketplaceNetworkOffline
	}

	subID = strings.TrimSpace(subID)
	planID = strings.TrimSpace(planID)
	if subID == "" {
		return nil, fmt.Errorf("%w: missing subscription_id", ErrMarketplaceAuthFailed)
	}

	offerType, ok := a.plans[planID]
	if !ok {
		return nil, fmt.Errorf("%w: unrecognized GCP plan '%s'", ErrInvalidMarketplacePlan, planID)
	}

	maxDB := 50
	if offerType == OfferMetered || offerType == OfferBYOL {
		maxDB = -1
	}

	return &MarketplaceSubscriptionInfo{
		Provider:       ProviderGCP,
		SubscriptionID: subID,
		CustomerID:     fmt.Sprintf("gcp-proj-%s", subID),
		PlanID:         planID,
		OfferType:      offerType,
		Status:         "active",
		MaxDatabases:   maxDB,
		Entitlements:   defaultMarketplaceEntitlements,
		ExpiresAt:      time.Now().UTC().Add(365 * 24 * time.Hour),
	}, nil
}

func (a *GCPMarketplaceAdapter) EmitUsage(ctx context.Context, record *metadata.MarketplaceMeteringRecord) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.offlineSim {
		return ErrMarketplaceNetworkOffline
	}

	if record.Provider != string(ProviderGCP) {
		return fmt.Errorf("provider mismatch: expected %s, got %s", ProviderGCP, record.Provider)
	}

	a.emittedUsage = append(a.emittedUsage, record)
	return nil
}

// =========================================================================
// Offline File Adapter (Zero Egress)
// =========================================================================

type OfflineAdapter struct{}

func NewOfflineAdapter() *OfflineAdapter {
	return &OfflineAdapter{}
}

func (a *OfflineAdapter) Provider() LicenseProvider {
	return ProviderOffline
}

func (a *OfflineAdapter) ValidateSubscription(ctx context.Context, subID, planID string) (*MarketplaceSubscriptionInfo, error) {
	return nil, fmt.Errorf("offline provider utilizes cryptographically signed .lic files; direct cloud marketplace validation is not supported")
}

func (a *OfflineAdapter) EmitUsage(ctx context.Context, record *metadata.MarketplaceMeteringRecord) error {
	// Invariant: offline license produces ZERO network egress
	return nil
}

// =========================================================================
// Marketplace Metering Manager
// =========================================================================

type MarketplaceMeteringManager struct {
	repo     metadata.Repository
	mu       sync.RWMutex
	adapters map[LicenseProvider]MarketplaceAdapter
}

func NewMarketplaceMeteringManager(repo metadata.Repository) *MarketplaceMeteringManager {
	mgr := &MarketplaceMeteringManager{
		repo:     repo,
		adapters: make(map[LicenseProvider]MarketplaceAdapter),
	}
	// Offline adapter only: the cloud marketplace adapters are simulators and are not registered in production (see above).
	mgr.RegisterAdapter(NewOfflineAdapter())
	return mgr
}

func (m *MarketplaceMeteringManager) RegisterAdapter(adapter MarketplaceAdapter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.adapters[adapter.Provider()] = adapter
}

func (m *MarketplaceMeteringManager) GetAdapter(provider LicenseProvider) (MarketplaceAdapter, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ad, ok := m.adapters[provider]
	return ad, ok
}

// RecordHourlyUsage ensures deterministic deduplication per (provider, subscription, dimension, hour).
// Duplicate recording calls within the same hour will return ErrDuplicateMeteringRecord, preventing double billing.
func (m *MarketplaceMeteringManager) RecordHourlyUsage(
	ctx context.Context,
	provider LicenseProvider,
	subscriptionID, dimension string,
	quantity int,
	recordTime time.Time,
) (*metadata.MarketplaceMeteringRecord, error) {
	canonicalProvider := NormalizeProvider(string(provider))
	if canonicalProvider == ProviderOffline {
		// Offline installations do not emit cloud marketplace metering
		return nil, nil
	}

	truncatedHour := recordTime.UTC().Truncate(time.Hour)
	recordID := fmt.Sprintf("meter:%s:%s:%s:%s",
		canonicalProvider,
		subscriptionID,
		dimension,
		truncatedHour.Format("2006010215"),
	)

	// Check idempotency / deduplication
	existing, err := m.repo.GetMeteringRecord(ctx, recordID)
	if err == nil && existing != nil {
		return existing, ErrDuplicateMeteringRecord
	}

	rec := &metadata.MarketplaceMeteringRecord{
		RecordID:        recordID,
		Provider:        string(canonicalProvider),
		SubscriptionID:  subscriptionID,
		Dimension:       dimension,
		Quantity:        quantity,
		RecordTimestamp: truncatedHour,
		Delivered:       false,
		Attempts:        0,
		CreatedAt:       time.Now().UTC(),
	}

	if err := m.repo.SaveMeteringRecord(ctx, rec); err != nil {
		return nil, fmt.Errorf("failed to save metering record to outbox: %w", err)
	}

	return rec, nil
}

// FlushOutbox attempts to deliver all queued outbox records to their respective cloud provider adapters.
// On transient network failure, error details and attempt counts are updated without losing the record.
func (m *MarketplaceMeteringManager) FlushOutbox(ctx context.Context) (int, error) {
	records, err := m.repo.ListUndeliveredMeteringRecords(ctx, 100)
	if err != nil {
		return 0, fmt.Errorf("failed to list undelivered metering records: %w", err)
	}

	deliveredCount := 0
	var lastErr error

	for _, rec := range records {
		prov := NormalizeProvider(rec.Provider)
		adapter, ok := m.GetAdapter(prov)
		if !ok {
			errMsg := fmt.Sprintf("no adapter registered for provider '%s'", rec.Provider)
			_ = m.repo.UpdateMeteringRecordAttempt(ctx, rec.RecordID, errMsg)
			lastErr = ErrUnsupportedProvider
			continue
		}

		if err := adapter.EmitUsage(ctx, &rec); err != nil {
			_ = m.repo.UpdateMeteringRecordAttempt(ctx, rec.RecordID, err.Error())
			lastErr = err
			continue
		}

		now := time.Now().UTC()
		if err := m.repo.MarkMeteringRecordDelivered(ctx, rec.RecordID, now); err != nil {
			lastErr = err
			continue
		}
		deliveredCount++
	}

	return deliveredCount, lastErr
}
