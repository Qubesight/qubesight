// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/metadata"
)

// LicenseManager coordinates license validation, persistent storage, and runtime entitlement enforcement.
type LicenseManager struct {
	mu             sync.RWMutex
	repo           metadata.Repository
	keyStore       *TrustedKeyStore
	deploymentID   string
	nodeID         string
	cachedClaims   *LicenseClaims
	cachedRawToken string
	meteringMgr    *MarketplaceMeteringManager
	// countMonitored: the number of "monitored databases" counted in the license (SetMonitoredDatabaseCounter). If none is supplied, the registered asset inventory
	// (metadata_assets, status active) is counted.
	countMonitored func(ctx context.Context) (int, error)
	// market: cloud marketplace entitlement check (UseAWSMarketplace); nil = offline license file.
	market *marketplaceRuntime
	// trialDB / trial: marketplace trial (trial.go). If there is no real Enterprise license, a running trial turns on Enterprise.
	trialDB func() *sql.DB
	trial   *Trial
	// testMaxDB: a test setting that only LOWERS the limit, for trying the overage warning (entitlement.go, license_test_max_databases); 0 = none.
	testMaxDB int
	// azure: entitlement from the Azure Marketplace plan (azure_plan.go); nil = not an Azure installation.
	azure *azurePlanRuntime
	// trialExpected / trialWatchUntil: on a marketplace installation first boot writes the trial within a few seconds (trial.go TrialPending).
	trialExpected   bool
	trialWatchUntil time.Time
}

// SetMonitoredDatabaseCounter supplies the source of the monitored database count counted against the license limit. In the product this is the database servers whose activity was seen in the logs within the last
// MonitoredWindowDays days (metadata.PostgresRepository.CountMonitoredDatabases): there is no UI flow that fills the registered asset
// inventory, that table holds only rows added manually/by API (lab: a single test record; in reality 6 servers).
func (m *LicenseManager) SetMonitoredDatabaseCounter(f func(ctx context.Context) (int, error)) {
	m.mu.Lock()
	m.countMonitored = f
	m.mu.Unlock()
}

// MonitoredWindowDays: the number of most recent days in which a database server's activity must have been seen in the logs for it to count as "monitored".
const MonitoredWindowDays = 30

// monitoredCount is the number of monitored databases counted in the license.
func (m *LicenseManager) monitoredCount(ctx context.Context) (int, error) {
	m.mu.RLock()
	f := m.countMonitored
	m.mu.RUnlock()
	if f != nil {
		return f(ctx)
	}
	assets, err := m.repo.ListAssets(ctx, metadata.AssetFilter{Status: "active"})
	if err != nil {
		return 0, err
	}
	return len(assets), nil
}

// NewLicenseManager creates a new license manager.
func NewLicenseManager(repo metadata.Repository, keyStore *TrustedKeyStore, deploymentID, nodeID string) *LicenseManager {
	if deploymentID == "" {
		deploymentID = "qs-default-deployment"
	}
	if nodeID == "" {
		nodeID = "qs-node-primary"
	}
	return &LicenseManager{
		repo:         repo,
		keyStore:     keyStore,
		deploymentID: deploymentID,
		nodeID:       nodeID,
		meteringMgr:  NewMarketplaceMeteringManager(repo),
	}
}

// RegisterMarketplaceAdapter registers a custom cloud provider adapter.
func (m *LicenseManager) RegisterMarketplaceAdapter(adapter MarketplaceAdapter) {
	m.meteringMgr.RegisterAdapter(adapter)
}

