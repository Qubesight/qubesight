// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/infraupg"
)

// Image identity of the infrastructure images on a Docker host with the containerd image store: such a host reports the manifest digest as the image ID, not
// the configuration digest the release lock records, so only the layer list of the archive that was verified against the lock can tell the image.

// writeImageArchive writes a `docker save`-like archive of one image: config file named by the locked config digest, with diff_ids.
func writeImageArchive(t *testing.T, path, ref, configID string, diffIDs []string) {
	t.Helper()
	cfg, _ := json.Marshal(map[string]any{"rootfs": map[string]any{"type": "layers", "diff_ids": diffIDs}})
	man, _ := json.Marshal([]map[string]any{{"Config": strings.TrimPrefix(configID, "sha256:") + ".json", "RepoTags": []string{ref}, "Layers": []string{"l.tar"}}})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	for _, e := range []struct {
		n string
		b []byte
	}{{strings.TrimPrefix(configID, "sha256:") + ".json", cfg}, {"manifest.json", man}} {
		_ = tw.WriteHeader(&tar.Header{Name: e.n, Mode: 0o644, Size: int64(len(e.b))})
		_, _ = tw.Write(e.b)
	}
	_ = tw.Close()
	_ = f.Close()
}

type identityHarness struct {
	eng      *Engine
	fd       *fakeDocker
	ref      string
	lockedID string
	archive  string
}

func newIdentityHarness(t *testing.T, diffIDs []string) *identityHarness {
	t.Helper()
	fd := newFakeDocker(t)
	stack := t.TempDir()
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(context.Background(), Config{StackDir: stack}, st, fd, nil, nil)
	ref := infraupg.ClickHouseBaseRef
	lk, _ := infraupg.LockedImageFor(ref)
	id, err := lk.ID(fd.arch)
	if err != nil || id == "" {
		t.Fatalf("no locked ID: %v", err)
	}
	h := &identityHarness{eng: eng, fd: fd, ref: ref, lockedID: id, archive: filepath.Join(stack, infraImagesDir, "ch.tar")}
	writeImageArchive(t, h.archive, ref, id, diffIDs)
	return h
}

// the layer list of the archive: the locked one (an archive is read for its layers only after its configuration digest equals the locked ID, so these are the locked layers)
var archiveLayerIDs = func() []string {
	lk, _ := infraupg.LockedImageFor(infraupg.ClickHouseBaseRef)
	id, _ := lk.Identity("arm64") // the fake Docker reports arm64
	return id.Layers
}()

// the archive is found by the locked ID, and its layer list is read
func TestInfraArchiveReturnsLayers(t *testing.T) {
	h := newIdentityHarness(t, archiveLayerIDs)
	file, layers := h.eng.infraArchive(h.lockedID)
	if file != h.archive || layers != imageid.JoinLayers(archiveLayerIDs) {
		t.Fatalf("archive %q layers %q", file, layers)
	}
	if f, _ := h.eng.infraArchive("sha256:" + strings.Repeat("9", 64)); f != "" {
		t.Fatalf("an archive of another image must be ignored: %q", f)
	}
}

func (h *identityHarness) load(reportedID string, layers []string) {
	h.fd.loadMap["ch.tar"] = loadSpec{refs: map[string]string{h.ref: reportedID}}
	h.fd.layers[reportedID] = layers
}

// classic store (and Podman): the loaded image reports the locked configuration digest as its ID: accepted, tagged by ID as before
func TestImgDeliverClassicStoreEqualID(t *testing.T) {
	h := newIdentityHarness(t, archiveLayerIDs)
	h.load(h.lockedID, nil)
	s, err := h.eng.imgProbe(context.Background(), h.ref)
	if err != nil || s.Source != "tar" || s.Tar != h.archive {
		t.Fatalf("probe: %+v %v", s, err)
	}
	if err := h.eng.imgDeliver(context.Background(), s); err != nil {
		t.Fatalf("classic store, equal ID: %v", err)
	}
}

