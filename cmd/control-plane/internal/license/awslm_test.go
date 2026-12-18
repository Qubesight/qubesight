// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/licensemanager"
	lmtypes "github.com/aws/aws-sdk-go-v2/service/licensemanager/types"
	"github.com/aws/smithy-go"

	"github.com/qubesight/control-plane/internal/metadata"
)

// fakeLM is a fake of License Manager: the license list, checkout/extend/checkin counters and the requested errors.
type fakeLM struct {
	licenses   []lmtypes.GrantedLicense
	listErr    error
	checkErr   error
	checkouts  []string // requested values
	extends    int
	checkins   int
	extendFail bool
}

func (f *fakeLM) ListReceivedLicenses(ctx context.Context, in *licensemanager.ListReceivedLicensesInput, _ ...func(*licensemanager.Options)) (*licensemanager.ListReceivedLicensesOutput, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	if len(in.Filters) != 1 || aws.ToString(in.Filters[0].Name) != "ProductSKU" || in.Filters[0].Values[0] != "prod-test" {
		return nil, errors.New("unexpected filter")
	}
	return &licensemanager.ListReceivedLicensesOutput{Licenses: f.licenses}, nil
}

func (f *fakeLM) CheckoutLicense(ctx context.Context, in *licensemanager.CheckoutLicenseInput, _ ...func(*licensemanager.Options)) (*licensemanager.CheckoutLicenseOutput, error) {
	if f.checkErr != nil {
		return nil, f.checkErr
	}
	if in.CheckoutType != lmtypes.CheckoutTypeProvisional || aws.ToString(in.KeyFingerprint) != AWSMarketplaceKeyFingerprint || aws.ToString(in.ClientToken) == "" {
		return nil, errors.New("bad checkout input")
	}
	f.checkouts = append(f.checkouts, aws.ToString(in.Entitlements[0].Value))
	exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	return &licensemanager.CheckoutLicenseOutput{LicenseConsumptionToken: aws.String("tok-" + aws.ToString(in.Entitlements[0].Value)), Expiration: aws.String(exp)}, nil
}

func (f *fakeLM) ExtendLicenseConsumption(ctx context.Context, in *licensemanager.ExtendLicenseConsumptionInput, _ ...func(*licensemanager.Options)) (*licensemanager.ExtendLicenseConsumptionOutput, error) {
	if f.extendFail {
		return nil, errors.New("token expired")
	}
	f.extends++
	return &licensemanager.ExtendLicenseConsumptionOutput{LicenseConsumptionToken: in.LicenseConsumptionToken, Expiration: aws.String(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))}, nil
}

func (f *fakeLM) CheckInLicense(ctx context.Context, in *licensemanager.CheckInLicenseInput, _ ...func(*licensemanager.Options)) (*licensemanager.CheckInLicenseOutput, error) {
	f.checkins++
	return &licensemanager.CheckInLicenseOutput{}, nil
}

func grantedLicense(maxDB int64, end time.Time) lmtypes.GrantedLicense {
	return lmtypes.GrantedLicense{LicenseArn: aws.String("arn:aws:license-manager::294406891311:license/l-abc123"), ProductName: aws.String("QubeSight Enterprise"),
		ProductSKU: aws.String("prod-test"), Status: lmtypes.LicenseStatusAvailable,
		Issuer:       &lmtypes.IssuerDetails{KeyFingerprint: aws.String(AWSMarketplaceKeyFingerprint), Name: aws.String("AWS/Marketplace")},
		Validity:     &lmtypes.DatetimeRange{Begin: aws.String(time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)), End: aws.String(end.UTC().Format(time.RFC3339))},
		Entitlements: []lmtypes.Entitlement{{Name: aws.String("MonitoredDatabases"), Unit: lmtypes.EntitlementUnitCount, MaxCount: aws.Int64(maxDB)}}}
}

func newMarketMgr(t *testing.T, lm *fakeLM, monitored *int) (*LicenseManager, *metadata.MemoryRepository) {
	t.Helper()
	repo := metadata.NewMemoryRepository()
	m := NewLicenseManager(repo, NewTrustedKeyStore(), "dep", "node")
	m.SetMonitoredDatabaseCounter(func(context.Context) (int, error) { return *monitored, nil })
	m.UseAWSMarketplace(NewAWSLicenseManagerAdapter(AWSMarketplaceConfig{ProductSKU: "prod-test"}, lm))
	if err := m.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m, repo
}

func TestAWSMarketplaceConfigFromEnv(t *testing.T) {
	env := map[string]string{}
	get := func(k string) string { return env[k] }
	if _, ok := AWSMarketplaceConfigFromEnv(get); ok {
		t.Fatal("QUBESIGHT_MARKETPLACE boşken denetim açılmamalı")
	}
	env["QUBESIGHT_MARKETPLACE"], env["QUBESIGHT_AWS_PRODUCT_SKU"], env["AWS_REGION"] = "AWS", "prod-x", "eu-west-1"
	c, ok := AWSMarketplaceConfigFromEnv(get)
	if !ok || c.ProductSKU != "prod-x" || c.Region != "eu-west-1" || c.Entitlement != DefaultAWSEntitlement || c.KeyFingerprint != AWSMarketplaceKeyFingerprint ||
		c.OfflineGrace != DefaultMarketplaceGrace || c.NoticeGrace != DefaultMarketplaceNotice {
		t.Fatalf("ayar = %+v", c)
	}
}

