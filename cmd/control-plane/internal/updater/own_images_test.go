// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"archive/tar"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

// The signed record of the images the release built itself (own_images.go): how the update service finds it, what the single-server MinIO step does with it, and what
// it does without it (the behaviour of every release before 2.0.141 stays).

var recLayers = []string{"sha256:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("b", 64)}

// writeRecord signs a record for the MinIO image into dir (the engine trusts the key).
func writeRecord(t *testing.T, e *Engine, dir, release, id string, layers []string) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	e.Trust = patch.NewTrustStore(patch.TrustedKey{Name: "test", Key: pub})
	rec := ownimages.Record{Schema: ownimages.Schema, Release: release, Arch: "arm64", Images: []ownimages.Image{{Ref: infraupg.MinIOTargetRef, ID: id, Layers: layers}}}
	raw, err := rec.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := ownimages.Sign(priv, raw)
	if err := ownimages.Save(dir, raw, sig); err != nil {
		t.Fatal(err)
	}
}

func minioRow(t *testing.T, h *mnHarness) string {
	t.Helper()
	return rowOf(t, h.preview().Overview, infraupg.SvcMinIO).Image
}

func TestOwnImages_PresentImageMustBeTheSignedOne(t *testing.T) {
	h := newMinioHarness(t)
	if got := minioRow(t, h); got != "present" {
		t.Fatalf("without a record the image under the name counts: %q", got)
	}
	// a record whose ID the host does not report and whose layers it does not hold: the image under the name is not the signed one
	writeRecord(t, h.eng, filepath.Join(h.sim.stack, ownimages.ReleaseDir), "2.0.141", fakeID("signed-minio"), recLayers)
	if got := minioRow(t, h); got == "present" {
		t.Fatalf("a different image under the name must not count as present when a record lists the image (row %q)", got)
	}
	// the host reports another ID but holds the signed layers (containerd image store): present
	h.sim.fakeDocker.mu.Lock()
	h.sim.fakeDocker.layers[h.sim.newID] = recLayers
	h.sim.fakeDocker.mu.Unlock()
	if got := minioRow(t, h); got != "present" {
		t.Fatalf("same layers as the record: present expected, got %q", got)
	}
	// the host reports exactly the signed ID
	writeRecord(t, h.eng, filepath.Join(h.sim.stack, ownimages.ReleaseDir), "2.0.141", h.sim.newID, recLayers)
	h.sim.fakeDocker.mu.Lock()
	delete(h.sim.fakeDocker.layers, h.sim.newID)
	h.sim.fakeDocker.mu.Unlock()
	if got := minioRow(t, h); got != "present" {
		t.Fatalf("same ID: %q", got)
	}
}

// writeIDArchive writes infra-images/minio.tar carrying the MinIO target name, config file named after a digest, and a matching SHA256SUMS; it returns the image ID.
func writeIDArchive(t *testing.T, dir, seed string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"rootfs": map[string]any{"diff_ids": recLayers}, "seed": seed})
	sum := sha256.Sum256(cfg)
	id := hex.EncodeToString(sum[:])
	man, _ := json.Marshal([]map[string]any{{"Config": id + ".json", "RepoTags": []string{infraupg.MinIOTargetRef}}})
	p := filepath.Join(dir, "minio.tar")
	f, _ := os.Create(p)
	tw := tar.NewWriter(f)
	for _, e := range []struct {
		n string
		b []byte
	}{{id + ".json", cfg}, {"manifest.json", man}} {
		_ = tw.WriteHeader(&tar.Header{Name: e.n, Mode: 0o644, Size: int64(len(e.b))})
		_, _ = tw.Write(e.b)
	}
	_ = tw.Close()
	_ = f.Close()
	b, _ := os.ReadFile(p)
	s := sha256.Sum256(b)
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(hex.EncodeToString(s[:])+"  minio.tar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + id
}

func TestOwnImages_ArchiveCountsOnlyWhenItCarriesTheSignedImage(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.fakeDocker.mu.Lock()
	delete(h.sim.fakeDocker.images, infraupg.MinIOTargetRef)
	h.sim.fakeDocker.mu.Unlock()
	id := writeIDArchive(t, filepath.Join(h.sim.stack, infraImagesDir), "release")
	// no record: the checksum alone decides, as before
	if got := minioRow(t, h); got != "tar" {
		t.Fatalf("no record: %q", got)
	}
	// a record that lists another image: the archive is ignored
	writeRecord(t, h.eng, filepath.Join(h.sim.stack, ownimages.ReleaseDir), "2.0.141", fakeID("another"), recLayers)
	if got := minioRow(t, h); got == "tar" {
		t.Fatalf("an archive that is not the signed image must be ignored (row %q)", got)
	}
	// a record that lists this archive's image: accepted
	writeRecord(t, h.eng, filepath.Join(h.sim.stack, ownimages.ReleaseDir), "2.0.141", id, recLayers)
	if got := minioRow(t, h); got != "tar" {
		t.Fatalf("the signed archive: %q", got)
	}
}

