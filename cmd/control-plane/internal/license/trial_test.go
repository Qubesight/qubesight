// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Trial: while there is no license, a running trial turns on Enterprise and shows on screen as a trial; when it ends it returns to Community. A real license (marketplace
// entitlement) always comes first (even while a trial runs, the status shows the real license).
func TestTrialEnterpriseUntilEndAndRealLicenseWins(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	m := NewLicenseManager(repo, NewTrustedKeyStore(), "dep", "node")
	if err := m.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if m.IsEnterprise() || m.OnTrial() {
		t.Fatal("deneme yokken Community")
	}
	now := time.Now().UTC()
	m.trial = &Trial{StartedAt: now.Add(-25 * 24 * time.Hour), EndsAt: now.Add(5*24*time.Hour - time.Minute), Days: 30, Source: "azure-marketplace"}
	if !m.IsEnterprise() || !m.OnTrial() {
		t.Fatal("süren deneme Enterprise'ı açmalı")
	}
	st, _ := m.GetStatus(ctx)
	if st.MessageCode != MessageTrial || st.Edition != "enterprise" || st.Trial == nil || st.Trial.DaysLeft != 5 || st.DaysRemaining != 5 || !st.Valid {
		t.Fatalf("deneme durumu: %+v / %+v", st, st.Trial)
	}
	// The start of the validity window is the start of the trial (2.0.111 F8: the screen showed "-- - end").
	if !st.NotBefore.Equal(m.trial.StartedAt) || !st.ExpiresAt.Equal(m.trial.EndsAt) {
		t.Fatalf("trial validity window: not_before=%v expires_at=%v, want %v – %v", st.NotBefore, st.ExpiresAt, m.trial.StartedAt, m.trial.EndsAt)
	}
	// A real license (Azure Enterprise plan) arrives: even while the trial runs the status is the real license, OnTrial is false.
	imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata") != "true" {
			http.Error(w, "no metadata header", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"vmId": "vm-1", "subscriptionId": "sub-1",
			"plan": map[string]string{"name": "enterprise-25", "product": "qubesight", "publisher": "fklabs"}})
	}))
	defer imds.Close()
	m.UseAzureMarketplace(imds.URL, imds.Client())
	if _, err := m.RefreshAzurePlan(ctx); err != nil {
		t.Fatal(err)
	}
	if m.OnTrial() || !m.IsEnterprise() {
		t.Fatal("gerçek lisans varken deneme sayılmamalı")
	}
	st, _ = m.GetStatus(ctx)
	if st.MessageCode != MessageActive || st.Provider != string(ProviderAzure) || st.MaxMonitoredDatabases != 25 || st.PlanID != "enterprise-25" || st.Marketplace == nil {
		t.Fatalf("Azure plan durumu: %+v", st)
	}
	// The trial ends, there is no real license (new manager, no Azure record): Community.
	m2 := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	_ = m2.Init(ctx)
	m2.trial = &Trial{StartedAt: now.Add(-31 * 24 * time.Hour), EndsAt: now.Add(-24 * time.Hour), Days: 30, Source: "aws-marketplace"}
	if m2.IsEnterprise() || m2.OnTrial() {
		t.Fatal("bitmiş deneme Community olmalı")
	}
	st, _ = m2.GetStatus(ctx)
	if st.MessageCode != MessageTrialEnded || st.Edition != "community" || st.Trial == nil || st.Trial.Active || !strings.Contains(st.Message, "paused without data loss") {
		t.Fatalf("bitmiş deneme durumu: %+v", st)
	}
}