// containerd image store: the ID is another digest, the layers equal the archive's: accepted without any tag by ID (the locked ID is no image ID there)
func TestImgDeliverContainerdStoreEqualLayers(t *testing.T) {
	h := newIdentityHarness(t, archiveLayerIDs)
	h.load(fakeID("manifest-digest"), archiveLayerIDs)
	s, _ := h.eng.imgProbe(context.Background(), h.ref)
	if s.Source != "tar" || s.TarLayers == "" {
		t.Fatalf("probe: %+v", s)
	}
	if err := h.eng.imgDeliver(context.Background(), s); err != nil {
		t.Fatalf("containerd store, equal layers must be accepted: %v", err)
	}
}

// containerd image store, but the image under the name has other layers: refused
func TestImgDeliverContainerdStoreDifferentLayersRefused(t *testing.T) {
	h := newIdentityHarness(t, archiveLayerIDs)
	h.load(fakeID("manifest-digest"), []string{"sha256:" + strings.Repeat("c", 64), archiveLayerIDs[1]})
	s, _ := h.eng.imgProbe(context.Background(), h.ref)
	err := h.eng.imgDeliver(context.Background(), s)
	if err == nil || !strings.Contains(err.Error(), "does not match the release lock") {
		t.Fatalf("different layers must be refused: %v", err)
	}
}

// the layers of the image on the host cannot be read, or the archive states none: refused
func TestImgDeliverUnreadableRefused(t *testing.T) {
	h := newIdentityHarness(t, archiveLayerIDs)
	h.load(fakeID("manifest-digest"), nil) // an image without a readable layer list
	s, _ := h.eng.imgProbe(context.Background(), h.ref)
	if err := h.eng.imgDeliver(context.Background(), s); err == nil {
		t.Fatal("an image whose layers cannot be read must be refused")
	}
	h2 := newIdentityHarness(t, nil) // the archive carries no diff_ids
	h2.load(fakeID("manifest-digest"), archiveLayerIDs)
	s2, _ := h2.eng.imgProbe(context.Background(), h2.ref)
	if s2.TarLayers != "" {
		t.Fatalf("no layers expected: %+v", s2)
	}
	if err := h2.eng.imgDeliver(context.Background(), s2); err == nil {
		t.Fatal("without an archive layer list a different ID must be refused")
	}
	h3 := newIdentityHarness(t, archiveLayerIDs)
	h3.fd.loadMap["ch.tar"] = loadSpec{refs: map[string]string{}} // the load leaves nothing under the name
	s3, _ := h3.eng.imgProbe(context.Background(), h3.ref)
	if err := h3.eng.imgDeliver(context.Background(), s3); err == nil {
		t.Fatal("an image that is not there after the load must be refused")
	}
}

// an image that is already on a containerd-store host (reported with the manifest digest) is recognised as present only when an archive states its layers
func TestImgProbePresentByLayers(t *testing.T) {
	h := newIdentityHarness(t, archiveLayerIDs)
	mid := fakeID("manifest-digest")
	h.fd.images[h.ref] = mid
	h.fd.known[mid] = true
	h.fd.layers[mid] = archiveLayerIDs
	s, _ := h.eng.imgProbe(context.Background(), h.ref)
	if s.Source != "present" {
		t.Fatalf("same layers as the archive: present expected, got %+v", s)
	}
	if err := h.eng.imgDeliver(context.Background(), s); err != nil {
		t.Fatalf("present by layers: %v", err)
	}
	h.fd.layers[mid] = []string{"sha256:" + strings.Repeat("d", 64)}
	if s, _ := h.eng.imgProbe(context.Background(), h.ref); s.Source == "present" {
		t.Fatalf("other layers must not count as present: %+v", s)
	}
}

// ---- pulled by digest (no archive): the image is verified by the lock rule under the digest reference it was pulled by ----

func pulledSupply(h *identityHarness) imgSupply {
	lk, _ := infraupg.LockedImageFor(h.ref)
	id, _ := lk.Identity(h.fd.arch)
	return imgSupply{Ref: h.ref, Locked: lk, Identity: id, LockedID: h.lockedID, Source: "pull"}
}

