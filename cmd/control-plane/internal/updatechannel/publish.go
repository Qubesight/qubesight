// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/qubesight/control-plane/internal/patch"
)

// Publisher side (qubesight-patch channel ...): the channel directory consists of plain files and is published as-is from any static HTTPS server
// (S3 + CloudFront, nginx ...):
//
//	<root>/channels/<channel>/manifest.json   the signed manifest
//	<root>/channels/<channel>/manifest.sig    detached signature (release signing key)
//	<root>/patches/<version>/<file>.qspatch   packages (themselves also signed separately)
//	<root>/patches/<version>/own-images/<arch>/...  archives of the self-built images + a copy of their signed record (own_images.go)

// LoadUnsigned reads the manifest in the directory WITHOUT verifying its signature (the publisher updates its own directory; the signature is re-made on every write).
// If there is no manifest, an empty manifest is returned.
func LoadUnsigned(root, channel string) (*Manifest, error) {
	if !ValidChannel(channel) {
		return nil, fmt.Errorf("kanal adı geçersiz: %q", channel)
	}
	mp, _ := ManifestPaths(channel)
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(mp)))
	if errors.Is(err, os.ErrNotExist) {
		return &Manifest{Format: Format, Channel: channel}, nil
	}
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s okunamadı: %w", mp, err)
	}
	if m.Format != Format || m.Channel != channel {
		return nil, fmt.Errorf("%s bu kanalın bildirgesi değil (%s/%s)", mp, m.Format, m.Channel)
	}
	return &m, nil
}

// AddArtifact adds a package to a release (an old entry at the same path is replaced); the release is created if it does not exist. A delta package (kind delta) is
// written to Deltas (2.0.110+): only clients that can fall back to the full package see it. The release's full package must be added first (Artifacts cannot be empty).
func (m *Manifest) AddArtifact(version, title, notes string, releasedAt time.Time, a Artifact) {
	if a.Kind == "delta" {
		m.addDelta(version, title, notes, releasedAt, a)
		return
	}
	for i := range m.Releases {
		r := &m.Releases[i]
		if r.Version != version {
			continue
		}
		if title != "" {
			r.Title = title
		}
		if notes != "" {
			r.Notes = notes
		}
		for j := range r.Artifacts {
			if r.Artifacts[j].Path == a.Path {
				r.Artifacts[j] = a
				return
			}
		}
		r.Artifacts = append(r.Artifacts, a)
		return
	}
	m.Releases = append(m.Releases, Release{Version: version, Title: title, Notes: notes, ReleasedAt: releasedAt.UTC().Truncate(time.Second), Artifacts: []Artifact{a}})
	sort.Slice(m.Releases, func(i, j int) bool { return patch.CompareVersions(m.Releases[i].Version, m.Releases[j].Version) > 0 })
}

func (m *Manifest) addDelta(version, title, notes string, releasedAt time.Time, a Artifact) {
	for i := range m.Releases {
		r := &m.Releases[i]
		if r.Version != version {
			continue
		}
		if title != "" {
			r.Title = title
		}
		if notes != "" {
			r.Notes = notes
		}
		// An old entry at the same path (including a delta that a pre-2.0.109 publisher wrote to Artifacts) is removed.
		r.Artifacts = slices.DeleteFunc(r.Artifacts, func(x Artifact) bool { return x.Path == a.Path })
		for j := range r.Deltas {
			if r.Deltas[j].Path == a.Path {
				r.Deltas[j] = a
				return
			}
		}
		r.Deltas = append(r.Deltas, a)
		return
	}
	m.Releases = append(m.Releases, Release{Version: version, Title: title, Notes: notes, ReleasedAt: releasedAt.UTC().Truncate(time.Second), Deltas: []Artifact{a}})
	sort.Slice(m.Releases, func(i, j int) bool { return patch.CompareVersions(m.Releases[i].Version, m.Releases[j].Version) > 0 })
}

