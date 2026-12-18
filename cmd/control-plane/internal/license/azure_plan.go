// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
)

// Azure Marketplace purchase: the customer sets up Enterprise from the paid plan (e.g. `enterprise-25`) of the VM offer on Azure Marketplace;
// Microsoft collects the software fee hourly on its own invoice. The product reads the Enterprise entitlement from the virtual machine's instance metadata service
// (IMDS, 169.254.169.254): compute.plan = {publisher: fklabs, product: qubesight..., name: enterprise[-N]}. Azure itself attaches the plan information to the machine
// created from the marketplace image (the customer cannot change it). First boot writes QUBESIGHT_MARKETPLACE=azure.
//
//   - `enterprise`     -> Enterprise, no limit on monitored databases
//   - `enterprise-<N>` -> Enterprise, up to N databases (log ingest does not stop on overage; the status screen warns)
//   - any other plan / no plan (community, BYOL) -> this path grants no entitlement; an installed offline license or the trial remains valid.
//
// If IMDS is unreachable, Enterprise stays on for AzureOfflineGrace after the last successful check (same rule as AWS).

const (
	AzurePublisher       = "fklabs"
	AzureProductPrefix   = "qubesight"
	AzureIMDSComputeURL  = "http://169.254.169.254/metadata/instance/compute?api-version=2021-02-01"
	AzureOfflineGrace    = 14 * 24 * time.Hour
	DefaultAzureInterval = time.Hour
)

// AzurePlan is the IMDS compute.plan field.
type AzurePlan struct {
	Name      string `json:"name"`
	Product   string `json:"product"`
	Publisher string `json:"publisher"`
}

type azureCompute struct {
	Plan           AzurePlan `json:"plan"`
	VMID           string    `json:"vmId"`
	SubscriptionID string    `json:"subscriptionId"`
}

// AzureEnterprisePlan says whether the plan grants the Enterprise entitlement and what the database limit is (0 = unlimited).
func AzureEnterprisePlan(p AzurePlan) (bool, int) {
	if !strings.EqualFold(strings.TrimSpace(p.Publisher), AzurePublisher) || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.Product)), AzureProductPrefix) {
		return false, 0
	}
	name := strings.ToLower(strings.TrimSpace(p.Name))
	if name == "enterprise" {
		return true, 0
	}
	if rest, ok := strings.CutPrefix(name, "enterprise-"); ok {
		if n, err := strconv.Atoi(rest); err == nil && n > 0 {
			return true, n
		}
	}
	return false, 0
}

// AzurePlanAdapter makes the stored entitlement that came from the Azure plan trusted (load: an unsigned marketplace record is trusted only if its provider's
// adapter is registered). There is no metering: Microsoft collects the fee at the hourly plan price.
type AzurePlanAdapter struct{}

func NewAzurePlanAdapter() *AzurePlanAdapter          { return &AzurePlanAdapter{} }
func (a *AzurePlanAdapter) Provider() LicenseProvider { return ProviderAzure }
func (a *AzurePlanAdapter) EmitUsage(context.Context, *metadata.MarketplaceMeteringRecord) error {
	return nil
}
func (a *AzurePlanAdapter) ValidateSubscription(context.Context, string, string) (*MarketplaceSubscriptionInfo, error) {
	return nil, ErrUnsupportedProvider
}

type azurePlanRuntime struct {
	url    string
	client *http.Client
	status MarketplaceCheckStatus
}

// AzureMarketplaceFromEnv: QUBESIGHT_MARKETPLACE=azure ise true.
func AzureMarketplaceFromEnv(getenv func(string) string) bool {
	return strings.EqualFold(strings.TrimSpace(getenv("QUBESIGHT_MARKETPLACE")), "azure")
}

// UseAzureMarketplace turns on the Azure plan check (if imdsURL is empty, the real IMDS). The check starts with StartAzurePlanRefresh (control-plane);
// the worker only reads the record via RegisterMarketplaceAdapter(NewAzurePlanAdapter()).
func (m *LicenseManager) UseAzureMarketplace(imdsURL string, client *http.Client) {
	if imdsURL == "" {
		imdsURL = AzureIMDSComputeURL
	}
	if client == nil {
		// IMDS is a local link address: no proxy server is used.
		client = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	}
	m.RegisterMarketplaceAdapter(NewAzurePlanAdapter())
	m.mu.Lock()
	m.azure = &azurePlanRuntime{url: imdsURL, client: client, status: MarketplaceCheckStatus{Provider: string(ProviderAzure)}}
	m.mu.Unlock()
}

// AzurePlanStatus is the state of the last Azure plan check (nil if this is not an Azure installation).
func (m *LicenseManager) AzurePlanStatus() *MarketplaceCheckStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.azure == nil {
		return nil
	}
	s := m.azure.status
	return &s
}

// ErrAzureNotEnterprisePlan: the machine was not created from the Enterprise plan (community, BYOL or outside the marketplace).
var ErrAzureNotEnterprisePlan = errors.New("this VM was not deployed from a QubeSight Enterprise plan")

