// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
)

// The staging of an own-image archive that the control plane downloaded from the update channel (own_image_stage.go): resume, offsets, and every refusal leaves nothing staged.

type stageRig struct {
	t      *testing.T
	h      *mnHarness
	ref    string
	raw    []byte // the gzipped archive
	sha    string
	infra  string
	record string // the id in the signed record
}

// gzipOf reads plain archive bytes from writeIDArchive and gzips them (the channel serves .tar.gz).
func newStageRig(t *testing.T) *stageRig {
	t.Helper()
	h := newMinioHarness(t)
	tmp := t.TempDir()
	id := writeIDArchive(t, tmp, "channel")
	plain, err := os.ReadFile(filepath.Join(tmp, "minio.tar"))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(plain)
	_ = zw.Close()
	sum := sha256Hex(buf.Bytes())
	writeRecord(t, h.eng, filepath.Join(h.sim.stack, ownimages.ReleaseDir), "2.0.141", id, recLayers)
	return &stageRig{t: t, h: h, ref: infraupg.MinIOTargetRef, raw: buf.Bytes(), sha: sum, infra: filepath.Join(h.sim.stack, infraImagesDir), record: id}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (h *mnHarness) previewOffered(refs []string) InfraPreviewView {
	h.t.Helper()
	req := h.req()
	req.OfferedImages = refs
	v, err := h.eng.InfraPreview(context.Background(), req)
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (r *stageRig) begin(size int64, sha string) (OwnImageStageView, error) {
	return r.h.eng.OwnImageStageBegin(OwnImageStageStart{Ref: r.ref, Size: size, SHA256: sha})
}

func (r *stageRig) stagedNothing() {
	r.t.Helper()
	for _, d := range []string{r.infra, filepath.Join(r.infra, ownStageDir)} {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			r.t.Fatalf("a file was left behind in %s: %s", d, e.Name())
		}
	}
}

func wantStageCode(t *testing.T, err error, code string) {
	t.Helper()
	var se *ownStageErr
	if !errors.As(err, &se) || se.Code != code {
		t.Fatalf("want refusal %q, got %v", code, err)
	}
	if se.TR == "" || se.EN == "" {
		t.Fatalf("refusal %q must carry both languages: %+v", code, se)
	}
}

func TestOwnImageStage_HappyPathResumesAndWritesSums(t *testing.T) {
	r := newStageRig(t)
	size := int64(len(r.raw))
	if _, err := r.begin(size, r.sha); err != nil {
		t.Fatal(err)
	}
	cut := len(r.raw) / 3
	if v, err := r.h.eng.OwnImageStageAppend(r.ref, 0, bytes.NewReader(r.raw[:cut])); err != nil || v.Received != int64(cut) {
		t.Fatalf("first chunk: %+v %v", v, err)
	}
	// the transfer broke off: a new begin reports where to go on, the partial file stays
	v, err := r.begin(size, r.sha)
	if err != nil || v.Received != int64(cut) {
		t.Fatalf("resume: %+v %v", v, err)
	}
	// a chunk at the wrong offset is refused and says where the file stands
	v, err = r.h.eng.OwnImageStageAppend(r.ref, 1, bytes.NewReader(r.raw[1:5]))
	wantStageCode(t, err, "own_image_offset")
	if v.Received != int64(cut) {
		t.Fatalf("the offset refusal must say where the file stands: %+v", v)
	}
	if _, err := r.h.eng.OwnImageStageAppend(r.ref, int64(cut), bytes.NewReader(r.raw[cut:])); err != nil {
		t.Fatal(err)
	}
	done, err := r.h.eng.OwnImageStageComplete(t.Context(), r.ref)
	if err != nil || !done.Done || done.ImageID != r.record {
		t.Fatalf("complete: %+v %v", done, err)
	}
	final := filepath.Join(r.infra, ownimages.ArchiveFileName(r.ref))
	got, err := os.ReadFile(final)
	if err != nil || !bytes.Equal(got, r.raw) {
		t.Fatalf("the archive must be byte-identical to what was sent: %v", err)
	}
	sums, _ := os.ReadFile(filepath.Join(r.infra, "SHA256SUMS"))
	if !strings.Contains(string(sums), r.sha+"  "+ownimages.ArchiveFileName(r.ref)) {
		t.Fatalf("SHA256SUMS lacks the line:\n%s", sums)
	}
	if ents, _ := os.ReadDir(filepath.Join(r.infra, ownStageDir)); len(ents) != 0 {
		t.Fatalf("the staging directory must be empty after completion: %v", ents)
	}
	// a second staging replaces the line, it does not duplicate it
	if err := writeSumsLine(filepath.Join(r.infra, "SHA256SUMS"), ownimages.ArchiveFileName(r.ref), r.sha); err != nil {
		t.Fatal(err)
	}
	sums, _ = os.ReadFile(filepath.Join(r.infra, "SHA256SUMS"))
	if strings.Count(string(sums), ownimages.ArchiveFileName(r.ref)) != 1 {
		t.Fatalf("one line per file expected:\n%s", sums)
	}
}

func TestOwnImageStage_ImageNotInTheSignedRecordIsRefused(t *testing.T) {
	r := newStageRig(t)
	r.ref = "docker.io/library/other:1"
	_, err := r.begin(int64(len(r.raw)), r.sha)
	wantStageCode(t, err, "own_image_no_record")
	r.stagedNothing()
}

func TestOwnImageStage_BadRequestsAndDisk(t *testing.T) {
	r := newStageRig(t)
	for name, c := range map[string]struct {
		size int64
		sha  string
	}{"zero size": {0, r.sha}, "too big": {ownStageMaxBytes + 1, r.sha}, "bad sha": {10, "xyz"}} {
		if _, err := r.begin(c.size, c.sha); err == nil {
			t.Fatalf("%s must be refused", name)
		} else {
			wantStageCode(t, err, "own_image_request")
		}
	}
	old := ownStageFree
	defer func() { ownStageFree = old }()
	ownStageFree = func(string) (uint64, error) { return uint64(len(r.raw)) + ownStageMargin - 1, nil }
	_, err := r.begin(int64(len(r.raw)), r.sha)
	wantStageCode(t, err, "own_image_disk")
	r.stagedNothing()
	ownStageFree = func(string) (uint64, error) { return uint64(len(r.raw)) + ownStageMargin, nil }
	if _, err := r.begin(int64(len(r.raw)), r.sha); err != nil {
		t.Fatalf("exactly enough room must be accepted: %v", err)
	}
}

func TestOwnImageStage_EveryFailureLeavesNothingStaged(t *testing.T) {
	r := newStageRig(t)
	size := int64(len(r.raw))
	send := func(body []byte, sha string) error {
		if _, err := r.begin(int64(len(body)), sha); err != nil {
			return err
		}
		if _, err := r.h.eng.OwnImageStageAppend(r.ref, 0, bytes.NewReader(body)); err != nil {
			return err
		}
		_, err := r.h.eng.OwnImageStageComplete(t.Context(), r.ref)
		return err
	}
	// 1. incomplete: complete before all bytes arrived is refused, the partial file stays (it can resume)
	if _, err := r.begin(size, r.sha); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.eng.OwnImageStageAppend(r.ref, 0, bytes.NewReader(r.raw[:10])); err != nil {
		t.Fatal(err)
	}
	_, err := r.h.eng.OwnImageStageComplete(t.Context(), r.ref)
	wantStageCode(t, err, "own_image_incomplete")
	r.h.eng.OwnImageStageCancel(r.ref)
	r.stagedNothing()

	// 2. more bytes than the manifest announced
	if _, err := r.begin(size-5, r.sha); err != nil {
		t.Fatal(err)
	}
	_, err = r.h.eng.OwnImageStageAppend(r.ref, 0, bytes.NewReader(r.raw))
	wantStageCode(t, err, "own_image_size")
	r.h.eng.OwnImageStageCancel(r.ref)
	r.stagedNothing()

	// 3. SHA-256 differs from the signed manifest's
	wrong := append([]byte(nil), r.raw...)
	wrong[len(wrong)/2] ^= 0xff
	wantStageCode(t, send(wrong, r.sha), "own_image_sha256")
	r.stagedNothing()

	// 4. right hash of the bytes, but not an image archive
	junk := []byte("this is not an archive")
	wantStageCode(t, send(junk, sha256Hex(junk)), "own_image_unreadable")
	r.stagedNothing()

	// 5. a valid archive of another image than the record lists (identity), and 6. the same image with other layers
	writeRecord(t, r.h.eng, filepath.Join(r.h.sim.stack, ownimages.ReleaseDir), "2.0.141", fakeID("another"), recLayers)
	wantStageCode(t, send(r.raw, r.sha), "own_image_identity")
	r.stagedNothing()
	writeRecord(t, r.h.eng, filepath.Join(r.h.sim.stack, ownimages.ReleaseDir), "2.0.141", r.record, []string{"sha256:" + strings.Repeat("c", 64)})
	wantStageCode(t, send(r.raw, r.sha), "own_image_identity")
	r.stagedNothing()

	// the right record again: the very same bytes are accepted, so none of the above was a side effect
	writeRecord(t, r.h.eng, filepath.Join(r.h.sim.stack, ownimages.ReleaseDir), "2.0.141", r.record, recLayers)
	if err := send(r.raw, r.sha); err != nil {
		t.Fatalf("the signed archive must be accepted after the failures: %v", err)
	}
}

func TestOwnImageStage_ChangedAnnouncementDiscardsThePartialFile(t *testing.T) {
	r := newStageRig(t)
	if _, err := r.begin(int64(len(r.raw)), r.sha); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.eng.OwnImageStageAppend(r.ref, 0, bytes.NewReader(r.raw[:100])); err != nil {
		t.Fatal(err)
	}
	// a newer manifest announces other bytes: the old partial file must not be continued
	v, err := r.begin(int64(len(r.raw))+1, r.sha)
	if err != nil || v.Received != 0 {
		t.Fatalf("a different announcement starts from zero: %+v %v", v, err)
	}
	// and a chunk without an open transfer is refused
	r.h.eng.OwnImageStageCancel(r.ref)
	_, err = r.h.eng.OwnImageStageAppend(r.ref, 0, bytes.NewReader(r.raw[:1]))
	wantStageCode(t, err, "own_image_not_open")
}

func TestOwnImageStage_StagedArchiveIsWhatTheMinioStepFinds(t *testing.T) {
	r := newStageRig(t)
	// the image is not on the host; the offered channel archive is reported as "channel"
	r.h.sim.fakeDocker.mu.Lock()
	delete(r.h.sim.fakeDocker.images, infraupg.MinIOTargetRef)
	r.h.sim.fakeDocker.mu.Unlock()
	if got := minioRow(t, r.h); got == "channel" || got == "tar" {
		t.Fatalf("nothing staged and nothing offered: %q", got)
	}
	rows := r.h.previewOffered([]string{infraupg.MinIOTargetRef})
	if got := rowOf(t, rows.Overview, infraupg.SvcMinIO).Image; got != "channel" {
		t.Fatalf("an offered archive: %q", got)
	}
	if _, err := r.begin(int64(len(r.raw)), r.sha); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.eng.OwnImageStageAppend(r.ref, 0, bytes.NewReader(r.raw)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.eng.OwnImageStageComplete(t.Context(), r.ref); err != nil {
		t.Fatal(err)
	}
	// once staged it is an ordinary archive: "tar", and offering the channel no longer changes that
	if got := minioRow(t, r.h); got != "tar" {
		t.Fatalf("a staged archive: %q", got)
	}
	rows = r.h.previewOffered([]string{infraupg.MinIOTargetRef})
	if got := rowOf(t, rows.Overview, infraupg.SvcMinIO).Image; got != "tar" {
		t.Fatalf("staged archive beats the channel: %q", got)
	}
}

// The derived PostgreSQL and the restore helper database (single-server steps of Update infrastructure) are own-built images with no row in the lock: the channel supplies them the same
// way as MinIO. The row says "channel" and names the image; without an offer it stays blocked as before (with the --stage-infra-images hint).
func TestOwnImageChannel_PostgresRowReportsTheOfferedArchive(t *testing.T) {
	_, eng := pgEngine(t, true, false)
	req := pgReq()
	row := rowOf(t, mustPreview(t, eng, req).Overview, infraupg.SvcPostgres)
	if row.Image != "missing" || row.ImageRef != "" {
		t.Fatalf("nothing offered: %+v", row)
	}
	req.OfferedImages = []string{infraupg.MetadataDBTargetRef}
	row = rowOf(t, mustPreview(t, eng, req).Overview, infraupg.SvcPostgres)
	if row.Image != "channel" || row.ImageRef != infraupg.MetadataDBTargetRef {
		t.Fatalf("offered: %+v", row)
	}
	for _, b := range row.Blocks {
		if b.Code == "no_image" {
			t.Fatalf("an offered archive is not a block: %+v", row.Blocks)
		}
	}
	// another image's offer does not help
	req.OfferedImages = []string{infraupg.RestoreDBTargetRef}
	if row = rowOf(t, mustPreview(t, eng, req).Overview, infraupg.SvcPostgres); row.Image == "channel" {
		t.Fatalf("an offer for another image: %+v", row)
	}
	// nothing was staged: delivering the "channel" supply is refused, nothing is loaded
	err := eng.ownDeliver(context.Background(), ownSupply{Ref: infraupg.MetadataDBTargetRef, Source: "channel"})
	if err == nil || !strings.Contains(err.Error(), "not staged") {
		t.Fatalf("deliver: %v", err)
	}
}

func TestOwnImageChannel_RestoreHelperRowReportsTheOfferedArchive(t *testing.T) {
	_, eng := helpersEngine(t, false)
	signRecord(t, eng, filepath.Join(eng.installPath(""), ownimages.ReleaseDir), ownimagesImage(infraupg.RestoreDBTargetRef, fakeID("another")))
	req := helpersReq()
	row := rowOf(t, mustPreview(t, eng, req).Overview, infraupg.SvcHelpers)
	if row.Image == "channel" {
		t.Fatalf("nothing offered: %+v", row)
	}
	req.OfferedImages = []string{infraupg.RestoreDBTargetRef}
	row = rowOf(t, mustPreview(t, eng, req).Overview, infraupg.SvcHelpers)
	if row.Image != "channel" || row.ImageRef != infraupg.RestoreDBTargetRef {
		t.Fatalf("offered: %+v", row)
	}
}

func mustPreview(t *testing.T, eng *Engine, req InfraRequest) InfraPreviewView {
	t.Helper()
	v, err := eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The derived ClickHouse image (log-db) is an own image like the others: the channel archive is offered through the row, not a block, and only the offer for this very image counts.
func TestOwnImageChannel_ClickHouseRowReportsTheOfferedArchive(t *testing.T) {
	h, _ := newCHHarness(t)
	h.runOn(vendorCH, "24.3.18.7")
	h.setCompose(vendorCH)
	req := chReq()
	h.fakeDocker.mu.Lock() // the derived image is not on this server yet
	delete(h.fakeDocker.images, infraupg.ClickHouseTargetRef)
	h.fakeDocker.mu.Unlock()
	row := rowOf(t, mustPreview(t, h.eng, req).Overview, infraupg.SvcClickHouse)
	if row.Image != "missing" {
		t.Fatalf("nothing offered: %+v", row)
	}
	req.OfferedImages = []string{infraupg.RestoreDBTargetRef}
	if row = rowOf(t, mustPreview(t, h.eng, req).Overview, infraupg.SvcClickHouse); row.Image == "channel" {
		t.Fatalf("an offer for another image: %+v", row)
	}
	req.OfferedImages = []string{infraupg.ClickHouseTargetRef}
	row = rowOf(t, mustPreview(t, h.eng, req).Overview, infraupg.SvcClickHouse)
	if row.Image != "channel" || row.ImageRef != infraupg.ClickHouseTargetRef {
		t.Fatalf("offered: %+v", row)
	}
	for _, b := range row.Blocks {
		if b.Code == "no_image" {
			t.Fatalf("an offered archive is not a block: %+v", row.Blocks)
		}
	}
}

// Downloading the restore helper's archive at the start moves its row from "channel" to "tar"; the plan hash of the preview must still hold (found on a real host: the row fell
// back to the init helper's "pull" once the archive was staged, and the start answered "the state changed after the preview" for a plan the administrator had confirmed).
func TestOwnImageChannel_HelpersRowKeepsThePlanHashWhenTheArchiveIsStaged(t *testing.T) {
	h, eng := helpersEngine(t, false)
	tmp := t.TempDir()
	id := writeIDArchive(t, tmp, "restore-db")
	signRecord(t, eng, filepath.Join(eng.installPath(""), ownimages.ReleaseDir), ownimagesImage(infraupg.RestoreDBTargetRef, id))
	h.pgSim.fakeDocker.mu.Lock()
	delete(h.pgSim.fakeDocker.images, infraupg.RestoreDBTargetRef)
	h.pgSim.fakeDocker.mu.Unlock()
	req := helpersReq()
	req.OfferedImages = []string{infraupg.RestoreDBTargetRef}
	before := mustPreview(t, eng, req)
	if row := rowOf(t, before.Overview, infraupg.SvcHelpers); row.Image != "channel" {
		t.Fatalf("offered, not staged: %q", row.Image)
	}
	dir := eng.installPath(infraImagesDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	plain, err := os.ReadFile(filepath.Join(tmp, "minio.tar"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "restore-db.tar"), plain, 0o644); err != nil {
		t.Fatal(err)
	}
	after := mustPreview(t, eng, req)
	if row := rowOf(t, after.Overview, infraupg.SvcHelpers); row.Image != "tar" {
		t.Fatalf("a staged archive: %q", row.Image)
	}
	if before.Hash != after.Hash {
		t.Fatalf("staging the archive changed the plan hash: %s -> %s", before.Hash, after.Hash)
	}
}