// Init loads the current active license from repository on startup.
func (m *LicenseManager) Init(ctx context.Context) error {
	m.refreshTrial(ctx)
	claims, raw, err := m.load(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.cachedClaims = claims
	m.cachedRawToken = raw
	m.mu.Unlock()
	return nil
}

// Reload re-reads the stored license. In a cluster the license is loaded on one node; it is called regularly (StartAutoReload) so that the other nodes (and workers) see the new license without
// a restart. If the database is unreachable the license in hand is kept.
func (m *LicenseManager) Reload(ctx context.Context) error {
	// It is not re-verified if the record has not changed: a small clock difference between nodes (the clock-rollback check) must not drop a running license.
	// Expiry is checked separately in IsEnterprise.
	m.refreshTrial(ctx)
	stored, err := m.repo.GetActiveLicense(ctx)
	if err != nil && !errors.Is(err, metadata.ErrNotFound) {
		return err
	}
	m.mu.RLock()
	same := (err == nil && stored.RawToken == m.cachedRawToken && m.cachedClaims != nil) || (err != nil && m.cachedClaims == nil)
	m.mu.RUnlock()
	if same {
		return nil
	}
	claims, raw, err := m.load(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if raw != m.cachedRawToken {
		if claims != nil {
			log.Printf("[license] license reloaded: %s (%s)", claims.LicenseID, claims.Edition)
		} else if m.cachedClaims != nil {
			log.Printf("[license] no active license, running as the Community edition")
		}
	}
	m.cachedClaims = claims
	m.cachedRawToken = raw
	m.mu.Unlock()
	return nil
}

// StartAutoReload runs Reload in the background at the given interval.
func (m *LicenseManager) StartAutoReload(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Minute
	}
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c, cancel := context.WithTimeout(ctx, 15*time.Second)
				if err := m.Reload(c); err != nil {
					log.Printf("[license] could not reload the license (keeping the current one): %v", err)
				}
				cancel()
			}
		}
	}()
}

// IsEnterprise says whether Enterprise features are on: a valid, Enterprise-edition license is loaded and its term (including the grace period) has not
// expired -- or there is no license and the marketplace trial is running. When the term ends the product returns to Community; Community ingest sources and stored
// data are not affected, Enterprise ingest sources (Event Hub, Kinesis, CloudWatch Logs) pause without loss (worker/license_gate.go).
func (m *LicenseManager) IsEnterprise() bool {
	if m.licensedEnterprise() {
		return true
	}
	return m.Trial().Active(time.Now())
}

// licensedEnterprise: a real (non-trial) Enterprise license is valid.
func (m *LicenseManager) licensedEnterprise() bool {
	m.mu.RLock()
	c := m.cachedClaims
	m.mu.RUnlock()
	if c == nil || !strings.EqualFold(strings.TrimSpace(c.Edition), "enterprise") {
		return false
	}
	if c.ExpiresAt > 0 && time.Now().Unix() > c.ExpiresAt+int64(c.GracePeriodDays)*86400 {
		return false
	}
	if c.marketplaceUnverified(time.Now()) {
		return false
	}
	return true
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// OfflineLicenseToken is the text (JWS) of the installed offline license file; it is empty for a marketplace record or when there is no license. The update
// channel's download authorization sends it as proof of license (the channel server verifies it with the same embedded key).
func (m *LicenseManager) OfflineLicenseToken() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.cachedClaims == nil || strings.HasPrefix(m.cachedRawToken, "marketplace:") {
		return ""
	}
	return m.cachedRawToken
}

// IsAWSMarketplace says that the Enterprise entitlement comes from AWS Marketplace.
func (m *LicenseManager) IsAWSMarketplace() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cachedClaims != nil && NormalizeProvider(m.cachedClaims.Provider) == ProviderAWS
}

// load reads and verifies the stored active license. If there is no record or it cannot be verified it returns (nil, "", nil): the product runs unlicensed.
func (m *LicenseManager) load(ctx context.Context) (*LicenseClaims, string, error) {
	now := time.Now().UTC()
	lastSeen, _ := m.repo.RecordSystemTime(ctx, now)

	stored, err := m.repo.GetActiveLicense(ctx)
	if err != nil {
		if errors.Is(err, metadata.ErrNotFound) {
			return nil, "", nil
		}
		return nil, "", err
	}

	var claims *LicenseClaims
	if strings.HasPrefix(stored.RawToken, "marketplace:") {
		var c LicenseClaims
		if err := json.Unmarshal([]byte(stored.ClaimsJSON), &c); err != nil {
			log.Printf("[license] could not read the stored marketplace license (%s): %v", stored.LicenseID, err)
			return nil, "", nil
		}
		// An unsigned marketplace record is trusted only if its provider's adapter is registered. The product has no real marketplace integration;
		// so a record "activated" with the simulator of older versions is not counted as an Enterprise license.
		if _, ok := m.meteringMgr.GetAdapter(NormalizeProvider(c.Provider)); !ok || NormalizeProvider(c.Provider) == ProviderOffline {
			log.Printf("[license] the stored marketplace license (%s, %s) was ignored: this version has no %s integration", stored.LicenseID, c.Provider, c.Provider)
			return nil, "", nil
		}
		claims = &c
	} else {
		claims, err = ValidateToken(stored.RawToken, m.keyStore, now, m.deploymentID, m.nodeID, lastSeen)
		if err != nil {
			// License invalid or expired; run unlicensed - but say why.
			log.Printf("[license] the stored license (%s) could not be verified, running unlicensed: %v", stored.LicenseID, err)
			return nil, "", nil
		}
	}
	return claims, stored.RawToken, nil
}

