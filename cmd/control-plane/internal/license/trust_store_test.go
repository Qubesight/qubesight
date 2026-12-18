// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
	"github.com/qubesight/control-plane/internal/releasekeys"
)

// withMarketplaceSimulators registers the marketplace simulators (tests only) with the manager; the production constructor does not register them.
func withMarketplaceSimulators(m *LicenseManager) *LicenseManager {
	m.RegisterMarketplaceAdapter(NewAWSMarketplaceAdapter())
	m.RegisterMarketplaceAdapter(NewAzureMarketplaceAdapter())
	m.RegisterMarketplaceAdapter(NewGCPMarketplaceAdapter())
	return m
}

func trustTestClaims(now time.Time) LicenseClaims {
	return LicenseClaims{
		LicenseID: "lic-trust-1", CustomerID: "cust-1", Edition: "enterprise", Entitlements: []string{"all"},
		IssuedAt: now.Add(-time.Hour).Unix(), ExpiresAt: now.Add(30 * 24 * time.Hour).Unix(),
		DeploymentID: "dep-1", NodeBindings: []string{"*"}, MaxMonitoredDatabases: 10,
	}
}

// The product's trust store is not empty: the embedded release signing key is recognized by both DefaultRootKeyID and its own ID; the recovery key
// does not sign licenses. (Previously the store was created empty and every .lic upload was rejected with "unknown kid".)
func TestEmbeddedTrustedKeyStoreHasTheReleaseSigningKey(t *testing.T) {
	s := NewEmbeddedTrustedKeyStore()
	signing := releasekeys.Signing()
	for _, kid := range []string{DefaultRootKeyID, signing.ID} {
		pub, ok := s.GetPublicKey(kid)
		if !ok {
			t.Fatalf("%s güvenilen anahtarlarda olmalı", kid)
		}
		if ed, _ := pub.(ed25519.PublicKey); !ed.Equal(signing.Pub) {
			t.Fatalf("%s gömülü imza anahtarına eşlenmeli", kid)
		}
	}
	if _, ok := s.GetPublicKey(releasekeys.Recovery().ID); ok {
		t.Fatal("kurtarma anahtarı lisans imzalamamalı")
	}
	// Negative check: a signature from a different key with the same ID is rejected (the signature is checked, not the ID).
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now().UTC()
	forged := signEdDSAToken(t, otherPriv, trustTestClaims(now), DefaultRootKeyID)
	if _, err := ValidateToken(forged, s, now, "dep-1", "node-1", time.Time{}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("yabancı anahtarla imzalı lisans reddedilmeli: %v", err)
	}
}

// The trust store is built as in main (trustedKeyStoreFrom); a .lic signed with the private half of the signing key is loaded and activates.
// Since the real private key is not in the repository, the same setup is done with a test key.
func TestOfflineLicenseUploadWorksThroughTheEmbeddedTrustWiring(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	key := releasekeys.Key{Name: releasekeys.Signing().Name, ID: releasekeys.ID(pub), Pub: pub}
	store := trustedKeyStoreFrom([]releasekeys.Key{key})
	ctx := context.Background()
	mgr := NewLicenseManager(metadata.NewMemoryRepository(), store, "dep-1", "node-1")
	if err := mgr.Init(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, kid := range []string{DefaultRootKeyID, key.ID} {
		tok := signEdDSAToken(t, priv, trustTestClaims(now), kid)
		st, err := mgr.UploadLicense(ctx, tok, "admin")
		if err != nil || !st.Valid || !st.Active {
			t.Fatalf("kid=%s: lisans yüklenmeli: %+v %v", kid, st, err)
		}
	}
	// A key that arrives under the recovery key's name does not enter the store.
	if s := trustedKeyStoreFrom([]releasekeys.Key{{Name: releasekeys.Recovery().Name, ID: key.ID, Pub: pub}}); s.Len() != 0 {
		t.Fatalf("kurtarma anahtarı eklenmemeli: %d", s.Len())
	}
}

// With an empty trust store the upload is rejected with a clear error that states the reason, not "unknown kid".
func TestUploadWithoutTrustedKeysFailsWithAClearError(t *testing.T) {
	ctx := context.Background()
	mgr := NewLicenseManager(metadata.NewMemoryRepository(), NewTrustedKeyStore(), "dep-1", "node-1")
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	tok := signEdDSAToken(t, priv, trustTestClaims(time.Now().UTC()), DefaultRootKeyID)
	if _, err := mgr.UploadLicense(ctx, tok, "admin"); !errors.Is(err, ErrNoTrustedKeys) {
		t.Fatalf("açık hata beklenirdi: %v", err)
	}
}

// The production constructor does not register the marketplace simulators: an Enterprise license cannot activate with an arbitrary subscription ID. A record written earlier
// with the simulator is also not counted as a license at startup. Negative check: with the simulator registered the same request activates.
func TestMarketplaceSimulatorsAreNotRegisteredInProduction(t *testing.T) {
	ctx := context.Background()
	repo := metadata.NewMemoryRepository()
	prod := NewLicenseManager(repo, NewTrustedKeyStore(), "dep-1", "node-1")
	if _, err := prod.ActivateMarketplace(ctx, ProviderAWS, "any-sub", "qubesight-ee-contract", "admin"); !errors.Is(err, ErrUnsupportedProvider) {
		t.Fatalf("üretimde pazaryeri etkinleştirme reddedilmeli: %v", err)
	}

	sim := withMarketplaceSimulators(NewLicenseManager(repo, NewTrustedKeyStore(), "dep-1", "node-1"))
	if _, err := sim.ActivateMarketplace(ctx, ProviderAWS, "any-sub", "qubesight-ee-contract", "admin"); err != nil {
		t.Fatalf("negatif kontrol: simülatörle etkinleşmeli: %v", err)
	}
	restarted := NewLicenseManager(repo, NewTrustedKeyStore(), "dep-1", "node-1")
	if err := restarted.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if restarted.HasEntitlement("all") {
		t.Fatal("simülatörle yazılmış pazaryeri kaydı üretim açılışında lisans sayılmamalı")
	}
	again := withMarketplaceSimulators(NewLicenseManager(repo, NewTrustedKeyStore(), "dep-1", "node-1"))
	if err := again.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if !again.HasEntitlement("all") {
		t.Fatal("negatif kontrol: bağdaştırıcı kayıtlıyken kayıt okunmalı")
	}
}