// A successful check turns Enterprise on and shows the entitlement count and the monitored count; a second check with the same count extends instead of a new checkout,
// when the count changes the old consumption is released and checked out again (no double counting); DBs beyond the entitlement keep the checkout at the entitlement count, with no error.
func TestAWSMarketplaceEntitlementLifecycle(t *testing.T) {
	ctx := context.Background()
	lm := &fakeLM{licenses: []lmtypes.GrantedLicense{grantedLicense(10, time.Now().Add(300*24*time.Hour))}}
	monitored := 4
	m, repo := newMarketMgr(t, lm, &monitored)
	if m.IsEnterprise() {
		t.Fatal("denetimden önce Community olmalı")
	}
	if _, err := m.RefreshMarketplace(ctx); err != nil {
		t.Fatal(err)
	}
	if !m.IsEnterprise() {
		t.Fatal("başarılı denetimden sonra Enterprise olmalı")
	}
	st, _ := m.GetStatus(ctx)
	if st.MaxMonitoredDatabases != 10 || st.CurrentMonitoredDatabases != 4 || st.Provider != string(ProviderAWS) || st.Marketplace == nil ||
		st.Marketplace.EntitledDatabases != 10 || st.Marketplace.CheckedOut != 4 || st.VerifiedAt == nil || st.MessageCode != MessageActive {
		t.Fatalf("durum = %+v / %+v", st, st.Marketplace)
	}
	if _, err := m.RefreshMarketplace(ctx); err != nil || lm.extends != 1 || len(lm.checkouts) != 1 {
		t.Fatalf("aynı sayı: extend=%d checkout=%v err=%v", lm.extends, lm.checkouts, err)
	}
	monitored = 12 // yetkiden fazla
	if _, err := m.RefreshMarketplace(ctx); err != nil {
		t.Fatal(err)
	}
	if lm.checkins != 1 || len(lm.checkouts) != 2 || lm.checkouts[1] != "10" {
		t.Fatalf("sayı değişimi: checkins=%d checkouts=%v", lm.checkins, lm.checkouts)
	}
	ms := m.MarketplaceStatus()
	if !ms.OverEntitlement || !m.IsEnterprise() {
		t.Fatalf("aşım uyarısı olmalı ve Enterprise açık kalmalı: %+v", ms)
	}
	// The record is read in other processes (worker): a new manager trusts the same record while the adapter is registered, and does not when it is not.
	other := NewLicenseManager(repo, NewTrustedKeyStore(), "dep", "node")
	_ = other.Init(ctx)
	if other.IsEnterprise() {
		t.Fatal("adaptör kayıtlı değilken pazaryeri kaydına güvenilmemeli")
	}
	worker := NewLicenseManager(repo, NewTrustedKeyStore(), "dep", "node")
	worker.RegisterMarketplaceAdapter(NewAWSLicenseManagerAdapter(AWSMarketplaceConfig{ProductSKU: "prod-test"}, &fakeLM{}))
	_ = worker.Init(ctx)
	if !worker.IsEnterprise() {
		t.Fatal("worker kayıtlı pazaryeri yetkisini görmeli")
	}
}

// A transient error (network/throttling) does not change the stored entitlement; Enterprise stays on for 14 days after the last successful check, then turns off.
func TestAWSMarketplaceTransientErrorKeepsEnterpriseWithinGrace(t *testing.T) {
	ctx := context.Background()
	lm := &fakeLM{licenses: []lmtypes.GrantedLicense{grantedLicense(5, time.Now().Add(300*24*time.Hour))}}
	monitored := 2
	m, _ := newMarketMgr(t, lm, &monitored)
	if _, err := m.RefreshMarketplace(ctx); err != nil {
		t.Fatal(err)
	}
	lm.listErr = errors.New("dial tcp: i/o timeout")
	if _, err := m.RefreshMarketplace(ctx); err == nil || errors.Is(err, ErrMarketplaceNoEntitlement) {
		t.Fatalf("geçici hata bekleniyordu: %v", err)
	}
	if !m.IsEnterprise() {
		t.Fatal("geçici hatada Enterprise kapanmamalı")
	}
	ms := m.MarketplaceStatus()
	if ms.Definitive || ms.LastError == "" || ms.EnterpriseUntil == nil || ms.EnterpriseUntil.Before(time.Now().Add(13*24*time.Hour)) {
		t.Fatalf("durum = %+v", ms)
	}
	// Time expired: the last successful check was 15 days ago.
	m.mu.Lock()
	m.cachedClaims.VerifiedAt = time.Now().Add(-15 * 24 * time.Hour).Unix()
	m.mu.Unlock()
	if m.IsEnterprise() {
		t.Fatal("14 gün doğrulanamayan yetki Enterprise'ı kapatmalı")
	}
	st, _ := m.GetStatus(ctx)
	if st.MessageCode != MessageUnverified || st.Valid {
		t.Fatalf("durum kodu = %q valid=%v", st.MessageCode, st.Valid)
	}
}

