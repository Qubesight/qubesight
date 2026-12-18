// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/patch"
)

func testLayer(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	return b.Bytes()
}

func diffOf(b []byte) string { return "sha256:" + hex.EncodeToString(sum(b)) }

// writeImage writes a single-image docker-save archive (gzip layers when zip is set) and returns its diff ids.
func writeImage(t *testing.T, file, ref string, layers [][]byte, zip bool) []string {
	t.Helper()
	var diffs, paths []string
	data := map[string][]byte{}
	for _, l := range layers {
		diffs = append(diffs, diffOf(l))
		d := l
		if zip {
			var z bytes.Buffer
			zw := gzip.NewWriter(&z)
			_, _ = zw.Write(l)
			_ = zw.Close()
			d = z.Bytes()
		}
		p := strings.TrimPrefix(diffOf(d), "sha256:") + ".tar"
		paths = append(paths, p)
		data[p] = d
	}
	cfg, _ := json.Marshal(map[string]any{"architecture": "arm64", "os": "linux", "rootfs": map[string]any{"type": "layers", "diff_ids": diffs}})
	cfgName := strings.TrimPrefix(diffOf(cfg), "sha256:") + ".json"
	man, _ := json.Marshal([]map[string]any{{"Config": cfgName, "RepoTags": []string{ref}, "Layers": paths}})
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	put := func(name string, b []byte) {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(b)
	}
	put(cfgName, cfg)
	for _, p := range paths {
		put(p, data[p])
	}
	put("manifest.json", man)
	_ = tw.Close()
	_ = f.Close()
	return diffs
}

// deltaFixture: the running control plane holds the model layer; the new image shares it and changes the binary layer.
type deltaFixture struct {
	h      *harness
	model  []byte
	delta  string
	diffs  []string
	loaded []string // diff ids found in the archive handed to docker load
}

func newDeltaFixture(t *testing.T, localHasModel bool, tamper bool) *deltaFixture {
	h := newHarness(t)
	dir := t.TempDir()
	fx := &deltaFixture{h: h, model: testLayer(t, "app/model.gguf", strings.Repeat("m", 8000))}
	ref := patch.RepoFor("control-plane") + ":" + newVersion
	full := filepath.Join(dir, "full.tar")
	fx.diffs = writeImage(t, full, ref, [][]byte{fx.model, testLayer(t, "app/control-plane", "new")}, true)
	fx.delta = filepath.Join(dir, "control-plane.tar")
	omitted, err := patch.StripLayers(full, fx.delta, map[string]bool{fx.diffs[0]: true})
	if err != nil || len(omitted) != 1 {
		t.Fatalf("strip: %v %v", omitted, err)
	}

	// what the running image holds locally (podman/docker save: uncompressed)
	old := h.old["control-plane"]
	saved := filepath.Join(dir, "old.tar")
	writeImage(t, saved, "qubesight/control-plane:"+oldVersion, [][]byte{fx.model, testLayer(t, "app/control-plane", "old")}, false)
	if tamper { // the saved archive claims the model's diff id but its layer file holds other bytes
		rewriteEntry(t, saved, strings.TrimPrefix(fx.diffs[0], "sha256:")+".tar", testLayer(t, "app/model.gguf", strings.Repeat("x", 8000)))
	}
	if localHasModel {
		h.d.layers[old] = []string{fx.diffs[0], diffOf(testLayer(t, "app/control-plane", "old"))}
	} else {
		h.d.layers[old] = []string{diffOf(testLayer(t, "app/control-plane", "old"))}
	}
	h.d.saveFiles[old] = saved
	h.d.onLoad = func(path string) {
		if ids, err := patch.ArchiveDiffIDs(path); err == nil {
			fx.loaded = ids
		}
		// the archive handed to docker must hold every layer
		img, err := os.ReadFile(path)
		if err == nil && !bytes.Contains(img, fx.model[:512]) {
			t.Errorf("the assembled archive does not carry the base layer content")
		}
	}
	return fx
}

