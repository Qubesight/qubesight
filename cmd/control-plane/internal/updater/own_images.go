// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/qubesight/control-plane/internal/imageid"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

// The signed record of the images QubeSight builds itself (internal/ownimages). It reaches an installation two ways: inside a signed patch (payload/own-images.json + .sig,
// installed here when the patch is committed) and inside the offline package the installation was made from (<install dir>/release/own-images.json + .sig). The newest record that
// verifies against the embedded release keys is the one in force; an installation whose patches and package carry none has none, and behaves as it always did.

func (s *Store) OwnImagesDir() string { return filepath.Join(s.Dir, "own-images") }

// recordOwnImages is called when a patch has been committed: the record of the patch (if it carries one) is verified again and kept. It never fails the patch.
func (e *Engine) recordOwnImages(rr *runtimeRun, run *Run) {
	dir := filepath.Join(e.Store.PatchDir(run.PatchID), filepath.FromSlash(ownimages.PayloadDir))
	if err := e.keepOwnImagesFrom(dir); err != nil {
		e.warn(rr, "commit", "commit.own_images", map[string]string{"error": err.Error()}, err.Error())
	}
}

// keepOwnImagesFrom verifies the record in a patch payload directory with the trust store and keeps it in the update service's state when it is newer than (or the first
// to) the one in force. A directory without a record (a patch of an older release) is not an error. The returned error text is the warning of the caller.
func (e *Engine) keepOwnImagesFrom(dir string) error {
	rec, record, sig, err := ownimages.Load(dir, e.trust())
	if err != nil {
		if !os.IsNotExist(err) && err != ownimages.ErrUnsigned {
			return errors.New("The signed record of the infrastructure images in this patch was not accepted: " + err.Error())
		}
		return nil
	}
	if cur, curRaw, _ := ownimages.Best(e.trust(), e.Store.OwnImagesDir()); cur != nil {
		if c := patch.CompareVersions(rec.Release, cur.Release); c < 0 || (c == 0 && bytes.Equal(curRaw, record)) {
			return nil // an older record never replaces a newer one; the same record is not written again
		}
	}
	if err := ownimages.Save(e.Store.OwnImagesDir(), record, sig); err != nil {
		return errors.New("The signed record of the infrastructure images could not be kept: " + err.Error())
	}
	return nil
}

// adoptOwnImagesOfAppliedPatches keeps the signed record of every patch that was applied on this server and still holds its payload. Why it exists: a patch is committed by the
// update service that APPLIES it, and an update service older than 2.0.141 (every server patched from 2.0.140) does not know the record, so it commits without keeping it; the
// 2.0.141 update service takes over at the self-update step, and without this its "Update infrastructure" would refuse the PostgreSQL, ClickHouse and helper-image steps with
// "no signed record" although the signed 2.0.141 patch was applied. Called at start (Recover) and at the cleanup step of a patch run (the step the new service runs after the
// hand-over). Never fails anything.
func (e *Engine) adoptOwnImagesOfAppliedPatches() {
	patches, err := e.Store.ListPatches()
	if err != nil {
		return
	}
	for _, p := range patches { // newest upload first: the first that verifies wins, an older record never replaces a newer one
		if !p.Applied {
			continue
		}
		if err := e.keepOwnImagesFrom(filepath.Join(e.Store.PatchDir(p.ID), filepath.FromSlash(ownimages.PayloadDir))); err != nil {
			log.Printf("[updater] patch %s: %v", p.ID, err)
		}
	}
}

// OwnImages returns the record in force with the exact signed bytes ("" release when there is none).
func (e *Engine) OwnImages() (rec *ownimages.Record, record, sig []byte) {
	return ownimages.Best(e.trust(), e.Store.OwnImagesDir(), e.installPath(ownimages.ReleaseDir))
}

// ownImagesView is the answer of GET /v1/own-images: the record and its signature as signed, so that the caller verifies them itself.
type ownImagesView struct {
	Release   string `json:"release,omitempty"`
	Record    string `json:"record,omitempty"`
	Signature string `json:"signature,omitempty"`
}

func (s *Server) handleOwnImages(w http.ResponseWriter, r *http.Request) {
	rec, record, sig := s.Eng.OwnImages()
	if rec == nil {
		respondJSON(w, http.StatusOK, ownImagesView{})
		return
	}
	b, _ := json.Marshal(ownImagesView{Release: rec.Release, Record: string(record), Signature: string(sig)})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// ownImage is the signed identity of an image the release built itself ("" ok=false: no record, or the record does not list it: the caller behaves as before).
func (e *Engine) ownImage(ref string) (ownimages.Image, bool) {
	rec, _, _ := e.OwnImages()
	return rec.Lookup(ref)
}

// heldAsSigned: the image the runtime holds under name is the signed image: the same ID, or (Docker on the containerd image store reports the manifest digest as the ID)
// the same layer list. An unreadable image is never accepted.
func (e *Engine) heldAsSigned(ctx context.Context, name string, im ownimages.Image) bool {
	id, _, err := e.Docker.InspectImage(ctx, name)
	if err != nil || imageid.NormID(id) == "" {
		return false
	}
	if imageid.NormID(id) == imageid.NormID(im.ID) {
		return true
	}
	layers, err := e.Docker.ImageLayers(ctx, name)
	if err != nil {
		return false
	}
	return imageid.SameImage(im.ID, im.LayerString(), id, imageid.JoinLayers(layers))
}

// archiveIsSigned: an image archive is acceptable as the signed image: without a record for its image every archive passes as before; with one, its configuration digest must
// equal the signed ID.
func (e *Engine) archiveIsSigned(file string) bool {
	facts, err := imageid.ReadFile(file)
	if err != nil {
		return false
	}
	img, err := facts.Sole()
	if err != nil {
		return false
	}
	signed, ok := e.ownImage(infraupg.MinIOTargetRef)
	if !ok {
		return true
	}
	// the configuration digest AND the layer list of the record (2.0.141: an archive that carries the right digest with other layers is not the signed image)
	return imageid.NormID(img.ConfigID) == imageid.NormID(signed.ID) && len(img.Layers) > 0 && imageid.JoinLayers(img.Layers) == imageid.NormLayers(signed.LayerString())
}
