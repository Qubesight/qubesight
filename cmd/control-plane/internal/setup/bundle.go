// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"bufio"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/qubesight/control-plane/internal/releasekeys"
)

// The trust root of offline installation bundles is the embedded release keys in internal/releasekeys (same as the patch packages; their private halves
// are not in the repo). It verifies, without an internet connection, that the bundle really comes from the publisher.

// Canonical Target Defaults
const (
	CanonicalOS           = "ubuntu"
	CanonicalRelease24_04 = "24.04"
	CanonicalRelease22_04 = "22.04"
	CanonicalArchAMD64    = "amd64"
)

// TargetSpec defines the OS and hardware matrix supported by an offline bundle.
type TargetSpec struct {
	OS                string   `json:"os"`                 // e.g. "ubuntu"
	SupportedReleases []string `json:"supported_releases"` // e.g. ["24.04", "22.04"]
	Architecture      string   `json:"architecture"`       // e.g. "amd64"
	MinKernel         string   `json:"min_kernel,omitempty"`
}

// PackageEntry represents a required .deb package in the bundle.
type PackageEntry struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	Filename  string `json:"filename"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Required  bool   `json:"required"`
}

// ImageEntry represents a container image tarball in the bundle.
type ImageEntry struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Filename   string `json:"filename"`
	// Digest is the identity of the image the archive carries: its image ID ("sha256:<hex>", the digest of the image configuration). After `docker load`
	// the image under Repository:Tag must have it (verifyLoadedImageIdentity). An entry without it (a bundle made by an older release) is loaded as before and
	// reported with a warning. SHA256 below only proves the archive file is the signed one.
	Digest    string `json:"digest,omitempty"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

// SignatureBlock contains cryptographic authentication data for the bundle manifest.
type SignatureBlock struct {
	KeyID     string `json:"key_id"`
	Algorithm string `json:"algorithm"`  // "ed25519"
	PublicKey string `json:"public_key"` // Base64-encoded Ed25519 public key
	Value     string `json:"value"`      // Base64-encoded Ed25519 signature
}

// BundleManifest describes the complete contents, prerequisites, and signature of an offline installation bundle.
type BundleManifest struct {
	FormatVersion string         `json:"format_version"`
	Release       string         `json:"release"`
	CreatedAt     string         `json:"created_at"`
	Target        TargetSpec     `json:"target"`
	Packages      []PackageEntry `json:"packages"`
	Images        []ImageEntry   `json:"images"`
	Signature     SignatureBlock `json:"signature"`
}

// BundleFileCheck reports verification status for an individual artifact in the bundle.
type BundleFileCheck struct {
	Type     string `json:"type"` // "package" or "image"
	Name     string `json:"name"`
	Filename string `json:"filename"`
	Passed   bool   `json:"passed"`
	Error    string `json:"error,omitempty"`
	Expected string `json:"expected_sha256,omitempty"`
	Actual   string `json:"actual_sha256,omitempty"`
}

// BundleValidationReport summarizes complete bundle verification.
type BundleValidationReport struct {
	Valid          bool              `json:"valid"`
	SignatureValid bool              `json:"signature_valid"`
	TargetValid    bool              `json:"target_valid"`
	FilesValid     bool              `json:"files_valid"`
	Errors         []string          `json:"errors,omitempty"`
	FileChecks     []BundleFileCheck `json:"file_checks,omitempty"`
	HostInfo       HostOSInfo        `json:"host_info"`
}

// HostOSInfo holds detected host OS attributes.
type HostOSInfo struct {
	OS         string `json:"os"`
	VersionID  string `json:"version_id"`
	PrettyName string `json:"pretty_name"`
	Arch       string `json:"arch"`
}

// CanonicalBytes returns the deterministic byte slice of the manifest that was signed.
// The signature value itself is excluded from this digest calculation.
func (m *BundleManifest) CanonicalBytes() ([]byte, error) {
	clone := *m
	clone.Signature.Value = ""
	return json.Marshal(clone)
}

// SignManifest signs the manifest with the given Ed25519 private key and updates m.Signature.
func SignManifest(m *BundleManifest, keyID string, privKey ed25519.PrivateKey) error {
	m.Signature.KeyID = keyID
	m.Signature.Algorithm = "ed25519"
	pubBytes := privKey.Public().(ed25519.PublicKey)
	m.Signature.PublicKey = base64.StdEncoding.EncodeToString(pubBytes)
	m.Signature.Value = ""

	payload, err := m.CanonicalBytes()
	if err != nil {
		return fmt.Errorf("failed to serialize canonical manifest: %w", err)
	}

	sig := ed25519.Sign(privKey, payload)
	m.Signature.Value = base64.StdEncoding.EncodeToString(sig)
	return nil
}