// A definite negative answer (no entitlement) turns Enterprise off after 72 hours, not immediately; the end is only brought forward; it turns on again when the contract returns.
func TestAWSMarketplaceDenialEndsEnterpriseAfterNotice(t *testing.T) {
	ctx := context.Background()
	lm := &fakeLM{licenses: []lmtypes.GrantedLicense{grantedLicense(5, time.Now().Add(300*24*time.Hour))}}
	monitored := 1
	m, repo := newMarketMgr(t, lm, &monitored)
	if _, err := m.RefreshMarketplace(ctx); err != nil {
		t.Fatal(err)
	}
	lm.checkErr = &smithy.GenericAPIError{Code: "NoEntitlementsAllowedException", Message: "fake"}
	lm.extendFail = true
	_, err := m.RefreshMarketplace(ctx)
	if !errors.Is(err, ErrMarketplaceNoEntitlement) {
		t.Fatalf("kesin olumsuz bekleniyordu: %v", err)
	}
	if !m.IsEnterprise() {
		t.Fatal("ret anında Enterprise hemen kapanmamalı (72 saat)")
	}
	ms := m.MarketplaceStatus()
	if !ms.Definitive || ms.EnterpriseUntil == nil || ms.EnterpriseUntil.After(time.Now().Add(73*time.Hour)) || ms.EnterpriseUntil.Before(time.Now().Add(71*time.Hour)) {
		t.Fatalf("durum = %+v", ms)
	}
	first := *ms.EnterpriseUntil
	_, _ = m.RefreshMarketplace(ctx)
	if got := *m.MarketplaceStatus().EnterpriseUntil; got.After(first) {
		t.Fatalf("ikinci ret bitişi uzatmamalı: %v > %v", got, first)
	}
	audit, _ := repo.ListLicenseAudit(ctx, 10)
	found := false
	for _, a := range audit {
		if a.Action == "expire" && strings.Contains(a.Details, "log ingestion continues") {
			found = true
		}
	}
	if !found {
		t.Fatalf("ret denetim kaydı yok: %+v", audit)
	}
	// 72 hours passed.
	m.mu.Lock()
	m.cachedClaims.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	m.mu.Unlock()
	if m.IsEnterprise() {
		t.Fatal("bildirim süresi dolunca Enterprise kapanmalı")
	}
	// The contract was renewed.
	lm.checkErr, lm.extendFail = nil, false
	if _, err := m.RefreshMarketplace(ctx); err != nil || !m.IsEnterprise() {
		t.Fatalf("yenilenen sözleşme Enterprise'ı açmalı: %v", err)
	}
}

// If there is no license or it has expired it is a definite negative; a manually uploaded signed license (BYOL) is not affected by the marketplace check.
func TestAWSMarketplaceNoLicenseAndBYOLUntouched(t *testing.T) {
	ctx := context.Background()
	lm := &fakeLM{}
	monitored := 1
	m, repo := newMarketMgr(t, lm, &monitored)
	if _, err := m.RefreshMarketplace(ctx); !errors.Is(err, ErrMarketplaceNoEntitlement) {
		t.Fatalf("lisans yokken kesin olumsuz bekleniyordu: %v", err)
	}
	lm.licenses = []lmtypes.GrantedLicense{grantedLicense(5, time.Now().Add(-time.Hour))}
	if _, err := m.RefreshMarketplace(ctx); !errors.Is(err, ErrMarketplaceNoEntitlement) {
		t.Fatalf("süresi dolmuş lisans kesin olumsuz olmalı: %v", err)
	}
	if m.IsEnterprise() {
		t.Fatal("Community kalmalı")
	}
	// BYOL: while a signed record (marketplace: no prefix) is active, a successful check does not change it.
	_ = repo.SaveLicense(ctx, &metadata.StoredLicense{LicenseID: "byol-1", Edition: "enterprise", RawToken: "eyJ.byol.sig", ClaimsJSON: "{}", IsActive: true})
	lm.licenses = []lmtypes.GrantedLicense{grantedLicense(5, time.Now().Add(100*24*time.Hour))}
	if _, err := m.RefreshMarketplace(ctx); err != nil {
		t.Fatal(err)
	}
	stored, _ := repo.GetActiveLicense(ctx)
	if stored.LicenseID != "byol-1" {
		t.Fatalf("BYOL kaydı değişmemeli: %s", stored.LicenseID)
	}
}

// "Service role not found" (License Manager not set up in the account) is treated as transient and carries an understandable hint.
func TestAWSMarketplaceServiceRoleMissingIsTransientWithHint(t *testing.T) {
	err := classifyLMError(&smithy.GenericAPIError{Code: "AccessDeniedException", Message: "Service role not found. Consult setup procedures in License Manager User Guide"})
	if errors.Is(err, ErrMarketplaceNoEntitlement) || !strings.Contains(err.Error(), "not set up in this account") {
		t.Fatalf("hata = %v", err)
	}
}
