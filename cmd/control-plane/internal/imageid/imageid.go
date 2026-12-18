// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package imageid is the one place that decides whether the image a container runtime holds under a name is the image that was meant: the identity
// comparison (ID, or layer list on the Docker containerd image store) and the reading of that identity out of a `docker save` / `podman save` archive.
// It is used by the offline-bundle loader (internal/setup, Community and Enterprise) and by the node-to-node image copies and the vault image check of the
// Enterprise build (internal/api). It has no Enterprise dependency.
package imageid

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
)

// NormID makes Docker's "sha256:<hex>" and Podman's "<hex>" the same value: lower case, first line only, without the "sha256:" prefix.
func NormID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if i := strings.Index(id, "\n"); i >= 0 {
		id = id[:i]
	}
	return strings.TrimPrefix(id, "sha256:")
}

// NormLayers makes a layer list comparable ("sha256:" prefixes removed, lower case, first line only).
func NormLayers(out string) string {
	out = strings.ToLower(strings.TrimSpace(out))
	if i := strings.Index(out, "\n"); i >= 0 {
		out = out[:i]
	}
	return strings.ReplaceAll(out, "sha256:", "")
}

// JoinLayers turns rootfs.diff_ids into the form `docker image inspect --format '{{range .RootFS.Layers}}{{.}},{{end}}'` prints, normalised.
func JoinLayers(layers []string) string {
	if len(layers) == 0 {
		return ""
	}
	return NormLayers(strings.Join(layers, ",") + ",")
}

// Image is the identity of one image: what a runtime would report for it.
type Image struct {
	ConfigID string   // the configuration digest, normalised: the image ID on the classic Docker store and on Podman
	Layers   []string // rootfs.diff_ids
}

// Kind says why a check failed; callers that need both languages map it (internal/api), others use Error().
type Kind int

const (
	KindArchiveUnreadable Kind = iota + 1 // the archive could not be read (Cause)
	KindNoManifest                        // no manifest.json
	KindBadManifest                       // manifest.json unreadable (Cause)
	KindNotContained                      // the archive does not hold Ref (Holds lists what it holds)
	KindNoConfig                          // the archive names no configuration file
	KindLoadedUnreadable                  // the ID of the image on the host could not be read
	KindArchiveNoID                       // the archive has no usable ID
	KindMismatch                          // the image on the host is not the image of the archive
	KindNotLocked                         // the image on the host is not the image deploy/images.lock names (Locked.Check)
	KindLockNoIdentity                    // the lock row has no configuration digest for this architecture
)

// Error is a failed identity check.
type Error struct {
	Kind      Kind
	Ref       string
	Holds     []string
	Want, Got string // normalised IDs (mismatch)
	Cause     error
}

func (e *Error) Error() string {
	switch e.Kind {
	case KindArchiveUnreadable:
		return fmt.Sprintf("the image archive could not be read: %v", e.Cause)
	case KindNoManifest:
		return "the image archive has no manifest.json"
	case KindBadManifest:
		return fmt.Sprintf("the manifest.json of the image archive could not be read: %v", e.Cause)
	case KindNotContained:
		return fmt.Sprintf("the image archive does not contain %s (it holds: %s)", e.Ref, strings.Join(e.Holds, ", "))
	case KindNoConfig:
		return "the image archive names no configuration file"
	case KindLoadedUnreadable:
		return "the ID of the loaded image could not be read"
	case KindArchiveNoID:
		return "the ID of the image in the archive could not be read"
	case KindMismatch:
		return fmt.Sprintf("the loaded image is not the image of the archive (archive %.19s, host %.19s)", e.Want, e.Got)
	case KindNotLocked:
		return fmt.Sprintf("the image on the host is not the image of the release lock (lock %.19s, host %.19s)", e.Want, e.Got)
	case KindLockNoIdentity:
		return "the release lock has no image for this architecture"
	}
	return "image identity check failed"
}

func (e *Error) Unwrap() error { return e.Cause }