// Docker on the containerd image store: the pulled image's ID and RepoDigest are the index digest, the config digest is not an image ID there. It is accepted by the lock's
// digest and layer list and named for the compose file.
func TestPullByDigestContainerdStoreAccepted(t *testing.T) {
	h := newIdentityHarness(t, nil)
	s := pulledSupply(h)
	pr := s.Locked.PullRef()
	h.fd.images[pr] = s.Locked.Digest
	h.fd.known[s.Locked.Digest] = true
	h.fd.layers[s.Locked.Digest] = archiveLayerIDs
	h.fd.repoDigests[pr] = []string{pr}
	if err := h.eng.imgDeliver(context.Background(), s); err != nil {
		t.Fatalf("containerd store, pulled by the locked digest: %v", err)
	}
}

// the same pull, but the layers the runtime reports are not the locked ones, or the digest is another one, or the image cannot be read back: refused, nothing named
func TestPullByDigestRefused(t *testing.T) {
	for name, mk := range map[string]func(h *identityHarness, s imgSupply){
		"wrong layers": func(h *identityHarness, s imgSupply) {
			pr := s.Locked.PullRef()
			h.fd.images[pr], h.fd.known[s.Locked.Digest] = s.Locked.Digest, true
			h.fd.layers[s.Locked.Digest] = []string{archiveLayerIDs[0], "sha256:" + strings.Repeat("c", 64)}
			h.fd.repoDigests[pr] = []string{pr}
		},
		"wrong digest": func(h *identityHarness, s imgSupply) {
			pr, other := s.Locked.PullRef(), fakeID("another index")
			h.fd.images[pr], h.fd.known[other] = other, true
			h.fd.layers[other] = archiveLayerIDs
			h.fd.repoDigests[pr] = []string{"clickhouse/clickhouse-server@" + other}
		},
		"unreadable": func(h *identityHarness, s imgSupply) {},
	} {
		t.Run(name, func(t *testing.T) {
			h := newIdentityHarness(t, nil)
			s := pulledSupply(h)
			mk(h, s)
			if err := h.eng.imgDeliver(context.Background(), s); err == nil {
				t.Fatal("an image that is not the locked one was accepted")
			}
		})
	}
}

// an image that is already on a containerd-store host and carries the locked digests and layers is recognised as present without any archive
func TestImgProbePresentByLockedDigestsWithoutArchive(t *testing.T) {
	h := newIdentityHarness(t, nil)
	lk, _ := infraupg.LockedImageFor(h.ref)
	id, _ := lk.Identity(h.fd.arch)
	h.fd.images[h.ref] = id.ManifestDigest
	h.fd.known[id.ManifestDigest] = true
	h.fd.layers[id.ManifestDigest] = id.Layers
	if s, _ := h.eng.imgProbe(context.Background(), h.ref); s.Source != "present" {
		t.Fatalf("locked digest and layers, no archive: present expected, got %q", s.Source)
	}
	h.fd.layers[id.ManifestDigest] = nil
	if s, _ := h.eng.imgProbe(context.Background(), h.ref); s.Source == "present" {
		t.Fatal("no readable layer list must not be present")
	}
}

// The images/*.tar.gz files of the offline package are accepted in infra-images/ as they are: found by the locked ID, layers read, MinIO archive recognised by its tag.
func TestInfraArchiveAcceptsGzippedArchive(t *testing.T) {
	h := newIdentityHarness(t, archiveLayerIDs)
	raw, err := os.ReadFile(h.archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := strings.TrimSuffix(h.archive, ".tar") + ".tar.gz"
	f, err := os.Create(gz)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(f)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	_ = f.Close()
	if err := os.Remove(h.archive); err != nil {
		t.Fatal(err)
	}
	file, layers := h.eng.infraArchive(h.lockedID)
	if file != gz || layers != imageid.JoinLayers(archiveLayerIDs) {
		t.Fatalf("gzipped archive: %q layers %q", file, layers)
	}
	if tags, err := infraupg.ReadTarRepoTags(gz); err != nil || len(tags) != 1 || tags[0] != h.ref {
		t.Fatalf("repo tags of a gzipped archive: %v %v", tags, err)
	}
}
