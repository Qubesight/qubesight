// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundle_SignatureVerification(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate ed25519 key: %v", err)
	}

	manifest := &BundleManifest{
		FormatVersion: "1.0.0",
		Release:       "2.0.0",
		CreatedAt:     "2026-09-14T12:00:00Z",
		Target: TargetSpec{
			OS:                CanonicalOS,
			SupportedReleases: []string{CanonicalRelease24_04, CanonicalRelease22_04},
			Architecture:      CanonicalArchAMD64,
		},
		Packages: []PackageEntry{
			{
				Name:      "docker-ce",
				Version:   "26.1.4",
				Filename:  "docker-ce_26.1.4_amd64.deb",
				SHA256:    "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				SizeBytes: 100,
				Required:  true,
			},
		},
		Images: []ImageEntry{
			{
				Repository: "qubesight/control-plane",
				Tag:        "2.0.0",
				Filename:   "control-plane-2.0.0.tar",
				SHA256:     "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				SizeBytes:  200,
			},
		},
	}

	// 1. Sign manifest
	if err := SignManifest(manifest, "test-key", priv); err != nil {
		t.Fatalf("SignManifest failed: %v", err)
	}

	// 2. Positive: Verify with trusted key
	if err := manifest.VerifySignature(pub); err != nil {
		t.Fatalf("VerifySignature failed for valid signature: %v", err)
	}

	// 3. Negative: Tampered payload
	tampered := *manifest
	tampered.Release = "2.0.1-tampered"
	if err := tampered.VerifySignature(pub); err == nil {
		t.Fatal("VerifySignature should have failed for tampered release version")
	}

	// 4. Negative: Tampered package list
	tamperedPkg := *manifest
	tamperedPkg.Packages = append([]PackageEntry{}, manifest.Packages...)
	tamperedPkg.Packages[0].Version = "malicious-version"
	if err := tamperedPkg.VerifySignature(pub); err == nil {
		t.Fatal("VerifySignature should have failed for tampered packages")
	}

	// 5. Negative: Invalid public key
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	otherPub := otherPriv.Public().(ed25519.PublicKey)
	if err := manifest.VerifySignature(otherPub); err == nil {
		t.Fatal("VerifySignature should have failed when checked with wrong public key")
	}
}

func TestBundle_TargetCompatibility(t *testing.T) {
	manifest := &BundleManifest{
		Target: TargetSpec{
			OS:                "ubuntu",
			SupportedReleases: []string{"24.04", "22.04"},
			Architecture:      "amd64",
		},
	}

	// Positive: Ubuntu 24.04 amd64
	host24 := HostOSInfo{
		OS:        "ubuntu",
		VersionID: "24.04",
		Arch:      "amd64",
	}
	if err := manifest.VerifyTargetCompatibility(host24); err != nil {
		t.Fatalf("Ubuntu 24.04 amd64 should be compatible: %v", err)
	}

	// Positive: Ubuntu 22.04.4 LTS amd64
	host22 := HostOSInfo{
		OS:        "ubuntu",
		VersionID: "22.04.4",
		Arch:      "amd64",
	}
	if err := manifest.VerifyTargetCompatibility(host22); err != nil {
		t.Fatalf("Ubuntu 22.04 amd64 should be compatible: %v", err)
	}

	// Negative: Wrong Architecture
	hostARM := HostOSInfo{
		OS:        "ubuntu",
		VersionID: "24.04",
		Arch:      "arm64",
	}
	if err := manifest.VerifyTargetCompatibility(hostARM); err == nil {
		t.Fatal("arm64 host should fail compatibility check when bundle targets amd64")
	} else if !strings.Contains(err.Error(), "architecture mismatch") {
		t.Fatalf("expected architecture mismatch error, got: %v", err)
	}

	// Negative: Unsupported OS distribution
	hostDebian := HostOSInfo{
		OS:        "debian",
		VersionID: "12",
		Arch:      "amd64",
	}
	if err := manifest.VerifyTargetCompatibility(hostDebian); err == nil {
		t.Fatal("debian host should fail compatibility check when bundle targets ubuntu")
	} else if !strings.Contains(err.Error(), "operating system mismatch") {
		t.Fatalf("expected OS mismatch error, got: %v", err)
	}

	// Negative: Unsupported OS release
	hostOld := HostOSInfo{
		OS:        "ubuntu",
		VersionID: "18.04",
		Arch:      "amd64",
	}
	if err := manifest.VerifyTargetCompatibility(hostOld); err == nil {
		t.Fatal("Ubuntu 18.04 should fail compatibility check")
	} else if !strings.Contains(err.Error(), "unsupported OS release") {
		t.Fatalf("expected unsupported OS release error, got: %v", err)
	}
}

