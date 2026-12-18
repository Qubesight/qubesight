// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/metadata"
)

// A license produced by the publisher tool passes the product's verifier; when loaded, Enterprise turns on, another node's manager sees it with Reload, and when its term (including the grace period) ends
// it returns to Community.
func TestSignedLicenseActivatesEnterpriseAndReloads(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	store := NewTrustedKeyStore()
	if err := store.AddPublicKey(DefaultRootKeyID, pub); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tok, err := SignToken(priv, LicenseClaims{LicenseID: "QS-T1", CustomerID: "acme", Edition: "enterprise", Entitlements: []string{"all"},
		IssuedAt: now.Unix(), NotBefore: now.Add(-time.Hour).Unix(), ExpiresAt: now.Add(24 * time.Hour).Unix(), GracePeriodDays: 0})
	if err != nil {
		t.Fatal(err)
	}
	repo := metadata.NewMemoryRepository()
	a := NewLicenseManager(repo, store, "dep-1", "node-1")
	b := NewLicenseManager(repo, store, "dep-1", "node-2")
	ctx := context.Background()
	if a.IsEnterprise() || b.IsEnterprise() {
		t.Fatal("no license must mean community")
	}
	if _, err := a.UploadLicense(ctx, tok, "admin"); err != nil {
		t.Fatal(err)
	}
	if !a.IsEnterprise() {
		t.Fatal("uploaded enterprise license must enable enterprise")
	}
	if b.IsEnterprise() {
		t.Fatal("other node sees the license only after reload")
	}
	if err := b.Reload(ctx); err != nil || !b.IsEnterprise() {
		t.Fatalf("reload on the other node: %v enterprise=%v", err, b.IsEnterprise())
	}

	// A license signed with a different key is rejected.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	bad, _ := SignToken(other, LicenseClaims{LicenseID: "QS-T2", CustomerID: "evil", Edition: "enterprise", ExpiresAt: now.Add(time.Hour).Unix()})
	if _, err := a.UploadLicense(ctx, bad, "admin"); err == nil {
		t.Fatal("license signed by a foreign key must be rejected")
	}

	// An expired license (grace period also over) does not turn on Enterprise.
	a.mu.Lock()
	a.cachedClaims.ExpiresAt = now.Add(-48 * time.Hour).Unix()
	a.mu.Unlock()
	if a.IsEnterprise() {
		t.Fatal("expired license must fall back to community")
	}
}