// UploadLicense performs atomic validation, limit checking, activation, and audit logging.
// If the uploaded token fails validation, existing active license is preserved completely intact.
func (m *LicenseManager) UploadLicense(ctx context.Context, rawToken, actor string) (*LicenseStatus, error) {
	if actor == "" {
		actor = "administrator"
	}

	now := time.Now().UTC()
	lastSeen, err := m.repo.RecordSystemTime(ctx, now)
	if err != nil && !errors.Is(err, metadata.ErrNotFound) {
		// Log or proceed with caution
	}

	// 1. Strict Cryptographic & Business Rule Validation
	var claims *LicenseClaims
	if m.keyStore == nil || m.keyStore.Len() == 0 {
		// If the trust store is empty no file can be verified: the reason is stated explicitly instead of "unknown kid".
		err = ErrNoTrustedKeys
	} else {
		claims, err = ValidateToken(rawToken, m.keyStore, now, m.deploymentID, m.nodeID, lastSeen)
	}
	if err != nil {
		// Audit rejection without altering existing license
		_ = m.repo.SaveLicenseAudit(ctx, &metadata.LicenseAuditEntry{
			LicenseID: "unknown",
			Action:    "reject",
			Actor:     actor,
			Details:   fmt.Sprintf("Validation failed: %v", err),
			CreatedAt: now,
		})
		return nil, fmt.Errorf("licence validation failed: %w", err)
	}

	// 2. Monitored Database Limit Check
	activeCount, err := m.monitoredCount(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to count monitored databases for licence verification: %w", err)
	}

	// A license smaller than the limit is NOT REJECTED (user decision, 12 Nov 2026): rejecting would drop the product to Community when the old license ends and would
	// stop Enterprise ingest. The license activates, the overage becomes a persistent warning (Assurance Center critical item, banner on every page,
	// daily notification; see entitlement.go) and "accepted below the limit" is written to the audit record.
	undersized := ""
	if claims.MaxMonitoredDatabases > 0 && activeCount > claims.MaxMonitoredDatabases {
		undersized = fmt.Sprintf("; accepted below current usage: %d monitored databases > limit %d (over-entitlement warning stays until a larger licence is installed)", activeCount, claims.MaxMonitoredDatabases)
	}

	// 3. Atomic Database Activation
	claimsJSON, _ := json.Marshal(claims)
	stored := &metadata.StoredLicense{
		LicenseID:  claims.LicenseID,
		CustomerID: claims.CustomerID,
		Edition:    claims.Edition,
		RawToken:   rawToken,
		ClaimsJSON: string(claimsJSON),
		IsActive:   true,
		IssuedAt:   time.Unix(claims.IssuedAt, 0).UTC(),
		NotBefore:  time.Unix(claims.NotBefore, 0).UTC(),
		ExpiresAt:  time.Unix(claims.ExpiresAt, 0).UTC(),
		CreatedAt:  now,
	}

	if err := m.repo.SaveLicense(ctx, stored); err != nil {
		return nil, fmt.Errorf("failed to persist active licence in metadata: %w", err)
	}

	// 4. Update In-Memory Cache
	m.mu.Lock()
	m.cachedClaims = claims
	m.cachedRawToken = rawToken
	m.mu.Unlock()

	// 5. Audit Successful Activation
	_ = m.repo.SaveLicenseAudit(ctx, &metadata.LicenseAuditEntry{
		LicenseID: claims.LicenseID,
		Action:    "activate",
		Actor:     actor,
		Details:   fmt.Sprintf("Activated edition=%s for customer=%s (limit: %d DBs)%s", claims.Edition, claims.CustomerID, claims.MaxMonitoredDatabases, undersized),
		CreatedAt: now,
	})

	return m.GetStatus(ctx)
}