// VerifySignature verifies the manifest signature against trustedPubKey or, when it is empty, against the embedded release keys.
// The public key carried inside the manifest (m.Signature.PublicKey) is NEVER trusted: a package cannot vouch for itself.
func (m *BundleManifest) VerifySignature(trustedPubKey ed25519.PublicKey) error {
	if m.Signature.Algorithm != "ed25519" {
		return fmt.Errorf("unsupported signature algorithm: %s (expected ed25519)", m.Signature.Algorithm)
	}
	if m.Signature.Value == "" {
		return errors.New("manifest has no cryptographic signature")
	}

	sigBytes, err := base64.StdEncoding.DecodeString(m.Signature.Value)
	if err != nil {
		return fmt.Errorf("malformed signature base64: %w", err)
	}

	var candidates []ed25519.PublicKey
	if len(trustedPubKey) > 0 {
		candidates = []ed25519.PublicKey{trustedPubKey}
	} else {
		for _, k := range releasekeys.Embedded() {
			candidates = append(candidates, k.Pub)
		}
	}

	payload, err := m.CanonicalBytes()
	if err != nil {
		return fmt.Errorf("failed to serialize canonical payload: %w", err)
	}

	// The embedded candidates are already stripped of revoked ones by releasekeys.Embedded(); an explicitly supplied key is the caller's (tests') responsibility.
	for _, pub := range candidates {
		if ed25519.Verify(pub, payload, sigBytes) {
			return nil
		}
	}
	return errors.New("manifest signature verification failed (tampered manifest or not signed by a trusted QubeSight release key)")
}

// ParseOSRelease parses key-value pairs from an /etc/os-release file format.
func ParseOSRelease(r io.Reader) HostOSInfo {
	info := HostOSInfo{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.Trim(strings.TrimSpace(parts[1]), "\"'\r\n")

		switch key {
		case "ID":
			info.OS = strings.ToLower(val)
		case "VERSION_ID":
			info.VersionID = val
		case "PRETTY_NAME":
			info.PrettyName = val
		}
	}
	return info
}

