// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

// Own-image archives on the channel (2.0.141, docs/plans/INFRA_IMAGES_CHANNEL.md). The release builds three images itself (MinIO "...-qs4", Patroni, keepalived); their identities are
// in the signed record own-images.json that travels with the signed patch. An online installation that has no offline package fetches the archives from the channel instead of
// building MinIO on the customer's server. The archives sit next to the patch, under the path the download authorisation already covers (patches/...):
//
//	patches/<version>/own-images/<arch>/<file>.tar.gz       one archive per image (gzip of the `docker save` archive; docker load reads it as it is)
//	patches/<version>/own-images/<arch>/own-images.json     a copy of the signed record (and .sig): lets `channel verify` check the set without opening the patch
//
// The manifest lists the archives (Release.OwnImages: ref, arch, path, SHA-256, size) and is signed like everything else in it, but the manifest is NOT what makes an archive
// acceptable: the client checks the downloaded archive against the signed record (configuration digest and layer list) before it loads anything.

// OwnImage is one archive of an image the release built itself.
type OwnImage struct {
	Ref    string `json:"ref"`
	Arch   string `json:"arch"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

const (
	maxOwnImages = 24
	// OwnImagesRecordName and OwnImagesSigName are the file names of the record copy beside the archives.
	OwnImagesRecordName = ownimages.RecordFile
	OwnImagesSigName    = ownimages.SigFile
)

// OwnImagesDir is the directory (relative to the channel root) of one release and architecture.
func OwnImagesDir(version, arch string) string { return "patches/" + version + "/own-images/" + arch }

func (r *Release) validateOwnImages(used map[string]bool) error {
	if len(r.OwnImages) == 0 {
		return nil
	}
	if len(r.OwnImages) > maxOwnImages {
		return fmt.Errorf("own_images: en çok %d imaj", maxOwnImages)
	}
	seen := map[string]bool{}
	for i, im := range r.OwnImages {
		bad := func(f string, a ...any) error { return fmt.Errorf("own_images %d: %s", i+1, fmt.Sprintf(f, a...)) }
		if !ownimages.ValidRef(im.Ref) {
			return bad("imaj adı %q", im.Ref)
		}
		if im.Arch != "amd64" && im.Arch != "arm64" {
			return bad("mimari %q", im.Arch)
		}
		if !hexRe.MatchString(im.SHA256) {
			return bad("sha256 64 küçük onaltılık karakter olmalı")
		}
		if im.Size <= 0 || im.Size > MaxArtifactBytes {
			return bad("boyut %d sınır dışı", im.Size)
		}
		if !ValidPath(im.Path) || !strings.HasPrefix(im.Path, OwnImagesDir(r.Version, im.Arch)+"/") {
			return bad("yol %q bu sürümün own-images dizininde olmalı", im.Path)
		}
		if used[im.Path] {
			return bad("%s iki kez listelenmiş", im.Path)
		}
		k := im.Arch + "|" + ownimages.RefKey(im.Ref)
		if seen[k] {
			return bad("%s (%s) iki kez listelenmiş", im.Ref, im.Arch)
		}
		seen[k], used[im.Path] = true, true
	}
	return nil
}

// OwnImage finds the archive of an image (a leading docker.io/ or localhost/ in ref does not matter) for an architecture.
func (r *Release) OwnImage(ref, arch string) (OwnImage, bool) {
	k := ownimages.RefKey(ref)
	for _, im := range r.OwnImages {
		if im.Arch == arch && ownimages.RefKey(im.Ref) == k {
			return im, true
		}
	}
	return OwnImage{}, false
}

// Release finds a release of the manifest by version.
func (m *Manifest) Release(version string) (*Release, bool) {
	for i := range m.Releases {
		if m.Releases[i].Version == version {
			return &m.Releases[i], true
		}
	}
	return nil, false
}

// SetOwnImages replaces the archives of one architecture of a release (other architectures stay); the release must exist (its full package is added first).
func (m *Manifest) SetOwnImages(version, arch string, imgs []OwnImage) error {
	r, ok := m.Release(version)
	if !ok {
		return errors.New("sürüm kanalda yok: önce yaması eklenmeli")
	}
	kept := r.OwnImages[:0:0]
	for _, im := range r.OwnImages {
		if im.Arch != arch {
			kept = append(kept, im)
		}
	}
	kept = append(kept, imgs...)
	sort.Slice(kept, func(i, j int) bool {
		if kept[i].Arch != kept[j].Arch {
			return kept[i].Arch < kept[j].Arch
		}
		return kept[i].Ref < kept[j].Ref
	})
	r.OwnImages = kept
	return nil
}

// ---- the check of a publishing directory ----

// OwnImageFacts is what the publisher's tool reads from an archive file (its configuration digest and layers).
type OwnImageFacts struct {
	ID     string   // "sha256:..."
	Layers []string // "sha256:..."
}

// CheckOwnImages is the pre-publish gate for the archives of a channel directory: for every release that has a record copy in its own-images directory, the record verifies against the
// trust store, is for this release and architecture, and every image it names has an archive in the manifest whose file exists, whose SHA-256 and size are the manifest's, and whose image
// is the recorded one (configuration digest and layers read from the archive by facts). A manifest entry the record does not name is refused too. A release without a record copy has
// nothing to check (an older release).
func CheckOwnImages(root string, m *Manifest, ts *patch.TrustStore, hashFile func(path string) (string, int64, error), facts func(path, ref string) (OwnImageFacts, error)) error {
	for _, r := range m.Releases {
		for _, arch := range []string{"amd64", "arm64"} {
			dir := OwnImagesDir(r.Version, arch)
			rec, _, _, err := ownimages.Load(rootJoin(root, dir), ts)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("%s %s: kayıt doğrulanmadı: %w", r.Version, dir, err)
			}
			if rec.Release != r.Version || rec.Arch != arch {
				return fmt.Errorf("%s %s: kayıt %s/%s için, beklenen %s/%s", r.Version, dir, rec.Release, rec.Arch, r.Version, arch)
			}
			listed := map[string]bool{}
			for _, im := range rec.Images {
				oi, ok := r.OwnImage(im.Ref, arch)
				if !ok {
					return fmt.Errorf("%s: imzalı kayıt %s (%s) imajını adlandırıyor ama kanalda arşivi yok", r.Version, im.Ref, arch)
				}
				listed[ownimages.RefKey(im.Ref)] = true
				full := rootJoin(root, oi.Path)
				sum, size, err := hashFile(full)
				if err != nil {
					return fmt.Errorf("%s %s: %w", r.Version, oi.Path, err)
				}
				if size != oi.Size || sum != oi.SHA256 {
					return fmt.Errorf("%s %s: dosya bildirgeyle uyuşmuyor (boyut %d/%d, sha256 %s/%s)", r.Version, oi.Path, size, oi.Size, sum, oi.SHA256)
				}
				f, err := facts(full, im.Ref)
				if err != nil {
					return fmt.Errorf("%s %s: arşiv okunamadı: %w", r.Version, oi.Path, err)
				}
				if !strings.EqualFold(f.ID, im.ID) || !strings.EqualFold(strings.Join(f.Layers, ","), strings.Join(im.Layers, ",")) {
					return fmt.Errorf("%s %s: arşivdeki imaj imzalı kayıttaki imaj değil (kimlik %s, kayıtta %s)", r.Version, oi.Path, f.ID, im.ID)
				}
			}
			for _, oi := range r.OwnImages {
				if oi.Arch == arch && !listed[ownimages.RefKey(oi.Ref)] {
					return fmt.Errorf("%s: bildirgedeki %s (%s) arşivini imzalı kayıt adlandırmıyor", r.Version, oi.Ref, arch)
				}
			}
		}
	}
	return nil
}

func rootJoin(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }
