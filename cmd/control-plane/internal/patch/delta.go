// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package patch

// Delta patch: layers ALREADY present on the target machine are left out of the image archive, and the manifest lists them as ImageSpec.BaseLayers
// (uncompressed layer digest, "diff id"). The large, unchanging part of the control-plane image (llama-server, packages)
// does not change from version to version; where a full patch carries ~370 MB every time, a delta patch carries only the changed layers (a few tens of MB).
//
// Before loading, the update service takes the missing layers from the local image store (docker/podman save), compares the uncompressed SHA-256 of each with
// the diff id in the signed configuration document and builds a complete archive in the classic docker-save layout (manifest.json + configuration + layers);
// after loading, the image ID is compared with the signed manifest as usual. A system that does not have a layer locally rejects the delta patch
// in the pre-check (a full patch is needed).

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ArchiveLayer is one layer of an image archive: the file that holds it and its uncompressed digest (diff id).
type ArchiveLayer struct {
	Path   string
	DiffID string
}

// archiveImage is the single image a docker-save archive describes (classic manifest.json, which both Docker engines and podman write).
type archiveImage struct {
	ConfigPath string
	Config     []byte
	RepoTags   []string
	Layers     []ArchiveLayer
}

var diffIDRe = sha256HexRe // the hex part; diff ids are "sha256:<hex>"

