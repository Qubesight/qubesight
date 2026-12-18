// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Limits bounds what a package may consume while it is being read.
type Limits struct {
	// MaxPackageBytes caps the whole archive (default 8 GiB).
	MaxPackageBytes int64
	// MaxFileBytes caps one payload file (default 4 GiB).
	MaxFileBytes int64
}

func (l Limits) withDefaults() Limits {
	if l.MaxPackageBytes <= 0 {
		l.MaxPackageBytes = 8 << 30
	}
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = 4 << 30
	}
	return l
}

// FileResult reports one payload file's verification.
type FileResult struct {
	Path           string `json:"path"`
	Size           int64  `json:"size"`
	ExpectedSHA256 string `json:"expected_sha256"`
	ActualSHA256   string `json:"actual_sha256"`
	OK             bool   `json:"ok"`
}

// Verification is the outcome of reading a package: everything in it is only populated for a package whose
// signature, digests and structure all checked out.
type Verification struct {
	Manifest       Manifest     `json:"manifest"`
	ManifestSHA256 string       `json:"manifest_sha256"`
	PackageSHA256  string       `json:"package_sha256"`
	PackageSize    int64        `json:"package_size"`
	SignerKeyID    string       `json:"signer_key_id"`
	SignerName     string       `json:"signer_name"`
	Files          []FileResult `json:"files"`
}

// limitedReader fails loudly (instead of truncating) once more than max bytes have been read.
type limitedReader struct {
	r   io.Reader
	n   int64
	max int64
}

func (l *limitedReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.n += int64(n)
	if l.n > l.max {
		return n, ErrTooLarge
	}
	return n, err
}

