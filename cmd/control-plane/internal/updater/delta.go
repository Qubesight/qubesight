// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/qubesight/control-plane/internal/patch"
)

// Delta patch (patch format 2, internal/patch/delta.go): the image archive does not carry the layers already present on the target. The precheck verifies that every missing layer
// exists in a local image (if not, it stops without touching anything: a full patch is needed); the load step saves (save) those images,
// verifies the layers against their digests and extracts them, assembles the full archive, and loads it.

// baseSource is a local image that supplies some base layers of a delta archive.
type baseSource struct {
	ref    string
	layers map[string]bool
}

// deltaSources finds local images holding the base layers of every delta archive of the patch (payload path -> sources). The image the
// service runs now comes first, then the other local images of the service's repository.
func (e *Engine) deltaSources(ctx context.Context, rr *runtimeRun) (map[string][]baseSource, error) {
	out := map[string][]baseSource{}
	if rr.man == nil || !rr.man.Delta() {
		return out, nil
	}
	layersOf := map[string][]string{}
	layers := func(ref string) []string {
		if l, ok := layersOf[ref]; ok {
			return l
		}
		l, err := e.Docker.ImageLayers(ctx, ref)
		if err != nil {
			l = nil
		}
		layersOf[ref] = l
		return l
	}
	for _, sp := range rr.man.OrderedServices() {
		if len(sp.Image.BaseLayers) == 0 {
			continue
		}
		if _, done := out[sp.Image.File]; done {
			continue
		}
		need := map[string]bool{}
		for _, l := range sp.Image.BaseLayers {
			need[l] = true
		}
		var cands []string
		for _, ps := range rr.run.Services {
			if ps.Name == sp.Name && ps.Previous.ID != "" {
				cands = append(cands, ps.Previous.ID)
			}
		}
		if ids, err := e.Docker.ImageIDs(ctx, patch.RepoFor(sp.Name)); err == nil {
			cands = append(cands, ids...)
		}
		seen := map[string]bool{}
		var srcs []baseSource
		for _, c := range cands {
			if seen[c] || len(need) == 0 {
				continue
			}
			seen[c] = true
			cover := map[string]bool{}
			for _, l := range layers(c) {
				if need[l] {
					cover[l] = true
					delete(need, l)
				}
			}
			if len(cover) > 0 {
				srcs = append(srcs, baseSource{ref: c, layers: cover})
			}
		}
		if len(need) > 0 {
			var miss []string
			for _, l := range sp.Image.BaseLayers {
				if need[l] {
					miss = append(miss, short(l))
				}
			}
			return nil, fmt.Errorf("%w: %s needs %s that no local %s image has (%s); install the full patch instead of the delta patch",
				patch.ErrBaseLayerMissing, sp.Image.Ref, countNoun(len(miss), "layer", "layers"), patch.RepoFor(sp.Name), strings.Join(miss, ", "))
		}
		out[sp.Image.File] = srcs
	}
	return out, nil
}

// assembleDelta builds the complete image archive of a delta payload file in a work directory and returns its path; cleanup removes it.
func (e *Engine) assembleDelta(ctx context.Context, rr *runtimeRun, payload string, srcs []baseSource) (string, func(), error) {
	if err := os.MkdirAll(e.Store.TmpDir(), 0o700); err != nil {
		return "", func() {}, err
	}
	work, err := os.MkdirTemp(e.Store.TmpDir(), "delta-")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(work) }
	base := map[string]string{}
	for i, s := range srcs {
		saved := filepath.Join(work, "base-"+strconv.Itoa(i)+".tar")
		e.info(rr, "load_images", "images.base", map[string]string{"image": short(s.ref), "layers": strconv.Itoa(len(s.layers))},
			fmt.Sprintf("Taking %s from the local image %s", countNoun(len(s.layers), "unchanged layer", "unchanged layers"), short(s.ref)))
		if err := e.Docker.SaveImage(ctx, s.ref, saved); err != nil {
			cleanup()
			return "", func() {}, fmt.Errorf("saving the local image %s: %w", short(s.ref), err)
		}
		got, err := patch.ExtractLayers(saved, s.layers, work)
		_ = os.Remove(saved)
		if err != nil {
			cleanup()
			return "", func() {}, fmt.Errorf("base layers of %s: %w", short(s.ref), err)
		}
		for l := range s.layers {
			if got[l] == "" {
				cleanup()
				return "", func() {}, fmt.Errorf("%w: %s was not in the saved image %s", patch.ErrBaseLayerMissing, short(l), short(s.ref))
			}
			base[l] = got[l]
		}
	}
	full := filepath.Join(work, filepath.Base(payload))
	if err := patch.AssembleArchive(payload, full, base); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return full, cleanup, nil
}

// pruneImages removes release images older than the newest patch.KeepReleases per repository after a successful run. The images of this
// run (target and previous, the rollback target) are protected; removal is never forced, so an image a container still uses (also outside
// the compose project) stays. Failures are only logged: a cleanup never fails a finished update.
func (e *Engine) pruneImages(ctx context.Context, rr *runtimeRun) {
	tags, err := e.Docker.ImageTags(ctx)
	if err != nil {
		e.warn(rr, "cleanup", "cleanup.images_failed", map[string]string{"error": err.Error()}, "Old images were not listed: "+err.Error())
		return
	}
	protect := map[string]bool{}
	for _, ps := range rr.run.Services {
		protect[ps.Previous.ID], protect[ps.Target.ID], protect[ps.Target.Held] = true, true, true
	}
	removed := 0
	for _, ref := range patch.PruneRefs(tags, patch.KeepReleases, protect) {
		if err := e.Docker.RemoveImage(ctx, ref); err == nil {
			removed++
		}
	}
	if removed > 0 {
		e.info(rr, "cleanup", "cleanup.images", map[string]string{"count": strconv.Itoa(removed), "keep": strconv.Itoa(patch.KeepReleases)},
			fmt.Sprintf("Removed %s; the newest %d releases of each image stay", countNoun(removed, "old release image tag", "old release image tags"), patch.KeepReleases))
	}
}

// countNoun writes "1 <one>" or "<n> <many>" for English text.
func countNoun(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}
