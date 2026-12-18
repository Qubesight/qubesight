// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// fixtureSigningSeedBase64 is only the seed of the deterministic key that signs the deploy/offline TEST bundle. The product does NOT TRUST this key
// (it used to be the embedded key; it is on the revocation list in internal/releasekeys): the private halves of the real release keys never enter the repository.
const fixtureSigningSeedBase64 = "Lk+Ol+AgpGr2GyWyr/ye7I5ImxptYxWCQL3ryHwb6Wc="

func TestGenerateAndVerifyCanonicalManifest(t *testing.T) {
	seed, err := base64.StdEncoding.DecodeString(fixtureSigningSeedBase64)
	if err != nil {
		t.Fatalf("failed to decode seed: %v", err)
	}
	privKey := ed25519.NewKeyFromSeed(seed)
	pubKey := privKey.Public().(ed25519.PublicKey)

	bundleDir := "../../../../deploy/offline"
	if _, serr := os.Stat(filepath.Join(bundleDir, "manifest.json")); os.IsNotExist(serr) {
		t.Skip("deploy/offline/manifest.json is not in this tree (the Community export does not carry the offline test bundle)")
	}
	manifestPath := filepath.Join(bundleDir, "manifest.json")

	// Verify packages and images exist in deploy/offline/packages and images
	pkgDir := filepath.Join(bundleDir, "packages")
	imgDir := filepath.Join(bundleDir, "images")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(imgDir, 0755); err != nil {
		t.Fatal(err)
	}

	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		t.Fatalf("failed to load manifest: %v", err)
	}

	// For each package, ensure fixture file exists and record actual SHA256 and size
	for i, pkg := range manifest.Packages {
		pPath := filepath.Join(pkgDir, pkg.Filename)
		if _, statErr := os.Stat(pPath); os.IsNotExist(statErr) {
			content := []byte("QUBESIGHT_OFFLINE_FIXTURE_DEB:" + pkg.Name + ":" + pkg.Version + "\n")
			if wErr := os.WriteFile(pPath, content, 0644); wErr != nil {
				t.Fatal(wErr)
			}
		}
		info, _ := os.Stat(pPath)
		h, hErr := ComputeFileSHA256(pPath)
		if hErr != nil {
			t.Fatal(hErr)
		}
		manifest.Packages[i].SHA256 = h
		manifest.Packages[i].SizeBytes = info.Size()
	}

	// For each image, ensure fixture file exists and record actual SHA256 and size
	for i, img := range manifest.Images {
		iPath := filepath.Join(imgDir, img.Filename)
		if _, statErr := os.Stat(iPath); os.IsNotExist(statErr) {
			content := []byte("QUBESIGHT_OFFLINE_FIXTURE_IMAGE:" + img.Repository + ":" + img.Tag + "\n")
			if wErr := os.WriteFile(iPath, content, 0644); wErr != nil {
				t.Fatal(wErr)
			}
		}
		info, _ := os.Stat(iPath)
		h, hErr := ComputeFileSHA256(iPath)
		if hErr != nil {
			t.Fatal(hErr)
		}
		manifest.Images[i].SHA256 = h
		manifest.Images[i].SizeBytes = info.Size()
	}

	// Sign manifest
	if err := SignManifest(manifest, "qubesight-release-2026", privKey); err != nil {
		t.Fatalf("failed to sign manifest: %v", err)
	}

	// Write back signed manifest
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, data, 0644); err != nil {
		t.Fatal(err)
	}

	// Verify signed manifest
	if err := manifest.VerifySignature(pubKey); err != nil {
		t.Fatalf("manifest signature verification failed: %v", err)
	}

	// Validate full bundle
	report := manifest.ValidateFullBundle(bundleDir, pubKey)
	if !report.SignatureValid {
		t.Fatal("expected report.SignatureValid to be true")
	}
	if !report.FilesValid {
		t.Fatalf("expected report.FilesValid to be true, errors: %v", report.Errors)
	}
}