// Azure plan: only the enterprise[-N] plan from the fklabs/qubesight* publisher grants an entitlement; the community plan and a foreign publisher do not; an installed
// offline license (BYOL) is left alone; the worker trusts the record only while the Azure adapter is registered.
func TestAzurePlanEntitlement(t *testing.T) {
	for _, c := range []struct {
		p    AzurePlan
		ok   bool
		maxN int
	}{
		{AzurePlan{"enterprise", "qubesight", "fklabs"}, true, 0},
		{AzurePlan{"enterprise-100", "qubesight-vm", "FKLabs"}, true, 100},
		{AzurePlan{"community", "qubesight", "fklabs"}, false, 0},
		{AzurePlan{"enterprise", "qubesight", "someoneelse"}, false, 0},
		{AzurePlan{"enterprise-x", "qubesight", "fklabs"}, false, 0},
		{AzurePlan{}, false, 0},
	} {
		if ok, n := AzureEnterprisePlan(c.p); ok != c.ok || n != c.maxN {
			t.Fatalf("%+v → %v %d", c.p, ok, n)
		}
	}
	ctx := context.Background()
	plan := map[string]string{"name": "community", "product": "qubesight", "publisher": "fklabs"}
	imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"vmId": "vm-2", "subscriptionId": "sub-2", "plan": plan})
	}))
	defer imds.Close()
	repo := metadata.NewMemoryRepository()
	m := NewLicenseManager(repo, NewTrustedKeyStore(), "dep", "node")
	m.UseAzureMarketplace(imds.URL, imds.Client())
	_ = m.Init(ctx)
	if _, err := m.RefreshAzurePlan(ctx); err != ErrAzureNotEnterprisePlan || m.IsEnterprise() {
		t.Fatalf("community planı yetki vermemeli: %v", err)
	}
	plan["name"] = "enterprise"
	if _, err := m.RefreshAzurePlan(ctx); err != nil || !m.IsEnterprise() {
		t.Fatalf("enterprise planı: %v", err)
	}
	worker := NewLicenseManager(repo, NewTrustedKeyStore(), "dep", "node")
	_ = worker.Init(ctx)
	if worker.IsEnterprise() {
		t.Fatal("bağdaştırıcı kayıtlı değilken Azure kaydına güvenilmemeli")
	}
	worker2 := NewLicenseManager(repo, NewTrustedKeyStore(), "dep", "node")
	worker2.RegisterMarketplaceAdapter(NewAzurePlanAdapter())
	_ = worker2.Init(ctx)
	if !worker2.IsEnterprise() {
		t.Fatal("worker kayıtlı Azure yetkisini görmeli")
	}
	// BYOL: while a signed record is active the plan check does not change it.
	_ = repo.SaveLicense(ctx, &metadata.StoredLicense{LicenseID: "byol-1", Edition: "enterprise", RawToken: "eyJ.byol.sig", ClaimsJSON: "{}", IsActive: true})
	if _, err := m.RefreshAzurePlan(ctx); err != nil {
		t.Fatal(err)
	}
	if stored, _ := repo.GetActiveLicense(ctx); stored.LicenseID != "byol-1" {
		t.Fatalf("BYOL kaydı değişmemeli: %s", stored.LicenseID)
	}
}