func TestBundle_FileIntegrityChecks(t *testing.T) {
	tempDir := t.TempDir()
	pkgDir := filepath.Join(tempDir, "packages")
	imgDir := filepath.Join(tempDir, "images")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(imgDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create test file 1: docker-ce.deb
	pkgContent := []byte("fake-deb-binary-data-docker-ce")
	pkgFile := filepath.Join(pkgDir, "docker-ce.deb")
	if err := os.WriteFile(pkgFile, pkgContent, 0644); err != nil {
		t.Fatal(err)
	}
	pkgHash, err := ComputeFileSHA256(pkgFile)
	if err != nil {
		t.Fatal(err)
	}

	// Create test file 2: control-plane.tar
	imgContent := []byte("fake-docker-tar-image-qubesight-control-plane")
	imgFile := filepath.Join(imgDir, "control-plane.tar")
	if err := os.WriteFile(imgFile, imgContent, 0644); err != nil {
		t.Fatal(err)
	}
	imgHash, err := ComputeFileSHA256(imgFile)
	if err != nil {
		t.Fatal(err)
	}

	manifest := &BundleManifest{
		Packages: []PackageEntry{
			{
				Name:      "docker-ce",
				Filename:  "docker-ce.deb",
				SHA256:    pkgHash,
				SizeBytes: int64(len(pkgContent)),
				Required:  true,
			},
		},
		Images: []ImageEntry{
			{
				Repository: "qubesight/control-plane",
				Tag:        "2.0.0",
				Filename:   "control-plane.tar",
				SHA256:     imgHash,
				SizeBytes:  int64(len(imgContent)),
			},
		},
	}

	// Positive: Verify all files
	checks, err := manifest.VerifyBundleFiles(tempDir)
	if err != nil {
		t.Fatalf("VerifyBundleFiles failed on valid bundle: %v", err)
	}
	if len(checks) != 2 {
		t.Fatalf("expected 2 file checks, got %d", len(checks))
	}
	for _, c := range checks {
		if !c.Passed {
			t.Fatalf("check for %s should have passed, error: %s", c.Filename, c.Error)
		}
	}

	// Negative 1: Missing package file
	manifestMissing := *manifest
	manifestMissing.Packages = []PackageEntry{
		{
			Name:     "missing-deb",
			Filename: "non-existent.deb",
			SHA256:   "123456",
			Required: true,
		},
	}
	_, errMissing := manifestMissing.VerifyBundleFiles(tempDir)
	if errMissing == nil {
		t.Fatal("VerifyBundleFiles should fail when required package is missing")
	}

	// Negative 2: Checksum mismatch (corrupted file)
	manifestCorrupt := *manifest
	manifestCorrupt.Packages = []PackageEntry{
		{
			Name:     "docker-ce",
			Filename: "docker-ce.deb",
			SHA256:   hex.EncodeToString([]byte("wrong-hash-ffffffffffffffffffffffffff")),
			Required: true,
		},
	}
	_, errCorrupt := manifestCorrupt.VerifyBundleFiles(tempDir)
	if errCorrupt == nil {
		t.Fatal("VerifyBundleFiles should fail on SHA256 checksum mismatch")
	}
}

func TestBundle_EmbeddedZeroExternalCDN(t *testing.T) {
	// Acceptance criterion: no CDN/font/registry dependency
	// Inspect all embedded files in WebFS to guarantee zero external URLs
	err := fs.WalkDir(WebFS, "web", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		content, rErr := WebFS.ReadFile(path)
		if rErr != nil {
			return rErr
		}
		text := string(content)

		forbiddenPrefixes := []string{
			"http://",
			"https://",
			"fonts.googleapis.com",
			"fonts.gstatic.com",
			"cdnjs.cloudflare.com",
			"unpkg.com",
			"cdn.jsdelivr.net",
		}
		for _, forbidden := range forbiddenPrefixes {
			if strings.Contains(text, forbidden) {
				t.Fatalf("Embedded web asset %s contains forbidden external reference: %s", path, forbidden)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("failed to scan embedded WebFS: %v", err)
	}
}
