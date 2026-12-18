// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"testing"
)

// When no trusted key is given, the signature is verified with the release keys EMBEDDED in the product; the public key carried by the bundle itself is never trusted.
// Previously an empty key meant "use the key in the manifest": any bundle signed with its own key was treated as "signature valid" by `verify-bundle`, the installation wizard's
// verification endpoint and the upgrade manager.
func TestSelfSignedBundleIsNotTrustedWithoutTheReleaseKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := &BundleManifest{FormatVersion: "1.0.0", Release: "9.9.9", CreatedAt: "2026-10-20T00:00:00Z",
		Target: TargetSpec{OS: CanonicalOS, SupportedReleases: []string{CanonicalRelease24_04}, Architecture: CanonicalArchAMD64}}
	if err := SignManifest(m, "saldirgan", priv); err != nil {
		t.Fatal(err)
	}
	if m.Signature.PublicKey == "" {
		t.Fatal("test ön koşulu: imzalı manifest kendi genel anahtarını taşımalı")
	}
	if err := m.VerifySignature(nil); err == nil || !strings.Contains(err.Error(), "trusted QubeSight release key") {
		t.Fatalf("kendi kendini imzalayan paket reddedilmeli: %v", err)
	}
	if r := m.ValidateFullBundle(t.TempDir(), nil); r.SignatureValid {
		t.Fatal("ValidateFullBundle(nil) kendi kendini imzalayan paketi geçerli saymamalı")
	}
	if err := m.VerifySignature(pub); err != nil {
		t.Fatalf("açıkça verilen anahtarla doğrulama çalışmalı: %v", err)
	}
}

// The deploy/offline test bundle in the repo (signed with an old key whose seed is in the repo) is not verified by the default trust root.
func TestRepositoryFixtureBundleIsNotTrustedByDefault(t *testing.T) {
	if _, serr := os.Stat("../../../../deploy/offline/manifest.json"); os.IsNotExist(serr) {
		t.Skip("deploy/offline/manifest.json is not in this tree (the Community export does not carry the offline test bundle)")
	}
	m, err := LoadManifest("../../../../deploy/offline/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.VerifySignature(nil); err == nil {
		t.Fatal("test paketi gömülü yayın anahtarlarıyla doğrulanmamalı")
	}
}
