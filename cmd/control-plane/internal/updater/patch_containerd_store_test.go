// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/patch"
)

// A signed patch on Docker with the containerd image store (the AWS single-server proof, b1): `docker image inspect .Id` of a loaded image is the MANIFEST digest, the signed manifest
// names the CONFIGURATION digest. The run used to stop at load_images ("loaded as 58c7f3b82567 but the signed manifest says a2594b737247") and roll back. The image is now accepted when the
// archive of the patch carries the signed configuration and the host's layer list equals the archive's, the ID the host uses is recorded in the plan, and every later comparison of a
// container's image with the target (blue/green partition, canary, post-verify, rollback) goes through it.
type csFixture struct {
	h        *harness
	archives map[string]string // service -> real docker-save archive of the patch
	diffs    map[string][]string
	loaded   map[string]string // service -> the ID the (fake) containerd-store daemon reports after the load
}

func newCSFixture(t *testing.T) *csFixture {
	h := newHarness(t)
	fx := &csFixture{h: h, archives: map[string]string{}, diffs: map[string][]string{}, loaded: map[string]string{}}
	dir := t.TempDir()
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		file := filepath.Join(dir, svc+".tar")
		fx.diffs[svc] = writeImage(t, file, patch.RepoFor(svc)+":"+newVersion, [][]byte{testLayer(t, "base-"+svc, "base"), testLayer(t, "app-"+svc, "new")}, false)
		fx.archives[svc] = file
		fx.loaded[svc] = fakeID("manifest-digest-" + svc)
		h.d.layers[fx.loaded[svc]] = fx.diffs[svc] // what the daemon reports as RootFS.Layers of the loaded image
	}
	return fx
}

func (fx *csFixture) stage() *PatchRecord {
	return fx.h.stage(fx.h.buildPatch(patchOpts{archive: fx.archives, loadedIDs: fx.loaded}))
}

func TestSignedPatchInstallsOnDockerWithTheContainerdImageStore(t *testing.T) {
	fx := newCSFixture(t)
	run := fx.h.waitRun(fx.h.start(fx.stage()).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if ids := fx.h.d.imageOf(svc); len(ids) != 1 || ids[0] != fx.loaded[svc] {
			t.Fatalf("%s must run the loaded image %s: %v", svc, fx.loaded[svc], ids)
		}
		ps := planService(run, svc)
		if ps == nil || ps.Target.Held != strings.TrimPrefix(fx.loaded[svc], "sha256:") || !ps.Target.Same(fx.loaded[svc]) {
			t.Fatalf("%s: the plan must record the ID the host uses: %+v", svc, ps)
		}
	}
}

func TestManualRollbackAfterAPatchOnTheContainerdImageStore(t *testing.T) {
	fx := newCSFixture(t)
	if r := fx.h.waitRun(fx.h.start(fx.stage()).ID); r.State != RunSucceeded {
		t.Fatalf("setup run: %s %s %s", r.State, r.ErrorStep, r.Error)
	}
	rb, err := fx.h.eng.Rollback(fx.h.ctx, "alice")
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	run := fx.h.waitRun(rb.ID)
	if run.State != RunSucceeded || run.Kind != KindRollback {
		t.Fatalf("rollback run: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if ids := fx.h.d.imageOf(svc); len(ids) != 1 || ids[0] != fx.h.old[svc] {
			t.Fatalf("%s must run the previous image again: %v", svc, ids)
		}
	}
}

// What must still be refused on that host: the same ID mismatch with another layer list, an archive that carries another configuration than the manifest signs, an unreadable
// archive, and a host that reports no layers.
func TestContainerdStoreIdentityStillRefusesWhatIsNotTheSignedImage(t *testing.T) {
	t.Run("another layer list", func(t *testing.T) {
		fx := newCSFixture(t)
		fx.h.d.layers[fx.loaded["ui"]] = []string{diffOf([]byte("some other layer"))}
		run := fx.h.waitRun(fx.h.start(fx.stage()).ID)
		if run.State == RunSucceeded || run.ErrorStep != "load_images" || !strings.Contains(run.Error, "layer list does not equal the archive's") {
			t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
		}
		if fx.h.d.indexOf("scale", 0) >= 0 {
			t.Fatal("nothing may start from an image that is not the signed one")
		}
	})
	t.Run("the host reports no layers", func(t *testing.T) {
		fx := newCSFixture(t)
		delete(fx.h.d.layers, fx.loaded["worker"])
		run := fx.h.waitRun(fx.h.start(fx.stage()).ID)
		if run.State == RunSucceeded || run.ErrorStep != "load_images" || !strings.Contains(run.Error, "digest") {
			t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
		}
	})
	t.Run("the manifest signs another configuration than the archive carries", func(t *testing.T) {
		fx := newCSFixture(t)
		rec := fx.h.stage(fx.h.buildPatch(patchOpts{archive: fx.archives, loadedIDs: fx.loaded, idOverride: map[string]string{"ui": fakeID("another-config")}}))
		run := fx.h.waitRun(fx.h.start(rec).ID)
		if run.State == RunSucceeded || run.ErrorStep != "load_images" || !strings.Contains(run.Error, "the archive of the patch carries image") {
			t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
		}
	})
}

// A delta patch on the containerd image store: the base layers come from the running image, the assembled archive is loaded, the host reports its own ID for it.
func TestDeltaPatchOnTheContainerdImageStore(t *testing.T) {
	fx := newDeltaFixture(t, true, false)
	loaded := fakeID("manifest-digest-delta")
	fx.h.d.layers[loaded] = fx.diffs
	rec := fx.h.stage(fx.h.buildPatch(patchOpts{services: []string{"control-plane"}, archive: map[string]string{"control-plane": fx.delta},
		baseLayers: map[string][]string{"control-plane": {fx.diffs[0]}}, loadedIDs: map[string]string{"control-plane": loaded}}))
	run := fx.h.waitRun(fx.h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if ids := fx.h.d.imageOf("control-plane"); len(ids) != 1 || ids[0] != loaded {
		t.Fatalf("control-plane must run the loaded image: %v", ids)
	}
}
