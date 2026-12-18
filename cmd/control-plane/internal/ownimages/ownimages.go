// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package ownimages is the signed record of the infrastructure images QubeSight builds itself (MinIO "...-qs4", Patroni, keepalived): name -> image ID (configuration
// digest) and layer list, as the release build wrote them from the images it actually built.
//
// Third-party images have a fixed, reviewed identity in deploy/images.lock, compiled into the product. The own-built images cannot: their builds are not bit-reproducible
// (`apk upgrade` runs at build time), so the identity exists only after the release build has produced the image. The release writes it down here, signs the record
// with the release key and ships it with the signed patch (payload/own-images.json + .sig, listed in the signed manifest, ignored by an update service that does not know it) and
// with the offline package (release/own-images.json + .sig). The update service verifies it against the embedded release keys when it installs a patch or finds it in the
// installation, and the control plane uses it as the FIRST source of the expected identity of such an image. A release without a record (an older one) changes nothing.
//
// The signature covers the record bytes with a purpose prefix of its own, so it can never be taken for a patch manifest, an installation checksum or a licence.
package ownimages

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/qubesight/control-plane/internal/patch"
)

const (
	Schema = 1
	// Names of the record and its signature, in a patch payload (PayloadDir), in an installation (ReleaseDir) and in the update service's state.
	RecordFile = "own-images.json"
	SigFile    = "own-images.json.sig"
	PayloadDir = "payload/"
	ReleaseDir = "release"

	signingContext = "qubesight-own-images-v1\n"
	maxRecord      = 256 << 10
	maxSig         = 8 << 10
)

var (
	idRe    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	refRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,100}:[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	relRe   = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
	errForm = errors.New("own-images record: malformed")
	// ErrUntrusted: the signature does not verify against a key of the trust store. ErrUnsigned: there is no signature.
	ErrUntrusted = errors.New("own-images record: signature does not verify against a trusted release key")
	ErrUnsigned  = errors.New("own-images record: not signed")
)

// Image is one own-built image of the release.
type Image struct {
	Ref    string   `json:"ref"`    // the name the compose files and the update flows use, e.g. qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4
	ID     string   `json:"id"`     // image ID: "sha256:" + configuration digest (what Podman and the classic Docker store report)
	Layers []string `json:"layers"` // rootfs.diff_ids ("sha256:...", in order): what a Docker host on the containerd image store is compared by
}

// Record is the signed document.
type Record struct {
	Schema  int     `json:"schema"`
	Release string  `json:"release"` // MAJOR.MINOR.PATCH
	Arch    string  `json:"arch"`    // amd64 | arm64
	Commit  string  `json:"commit,omitempty"`
	Images  []Image `json:"images"`
}