// RemoveRelease removes the release from the channel (a withdrawn release; clients no longer select it). False if not found.
func (m *Manifest) RemoveRelease(version string) bool {
	for i := range m.Releases {
		if m.Releases[i].Version == version {
			m.Releases = append(m.Releases[:i], m.Releases[i+1:]...)
			return true
		}
	}
	return false
}

// SignAndWrite increments the sequence number, writes the issued/expiry dates, signs, and writes the two files atomically
// (signature first, then the manifest; a client reading between the two sees a signature error and recovers on the next check). The written manifest
// is run through the same verifier the client uses.
func SignAndWrite(root string, m *Manifest, priv ed25519.PrivateKey, now time.Time, validity time.Duration) ([]byte, error) {
	if validity <= 0 || validity > MaxValidity {
		return nil, fmt.Errorf("geçerlilik süresi 0 ile %s arasında olmalı", MaxValidity)
	}
	m.Format = Format
	m.Sequence++
	m.IssuedAt = now.UTC().Truncate(time.Second)
	m.ExpiresAt = m.IssuedAt.Add(validity)
	if m.Releases == nil {
		m.Releases = []Release{}
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	if _, err := Parse(raw); err != nil {
		return nil, err
	}
	sig, err := Sign(priv, raw)
	if err != nil {
		return nil, err
	}
	ts := patch.NewTrustStore()
	ts.Add("publisher", priv.Public().(ed25519.PublicKey))
	if _, err := VerifyWith(ts, raw, sig); err != nil {
		return nil, err
	}
	mp, sp := ManifestPaths(m.Channel)
	dir := filepath.Join(root, filepath.FromSlash(filepath.Dir(mp)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		rel  string
		data []byte
	}{{sp, sig}, {mp, raw}} {
		dst := filepath.Join(root, filepath.FromSlash(f.rel))
		tmp := dst + ".tmp"
		if err := os.WriteFile(tmp, f.data, 0o644); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, dst); err != nil {
			return nil, err
		}
	}
	return raw, nil
}

// VerifyDir verifies the manifest in the publishing directory the way the client does, and checks the size/SHA-256 of each package's file.
func VerifyDir(root, channel string, ts *patch.TrustStore, now time.Time, hashFile func(path string) (string, int64, error)) (*Manifest, patch.TrustedKey, error) {
	mp, sp := ManifestPaths(channel)
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(mp)))
	if err != nil {
		return nil, patch.TrustedKey{}, err
	}
	sig, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sp)))
	if err != nil {
		return nil, patch.TrustedKey{}, err
	}
	k, err := VerifyWith(ts, raw, sig)
	if err != nil {
		return nil, k, err
	}
	m, err := Parse(raw)
	if err != nil {
		return nil, k, err
	}
	if err := Accept(m, raw, channel, Prev{}, now); err != nil {
		return m, k, err
	}
	for _, r := range m.Releases {
		for _, a := range slices.Concat(r.Artifacts, r.Deltas) {
			sum, size, err := hashFile(filepath.Join(root, filepath.FromSlash(a.Path)))
			if err != nil {
				return m, k, fmt.Errorf("%s %s: %w", r.Version, a.Path, err)
			}
			if size != a.Size || !bytes.Equal([]byte(sum), []byte(a.SHA256)) {
				return m, k, fmt.Errorf("%s %s: dosya bildirgeyle uyuşmuyor (boyut %d/%d, sha256 %s/%s)", r.Version, a.Path, size, a.Size, sum, a.SHA256)
			}
		}
		for _, oi := range r.OwnImages {
			sum, size, err := hashFile(filepath.Join(root, filepath.FromSlash(oi.Path)))
			if err != nil {
				return m, k, fmt.Errorf("%s %s: %w", r.Version, oi.Path, err)
			}
			if size != oi.Size || sum != oi.SHA256 {
				return m, k, fmt.Errorf("%s %s: dosya bildirgeyle uyuşmuyor (boyut %d/%d, sha256 %s/%s)", r.Version, oi.Path, size, oi.Size, sum, oi.SHA256)
			}
		}
	}
	return m, k, nil
}