// rewriteEntry replaces the bytes of one archive entry, keeping its name.
func rewriteEntry(t *testing.T, file, name string, data []byte) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	found := false
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(tr)
		body := b.Bytes()
		if hdr.Name == name {
			body, found = data, true
		}
		_ = tw.WriteHeader(&tar.Header{Name: hdr.Name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(body)
	}
	_ = tw.Close()
	if !found {
		t.Fatalf("%s has no entry %s", file, name)
	}
	if err := os.WriteFile(file, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (fx *deltaFixture) stage() *PatchRecord {
	return fx.h.stage(fx.h.buildPatch(patchOpts{services: []string{"control-plane"},
		archive: map[string]string{"control-plane": fx.delta}, baseLayers: map[string][]string{"control-plane": {fx.diffs[0]}}}))
}

func TestDeltaPatchTakesUnchangedLayersFromTheRunningImage(t *testing.T) {
	fx := newDeltaFixture(t, true, false)
	run := fx.h.waitRun(fx.h.start(fx.stage()).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if len(fx.loaded) != 2 || fx.loaded[0] != fx.diffs[0] || fx.loaded[1] != fx.diffs[1] {
		t.Fatalf("loaded archive layers %v, want %v", fx.loaded, fx.diffs)
	}
	if fx.h.d.indexOf("save ", 0) < 0 {
		t.Fatal("the running image was never saved to take its layers")
	}
	left, _ := os.ReadDir(fx.h.store.TmpDir())
	if len(left) != 0 {
		t.Fatalf("the delta work directory must be removed: %v", left)
	}
}

func TestDeltaPatchWithoutTheBaseLayerStopsAtPreflight(t *testing.T) {
	fx := newDeltaFixture(t, false, false)
	run := fx.h.waitRun(fx.h.start(fx.stage()).ID)
	if run.State == RunSucceeded || run.ErrorStep != "preflight" || !strings.Contains(run.Error, "full patch") {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if fx.h.d.indexOf("load ", 0) >= 0 || fx.h.d.indexOf("scale", 0) >= 0 {
		t.Fatal("nothing may be loaded or started when a base layer is missing")
	}
}

func TestDeltaPatchRefusesALocalLayerThatDoesNotMatchItsDigest(t *testing.T) {
	fx := newDeltaFixture(t, true, true)
	run := fx.h.waitRun(fx.h.start(fx.stage()).ID)
	if run.State == RunSucceeded || run.ErrorStep != "load_images" || !strings.Contains(run.Error, "digest") {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if fx.h.d.indexOf("load ", 0) >= 0 || fx.h.d.indexOf("scale", 0) >= 0 {
		t.Fatal("a tampered base layer must never reach docker load")
	}
}

func TestSuccessfulRunRemovesOldReleaseImagesButKeepsTheRollbackTarget(t *testing.T) {
	h := newHarness(t)
	for _, v := range []string{"1.9.7", "1.9.8", "1.9.9"} { // older UI releases nothing runs
		h.d.images["qubesight/ui:"+v] = fakeID("ui-" + v)
	}
	h.d.images["qubesight/ui:analysis-test"] = fakeID("ui-dev")
	h.d.images["vendor/clickhouse:1.0.0"] = fakeID("vendor-ch")
	run := h.waitRun(h.start(h.stage(h.buildPatch(patchOpts{services: []string{"ui"}}))).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s err=%s", run.State, run.Error)
	}
	// newest three UI releases: 2.1.0 (new), 2.0.0 (previous, rollback target), 1.9.9; older ones go
	for ref, want := range map[string]bool{"qubesight/ui:2.1.0": true, "qubesight/ui:" + oldVersion: true, "qubesight/ui:1.9.9": true,
		"qubesight/ui:1.9.8": false, "qubesight/ui:1.9.7": false, "qubesight/ui:analysis-test": true, "vendor/clickhouse:1.0.0": true} {
		if _, ok := h.d.images[ref]; ok != want {
			t.Errorf("%s present=%v, want %v", ref, ok, want)
		}
	}
}