// Matches: the image on the host (gotID from `{{.Id}}`, gotLayers from `{{range .RootFS.Layers}}`, both as read, normalised here) is the image a:
// the IDs are equal, or (Docker on the containerd image store reports the manifest digest where everyone else reports the configuration digest) the
// layer list is the same non-empty one.
func Matches(a Image, gotID, gotLayers string) error {
	gotID, gotLayers = NormID(gotID), NormLayers(gotLayers)
	a.ConfigID = NormID(a.ConfigID)
	switch {
	case gotID == "":
		return &Error{Kind: KindLoadedUnreadable}
	case a.ConfigID == "":
		return &Error{Kind: KindArchiveNoID}
	case gotID == a.ConfigID:
		return nil
	case gotLayers != "" && len(a.Layers) > 0 && gotLayers == JoinLayers(a.Layers):
		return nil
	}
	return &Error{Kind: KindMismatch, Want: a.ConfigID, Got: gotID}
}

// SameImage compares two images as two hosts (or one host at two times) report them: the IDs are equal, or (Docker on the containerd image store reports the
// manifest digest where everyone else reports the configuration digest) the layer lists are equal and not empty. Unreadable (empty) IDs are never the same.
func SameImage(wantID, wantLayers, gotID, gotLayers string) bool {
	wantID, gotID = NormID(wantID), NormID(gotID)
	if wantID == "" || gotID == "" {
		return false
	}
	if wantID == gotID {
		return true
	}
	wl := NormLayers(wantLayers)
	return wl != "" && wl == NormLayers(gotLayers)
}

// RefKey: a reference without the registry prefix the runtimes add ("docker.io/", "localhost/").
func RefKey(ref string) string {
	r := strings.ToLower(strings.TrimSpace(ref))
	for _, p := range []string{"docker.io/", "localhost/"} {
		r = strings.TrimPrefix(r, p)
	}
	return r
}

// SameRef: two references name the same image (a tag matches with or without the registry prefix Podman adds).
func SameRef(a, b string) bool {
	na, nb := RefKey(a), RefKey(b)
	return na == nb || strings.HasSuffix(na, "/"+nb) || strings.HasSuffix(nb, "/"+na)
}

// ---- reading an archive ----

const (
	smallFileMax  = 1 << 20  // a configuration or manifest file is far smaller
	smallFilesMax = 256      // entries kept
	smallTotalMax = 16 << 20 // bytes kept
)

// Facts is what an archive says about itself: manifest.json (tags and configuration file) and the small JSON files (the image configurations; layers are
// skipped).
type Facts struct {
	pw    *io.PipeWriter
	done  chan struct{}
	mu    sync.Mutex
	small map[string][]byte
	err   error
}

func newFacts() *Facts { return &Facts{small: map[string][]byte{}} }

// ReadFile reads the facts of an archive file (plain or gzipped tar) without loading it.
func ReadFile(file string) (*Facts, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fa := newFacts()
	var magic [2]byte
	if n, _ := io.ReadFull(f, magic[:]); n == 2 && !(magic[0] == 0x1f && magic[1] == 0x8b) {
		// a plain tar: read it from the file itself, so that the tar reader can seek over the layers instead of reading gigabytes
		if _, err := f.Seek(0, io.SeekStart); err == nil {
			fa.parseTar(f)
			return fa, nil
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	fa.parse(f)
	return fa, nil
}

// Sniff returns a reader that yields r unchanged and collects the facts of the archive while it is read (a stream is read once); Finish ends the collection.
func Sniff(r io.Reader) (io.Reader, *Facts) {
	pr, pw := io.Pipe()
	f := newFacts()
	f.pw, f.done = pw, make(chan struct{})
	go func() {
		defer close(f.done)
		f.parse(pr)
		_, _ = io.Copy(io.Discard, pr) // keep draining: the producer must never block on us
	}()
	return &tee{r: r, w: pw}, f
}

// Finish ends the collection (whatever the consumer did with the stream) and waits for the parser. Only for Facts made by Sniff.
func (f *Facts) Finish() {
	if f.pw == nil {
		return
	}
	_ = f.pw.Close()
	<-f.done
}

// tee copies what it reads into the pipe; a failing pipe write never fails the stream.
type tee struct {
	r io.Reader
	w *io.PipeWriter
}

func (t *tee) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		_, _ = t.w.Write(p[:n])
	}
	if err != nil {
		t.w.CloseWithError(err)
	}
	return n, err
}

