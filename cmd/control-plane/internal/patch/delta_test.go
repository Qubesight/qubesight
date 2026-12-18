// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// layerTar is a tiny real layer: a tar with one file.
func layerTar(t *testing.T, name, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte(body))
	_ = tw.Close()
	return b.Bytes()
}

func digest(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }

func gz(t *testing.T, b []byte) []byte {
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return out.Bytes()
}

// writeTestImage writes a docker-save archive: OCI-style blob paths (like buildx) or podman-style "<hex>.tar" files. Layers marked in
// compress are stored gzip-compressed. It returns the image id and the diff ids.
func writeTestImage(t *testing.T, file, ref string, layers [][]byte, compress map[int]bool, podman bool) (string, []string) {
	t.Helper()
	var diffs, paths []string
	files := map[string][]byte{}
	for i, l := range layers {
		diffs = append(diffs, digest(l))
		data := l
		if compress[i] {
			data = gz(t, l)
		}
		p := "blobs/sha256/" + strings.TrimPrefix(digest(data), "sha256:")
		if podman {
			p = strings.TrimPrefix(digest(data), "sha256:") + ".tar"
		}
		paths = append(paths, p)
		files[p] = data
	}
	cfg, _ := json.Marshal(map[string]any{"architecture": "amd64", "os": "linux", "rootfs": map[string]any{"type": "layers", "diff_ids": diffs}})
	cfgPath := "blobs/sha256/" + strings.TrimPrefix(digest(cfg), "sha256:")
	if podman {
		cfgPath = strings.TrimPrefix(digest(cfg), "sha256:") + ".json"
	}
	man, _ := json.Marshal([]map[string]any{{"Config": cfgPath, "RepoTags": []string{ref}, "Layers": paths}})
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	put := func(name string, data []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(data)
	}
	put(cfgPath, cfg)
	for _, p := range paths {
		put(p, files[p])
	}
	put("manifest.json", man)
	if !podman {
		put("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`))
	}
	_ = tw.Close()
	_ = f.Close()
	return digest(cfg), diffs
}

func TestDeltaStripExtractAssembleRoundTrip(t *testing.T) {
	dir := t.TempDir()
	base1, base2, changed := layerTar(t, "app/model.gguf", strings.Repeat("m", 5000)), layerTar(t, "app/llama", "llama"), layerTar(t, "app/control-plane", "v2")
	full := filepath.Join(dir, "full.tar")
	id, diffs := writeTestImage(t, full, "qubesight/control-plane:2.0.42", [][]byte{base1, base2, changed}, map[int]bool{0: true, 1: true, 2: true}, false)

	// the target has the two base layers in an older image (uncompressed, podman layout)
	local := filepath.Join(dir, "local.tar")
	_, localDiffs := writeTestImage(t, local, "qubesight/control-plane:2.0.41", [][]byte{base1, base2, layerTar(t, "app/control-plane", "v1")}, nil, true)
	if localDiffs[0] != diffs[0] || localDiffs[1] != diffs[1] {
		t.Fatal("test setup: shared layers must have the same diff ids")
	}

	delta := filepath.Join(dir, "delta.tar")
	omitted, err := StripLayers(full, delta, map[string]bool{diffs[0]: true, diffs[1]: true, "sha256:" + strings.Repeat("a", 64): true})
	if err != nil {
		t.Fatal(err)
	}
	if len(omitted) != 2 || omitted[0] != diffs[0] || omitted[1] != diffs[1] {
		t.Fatalf("omitted %v", omitted)
	}
	a, _ := os.Stat(full)
	b, _ := os.Stat(delta)
	if b.Size() >= a.Size() {
		t.Fatalf("delta (%d) must be smaller than the full archive (%d)", b.Size(), a.Size())
	}
	// the delta still carries the config: same image id, every diff id listed
	if info, err := InspectArchive(delta, "qubesight/control-plane:2.0.42"); err != nil || info.ID != id {
		t.Fatalf("delta id %v %v (want %s)", info, err, id)
	}
	if got, _ := ArchiveDiffIDs(delta); len(got) != 3 {
		t.Fatalf("delta diff ids %v", got)
	}

	// the assembly is refused while a base layer is missing
	if err := AssembleArchive(delta, filepath.Join(dir, "x.tar"), map[string]string{}); !errors.Is(err, ErrBaseLayerMissing) {
		t.Fatalf("want ErrBaseLayerMissing, got %v", err)
	}

	work := t.TempDir()
	got, err := ExtractLayers(local, map[string]bool{diffs[0]: true, diffs[1]: true}, work)
	if err != nil || len(got) != 2 {
		t.Fatalf("extract: %v %v", got, err)
	}
	out := filepath.Join(dir, "assembled.tar")
	if err := AssembleArchive(delta, out, got); err != nil {
		t.Fatal(err)
	}
	if info, err := InspectArchive(out, "qubesight/control-plane:2.0.42"); err != nil || info.ID != id {
		t.Fatalf("assembled id %v %v (want %s)", info, err, id)
	}
	// every layer of the assembled archive hashes (after decompression) to its diff id, in order
	img, _, err := readArchiveImage(out)
	if err != nil {
		t.Fatal(err)
	}
	contents := readEntries(t, out)
	for i, l := range img.Layers {
		data := contents[l.Path]
		if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
			zr, _ := gzip.NewReader(bytes.NewReader(data))
			data, _ = io.ReadAll(zr)
		}
		if digest(data) != diffs[i] || l.DiffID != diffs[i] {
			t.Fatalf("layer %d: content %s, listed %s, want %s", i, digest(data), l.DiffID, diffs[i])
		}
	}
	if !bytes.Contains(contents["manifest.json"], []byte(`"docker.io/qubesight/control-plane:2.0.42"`)) {
		t.Fatalf("the tag must be fully qualified: %s", contents["manifest.json"])
	}
	if _, ok := contents["index.json"]; ok {
		t.Fatal("the assembled archive must use the classic layout only")
	}
}

