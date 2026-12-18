// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package imageid

import (
	"encoding/json"
	"fmt"
	"strings"
)

// The identity rule for an image that was pulled by digest or loaded from a signed archive and has to be THE image deploy/images.lock names.
//
// What the runtimes report for one and the same image (docs/plans/IMAGE_IDENTITY_RUNTIMES.md has the sources):
//
//	Docker, classic store (overlay2, the default of every install up to Engine 28 and of upgraded 29 hosts)
//	    Id = the digest of the image configuration; RepoDigests = repo@<digest the registry served for the pull>, the INDEX digest for a multi-platform tag; both are dropped by docker save/load.
//	Docker 29 on the containerd image store (the default of NEW installs from Engine 29.0)
//	    Id = the digest of the image TARGET: the index digest when an index was pulled, the manifest digest of a single-platform pull or load. Never the configuration digest;
//	    `docker image inspect sha256:<config digest>` finds nothing. RepoDigests = name@<target digest> of every name the image has, loaded images included.
//	    RootFS.Layers = the diff_ids of the configuration of the host's platform.
//	Podman 4 and 5
//	    Id = the configuration digest (without "sha256:"); RepoDigests = every local name combined with every manifest digest the storage knows (so the repository part says nothing).
//
// So a pulled image can only be recognised by (a) Id = the locked configuration digest, or (b) a digest of the locked index or manifest (as Id or in RepoDigests) AND the locked layer list.
// Each is content addressed: a digest of the manifest commits to the configuration and the layers, the configuration digest commits to the diff_ids. Nothing is accepted on a name,
// a tag, a repository part or a partial match.

// Locked is what deploy/images.lock records for one image and one architecture.
type Locked struct {
	Repos          []string // repository names the image goes by (the lock ref and its source, without tag); compared without docker.io/ and library/
	ConfigID       string   // configuration digest ("sha256:<hex>")
	IndexDigest    string   // manifest-list digest the image is pulled by
	ManifestDigest string   // digest of the manifest of this architecture
	Layers         []string // rootfs.diff_ids of the configuration
}

// Held is what a runtime reports for the image under some name (see InspectFormat).
type Held struct {
	ID          string
	RepoDigests []string
	Layers      []string
}

// InspectFormat is the --format of `docker|podman image inspect` ParseInspect reads: one call, three facts, the same template on both runtimes.
const InspectFormat = "{{.Id}}|{{json .RepoDigests}}|{{json .RootFS.Layers}}"

// ParseInspect reads the output of `image inspect --format InspectFormat`.
func ParseInspect(out string) (Held, error) {
	line := strings.TrimSpace(out)
	if i := strings.Index(line, "\n"); i >= 0 {
		line = line[:i]
	}
	parts := strings.SplitN(line, "|", 3)
	if len(parts) != 3 || NormID(parts[0]) == "" {
		return Held{}, fmt.Errorf("unexpected image inspect output %.60q", out)
	}
	h := Held{ID: parts[0]}
	for i, dst := range []*[]string{&h.RepoDigests, &h.Layers} {
		raw := strings.TrimSpace(parts[i+1])
		if raw == "" || raw == "null" || raw == "<nil>" {
			continue
		}
		if err := json.Unmarshal([]byte(raw), dst); err != nil {
			return Held{}, fmt.Errorf("unexpected image inspect output %.60q", out)
		}
	}
	return h, nil
}

// Via says which clause accepted an image.
type Via string

const (
	ViaConfigID Via = "config-id" // the runtime reports the configuration digest as the ID
	ViaManifest Via = "manifest"  // the ID or a RepoDigest is the locked index/manifest digest and the layer list is the locked one
)

// repoKey: a repository name without registry defaults ("docker.io/", "library/", "localhost/"), lower case.
func repoKey(r string) string {
	r = strings.ToLower(strings.TrimSpace(r))
	for _, p := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/", "localhost/", "library/"} {
		r = strings.TrimPrefix(r, p)
	}
	return r
}

func (l Locked) knownRepo(repo string) bool {
	k := repoKey(repo)
	for _, r := range l.Repos {
		if repoKey(r) == k {
			return true
		}
	}
	return false
}

func normDigest(d string) string { return NormID(d) }

// holdsDigest: the digest is the image's ID, or one of its RepoDigests of a repository the lock names.
func (l Locked) holdsDigest(h Held, digest string) bool {
	d := normDigest(digest)
	if d == "" {
		return false
	}
	if NormID(h.ID) == d {
		return true
	}
	for _, rd := range h.RepoDigests {
		i := strings.LastIndex(rd, "@")
		if i < 0 {
			continue
		}
		if normDigest(rd[i+1:]) == d && l.knownRepo(rd[:i]) {
			return true
		}
	}
	return false
}

// Check decides whether the image the runtime holds is the locked image. The error is an *Error (Kind KindNotLocked / KindLoadedUnreadable / KindLockNoIdentity).
func (l Locked) Check(h Held) (Via, error) {
	got := NormID(h.ID)
	switch {
	case got == "":
		return "", &Error{Kind: KindLoadedUnreadable}
	case NormID(l.ConfigID) == "":
		return "", &Error{Kind: KindLockNoIdentity}
	case got == NormID(l.ConfigID):
		return ViaConfigID, nil
	}
	hl, ll := JoinLayers(h.Layers), JoinLayers(l.Layers)
	if hl != "" && hl == ll && (l.holdsDigest(h, l.IndexDigest) || l.holdsDigest(h, l.ManifestDigest)) {
		return ViaManifest, nil
	}
	return "", &Error{Kind: KindNotLocked, Want: NormID(l.ConfigID), Got: got}
}

// Is reports whether Check accepts the image.
func (l Locked) Is(h Held) bool {
	_, err := l.Check(h)
	return err == nil
}
