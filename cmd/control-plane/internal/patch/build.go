// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

import (
	"archive/tar"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"time"
)

// BuildInput describes a package to assemble. Manifest.Files is computed from Sources; every payload path the
// manifest's services reference must have a source file.
type BuildInput struct {
	Manifest Manifest
	// Sources maps a manifest payload path (e.g. "payload/images/control-plane.tar") to a local file.
	Sources map[string]string
}

// Build writes a signed package to w and returns the finished manifest (with file digests filled in).
func Build(w io.Writer, in BuildInput, priv ed25519.PrivateKey) (*Manifest, error) {
	m := in.Manifest
	m.Format = FormatV1
	if m.Delta() {
		m.Format = FormatV2
	}
	m.Product = Product
	if m.CreatedAt == "" {
		m.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}

	paths := make([]string, 0, len(in.Sources))
	for p := range in.Sources {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	m.Files = m.Files[:0]
	for _, p := range paths {
		sum, size, err := hashFile(in.Sources[p])
		if err != nil {
			return nil, fmt.Errorf("payload %s: %w", p, err)
		}
		m.Files = append(m.Files, FileEntry{Path: p, SHA256: sum, Size: size})
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	manifestBytes, err := json.MarshalIndent(&m, "", "  ")
	if err != nil {
		return nil, err
	}
	// Re-parse what will be signed so a manifest the verifier would reject is never produced.
	if _, err := ParseManifest(manifestBytes); err != nil {
		return nil, err
	}
	sigBytes, err := Sign(priv, manifestBytes)
	if err != nil {
		return nil, err
	}

	created, _ := time.Parse(time.RFC3339, m.CreatedAt)
	tw := tar.NewWriter(w)
	put := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: created, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := put(ManifestName, manifestBytes); err != nil {
		return nil, err
	}
	if err := put(SignatureName, sigBytes); err != nil {
		return nil, err
	}
	for _, f := range m.Files {
		src, err := os.Open(in.Sources[f.Path])
		if err != nil {
			return nil, err
		}
		if err := tw.WriteHeader(&tar.Header{Name: f.Path, Mode: 0o644, Size: f.Size, ModTime: created, Typeflag: tar.TypeReg}); err != nil {
			src.Close()
			return nil, err
		}
		n, err := io.Copy(tw, src)
		src.Close()
		if err != nil {
			return nil, err
		}
		if n != f.Size {
			return nil, fmt.Errorf("payload %s changed while the package was being built", f.Path)
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return &m, nil
}

// SHA256File is a convenience wrapper used by the CLI to print the digest operators compare out of band.
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadManifestUnverified returns the manifest and signature document at the start of a package WITHOUT verifying
// anything. It exists for `inspect`; callers must present the result as unverified.
func ReadManifestUnverified(r io.Reader) (*Manifest, Signature, error) {
	tr := tar.NewReader(r)
	manifestBytes, err := readNamed(tr, ManifestName, maxManifestBytes)
	if err != nil {
		return nil, Signature{}, err
	}
	sigBytes, err := readNamed(tr, SignatureName, maxSignatureBytes)
	if err != nil {
		return nil, Signature{}, err
	}
	var sig Signature
	_ = json.Unmarshal(sigBytes, &sig)
	m, err := ParseManifest(manifestBytes)
	return m, sig, err
}