func TestOwnImages_PatchRecordIsKeptAndServedNewestWins(t *testing.T) {
	h := newMinioHarness(t)
	e := h.eng
	patchID := "p-1"
	writeRecord(t, e, filepath.Join(e.Store.PatchDir(patchID), "payload"), "2.0.142", fakeID("m2"), recLayers)
	e.recordOwnImages(nil, &Run{PatchID: patchID})
	rec, _, _ := e.OwnImages()
	if rec == nil || rec.Release != "2.0.142" {
		t.Fatalf("record after commit: %+v", rec)
	}
	// served exactly as signed, so that the control plane verifies it itself
	srv := &Server{Eng: e}
	w := httptest.NewRecorder()
	srv.handleOwnImages(w, httptest.NewRequest(http.MethodGet, "/v1/own-images", nil))
	var v ownImagesView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Release != "2.0.142" || v.Record == "" || v.Signature == "" {
		t.Fatalf("view: %+v %v", v, err)
	}
	if _, err := ownimages.Verify(e.trust(), []byte(v.Record), []byte(v.Signature)); err != nil {
		t.Fatalf("what is served must verify: %v", err)
	}
	// an installation without any record answers empty (and behaves as before)
	h2 := newMinioHarness(t)
	w2 := httptest.NewRecorder()
	(&Server{Eng: h2.eng}).handleOwnImages(w2, httptest.NewRequest(http.MethodGet, "/v1/own-images", nil))
	if strings.Contains(w2.Body.String(), "record") {
		t.Fatalf("no record expected: %s", w2.Body.String())
	}
}

// A server patched from 2.0.140: the 2.0.140 update service applied the 2.0.141 patch and committed it without keeping the record (it does not know the payload files), then the
// 2.0.141 service took over. Found on a real host (AWS, 2026-12-15): "Update infrastructure" refused the PostgreSQL, ClickHouse and helper-image steps with "no signed record" although
// the signed patch was applied. The new service must keep the record of an APPLIED patch at its start and at the cleanup step; an uploaded patch that was never applied counts for nothing.
func TestOwnImages_RecordOfAnAppliedPatchIsAdoptedByTheNewUpdateService(t *testing.T) {
	h := newMinioHarness(t)
	e := h.eng
	// a patch that was uploaded but never applied (a newer release): its record must not come into force
	writeRecord(t, e, filepath.Join(e.Store.PatchDir("p-upl"), "payload"), "2.0.150", fakeID("m150"), recLayers)
	if err := e.Store.SavePatchRecord(&PatchRecord{ID: "p-upl", Applied: false}); err != nil {
		t.Fatal(err)
	}
	// the applied patch (the trust store of writeRecord is the key of the last record written)
	writeRecord(t, e, filepath.Join(e.Store.PatchDir("p-app"), "payload"), "2.0.141", fakeID("m141"), recLayers)
	if err := e.Store.SavePatchRecord(&PatchRecord{ID: "p-app", Applied: true}); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := e.OwnImages(); rec != nil {
		t.Fatalf("nothing was kept yet, yet a record is in force: %+v", rec)
	}
	e.adoptOwnImagesOfAppliedPatches()
	rec, raw1, _ := e.OwnImages()
	if rec == nil || rec.Release != "2.0.141" {
		t.Fatalf("the record of the applied patch must be in force (and not the unapplied 2.0.150 one): %+v", rec)
	}
	if _, err := os.Stat(filepath.Join(e.Store.OwnImagesDir(), ownimages.RecordFile)); err != nil {
		t.Fatalf("the record is kept in the state directory: %v", err)
	}
	// again: the same record is not written a second time, and the answer does not change
	before, _ := os.Stat(filepath.Join(e.Store.OwnImagesDir(), ownimages.RecordFile))
	e.adoptOwnImagesOfAppliedPatches()
	after, _ := os.Stat(filepath.Join(e.Store.OwnImagesDir(), ownimages.RecordFile))
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the unchanged record was written again")
	}
	// the start-up path (Recover) finds it again after the state copy is gone
	if err := os.RemoveAll(e.Store.OwnImagesDir()); err != nil {
		t.Fatal(err)
	}
	e.Recover()
	rec2, raw2, _ := e.OwnImages()
	if rec2 == nil || string(raw1) != string(raw2) {
		t.Fatalf("Recover must adopt the record of the applied patch: %+v", rec2)
	}
	// the cleanup step of a patch run (the step the new update service runs after the hand-over) does the same
	if err := os.RemoveAll(e.Store.OwnImagesDir()); err != nil {
		t.Fatal(err)
	}
	rr := &runtimeRun{run: &Run{Kind: KindPatch, PatchID: "p-app"}, rec: &PatchRecord{ID: "p-app"}}
	if err := e.stepCleanup(context.Background(), rr); err != nil {
		t.Fatal(err)
	}
	if rec3, _, _ := e.OwnImages(); rec3 == nil || rec3.Release != "2.0.141" {
		t.Fatalf("the cleanup step must adopt the record: %+v", rec3)
	}
}