func readEntries(t *testing.T, file string) map[string][]byte {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string][]byte{}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[hdr.Name] = b
	}
}

// A local image whose layer file does not hash to the diff id its config claims can never supply a base layer.
func TestExtractLayersRejectsTamperedLocalLayer(t *testing.T) {
	dir := t.TempDir()
	good := layerTar(t, "app/model.gguf", "genuine")
	local := filepath.Join(dir, "local.tar")
	_, diffs := writeTestImage(t, local, "qubesight/control-plane:2.0.41", [][]byte{good}, nil, true)
	// rewrite the archive with other bytes under the same layer file name
	entries := readEntries(t, local)
	f, _ := os.Create(local)
	tw := tar.NewWriter(f)
	for name, data := range entries {
		if strings.HasSuffix(name, ".tar") {
			data = layerTar(t, "app/model.gguf", "evil!!!")
		}
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = f.Close()
	work := t.TempDir()
	if _, err := ExtractLayers(local, map[string]bool{diffs[0]: true}, work); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
	if left, _ := os.ReadDir(work); len(left) != 0 {
		t.Fatalf("a rejected layer must not stay on disk: %v", left)
	}
}

func TestManifestFormatMustMatchBaseLayers(t *testing.T) {
	m := *newFixture(t, nil).man
	m.Services[0].Image.BaseLayers = []string{"sha256:" + strings.Repeat("b", 64)}
	if err := m.Validate(); err == nil {
		t.Fatal("base layers in a format 1 manifest must be refused")
	}
	m.Format = FormatV2
	if err := m.Validate(); err != nil {
		t.Fatalf("format 2 with base layers: %v", err)
	}
	m.Services[0].Image.BaseLayers = append(m.Services[0].Image.BaseLayers, m.Services[0].Image.BaseLayers[0])
	if err := m.Validate(); err == nil {
		t.Fatal("duplicate base layers must be refused")
	}
	m.Services[0].Image.BaseLayers = nil
	if err := m.Validate(); err == nil {
		t.Fatal("format 2 without base layers must be refused (a full patch stays format 1 for older updaters)")
	}
}

func TestPruneRefsKeepsNewestReleasesProtectedAndForeignImages(t *testing.T) {
	id := func(s string) string { return "sha256:" + strings.Repeat(s, 64)[:64] }
	images := []LocalImage{
		{"docker.io/qubesight/control-plane:2.0.9", id("1")},
		{"docker.io/qubesight/control-plane:2.0.40", id("2")},
		{"docker.io/qubesight/control-plane:2.0.41", id("3")},
		{"docker.io/qubesight/control-plane:2.0.39", id("4")},
		{"docker.io/qubesight/control-plane:2.0.30", id("5")}, // protected (e.g. the rollback target)
		{"docker.io/qubesight/control-plane:2.0.38", id("6")},
		{"docker.io/qubesight/control-plane:analysis-test", id("7")},
		{"qubesight/worker:2.0.8", id("8")},
		{"qubesight/worker:2.0.26", id("9")},
		{"qubesight/minio:2.0.1", id("a")},
		{"localhost/qubesight/ui:2.0.1", id("b")},
		{"localhost/qubesight/ui:2.0.2", id("b")}, // same image as a kept tag
		{"localhost/qubesight/ui:2.0.3", id("c")},
		{"localhost/qubesight/ui:2.0.4", id("d")},
		{"localhost/qubesight/ui:2.0.5", id("e")},
	}
	got := PruneRefs(images, 3, map[string]bool{id("5"): true})
	want := []string{"docker.io/qubesight/control-plane:2.0.38", "docker.io/qubesight/control-plane:2.0.9", "localhost/qubesight/ui:2.0.2", "localhost/qubesight/ui:2.0.1"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}