// RefreshAzurePlan reads the plan from IMDS; if it is the Enterprise plan it stores the entitlement. An installed offline license is left alone (BYOL comes first).
func (m *LicenseManager) RefreshAzurePlan(ctx context.Context) (*MarketplaceCheckStatus, error) {
	m.mu.RLock()
	rt := m.azure
	m.mu.RUnlock()
	if rt == nil {
		return nil, ErrUnsupportedProvider
	}
	now := time.Now().UTC()
	comp, err := fetchAzureCompute(ctx, rt.client, rt.url)
	m.mu.Lock()
	rt.status.LastAttemptAt = &now
	cur := m.cachedClaims
	m.mu.Unlock()
	if err != nil {
		m.mu.Lock()
		rt.status.LastError = err.Error()
		m.mu.Unlock()
		return m.AzurePlanStatus(), err
	}
	ent, maxDB := AzureEnterprisePlan(comp.Plan)
	m.mu.Lock()
	rt.status.ProductSKU, rt.status.Entitlement = comp.Plan.Product, comp.Plan.Name
	m.mu.Unlock()
	if !ent {
		m.mu.Lock()
		rt.status.LastError, rt.status.Definitive = ErrAzureNotEnterprisePlan.Error(), true
		m.mu.Unlock()
		return m.AzurePlanStatus(), ErrAzureNotEnterprisePlan
	}
	stored, _ := m.repo.GetActiveLicense(ctx)
	offlineActive := stored != nil && !strings.HasPrefix(stored.RawToken, "marketplace:")
	limit := maxDB
	if limit == 0 {
		limit = -1
	}
	claims := &LicenseClaims{LicenseID: "lic-azure_marketplace-" + comp.VMID, CustomerID: comp.SubscriptionID, Edition: "enterprise",
		Provider: string(ProviderAzure), OfferType: string(OfferMetered), SubscriptionID: comp.SubscriptionID, PlanID: comp.Plan.Name,
		Entitlements: append([]string(nil), defaultMarketplaceEntitlements...), IssuedAt: now.Unix(), NotBefore: now.Unix(), DeploymentID: m.deploymentID,
		NodeBindings: []string{"*"}, MaxMonitoredDatabases: limit, VerifiedAt: now.Unix(), OfflineGraceSeconds: int64(AzureOfflineGrace / time.Second)}
	if !offlineActive {
		if err := m.saveProviderClaims(ctx, claims, cur, ProviderAzure, comp.VMID, fmt.Sprintf("Azure Marketplace plan %s verified (VM %s, databases: %s)", comp.Plan.Name, comp.VMID, dbLimitText(maxDB))); err != nil {
			m.mu.Lock()
			rt.status.LastError = err.Error()
			m.mu.Unlock()
			return m.AzurePlanStatus(), err
		}
	}
	until := now.Add(AzureOfflineGrace)
	m.mu.Lock()
	rt.status.LastSuccessAt, rt.status.LastError, rt.status.Definitive = &now, "", false
	rt.status.EntitledDatabases, rt.status.EnterpriseUntil = maxDB, &until
	m.mu.Unlock()
	return m.AzurePlanStatus(), nil
}

func dbLimitText(n int) string {
	if n <= 0 {
		return "unlimited"
	}
	return strconv.Itoa(n)
}

func fetchAzureCompute(ctx context.Context, client *http.Client, url string) (azureCompute, error) {
	var c azureCompute
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return c, err
	}
	req.Header.Set("Metadata", "true")
	resp, err := client.Do(req)
	if err != nil {
		return c, fmt.Errorf("Azure IMDS unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return c, fmt.Errorf("Azure IMDS HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return c, fmt.Errorf("Azure IMDS response unreadable: %w", err)
	}
	return c, nil
}

// saveProviderClaims stores the marketplace entitlement as the active license (the provider-independent form of AWS's saveMarketplaceClaims).
func (m *LicenseManager) saveProviderClaims(ctx context.Context, claims, prev *LicenseClaims, provider LicenseProvider, ref, auditDetails string) error {
	b, err := jsonMarshal(claims)
	if err != nil {
		return err
	}
	raw := fmt.Sprintf("marketplace:%s:%s:%d:%d", provider, ref, claims.VerifiedAt, claims.ExpiresAt)
	now := time.Now().UTC()
	if err := m.repo.SaveLicense(ctx, &metadata.StoredLicense{LicenseID: claims.LicenseID, CustomerID: claims.CustomerID, Edition: claims.Edition, RawToken: raw,
		ClaimsJSON: string(b), IsActive: true, IssuedAt: now, NotBefore: now, CreatedAt: now}); err != nil {
		return fmt.Errorf("failed to persist marketplace entitlement: %w", err)
	}
	m.mu.Lock()
	m.cachedClaims, m.cachedRawToken = claims, raw
	m.mu.Unlock()
	if prev == nil || NormalizeProvider(prev.Provider) != provider || prev.PlanID != claims.PlanID {
		_ = m.repo.SaveLicenseAudit(ctx, &metadata.LicenseAuditEntry{LicenseID: claims.LicenseID, Action: "activate", Actor: string(provider), Details: auditDetails, CreatedAt: now})
	}
	return nil
}

// StartAzurePlanRefresh checks the plan immediately and then at the every interval (each node checks its own machine; the plan is bound to the machine).
func (m *LicenseManager) StartAzurePlanRefresh(ctx context.Context, every time.Duration, logf func(string, ...any)) {
	if every <= 0 {
		every = DefaultAzureInterval
	}
	go func() {
		wait := 5 * time.Second
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, err := m.RefreshAzurePlan(c)
			cancel()
			wait = every
			if err != nil && !errors.Is(err, ErrAzureNotEnterprisePlan) {
				if logf != nil {
					logf("[license] the Azure plan check failed (Enterprise stays active for 14 days after the last successful check): %v", err)
				}
				wait = 5 * time.Minute
			}
		}
	}()
}