// readArchiveImage reads the manifest.json and the config document of a single-image docker-save archive; layer files are skipped.
func readArchiveImage(file string) (*archiveImage, map[string]int64, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	const maxSmall = 4 << 20
	small := map[string][]byte{}
	sizes := map[string]int64{}
	tr := tar.NewReader(bufio.NewReaderSize(f, 1<<20))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", filepath.Base(file), err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := cleanEntry(hdr.Name)
		sizes[name] = hdr.Size
		if hdr.Size <= maxSmall && (strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "blobs/sha256/")) {
			// small documents only: a layer bigger than maxSmall is never a config document
			data, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
			if err != nil {
				return nil, nil, err
			}
			small[name] = data
		}
	}
	raw, ok := small["manifest.json"]
	if !ok {
		return nil, nil, fmt.Errorf("%s has no manifest.json (not a docker-save archive)", filepath.Base(file))
	}
	var entries []struct {
		Config   string   `json:"Config"`
		RepoTags []string `json:"RepoTags"`
		Layers   []string `json:"Layers"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, nil, fmt.Errorf("manifest.json: %w", err)
	}
	if len(entries) != 1 {
		return nil, nil, fmt.Errorf("%s holds %d images (expected exactly one)", filepath.Base(file), len(entries))
	}
	e := entries[0]
	cfgPath := cleanEntry(e.Config)
	cfg, ok := small[cfgPath]
	if !ok {
		return nil, nil, fmt.Errorf("the config document %s is missing from %s", e.Config, filepath.Base(file))
	}
	var doc struct {
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(cfg, &doc); err != nil {
		return nil, nil, fmt.Errorf("config %s: %w", e.Config, err)
	}
	if len(doc.RootFS.DiffIDs) != len(e.Layers) {
		return nil, nil, fmt.Errorf("%s lists %d layers but its config has %d diff ids", filepath.Base(file), len(e.Layers), len(doc.RootFS.DiffIDs))
	}
	img := &archiveImage{ConfigPath: cfgPath, Config: cfg, RepoTags: e.RepoTags}
	for i, l := range e.Layers {
		d := doc.RootFS.DiffIDs[i]
		if !strings.HasPrefix(d, "sha256:") || !diffIDRe.MatchString(strings.TrimPrefix(d, "sha256:")) {
			return nil, nil, fmt.Errorf("config %s: invalid diff id %q", e.Config, d)
		}
		img.Layers = append(img.Layers, ArchiveLayer{Path: cleanEntry(l), DiffID: d})
	}
	return img, sizes, nil
}

func cleanEntry(name string) string { return strings.TrimPrefix(path.Clean(name), "./") }

// ArchiveDiffIDs returns the diff ids of the image in a docker-save archive (also of a delta archive: its config still lists every layer).
func ArchiveDiffIDs(file string) ([]string, error) {
	img, _, err := readArchiveImage(file)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(img.Layers))
	for _, l := range img.Layers {
		out = append(out, l.DiffID)
	}
	return out, nil
}

// StripLayers copies the image archive src to dst without the layer files whose diff id is in have, and returns the omitted diff ids
// (in image order, without duplicates). Nothing is omitted when have is empty; dst is then a plain copy.
func StripLayers(src, dst string, have map[string]bool) ([]string, error) {
	img, _, err := readArchiveImage(src)
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{}
	var omitted []string
	seen := map[string]bool{}
	for _, l := range img.Layers {
		if have[l.DiffID] {
			skip[l.Path] = true
			if !seen[l.DiffID] {
				seen[l.DiffID] = true
				omitted = append(omitted, l.DiffID)
			}
		}
	}
	// A blob that holds an omitted layer must not also be the file of a kept layer (impossible for content-addressed blobs; checked anyway).
	for _, l := range img.Layers {
		if skip[l.Path] && !have[l.DiffID] {
			return nil, fmt.Errorf("layer file %s is shared by layers with different diff ids", l.Path)
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(bufio.NewReaderSize(in, 1<<20))
	bw := bufio.NewWriterSize(out, 1<<20)
	tw := tar.NewWriter(bw)
	fail := func(err error) ([]string, error) {
		out.Close()
		os.Remove(dst)
		return nil, err
	}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(err)
		}
		if hdr.Typeflag == tar.TypeReg && skip[cleanEntry(hdr.Name)] {
			continue
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fail(err)
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return fail(err)
		}
	}
	if err := tw.Close(); err != nil {
		return fail(err)
	}
	if err := bw.Flush(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return nil, err
	}
	return omitted, nil
}

// ErrBaseLayerMissing means a delta archive needs a layer that is neither in the archive nor supplied from the local image store.
var ErrBaseLayerMissing = errors.New("patch: a base layer of the delta patch is not available on this host")

// ExtractLayers copies the layers of the docker-save archive saved whose diff id is in want into dir and returns diff id -> file. Every
// copied layer is hashed while it is written (gzip layers are decompressed for the hash, the file keeps the archive's bytes) and must hash
// to its diff id: a local image store can never smuggle different content into a delta patch.
func ExtractLayers(saved string, want map[string]bool, dir string) (map[string]string, error) {
	img, _, err := readArchiveImage(saved)
	if err != nil {
		return nil, err
	}
	byPath := map[string]string{}
	for _, l := range img.Layers {
		if want[l.DiffID] {
			byPath[l.Path] = l.DiffID
		}
	}
	got := map[string]string{}
	if len(byPath) == 0 {
		return got, nil
	}
	f, err := os.Open(saved)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(bufio.NewReaderSize(f, 1<<20))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		diff, ok := byPath[cleanEntry(hdr.Name)]
		if !ok || hdr.Typeflag != tar.TypeReg || got[diff] != "" {
			continue
		}
		dst := filepath.Join(dir, strings.TrimPrefix(diff, "sha256:")+".tar")
		if err := copyLayerVerified(tr, dst, diff); err != nil {
			return nil, err
		}
		got[diff] = dst
	}
	return got, nil
}

// copyLayerVerified writes src to dst and checks that the uncompressed content hashes to diffID.
func copyLayerVerified(src io.Reader, dst, diffID string) error {
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	hashed := make(chan error, 1)
	var sum string
	go func() {
		br := bufio.NewReaderSize(pr, 1<<16)
		var r io.Reader = br
		magic, _ := br.Peek(4)
		switch {
		case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
			zr, err := gzip.NewReader(br)
			if err != nil {
				_ = pr.CloseWithError(err)
				hashed <- err
				return
			}
			defer zr.Close()
			r = zr
		case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
			err := errors.New("zstd-compressed layers are not supported")
			_ = pr.CloseWithError(err)
			hashed <- err
			return
		}
		h := sha256.New()
		_, err := io.Copy(h, r)
		_, _ = io.Copy(io.Discard, br) // drain what the decompressor left (gzip trailer padding)
		sum = "sha256:" + hex.EncodeToString(h.Sum(nil))
		_ = pr.CloseWithError(err)
		hashed <- err
	}()
	bw := bufio.NewWriterSize(out, 1<<20)
	_, cerr := io.Copy(io.MultiWriter(bw, pw), src)
	_ = pw.CloseWithError(cerr)
	herr := <-hashed
	if ferr := bw.Flush(); cerr == nil {
		cerr = ferr
	}
	if ferr := out.Close(); cerr == nil {
		cerr = ferr
	}
	switch {
	case herr != nil:
		os.Remove(dst)
		return fmt.Errorf("layer %s: %w", short12(diffID), herr)
	case cerr != nil:
		os.Remove(dst)
		return cerr
	case sum != diffID:
		os.Remove(dst)
		return fmt.Errorf("%w: the local copy of layer %s hashes to %s", ErrDigestMismatch, short12(diffID), short12(sum))
	}
	return nil
}

func short12(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// AssembleArchive writes a complete classic docker-save archive to dst from the delta archive and the base layers (diff id -> file, from
// ExtractLayers). Layers the delta carries are copied from it unchanged; every other layer must be in base. The config document is the
// delta's, so the loaded image keeps the signed image id.
func AssembleArchive(delta, dst string, base map[string]string) error {
	img, sizes, err := readArchiveImage(delta)
	if err != nil {
		return err
	}
	type item struct{ name, from string } // from == "" means: copy the entry from the delta
	layers := make([]string, len(img.Layers))
	var items []item
	added := map[string]bool{}
	for i, l := range img.Layers {
		if _, inDelta := sizes[l.Path]; inDelta {
			layers[i] = l.Path
			if !added[l.Path] {
				added[l.Path] = true
				items = append(items, item{name: l.Path})
			}
			continue
		}
		file, ok := base[l.DiffID]
		if !ok {
			return fmt.Errorf("%w: %s", ErrBaseLayerMissing, l.DiffID)
		}
		name := "base/" + strings.TrimPrefix(l.DiffID, "sha256:") + ".tar"
		layers[i] = name
		if !added[name] {
			added[name] = true
			items = append(items, item{name: name, from: file})
		}
	}
	// Fully qualified tags, as buildx writes them into a full archive's index: podman would otherwise tag a short name as localhost/...
	tags := make([]string, 0, len(img.RepoTags))
	for _, t := range img.RepoTags {
		tags = append(tags, qualifyTag(t))
	}
	manifest, err := json.Marshal([]map[string]any{{"Config": img.ConfigPath, "RepoTags": tags, "Layers": layers}})
	if err != nil {
		return err
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(out, 1<<20)
	tw := tar.NewWriter(bw)
	fail := func(err error) error {
		out.Close()
		os.Remove(dst)
		return err
	}
	put := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := put(img.ConfigPath, img.Config); err != nil {
		return fail(err)
	}
	// layers carried by the delta: one pass over it
	fromDelta := map[string]bool{}
	for _, it := range items {
		if it.from == "" {
			fromDelta[it.name] = true
		}
	}
	if len(fromDelta) > 0 {
		in, err := os.Open(delta)
		if err != nil {
			return fail(err)
		}
		tr := tar.NewReader(bufio.NewReaderSize(in, 1<<20))
		for {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				in.Close()
				return fail(err)
			}
			name := cleanEntry(hdr.Name)
			if hdr.Typeflag != tar.TypeReg || !fromDelta[name] {
				continue
			}
			delete(fromDelta, name)
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: hdr.Size, Typeflag: tar.TypeReg}); err != nil {
				in.Close()
				return fail(err)
			}
			if _, err := io.Copy(tw, tr); err != nil {
				in.Close()
				return fail(err)
			}
		}
		in.Close()
	}
	for _, it := range items {
		if it.from == "" {
			continue
		}
		src, err := os.Open(it.from)
		if err != nil {
			return fail(err)
		}
		fi, err := src.Stat()
		if err == nil {
			err = tw.WriteHeader(&tar.Header{Name: it.name, Mode: 0o644, Size: fi.Size(), Typeflag: tar.TypeReg})
		}
		if err == nil {
			_, err = io.Copy(tw, src)
		}
		src.Close()
		if err != nil {
			return fail(err)
		}
	}
	// manifest.json last, like docker save: loaders read the whole archive before importing
	if err := put("manifest.json", manifest); err != nil {
		return fail(err)
	}
	if err := tw.Close(); err != nil {
		return fail(err)
	}
	if err := bw.Flush(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return nil
}

// qualifyTag prefixes docker.io/ to a tag without a registry host ("qubesight/ui:2.0.42" -> "docker.io/qubesight/ui:2.0.42").
func qualifyTag(tag string) string {
	first, _, found := strings.Cut(tag, "/")
	if !found || strings.ContainsAny(first, ".:") || first == "localhost" {
		return tag
	}
	return "docker.io/" + tag
}