// GetStatus returns the current live license status and database count.
func (m *LicenseManager) GetStatus(ctx context.Context) (*LicenseStatus, error) {
	st, err := m.getStatus(ctx)
	if st != nil {
		st.PausedIngest = m.PausedIngestSources(ctx)
	}
	return st, err
}

func (m *LicenseManager) getStatus(ctx context.Context) (*LicenseStatus, error) {
	m.mu.RLock()
	claims := m.cachedClaims
	m.mu.RUnlock()

	now := time.Now().UTC()
	_, _ = m.repo.RecordSystemTime(ctx, now)

	activeCount, _ := m.monitoredCount(ctx)

	undelivered, _ := m.repo.ListUndeliveredMeteringRecords(ctx, 100)
	undeliveredCount := len(undelivered)

	market := m.MarketplaceStatus()
	if market == nil {
		market = m.AzurePlanStatus()
	}
	trial := m.Trial()
	// Trial: while a real Enterprise license is not valid, a running trial turns on Enterprise; it appears on screen as a trial.
	if !m.licensedEnterprise() && trial.Active(now) {
		return &LicenseStatus{
			Marketplace: market, Valid: true, Active: true, Edition: "enterprise", Provider: "trial", OfferType: "trial",
			LicenseID: "trial-" + trial.Source, IssuedAt: trial.StartedAt, NotBefore: trial.StartedAt, ExpiresAt: trial.EndsAt, // with the start of the validity window (2.0.111: it showed "-- - end")
			DaysRemaining: trial.DaysLeft(now), CurrentMonitoredDatabases: activeCount,
			MaxMonitoredDatabases: -1, Entitlements: []string{"all"}, UndeliveredMeteringRecords: undeliveredCount,
			Message:     fmt.Sprintf("Enterprise trial (%s): %d days left. After it ends Enterprise ingest sources pause without data loss until a licence is installed; request a licence at support@fklabs.co.", trial.Source, trial.DaysLeft(now)),
			MessageCode: MessageTrial, MonitoredWindowDays: MonitoredWindowDays, Trial: trial.status(now),
		}, nil
	}
	if claims == nil {
		msg, code := communityMessage(trial, market, now)
		return &LicenseStatus{
			Marketplace:                market,
			Valid:                      false,
			Active:                     false,
			Edition:                    "community",
			Provider:                   string(ProviderOffline),
			OfferType:                  string(OfferBYOL),
			CurrentMonitoredDatabases:  activeCount,
			MaxMonitoredDatabases:      -1,
			Entitlements:               []string{"core_ingest", "clickhouse_query"},
			UndeliveredMeteringRecords: undeliveredCount,
			Message:                    msg,
			MessageCode:                code,
			MonitoredWindowDays:        MonitoredWindowDays,
			Trial:                      trial.status(now),
		}, nil
	}

	nowUnix := now.Unix()
	isExpired := claims.ExpiresAt > 0 && nowUnix > claims.ExpiresAt
	graceSec := int64(claims.GracePeriodDays) * 86400
	inGrace := isExpired && (nowUnix <= claims.ExpiresAt+graceSec)
	completelyExpired := claims.ExpiresAt > 0 && (nowUnix > claims.ExpiresAt+graceSec)

	daysRemaining := 0
	if claims.ExpiresAt > 0 {
		rem := time.Until(time.Unix(claims.ExpiresAt, 0))
		daysRemaining = int(rem.Hours() / 24)
		if daysRemaining < 0 {
			daysRemaining = 0
		}
	}

	msg, code := "Licence is active and valid.", MessageActive
	over := m.overEntitlementFor(ctx, activeCount)
	if over != nil {
		msg, code = fmt.Sprintf("Licensed database limit exceeded: %d monitored databases, licence covers %d. Ingestion continues; request an upgrade licence at support@fklabs.co.", over.Current, over.Max), MessageOverEntitlement
	}
	if inGrace {
		msg, code = fmt.Sprintf("Licence expired; operating under %d-day grace period.", claims.GracePeriodDays), MessageGrace
	} else if completelyExpired {
		msg, code = "Licence has expired; running in Community Edition mode. Stored logs remain accessible. "+pausedIngestSentence, MessageExpired
		if claims.VerifiedAt > 0 {
			msg, code = "The "+ProviderLabel(claims.Provider)+" entitlement has ended; Enterprise features are off. "+pausedIngestSentence+" Stored data is not affected.", MessageMarketplaceEnded
		}
	}
	unverified := claims.marketplaceUnverified(now)
	if unverified {
		msg, code = "The "+ProviderLabel(claims.Provider)+" entitlement could not be verified for too long; Enterprise features are off while the check is failing. "+pausedIngestSentence, MessageUnverified
	}
	var verifiedAt *time.Time
	if claims.VerifiedAt > 0 {
		t := time.Unix(claims.VerifiedAt, 0).UTC()
		verifiedAt = &t
	}

	provider := claims.Provider
	if provider == "" {
		provider = string(ProviderOffline)
	}
	offerType := claims.OfferType
	if offerType == "" {
		offerType = string(OfferContract)
	}

	return &LicenseStatus{
		Valid:       !completelyExpired && !unverified,
		Marketplace: market,
		VerifiedAt:  verifiedAt,
		// Active: within the license term and verified. It used to be true for every stored license: the UI showed an expired, in-grace or
		// unverifiable license as "Active" too (2.0.107). In the grace period Valid stays true (features are on), Active becomes false.
		Active:                     !isExpired && !unverified,
		LicenseID:                  claims.LicenseID,
		CustomerID:                 claims.CustomerID,
		Edition:                    claims.Edition,
		Provider:                   provider,
		OfferType:                  offerType,
		SubscriptionID:             claims.SubscriptionID,
		PlanID:                     claims.PlanID,
		IssuedAt:                   time.Unix(claims.IssuedAt, 0).UTC(),
		NotBefore:                  time.Unix(claims.NotBefore, 0).UTC(),
		ExpiresAt:                  time.Unix(claims.ExpiresAt, 0).UTC(),
		DaysRemaining:              daysRemaining,
		IsExpired:                  isExpired,
		InGracePeriod:              inGrace,
		DeploymentID:               claims.DeploymentID,
		NodeBindings:               claims.NodeBindings,
		MaxMonitoredDatabases:      claims.MaxMonitoredDatabases,
		CurrentMonitoredDatabases:  activeCount,
		Entitlements:               claims.Entitlements,
		UndeliveredMeteringRecords: undeliveredCount,
		Message:                    msg,
		MessageCode:                code,
		GracePeriodDays:            claims.GracePeriodDays,
		MonitoredWindowDays:        MonitoredWindowDays,
		Trial:                      trial.status(now),
		OverEntitlement:            over,
	}, nil
}

