// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// ArchiveImage is what a docker-save archive says about one image.
type ArchiveImage struct {
	// ID is the image's content id ("sha256:<hex>"): the digest of its config document. It is what `docker load` (and podman) report as the
	// image id, whatever the local image store of the machine that built the archive calls the image (Docker with the containerd image store
	// reports the digest of a manifest index instead, which the target machine never sees).
	ID           string
	Architecture string
}

// InspectArchive reads a docker-save archive (classic manifest.json layout or OCI layout with index.json, as written by both Docker engines) and
// returns the id and architecture of the image tagged ref. A single-image archive needs no ref match.
func InspectArchive(file, ref string) (ArchiveImage, error) {
	f, err := os.Open(file)
	if err != nil {
		return ArchiveImage{}, err
	}
	defer f.Close()
	const maxSmall = 4 << 20
	small := map[string][]byte{} // manifest, index and config documents; layers are skipped by the tar reader
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ArchiveImage{}, fmt.Errorf("reading %s: %w", file, err)
		}
		name := strings.TrimPrefix(path.Clean(hdr.Name), "./")
		if hdr.Typeflag != tar.TypeReg || hdr.Size > maxSmall {
			continue
		}
		if strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "blobs/sha256/") {
			data, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
			if err != nil {
				return ArchiveImage{}, err
			}
			small[name] = data
		}
	}
	configDigest := func(data []byte) (ArchiveImage, error) {
		sum := sha256.Sum256(data)
		var cfg struct {
			Architecture string `json:"architecture"`
		}
		_ = json.Unmarshal(data, &cfg)
		return ArchiveImage{ID: "sha256:" + hex.EncodeToString(sum[:]), Architecture: normalizeArch(cfg.Architecture)}, nil
	}
	sameRef := func(tag string) bool {
		if tag == ref || strings.TrimPrefix(tag, "docker.io/") == ref || strings.TrimPrefix(tag, "localhost/") == ref {
			return true
		}
		return strings.TrimPrefix(strings.TrimPrefix(tag, "docker.io/"), "library/") == ref
	}

	// Classic layout (and the compatibility file both Docker engines still write).
	if raw, ok := small["manifest.json"]; ok {
		var entries []struct {
			Config   string   `json:"Config"`
			RepoTags []string `json:"RepoTags"`
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			return ArchiveImage{}, fmt.Errorf("manifest.json: %w", err)
		}
		pick := -1
		for i, e := range entries {
			for _, tag := range e.RepoTags {
				if sameRef(tag) {
					pick = i
				}
			}
		}
		if pick < 0 && len(entries) == 1 {
			pick = 0
		}
		if pick >= 0 {
			cfg := small[path.Clean(entries[pick].Config)]
			if cfg == nil {
				return ArchiveImage{}, fmt.Errorf("the config document %s of %s is missing from the archive", entries[pick].Config, ref)
			}
			return configDigest(cfg)
		}
	}

	// OCI layout: index.json -> (index ->) manifest -> config.
	if raw, ok := small["index.json"]; ok {
		type descriptor struct {
			MediaType   string            `json:"mediaType"`
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
			Platform    *struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		}
		type document struct {
			Manifests []descriptor `json:"manifests"`
			Config    *descriptor  `json:"config"`
		}
		blob := func(digest string) []byte { return small["blobs/sha256/"+strings.TrimPrefix(digest, "sha256:")] }
		var idx document
		if err := json.Unmarshal(raw, &idx); err != nil {
			return ArchiveImage{}, fmt.Errorf("index.json: %w", err)
		}
		cands := idx.Manifests
		pick := -1
		for i, d := range cands {
			for _, key := range []string{"io.containerd.image.name", "org.opencontainers.image.ref.name"} {
				if v := d.Annotations[key]; v != "" && sameRef(v) {
					pick = i
				}
			}
		}
		if pick < 0 && len(cands) == 1 {
			pick = 0
		}
		if pick < 0 {
			return ArchiveImage{}, fmt.Errorf("the archive has no image tagged %s", ref)
		}
		cur := cands[pick]
		for depth := 0; depth < 4; depth++ {
			data := blob(cur.Digest)
			if data == nil {
				return ArchiveImage{}, fmt.Errorf("the descriptor %s of %s is missing from the archive", cur.Digest, ref)
			}
			var doc document
			if err := json.Unmarshal(data, &doc); err != nil {
				return ArchiveImage{}, fmt.Errorf("descriptor %s: %w", cur.Digest, err)
			}
			if doc.Config != nil {
				cfg := blob(doc.Config.Digest)
				if cfg == nil {
					return ArchiveImage{}, fmt.Errorf("the config document %s of %s is missing from the archive", doc.Config.Digest, ref)
				}
				return configDigest(cfg)
			}
			if len(doc.Manifests) == 0 {
				return ArchiveImage{}, fmt.Errorf("descriptor %s of %s holds neither a config nor manifests", cur.Digest, ref)
			}
			// a manifest list: prefer a Linux image; attestation manifests (os/arch "unknown") are never images
			next := -1
			for i, d := range doc.Manifests {
				if d.Platform != nil && d.Platform.OS == "linux" && d.Platform.Architecture != "unknown" && next < 0 {
					next = i
				}
			}
			if next < 0 {
				next = 0
			}
			cur = doc.Manifests[next]
		}
	}
	return ArchiveImage{}, fmt.Errorf("%s is not a docker-save archive of %s", file, ref)
}

func normalizeArch(a string) string {
	switch a {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return a
}