// Extract reads a package from r, verifies it and writes its payload files below destDir.
//
// Order of trust: the first entry must be manifest.json and the second manifest.sig; the signature over the exact
// manifest bytes is verified against trust before any other entry is read, and each payload entry must be listed in
// that signed manifest with a matching size and SHA-256. wantPackageSHA256 (optional, hex) pins the SHA-256 of the
// whole archive as published by the vendor out of band.
//
// destDir must be a fresh directory owned by this call: on any error everything written below it is removed.
func Extract(r io.Reader, destDir string, trust *TrustStore, lim Limits, wantPackageSHA256 string) (v *Verification, err error) {
	lim = lim.withDefaults()
	if trust == nil || trust.Len() == 0 {
		return nil, fmt.Errorf("%w: the trust store is empty", ErrUntrusted)
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(destDir)
		}
	}()

	pkgHash := sha256.New()
	counted := &limitedReader{r: io.TeeReader(r, pkgHash), max: lim.MaxPackageBytes}
	tr := tar.NewReader(counted)

	manifestBytes, err := readNamed(tr, ManifestName, maxManifestBytes)
	if err != nil {
		return nil, err
	}
	sigBytes, err := readNamed(tr, SignatureName, maxSignatureBytes)
	if err != nil {
		if errors.Is(err, ErrFormat) {
			return nil, fmt.Errorf("%w: %v", ErrUnsigned, err)
		}
		return nil, err
	}
	sigDoc, sig, err := parseSignature(sigBytes)
	if err != nil {
		return nil, err
	}
	signer, err := trust.Verify(sigDoc.KeyID, signedMessage(manifestBytes), sig)
	if err != nil {
		return nil, err
	}
	m, err := ParseManifest(manifestBytes)
	if err != nil {
		return nil, err
	}

	want := m.FileMap()
	got := make(map[string]FileResult, len(want))
	results := make([]FileResult, 0, len(want))
	for {
		hdr, nerr := tr.Next()
		if nerr == io.EOF {
			break
		}
		if nerr != nil {
			if errors.Is(nerr, ErrTooLarge) {
				return nil, ErrTooLarge
			}
			return nil, fmt.Errorf("%w: archive: %w", ErrFormat, nerr)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("%w: entry %q is not a regular file", ErrFormat, hdr.Name)
		}
		entry, listed := want[hdr.Name]
		if !listed {
			return nil, fmt.Errorf("%w: entry %q is not listed in the signed manifest", ErrDigestMismatch, hdr.Name)
		}
		if _, dup := got[hdr.Name]; dup {
			return nil, fmt.Errorf("%w: entry %q appears twice", ErrFormat, hdr.Name)
		}
		if hdr.Size != entry.Size {
			return nil, fmt.Errorf("%w: %s is %d bytes, manifest says %d", ErrDigestMismatch, hdr.Name, hdr.Size, entry.Size)
		}
		if entry.Size > lim.MaxFileBytes {
			return nil, fmt.Errorf("%w: %s is %d bytes", ErrTooLarge, hdr.Name, entry.Size)
		}
		actual, werr := writePayload(destDir, hdr.Name, tr, entry.Size)
		if werr != nil {
			return nil, werr
		}
		res := FileResult{Path: hdr.Name, Size: entry.Size, ExpectedSHA256: entry.SHA256, ActualSHA256: actual, OK: digestEqual(actual, entry.SHA256)}
		got[hdr.Name] = res
		results = append(results, res)
		if !res.OK {
			return &Verification{Files: results}, fmt.Errorf("%w: %s (expected %s, got %s)", ErrDigestMismatch, hdr.Name, entry.SHA256, actual)
		}
	}
	for _, f := range m.Files {
		if _, ok := got[f.Path]; !ok {
			return nil, fmt.Errorf("%w: %s is listed in the manifest but missing from the archive", ErrDigestMismatch, f.Path)
		}
	}

	// The archive ends with zero padding only; anything else after the tar end marker is rejected.
	if err := requireZeroTail(counted); err != nil {
		return nil, err
	}
	pkgSum := hex.EncodeToString(pkgHash.Sum(nil))
	if wantPackageSHA256 != "" && !digestEqual(pkgSum, strings.TrimSpace(wantPackageSHA256)) {
		return nil, fmt.Errorf("%w (expected %s, computed %s)", ErrPackageMismatch, strings.ToLower(strings.TrimSpace(wantPackageSHA256)), pkgSum)
	}

	mSum := sha256.Sum256(manifestBytes)
	// The stored copies let a later run re-verify the very same bytes without trusting the staging directory.
	if err := os.WriteFile(filepath.Join(destDir, ManifestName), manifestBytes, 0o400); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(destDir, SignatureName), sigBytes, 0o400); err != nil {
		return nil, err
	}
	return &Verification{
		Manifest:       *m,
		ManifestSHA256: hex.EncodeToString(mSum[:]),
		PackageSHA256:  pkgSum,
		PackageSize:    counted.n,
		SignerKeyID:    signer.ID,
		SignerName:     signer.Name,
		Files:          results,
	}, nil
}

// VerifyDir re-verifies a staged package directory produced by Extract: the stored manifest and signature are
// checked against the trust store again and every payload file is re-hashed from disk. A run calls this immediately
// before using the payload so a modified staging directory can never be applied.
func VerifyDir(dir string, trust *TrustStore) (*Verification, error) {
	manifestBytes, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	sigBytes, err := os.ReadFile(filepath.Join(dir, SignatureName))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsigned, err)
	}
	sigDoc, sig, err := parseSignature(sigBytes)
	if err != nil {
		return nil, err
	}
	signer, err := trust.Verify(sigDoc.KeyID, signedMessage(manifestBytes), sig)
	if err != nil {
		return nil, err
	}
	m, err := ParseManifest(manifestBytes)
	if err != nil {
		return nil, err
	}
	results := make([]FileResult, 0, len(m.Files))
	for _, f := range m.Files {
		full, err := safeJoin(dir, f.Path)
		if err != nil {
			return nil, err
		}
		actual, size, err := hashFile(full)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrDigestMismatch, f.Path, err)
		}
		res := FileResult{Path: f.Path, Size: size, ExpectedSHA256: f.SHA256, ActualSHA256: actual, OK: size == f.Size && digestEqual(actual, f.SHA256)}
		results = append(results, res)
		if !res.OK {
			return &Verification{Files: results}, fmt.Errorf("%w: %s changed after it was verified", ErrDigestMismatch, f.Path)
		}
	}
	mSum := sha256.Sum256(manifestBytes)
	return &Verification{
		Manifest:       *m,
		ManifestSHA256: hex.EncodeToString(mSum[:]),
		SignerKeyID:    signer.ID,
		SignerName:     signer.Name,
		Files:          results,
	}, nil
}