// ActivateMarketplace verifies a cloud marketplace subscription via adapter and activates it.
func (m *LicenseManager) ActivateMarketplace(
	ctx context.Context,
	provider LicenseProvider,
	subscriptionID, planID, actor string,
) (*LicenseStatus, error) {
	if actor == "" {
		actor = "marketplace-admin"
	}

	canonicalProvider := NormalizeProvider(string(provider))
	adapter, ok := m.meteringMgr.GetAdapter(canonicalProvider)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedProvider, provider)
	}

	// 1. Adapter validation against cloud plan allowlist and authentication
	subInfo, err := adapter.ValidateSubscription(ctx, subscriptionID, planID)
	if err != nil {
		_ = m.repo.SaveLicenseAudit(ctx, &metadata.LicenseAuditEntry{
			LicenseID: fmt.Sprintf("sub-%s", subscriptionID),
			Action:    "reject",
			Actor:     actor,
			Details:   fmt.Sprintf("Marketplace subscription validation failed (%s): %v", canonicalProvider, err),
			CreatedAt: time.Now().UTC(),
		})
		return nil, err
	}

	now := time.Now().UTC()

	// 2. Monitored database count limit verification
	activeCount, err := m.monitoredCount(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to count monitored databases for marketplace validation: %w", err)
	}
	// Same rule as the license file: if the plan limit is smaller than the current count, activation is not rejected; the overage is a persistent warning.
	undersized := ""
	if subInfo.MaxDatabases > 0 && activeCount > subInfo.MaxDatabases {
		undersized = fmt.Sprintf("; accepted below current usage: %d monitored databases > plan limit %d (over-entitlement warning stays until a larger plan or licence)", activeCount, subInfo.MaxDatabases)
	}

	// 3. Construct marketplace claims
	claims := &LicenseClaims{
		LicenseID:             fmt.Sprintf("lic-%s-%s", canonicalProvider, subInfo.SubscriptionID),
		CustomerID:            subInfo.CustomerID,
		Edition:               "enterprise",
		Provider:              string(canonicalProvider),
		OfferType:             string(subInfo.OfferType),
		SubscriptionID:        subInfo.SubscriptionID,
		PlanID:                subInfo.PlanID,
		Entitlements:          subInfo.Entitlements,
		IssuedAt:              now.Unix(),
		NotBefore:             now.Unix(),
		ExpiresAt:             subInfo.ExpiresAt.Unix(),
		GracePeriodDays:       14,
		DeploymentID:          m.deploymentID,
		NodeBindings:          []string{"*"}, // Cloud marketplace binds to cluster deployment_id; pod scaling permitted
		MaxMonitoredDatabases: subInfo.MaxDatabases,
	}

	claimsJSON, _ := json.Marshal(claims)
	rawToken := fmt.Sprintf("marketplace:%s:%s", canonicalProvider, subInfo.SubscriptionID)

	stored := &metadata.StoredLicense{
		LicenseID:  claims.LicenseID,
		CustomerID: claims.CustomerID,
		Edition:    claims.Edition,
		RawToken:   rawToken,
		ClaimsJSON: string(claimsJSON),
		IsActive:   true,
		IssuedAt:   now,
		NotBefore:  now,
		ExpiresAt:  subInfo.ExpiresAt,
		CreatedAt:  now,
	}

	if err := m.repo.SaveLicense(ctx, stored); err != nil {
		return nil, fmt.Errorf("failed to persist marketplace licence: %w", err)
	}

	// 4. Update memory cache
	m.mu.Lock()
	m.cachedClaims = claims
	m.cachedRawToken = rawToken
	m.mu.Unlock()

	// 5. Audit activation
	_ = m.repo.SaveLicenseAudit(ctx, &metadata.LicenseAuditEntry{
		LicenseID: claims.LicenseID,
		Action:    "activate",
		Actor:     actor,
		Details:   fmt.Sprintf("Activated %s subscription %s (plan: %s, offer: %s)%s", canonicalProvider, subInfo.SubscriptionID, subInfo.PlanID, subInfo.OfferType, undersized),
		CreatedAt: now,
	})

	return m.GetStatus(ctx)
}