// The trial record is written once: re-running the command does not extend the term; an unknown source is rejected; the manager reads the record from the database.
func TestStartTrialOnceAndLoad(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	tr, created, err := StartTrial(ctx, db, "azure-marketplace", "vm-123", 0, t0)
	if err != nil || !created || tr.Days != DefaultTrialDays || !tr.EndsAt.Equal(t0.Add(30*24*time.Hour)) || tr.InstanceID != "vm-123" {
		t.Fatalf("ilk başlatma: %+v %v %v", tr, created, err)
	}
	tr2, created, err := StartTrial(ctx, db, "aws-marketplace", "i-999", 60, t0.Add(20*24*time.Hour))
	if err != nil || created || !tr2.EndsAt.Equal(tr.EndsAt) || tr2.Source != "azure-marketplace" {
		t.Fatalf("ikinci çalıştırma süreyi değiştirmemeli: %+v %v %v", tr2, created, err)
	}
	if _, _, err := StartTrial(ctx, db, "onprem", "", 0, t0); err != ErrTrialSource {
		t.Fatalf("bilinmeyen kaynak: %v", err)
	}
	m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	m.SetTrialStore(func() *sql.DB { return db })
	_ = m.Init(ctx)
	if got := m.Trial(); got == nil || !got.EndsAt.Equal(tr.EndsAt) {
		t.Fatalf("yönetici denemeyi okumalı: %+v", got)
	}
	// Pause records (written by the worker) show on the status screen; a record older than 15 minutes is not counted.
	_, _ = db.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ('ingest_license_pause/w1', '{"sources":[{"source":"eventhub:a","since":"2026-11-12T10:00:00Z"}]}'::jsonb, NOW()),
		('ingest_license_pause/old', '{"sources":[{"source":"kinesis:b","since":"2026-11-12T10:00:00Z"}]}'::jsonb, NOW() - INTERVAL '1 hour')`)
	if p := m.PausedIngestSources(ctx); len(p) != 1 || p[0].Source != "eventhub:a" || p[0].Worker != "w1" {
		t.Fatalf("duraklama kayıtları: %+v", p)
	}
}

// The license status message is correct per provider: on an Azure installation "AWS" is not written; while Enterprise is off it does not say "log ingest is not affected"
// (Enterprise cloud ingest pauses without loss, Community ingest continues).
func TestStatusMessagesAreProviderAwareAndTruthful(t *testing.T) {
	now := time.Now().UTC()
	ended := &Trial{StartedAt: now.Add(-31 * 24 * time.Hour), EndsAt: now.Add(-24 * time.Hour), Days: 30, Source: "azure-marketplace"}
	running := &Trial{StartedAt: now, EndsAt: now.Add(24 * time.Hour), Days: 30, Source: "azure-marketplace"}
	cases := []struct {
		name        string
		trial       *Trial
		market      *MarketplaceCheckStatus
		code, has   string
		mustNotHave []string
	}{
		{"trial ended on azure", ended, &MarketplaceCheckStatus{Provider: string(ProviderAzure), Definitive: true}, MessageTrialEnded, humantime.Date(ended.EndsAt.UTC(), "en"), []string{"AWS"}},
		{"azure pending", nil, &MarketplaceCheckStatus{Provider: string(ProviderAzure)}, MessageAzurePending, "Azure Marketplace plan", []string{"AWS"}},
		{"azure community plan", nil, &MarketplaceCheckStatus{Provider: string(ProviderAzure), Definitive: true}, MessageAzureCommunityPlan, "redeploy on an Enterprise plan", []string{"AWS"}},
		{"aws pending", nil, &MarketplaceCheckStatus{Provider: string(ProviderAWS)}, MessageAWSPending, "AWS Marketplace entitlement", []string{"Azure"}},
		{"aws denied", nil, &MarketplaceCheckStatus{Provider: string(ProviderAWS), Definitive: true}, MessageAWSDenied, "No active AWS Marketplace", []string{"Azure"}},
		{"running trial is not 'ended'", running, nil, MessageCommunity, "Community Edition", nil},
		{"plain community", nil, nil, MessageCommunity, "No commercial licence", nil},
	}
	for _, c := range cases {
		msg, code := communityMessage(c.trial, c.market, now)
		if code != c.code || !strings.Contains(msg, c.has) {
			t.Fatalf("%s: %s / %q", c.name, code, msg)
		}
		for _, bad := range append(c.mustNotHave, "not affected") {
			if strings.Contains(msg, bad) {
				t.Fatalf("%s: %q must not appear: %q", c.name, bad, msg)
			}
		}
		if c.code != MessageCommunity && !strings.Contains(msg, "paused without data loss") {
			t.Fatalf("%s: the paused Enterprise ingest must be stated: %q", c.name, msg)
		}
	}

	// Azure installation, no real license, trial ended: GetStatus gives the provider-specific, correct message.
	ctx := context.Background()
	imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"vmId": "vm-9", "subscriptionId": "sub-9", "plan": map[string]string{"name": "community", "product": "qubesight", "publisher": "fklabs"}})
	}))
	defer imds.Close()
	m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	m.UseAzureMarketplace(imds.URL, imds.Client())
	_ = m.Init(ctx)
	_, _ = m.RefreshAzurePlan(ctx)
	st, _ := m.GetStatus(ctx)
	if st.MessageCode != MessageAzureCommunityPlan || strings.Contains(st.Message, "AWS") || strings.Contains(st.Message, "not affected") {
		t.Fatalf("Azure community plan status: %s %q", st.MessageCode, st.Message)
	}
	m.trial = ended
	if st, _ = m.GetStatus(ctx); st.MessageCode != MessageTrialEnded || strings.Contains(st.Message, "AWS") {
		t.Fatalf("Azure trial ended status: %s %q", st.MessageCode, st.Message)
	}

	// Marketplace entitlement ended / could not be verified for a long time: the provider's name and the paused Enterprise ingest.
	if l := ProviderLabel("azure_marketplace"); l != "Azure Marketplace" {
		t.Fatal(l)
	}
	if strings.Contains(pausedIngestSentence, "not affected") || !strings.Contains(pausedIngestSentence, "Event Hub") {
		t.Fatal(pausedIngestSentence)
	}
}

// AWS 2.0.97: the first-boot script writes the trial after the UI comes up; the manager saw it at the minutely re-read and the license screen
// showed "Community" for the first minute. The watch switches to the Enterprise trial within seconds once the record is written.
func TestTrialWatchPicksUpTrialWithinSeconds(t *testing.T) {
	db := testutil.Postgres(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	m.SetTrialStore(func() *sql.DB { return db })
	_ = m.Init(ctx)
	if m.IsEnterprise() || m.Trial() != nil {
		t.Fatal("no trial yet: must start as Community")
	}
	m.StartTrialWatch(ctx, 50*time.Millisecond, time.Minute)
	if _, _, err := StartTrial(ctx, db, "aws-marketplace", "i-123", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !m.IsEnterprise() {
		if time.Now().After(deadline) {
			t.Fatal("trial written by the first-boot command was not picked up within seconds")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !m.OnTrial() {
		t.Fatal("should be on trial")
	}
}

// If there is no trial store the watch does not start (lab/non-installation: no query).
func TestTrialWatchWithoutStoreIsNoop(t *testing.T) {
	m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	m.StartTrialWatch(context.Background(), time.Millisecond, time.Second) // must not panic, must not start a goroutine
	if m.Trial() != nil {
		t.Fatal("no store, no trial")
	}
}

// 2.0.101 (AWS cluster test F4): on an AWS Marketplace trial the aws-iid proof must be sendable to the update channel (previously it was sent only with a License
// Manager entitlement; during the trial automatic updates could not be received because of "no Enterprise license loaded"). It is not sent on an Azure
// trial, on an ended trial, or on an unlicensed installation.
func TestAWSInstanceProofAllowedOnAWSTrialOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	cases := []struct {
		name  string
		trial *Trial
		want  bool
	}{
		{"lisans yok", nil, false},
		{"süren AWS denemesi", &Trial{StartedAt: now.Add(-time.Hour), EndsAt: now.Add(29 * 24 * time.Hour), Days: 30, Source: "aws-marketplace"}, true},
		{"süren Azure denemesi", &Trial{StartedAt: now.Add(-time.Hour), EndsAt: now.Add(29 * 24 * time.Hour), Days: 30, Source: "azure-marketplace"}, false},
		{"bitmiş AWS denemesi", &Trial{StartedAt: now.Add(-31 * 24 * time.Hour), EndsAt: now.Add(-time.Hour), Days: 30, Source: "aws-marketplace"}, false},
	}
	for _, c := range cases {
		m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
		if err := m.Init(ctx); err != nil {
			t.Fatal(err)
		}
		m.trial = c.trial
		if got := m.AWSInstanceProofAllowed(); got != c.want {
			t.Errorf("%s: AWSInstanceProofAllowed = %v, beklenen %v", c.name, got, c.want)
		}
	}
}

// 2.0.101: an Azure Marketplace trial sends azure-attested to the update channel; an AWS trial and an ended trial do not.
func TestAzureInstanceProofAllowedOnAzureTrialOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	cases := []struct {
		name  string
		trial *Trial
		want  bool
	}{
		{"lisans yok", nil, false},
		{"süren Azure denemesi", &Trial{StartedAt: now.Add(-time.Hour), EndsAt: now.Add(29 * 24 * time.Hour), Days: 30, Source: "azure-marketplace"}, true},
		{"süren AWS denemesi", &Trial{StartedAt: now.Add(-time.Hour), EndsAt: now.Add(29 * 24 * time.Hour), Days: 30, Source: "aws-marketplace"}, false},
		{"bitmiş Azure denemesi", &Trial{StartedAt: now.Add(-31 * 24 * time.Hour), EndsAt: now.Add(-time.Hour), Days: 30, Source: "azure-marketplace"}, false},
	}
	for _, c := range cases {
		m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
		if err := m.Init(ctx); err != nil {
			t.Fatal(err)
		}
		m.trial = c.trial
		if got := m.AzureInstanceProofAllowed(); got != c.want {
			t.Errorf("%s: AzureInstanceProofAllowed = %v, beklenen %v", c.name, got, c.want)
		}
	}
}

// Azure 2.0.104 finding: on a marketplace installation, in the few seconds before first boot had written the trial record, the login page showed "community".
// While a trial is expected TrialPending is true (the label is not shown); once the record is seen it becomes false and the edition is enterprise. On a non-marketplace
// installation and after the watch time ends there is no waiting (if the trial is never written, Community is shown honestly).
func TestTrialPendingHidesCommunityUntilMarketplaceTrialSeen(t *testing.T) {
	db := testutil.Postgres(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	plain := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	plain.SetTrialStore(func() *sql.DB { return db })
	plain.StartTrialWatch(ctx, time.Hour, time.Minute)
	if plain.TrialPending(time.Now()) {
		t.Fatal("non-marketplace install must never be pending")
	}

	m := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep", "node")
	m.SetTrialStore(func() *sql.DB { return db })
	_ = m.Init(ctx)
	m.ExpectMarketplaceTrial()
	m.StartTrialWatch(ctx, 20*time.Millisecond, time.Minute)
	if !m.TrialPending(time.Now()) || m.IsEnterprise() {
		t.Fatal("marketplace install before the trial record: pending (label hidden), not yet enterprise")
	}
	if m.TrialPending(time.Now().Add(2 * time.Minute)) {
		t.Fatal("after the watch window the install is honestly Community, not pending forever")
	}
	if _, _, err := StartTrial(ctx, db, "azure-marketplace", "vm-1", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for m.TrialPending(time.Now()) || !m.IsEnterprise() {
		if time.Now().After(deadline) {
			t.Fatal("trial not picked up / still pending")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