// PayloadPath resolves a manifest payload path inside a staged directory (rejecting traversal).
func PayloadPath(dir, rel string) (string, error) { return safeJoin(dir, rel) }

func readNamed(tr *tar.Reader, name string, max int64) ([]byte, error) {
	hdr, err := tr.Next()
	if err != nil {
		if errors.Is(err, ErrTooLarge) {
			return nil, ErrTooLarge
		}
		return nil, fmt.Errorf("%w: expected %s first: %w", ErrFormat, name, err)
	}
	if hdr.Name != name || hdr.Typeflag != tar.TypeReg {
		return nil, fmt.Errorf("%w: the archive must start with %s (found %q)", ErrFormat, name, hdr.Name)
	}
	if hdr.Size <= 0 || hdr.Size > max {
		return nil, fmt.Errorf("%w: %s has an invalid size %d", ErrFormat, name, hdr.Size)
	}
	buf, err := io.ReadAll(io.LimitReader(tr, max+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrFormat, name, err)
	}
	if int64(len(buf)) != hdr.Size {
		return nil, fmt.Errorf("%w: %s is truncated", ErrFormat, name)
	}
	return buf, nil
}

func writePayload(destDir, rel string, src io.Reader, size int64) (string, error) {
	full, err := safeJoin(destDir, rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fw := &errWriter{w: f}
	n, copyErr := io.Copy(io.MultiWriter(fw, h), io.LimitReader(src, size+1))
	syncErr := f.Sync()
	closeErr := f.Close()
	switch {
	case fw.err != nil:
		// A local write failure (disk full, permissions) is not a problem with the package.
		return "", fmt.Errorf("writing %s: %w", rel, fw.err)
	case copyErr != nil:
		if errors.Is(copyErr, ErrTooLarge) {
			return "", ErrTooLarge
		}
		return "", fmt.Errorf("%w: %s: %w", ErrFormat, rel, copyErr)
	case n != size:
		return "", fmt.Errorf("%w: %s is truncated (%d of %d bytes)", ErrFormat, rel, n, size)
	case syncErr != nil:
		return "", syncErr
	case closeErr != nil:
		return "", closeErr
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// errWriter remembers the first error of the underlying writer so a failing disk can be told apart from a bad package.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	if err != nil && e.err == nil {
		e.err = err
	}
	return n, err
}

// safeJoin joins a manifest-validated payload path below base and refuses anything that resolves elsewhere.
func safeJoin(base, rel string) (string, error) {
	if !payloadPathRe.MatchString(rel) || strings.Contains(rel, "..") {
		return "", fmt.Errorf("%w: unsafe payload path %q", ErrFormat, rel)
	}
	full := filepath.Join(base, filepath.FromSlash(rel))
	cleanBase := filepath.Clean(base) + string(os.PathSeparator)
	if !strings.HasPrefix(full, cleanBase) {
		return "", fmt.Errorf("%w: payload path %q escapes the staging directory", ErrFormat, rel)
	}
	return full, nil
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func requireZeroTail(r io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 && !bytes.Equal(buf[:n], make([]byte, n)) {
			return fmt.Errorf("%w: unexpected data after the end of the archive", ErrFormat)
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				return ErrTooLarge
			}
			return fmt.Errorf("%w: %w", ErrFormat, err)
		}
	}
}