// RecordHourlyUsage records the current database asset usage into the metering outbox with hourly deduplication.
func (m *LicenseManager) RecordHourlyUsage(ctx context.Context, recordTime time.Time) (*metadata.MarketplaceMeteringRecord, error) {
	m.mu.RLock()
	claims := m.cachedClaims
	m.mu.RUnlock()

	if claims == nil {
		return nil, nil
	}

	canonicalProvider := NormalizeProvider(claims.Provider)
	if canonicalProvider == ProviderOffline || claims.SubscriptionID == "" {
		return nil, nil // No cloud metering for offline licenses
	}

	activeCount, err := m.monitoredCount(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to count monitored databases for usage metering: %w", err)
	}

	return m.meteringMgr.RecordHourlyUsage(
		ctx,
		canonicalProvider,
		claims.SubscriptionID,
		"monitored_databases",
		activeCount,
		recordTime,
	)
}

// FlushMeteringOutbox flushes all pending metering records in the outbox to the active cloud marketplace.
func (m *LicenseManager) FlushMeteringOutbox(ctx context.Context) (int, error) {
	return m.meteringMgr.FlushOutbox(ctx)
}

// CheckAssetLimit verifies that registering additional databases will not exceed licensed limits.
func (m *LicenseManager) CheckAssetLimit(ctx context.Context, additional int) error {
	m.mu.RLock()
	claims := m.cachedClaims
	m.mu.RUnlock()

	if claims == nil || claims.MaxMonitoredDatabases <= 0 {
		return nil // No limit configured
	}

	activeCount, err := m.monitoredCount(ctx)
	if err != nil {
		return err
	}

	if activeCount+additional > claims.MaxMonitoredDatabases {
		return fmt.Errorf("%w: adding %d assets would exceed licence limit of %d (currently active: %d)",
			ErrAssetLimitExceeded, additional, claims.MaxMonitoredDatabases, activeCount)
	}
	return nil
}