func (f *Facts) parse(r io.Reader) {
	var src io.Reader
	br := &peekReader{r: r}
	if b, _ := br.peek(2); len(b) == 2 && b[0] == 0x1f && b[1] == 0x8b { // `docker save | gzip` is accepted by `docker load`
		gz, err := gzip.NewReader(br)
		if err != nil {
			f.setErr(err)
			return
		}
		src = gz
	} else {
		src = br
	}
	f.parseTar(src)
}

func (f *Facts) parseTar(src io.Reader) {
	tr := tar.NewReader(src)
	total := 0
	for {
		h, err := tr.Next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				f.setErr(err)
			}
			return
		}
		name := strings.TrimPrefix(path.Clean(h.Name), "./")
		small := h.Typeflag == tar.TypeReg && h.Size <= smallFileMax && (name == "manifest.json" || strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "blobs/sha256/"))
		if !small || len(f.small) >= smallFilesMax || total+int(h.Size) > smallTotalMax {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			f.setErr(err)
			return
		}
		total += len(b)
		f.mu.Lock()
		f.small[name] = b
		f.mu.Unlock()
	}
}

func (f *Facts) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

// Image finds the image with the reference ref in manifest.json (a tag matches with or without the registry prefix Podman adds: "localhost/", "docker.io/").
func (f *Facts) Image(ref string) (Image, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.small["manifest.json"]
	if !ok {
		if f.err != nil {
			return Image{}, &Error{Kind: KindArchiveUnreadable, Cause: f.err}
		}
		return Image{}, &Error{Kind: KindNoManifest}
	}
	var entries []struct {
		Config   string
		RepoTags []string
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return Image{}, &Error{Kind: KindBadManifest, Cause: err}
	}
	var tags []string
	for _, e := range entries {
		for _, t := range e.RepoTags {
			tags = append(tags, t)
			if SameRef(t, ref) {
				return f.describe(e.Config)
			}
		}
	}
	return Image{}, &Error{Kind: KindNotContained, Ref: ref, Holds: tags}
}

// Sole is the image of an archive that holds exactly one image, whatever its tag (the infrastructure image archives are made that way); an archive with several
// images or none is an error.
func (f *Facts) Sole() (Image, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.small["manifest.json"]
	if !ok {
		if f.err != nil {
			return Image{}, &Error{Kind: KindArchiveUnreadable, Cause: f.err}
		}
		return Image{}, &Error{Kind: KindNoManifest}
	}
	var entries []struct{ Config string }
	if err := json.Unmarshal(raw, &entries); err != nil {
		return Image{}, &Error{Kind: KindBadManifest, Cause: err}
	}
	if len(entries) != 1 {
		return Image{}, &Error{Kind: KindBadManifest, Cause: fmt.Errorf("the archive holds %d images (must be 1)", len(entries))}
	}
	return f.describe(entries[0].Config)
}

func (f *Facts) describe(configPath string) (Image, error) {
	id := NormID(strings.TrimSuffix(path.Base(configPath), ".json"))
	if id == "" {
		return Image{}, &Error{Kind: KindNoConfig}
	}
	out := Image{ConfigID: id}
	if cfg, ok := f.small[strings.TrimPrefix(path.Clean(configPath), "./")]; ok {
		var c struct {
			Rootfs struct {
				DiffIDs []string `json:"diff_ids"`
			} `json:"rootfs"`
		}
		if json.Unmarshal(cfg, &c) == nil {
			for _, d := range c.Rootfs.DiffIDs {
				out.Layers = append(out.Layers, NormID(d))
			}
		}
	}
	return out, nil
}

// peekReader lets parse look at the first bytes of the stream without losing them.
type peekReader struct {
	r   io.Reader
	buf []byte
}

func (p *peekReader) peek(n int) ([]byte, error) {
	for len(p.buf) < n {
		b := make([]byte, n-len(p.buf))
		m, err := p.r.Read(b)
		p.buf = append(p.buf, b[:m]...)
		if err != nil {
			return p.buf, err
		}
	}
	return p.buf[:n], nil
}

func (p *peekReader) Read(b []byte) (int, error) {
	if len(p.buf) > 0 {
		n := copy(b, p.buf)
		p.buf = p.buf[n:]
		return n, nil
	}
	return p.r.Read(b)
}