// DetectHostOS detects current host operating system and architecture.
func DetectHostOS() HostOSInfo {
	info := HostOSInfo{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	f, err := os.Open("/etc/os-release")
	if err == nil {
		defer f.Close()
		parsed := ParseOSRelease(f)
		parsed.Arch = runtime.GOARCH
		return parsed
	}
	return info
}

// VerifyTargetCompatibility checks if the detected host matches bundle requirements.
func (m *BundleManifest) VerifyTargetCompatibility(host HostOSInfo) error {
	// In non-linux test or dev environments (e.g. Darwin/macOS), if host OS is darwin,
	// allow with warning unless running on linux
	if (host.OS == "darwin" && runtime.GOOS == "darwin") || os.Getenv("ALLOW_TEST_OS") == "1" {
		// Development bypass on macOS host
		return nil
	}

	// 1. Architecture check
	if m.Target.Architecture != "" && host.Arch != m.Target.Architecture {
		return fmt.Errorf("architecture mismatch: bundle requires %s, but host architecture is %s",
			m.Target.Architecture, host.Arch)
	}

	// 2. OS distribution check
	if m.Target.OS != "" && host.OS != m.Target.OS {
		return fmt.Errorf("operating system mismatch: bundle requires %s, but host is %s",
			m.Target.OS, host.OS)
	}

	// 3. OS version check
	if len(m.Target.SupportedReleases) > 0 && host.VersionID != "" {
		supported := false
		for _, rel := range m.Target.SupportedReleases {
			if strings.HasPrefix(host.VersionID, rel) {
				supported = true
				break
			}
		}
		if !supported {
			return fmt.Errorf("unsupported OS release %q: bundle supports %s",
				host.VersionID, strings.Join(m.Target.SupportedReleases, ", "))
		}
	}

	return nil
}

// VerifyBundleFiles checks that every required .deb and image tarball exists and matches its declared SHA256.
func (m *BundleManifest) VerifyBundleFiles(bundleDir string) ([]BundleFileCheck, error) {
	var checks []BundleFileCheck
	var firstErr error

	// 1. Check Packages (.deb)
	packagesDir := filepath.Join(bundleDir, "packages")
	for _, pkg := range m.Packages {
		pkgPath := filepath.Join(packagesDir, pkg.Filename)
		check := BundleFileCheck{
			Type:     "package",
			Name:     pkg.Name,
			Filename: pkg.Filename,
			Expected: pkg.SHA256,
		}

		info, statErr := os.Stat(pkgPath)
		if statErr != nil {
			check.Passed = false
			check.Error = fmt.Sprintf("missing package file: %s", pkg.Filename)
			checks = append(checks, check)
			if firstErr == nil && pkg.Required {
				firstErr = fmt.Errorf("required package %s missing at %s", pkg.Name, pkgPath)
			}
			continue
		}

		if pkg.SizeBytes > 0 && info.Size() != pkg.SizeBytes {
			check.Passed = false
			check.Error = fmt.Sprintf("file size mismatch: expected %d bytes, got %d", pkg.SizeBytes, info.Size())
			checks = append(checks, check)
			if firstErr == nil {
				firstErr = fmt.Errorf("package %s size mismatch", pkg.Filename)
			}
			continue
		}

		actualHash, hashErr := ComputeFileSHA256(pkgPath)
		if hashErr != nil {
			check.Passed = false
			check.Error = fmt.Sprintf("failed to hash file: %v", hashErr)
			checks = append(checks, check)
			if firstErr == nil {
				firstErr = hashErr
			}
			continue
		}

		check.Actual = actualHash
		if !strings.EqualFold(actualHash, pkg.SHA256) {
			check.Passed = false
			check.Error = fmt.Sprintf("SHA256 checksum mismatch: expected %s, got %s", pkg.SHA256, actualHash)
			if firstErr == nil {
				firstErr = fmt.Errorf("package %s checksum verification failed", pkg.Filename)
			}
		} else {
			check.Passed = true
		}
		checks = append(checks, check)
	}

	// 2. Check Images (.tar)
	imagesDir := filepath.Join(bundleDir, "images")
	for _, img := range m.Images {
		imgPath := filepath.Join(imagesDir, img.Filename)
		check := BundleFileCheck{
			Type:     "image",
			Name:     fmt.Sprintf("%s:%s", img.Repository, img.Tag),
			Filename: img.Filename,
			Expected: img.SHA256,
		}

		info, statErr := os.Stat(imgPath)
		if statErr != nil {
			check.Passed = false
			check.Error = fmt.Sprintf("missing image archive: %s", img.Filename)
			checks = append(checks, check)
			if firstErr == nil {
				firstErr = fmt.Errorf("required image %s missing at %s", img.Repository, imgPath)
			}
			continue
		}

		if img.SizeBytes > 0 && info.Size() != img.SizeBytes {
			check.Passed = false
			check.Error = fmt.Sprintf("image archive size mismatch: expected %d bytes, got %d", img.SizeBytes, info.Size())
			checks = append(checks, check)
			if firstErr == nil {
				firstErr = fmt.Errorf("image %s size mismatch", img.Filename)
			}
			continue
		}

		actualHash, hashErr := ComputeFileSHA256(imgPath)
		if hashErr != nil {
			check.Passed = false
			check.Error = fmt.Sprintf("failed to hash image archive: %v", hashErr)
			checks = append(checks, check)
			if firstErr == nil {
				firstErr = hashErr
			}
			continue
		}

		check.Actual = actualHash
		if !strings.EqualFold(actualHash, img.SHA256) {
			check.Passed = false
			check.Error = fmt.Sprintf("SHA256 checksum mismatch: expected %s, got %s", img.SHA256, actualHash)
			if firstErr == nil {
				firstErr = fmt.Errorf("image %s checksum verification failed", img.Filename)
			}
		} else {
			check.Passed = true
		}
		checks = append(checks, check)
	}

	return checks, firstErr
}

// ValidateFullBundle performs signature check, host OS compatibility, and all file checksums.
func (m *BundleManifest) ValidateFullBundle(bundleDir string, trustedPubKey ed25519.PublicKey) BundleValidationReport {
	host := DetectHostOS()
	report := BundleValidationReport{
		Valid:    true,
		HostInfo: host,
	}

	// 1. Signature Check
	if err := m.VerifySignature(trustedPubKey); err != nil {
		report.Valid = false
		report.SignatureValid = false
		report.Errors = append(report.Errors, fmt.Sprintf("Signature error: %v", err))
	} else {
		report.SignatureValid = true
	}

	// 2. Target Check
	if err := m.VerifyTargetCompatibility(host); err != nil {
		report.Valid = false
		report.TargetValid = false
		report.Errors = append(report.Errors, fmt.Sprintf("Target compatibility error: %v", err))
	} else {
		report.TargetValid = true
	}

	// 3. Files Check
	checks, err := m.VerifyBundleFiles(bundleDir)
	report.FileChecks = checks
	if err != nil {
		report.Valid = false
		report.FilesValid = false
		report.Errors = append(report.Errors, fmt.Sprintf("File integrity error: %v", err))
	} else {
		report.FilesValid = true
	}

	return report
}

// LoadManifest reads and decodes a manifest JSON file.
func LoadManifest(manifestPath string) (*BundleManifest, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read bundle manifest: %w", err)
	}
	var manifest BundleManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("failed to parse bundle manifest JSON: %w", err)
	}
	return &manifest, nil
}