// HasEntitlement returns whether the current active license grants a specific feature entitlement.
func (m *LicenseManager) HasEntitlement(entitlement string) bool {
	m.mu.RLock()
	claims := m.cachedClaims
	m.mu.RUnlock()

	if claims == nil {
		return false
	}
	for _, e := range claims.Entitlements {
		if e == "all" || e == entitlement {
			return true
		}
	}
	return false
}

// GetAuditLogs returns recent license audit history.
func (m *LicenseManager) GetAuditLogs(ctx context.Context, limit int) ([]metadata.LicenseAuditEntry, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	return m.repo.ListLicenseAudit(ctx, limit)
}

// pausedIngestSentence: the real state of ingest while Enterprise is off (worker/license_gate.go). It does not say "log ingest is not affected": Enterprise cloud
// ingest pauses without loss, Community ingest continues.
const pausedIngestSentence = "Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) (an Enterprise feature; enter the licence key in Settings > License to resume it); syslog, Kafka, Filebeat and Guardium ingestion continue."

// ProviderLabel is the readable name of the license provider (in messages).
func ProviderLabel(provider string) string {
	switch NormalizeProvider(provider) {
	case ProviderAWS:
		return "AWS Marketplace"
	case ProviderAzure:
		return "Azure Marketplace"
	case ProviderGCP:
		return "Google Cloud Marketplace"
	}
	return "cloud marketplace"
}

// communityMessage: status message while there is no real license (by provider). Priority: an ended trial (the most explanatory timeline), then
// the marketplace check (AWS entitlement / Azure plan), otherwise plain Community.
func communityMessage(trial *Trial, market *MarketplaceCheckStatus, now time.Time) (string, string) {
	if trial != nil && !trial.Active(now) {
		return "The Enterprise trial ended on " + humantime.Date(trial.EndsAt.UTC(), "en") + "; running in Community Edition mode. " + pausedIngestSentence + " Licences: support@fklabs.co", MessageTrialEnded
	}
	if market != nil {
		switch NormalizeProvider(market.Provider) {
		case ProviderAzure:
			if market.Definitive {
				return "This VM was deployed from an Azure Marketplace plan without Enterprise (for example community); running in Community Edition mode. " + pausedIngestSentence + " Enterprise is available with an FK Labs Enterprise subscription (enter the licence key in Settings > License, support@fklabs.co) or redeploy on an Enterprise plan and restore your backup.", MessageAzureCommunityPlan
			}
			return "The Azure Marketplace plan of this VM has not been verified yet (instance metadata); Enterprise features are off while verification is pending. " + pausedIngestSentence, MessageAzurePending
		default:
			if market.Definitive {
				return "No active AWS Marketplace entitlement for this product; running in Community Edition mode. " + pausedIngestSentence, MessageAWSDenied
			}
			return "The AWS Marketplace entitlement has not been verified yet; Enterprise features are off while verification is pending. " + pausedIngestSentence, MessageAWSPending
		}
	}
	return "No commercial licence installed; running in Community Edition mode.", MessageCommunity
}