// Parse decodes and validates a record (unknown fields are refused: a signed record is read exactly as it was written).
func Parse(raw []byte) (*Record, error) {
	if len(raw) == 0 || len(raw) > maxRecord {
		return nil, fmt.Errorf("%w: size %d", errForm, len(raw))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var r Record
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("%w: %v", errForm, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data", errForm)
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

// Validate checks the structure.
func (r *Record) Validate() error {
	bad := func(f string, a ...any) error { return fmt.Errorf("%w: %s", errForm, fmt.Sprintf(f, a...)) }
	if r.Schema != Schema {
		return bad("schema %d (this build reads %d)", r.Schema, Schema)
	}
	if !relRe.MatchString(r.Release) {
		return bad("release %q", r.Release)
	}
	if r.Arch != "amd64" && r.Arch != "arm64" {
		return bad("arch %q", r.Arch)
	}
	if len(r.Images) == 0 || len(r.Images) > 32 {
		return bad("1..32 images are required")
	}
	seen := map[string]bool{}
	for _, im := range r.Images {
		if !refRe.MatchString(im.Ref) {
			return bad("image ref %q", im.Ref)
		}
		k := refKey(im.Ref)
		if seen[k] {
			return bad("image %s listed twice", im.Ref)
		}
		seen[k] = true
		if !idRe.MatchString(im.ID) {
			return bad("image %s: id must be sha256:<64 hex>", im.Ref)
		}
		if len(im.Layers) == 0 || len(im.Layers) > 256 {
			return bad("image %s: 1..256 layers are required", im.Ref)
		}
		for _, l := range im.Layers {
			if !idRe.MatchString(l) {
				return bad("image %s: layer %q", im.Ref, l)
			}
		}
	}
	return nil
}

// Marshal is the canonical form that is signed: images sorted by ref, indented JSON, final newline.
func (r *Record) Marshal() ([]byte, error) {
	cp := *r
	cp.Images = append([]Image(nil), r.Images...)
	sort.Slice(cp.Images, func(i, j int) bool { return cp.Images[i].Ref < cp.Images[j].Ref })
	if err := cp.Validate(); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(&cp, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func refKey(ref string) string {
	r := strings.ToLower(strings.TrimSpace(ref))
	for _, p := range []string{"docker.io/library/", "docker.io/", "localhost/"} {
		r = strings.TrimPrefix(r, p)
	}
	return r
}

// RefKey is the form of an image name two names are compared in (lower case, no docker.io/ or localhost/ prefix).
func RefKey(ref string) string { return refKey(ref) }

// ValidRef says whether ref is a well-formed image reference of a record.
func ValidRef(ref string) bool { return refRe.MatchString(ref) }

// Lookup finds an image by name (a leading docker.io/ or localhost/ does not matter).
func (r *Record) Lookup(ref string) (Image, bool) {
	if r == nil {
		return Image{}, false
	}
	k := refKey(ref)
	for _, im := range r.Images {
		if refKey(im.Ref) == k {
			return im, true
		}
	}
	return Image{}, false
}

// LayerString is the layer list in the form `docker image inspect --format '{{range .RootFS.Layers}}{{.}},{{end}}'` prints, normalised ("a,b,").
func (im Image) LayerString() string {
	if len(im.Layers) == 0 {
		return ""
	}
	return strings.ReplaceAll(strings.ToLower(strings.Join(im.Layers, ","))+",", "sha256:", "")
}

type sigDoc struct {
	Algorithm string `json:"algorithm"`
	KeyID     string `json:"key_id"`
	Signature string `json:"signature"`
}

func message(record []byte) []byte {
	return append([]byte(signingContext), record...)
}

// Sign produces the detached signature document of the exact record bytes.
func Sign(priv ed25519.PrivateKey, record []byte) ([]byte, error) {
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("invalid private key")
	}
	return json.MarshalIndent(sigDoc{Algorithm: "ed25519", KeyID: patch.KeyID(pub), Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, message(record)))}, "", "  ")
}

// Verify checks the signature of the exact record bytes against the trust store (revoked keys are refused by the store) and returns the parsed record.
func Verify(trust *patch.TrustStore, record, sig []byte) (*Record, error) {
	if len(sig) == 0 {
		return nil, ErrUnsigned
	}
	if len(sig) > maxSig {
		return nil, ErrUntrusted
	}
	var d sigDoc
	if err := json.Unmarshal(sig, &d); err != nil || d.Algorithm != "ed25519" {
		return nil, fmt.Errorf("%w: signature file", errForm)
	}
	raw, err := base64.StdEncoding.DecodeString(d.Signature)
	if err != nil || len(raw) != ed25519.SignatureSize || trust == nil {
		return nil, ErrUntrusted
	}
	if _, err := trust.Verify(d.KeyID, message(record), raw); err != nil {
		return nil, ErrUntrusted
	}
	return Parse(record)
}

// Newer says whether record a is the record to use instead of b: the later release wins; the same release keeps b (the one already in use).
func Newer(a, b *Record) bool {
	if b == nil {
		return a != nil
	}
	return a != nil && patch.CompareVersions(a.Release, b.Release) > 0
}

// ---- files ----

// Save writes a verified record and its signature into dir (0700 dir, 0600 files; the sig first, the record last, each through a rename).
func Save(dir string, record, sig []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		b    []byte
	}{{SigFile, sig}, {RecordFile, record}} {
		tmp, err := os.CreateTemp(dir, ".own-images-*")
		if err != nil {
			return err
		}
		_, werr := tmp.Write(f.b)
		cerr := tmp.Close()
		if werr != nil || cerr != nil {
			_ = os.Remove(tmp.Name())
			return errors.Join(werr, cerr)
		}
		_ = os.Chmod(tmp.Name(), 0o600)
		if err := os.Rename(tmp.Name(), filepath.Join(dir, f.name)); err != nil {
			_ = os.Remove(tmp.Name())
			return err
		}
	}
	return nil
}

// Load reads the record and signature in dir and verifies them; the raw bytes are returned too (what a caller stores or serves).
func Load(dir string, trust *patch.TrustStore) (rec *Record, record, sig []byte, err error) {
	if record, err = readLimited(filepath.Join(dir, RecordFile), maxRecord); err != nil {
		return nil, nil, nil, err
	}
	if sig, err = readLimited(filepath.Join(dir, SigFile), maxSig); err != nil {
		return nil, nil, nil, ErrUnsigned
	}
	rec, err = Verify(trust, record, sig)
	if err != nil {
		return nil, nil, nil, err
	}
	return rec, record, sig, nil
}

func readLimited(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", errForm, filepath.Base(path), max)
	}
	return b, nil
}

// Best loads the records of several directories and returns the newest one that verifies (an unreadable or unverifiable one is skipped, never used).
func Best(trust *patch.TrustStore, dirs ...string) (rec *Record, record, sig []byte) {
	for _, d := range dirs {
		r, rb, sb, err := Load(d, trust)
		if err != nil {
			continue
		}
		if Newer(r, rec) {
			rec, record, sig = r, rb, sb
		}
	}
	return rec, record, sig
}
