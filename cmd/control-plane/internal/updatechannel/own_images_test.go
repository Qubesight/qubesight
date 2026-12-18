// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updatechannel

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

const minioRef = "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4"

func ownEntry(ver, arch, ref, file string) OwnImage {
	return OwnImage{Ref: ref, Arch: arch, Path: OwnImagesDir(ver, arch) + "/" + file, SHA256: strings.Repeat("b", 64), Size: 1234}
}

// A 2.0.140 client decodes the channel manifest into its own types without strict field checking; the new field must be invisible to it, and what it reads must be unchanged.
// legacyRelease is a copy of Release as 2.0.140 has it (no OwnImages).
type legacyRelease struct {
	Version    string     `json:"version"`
	Title      string     `json:"title,omitempty"`
	Notes      string     `json:"notes,omitempty"`
	ReleasedAt string     `json:"released_at"`
	Artifacts  []Artifact `json:"artifacts"`
	Deltas     []Artifact `json:"deltas,omitempty"`
}

type legacyManifest struct {
	Format       string          `json:"format"`
	Channel      string          `json:"channel"`
	Sequence     int64           `json:"sequence"`
	DownloadAuth string          `json:"download_auth,omitempty"`
	Releases     []legacyRelease `json:"releases"`
}

func TestOwnImagesAreInvisibleToA2140Client(t *testing.T) {
	m := sampleManifest()
	if err := m.SetOwnImages("2.1.0", "amd64", []OwnImage{ownEntry("2.1.0", "amd64", minioRef, "qubesight_minio.tar.gz")}); err != nil {
		t.Fatal(err)
	}
	raw := encode(t, m)
	if !strings.Contains(string(raw), `"own_images"`) {
		t.Fatal("the field is not written")
	}
	// the 2.0.140 reader: non-strict decode, same content
	var old legacyManifest
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if err := dec.Decode(&old); err != nil {
		t.Fatalf("a 2.0.140 client cannot read a manifest with own_images: %v", err)
	}
	var without legacyManifest
	if err := json.Unmarshal(encode(t, sampleManifest()), &without); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(old, without) {
		t.Fatalf("what a 2.0.140 client reads changed:\n%+v\n%+v", old, without)
	}
	// the current parser accepts it too, and a manifest without the field parses to no own images
	if _, err := Parse(raw); err != nil {
		t.Fatal(err)
	}
	plain, err := Parse(encode(t, sampleManifest()))
	if err != nil || len(plain.Releases[0].OwnImages) != 0 {
		t.Fatalf("a 2.0.140-shaped manifest: %v %+v", err, plain)
	}
	if strings.Contains(string(encode(t, sampleManifest())), "own_images") {
		t.Fatal("a release without own images must not carry the field")
	}
}

func TestOwnImagesValidation(t *testing.T) {
	good := ownEntry("2.1.0", "amd64", minioRef, "m.tar.gz")
	cases := map[string]func(o *OwnImage){
		"path of another release":  func(o *OwnImage) { o.Path = OwnImagesDir("2.0.5", "amd64") + "/m.tar.gz" },
		"path of another arch":     func(o *OwnImage) { o.Path = OwnImagesDir("2.1.0", "arm64") + "/m.tar.gz" },
		"path with ..":             func(o *OwnImage) { o.Path = OwnImagesDir("2.1.0", "amd64") + "/../../x" },
		"path outside patches":     func(o *OwnImage) { o.Path = "own-images/m.tar.gz" },
		"bad sha":                  func(o *OwnImage) { o.SHA256 = "xyz" },
		"zero size":                func(o *OwnImage) { o.Size = 0 },
		"bad arch":                 func(o *OwnImage) { o.Arch = "mips" },
		"bad ref":                  func(o *OwnImage) { o.Ref = "Not A Ref" },
		"path of the full package": func(o *OwnImage) { o.Path = "patches/2.1.0/full-amd64.qspatch" },
	}
	for name, mut := range cases {
		m := sampleManifest()
		o := good
		mut(&o)
		m.Releases[0].OwnImages = []OwnImage{o}
		if _, err := Parse(encode(t, m)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	m := sampleManifest()
	m.Releases[0].OwnImages = []OwnImage{good, good}
	if _, err := Parse(encode(t, m)); err == nil {
		t.Error("the same archive listed twice was accepted")
	}
	m = sampleManifest()
	dup := good
	dup.Path = OwnImagesDir("2.1.0", "amd64") + "/other.tar.gz"
	m.Releases[0].OwnImages = []OwnImage{good, dup}
	if _, err := Parse(encode(t, m)); err == nil {
		t.Error("the same image listed twice for one architecture was accepted")
	}
	m = sampleManifest()
	m.Releases[0].OwnImages = []OwnImage{good}
	got, err := Parse(encode(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if oi, ok := got.Releases[0].OwnImage("docker.io/"+minioRef, "amd64"); !ok || oi.Path != good.Path {
		t.Fatalf("lookup (a docker.io/ prefix does not matter): %+v %v", oi, ok)
	}
	if _, ok := got.Releases[0].OwnImage(minioRef, "arm64"); ok {
		t.Fatal("an amd64 archive was offered for arm64")
	}
}

func TestSetOwnImagesKeepsTheOtherArchitecture(t *testing.T) {
	m := sampleManifest()
	if err := m.SetOwnImages("2.1.0", "amd64", []OwnImage{ownEntry("2.1.0", "amd64", minioRef, "a.tar.gz")}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetOwnImages("2.1.0", "arm64", []OwnImage{ownEntry("2.1.0", "arm64", minioRef, "b.tar.gz")}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetOwnImages("2.1.0", "amd64", []OwnImage{ownEntry("2.1.0", "amd64", minioRef, "c.tar.gz")}); err != nil {
		t.Fatal(err)
	}
	if n := len(m.Releases[0].OwnImages); n != 2 {
		t.Fatalf("%d entries: %+v", n, m.Releases[0].OwnImages)
	}
	if oi, _ := m.Releases[0].OwnImage(minioRef, "amd64"); !strings.HasSuffix(oi.Path, "/c.tar.gz") {
		t.Fatalf("not replaced: %+v", oi)
	}
	if err := m.SetOwnImages("9.9.9", "amd64", nil); err == nil {
		t.Fatal("a release that is not in the channel accepted archives")
	}
}

func TestCheckOwnImages(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	ts := patch.NewTrustStore()
	ts.Add("t", pub)
	layer := "sha256:" + strings.Repeat("c", 64)
	id := "sha256:" + strings.Repeat("d", 64)
	rec := ownimages.Record{Schema: ownimages.Schema, Release: "2.1.0", Arch: "amd64", Images: []ownimages.Image{{Ref: minioRef, ID: id, Layers: []string{layer}}}}
	raw, err := rec.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := ownimages.Sign(priv, raw)

	root := t.TempDir()
	dir := filepath.Join(root, filepath.FromSlash(OwnImagesDir("2.1.0", "amd64")))
	if err := ownimages.Save(dir, raw, sig); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "m.tar.gz")
	if err := os.WriteFile(file, []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	hash := func(string) (string, int64, error) { return strings.Repeat("b", 64), 1234, nil }
	facts := func(string, string) (OwnImageFacts, error) {
		return OwnImageFacts{ID: id, Layers: []string{layer}}, nil
	}
	build := func() *Manifest {
		m := sampleManifest()
		_ = m.SetOwnImages("2.1.0", "amd64", []OwnImage{ownEntry("2.1.0", "amd64", minioRef, "m.tar.gz")})
		return m
	}
	if err := CheckOwnImages(root, build(), ts, hash, facts); err != nil {
		t.Fatalf("a complete set: %v", err)
	}
	// no record copy: nothing to check (an older release)
	if err := CheckOwnImages(t.TempDir(), sampleManifest(), ts, hash, facts); err != nil {
		t.Fatalf("a release without a record: %v", err)
	}
	// the record names an image the manifest has no archive for
	m := sampleManifest()
	if err := CheckOwnImages(root, m, ts, hash, facts); err == nil {
		t.Fatal("a record with no archive in the manifest was accepted")
	}
	// the archive is another image
	other := func(string, string) (OwnImageFacts, error) {
		return OwnImageFacts{ID: "sha256:" + strings.Repeat("e", 64), Layers: []string{layer}}, nil
	}
	if err := CheckOwnImages(root, build(), ts, hash, other); err == nil {
		t.Fatal("an archive of another image was accepted")
	}
	wrongLayers := func(string, string) (OwnImageFacts, error) {
		return OwnImageFacts{ID: id, Layers: []string{"sha256:" + strings.Repeat("f", 64)}}, nil
	}
	if err := CheckOwnImages(root, build(), ts, hash, wrongLayers); err == nil {
		t.Fatal("an archive with other layers was accepted")
	}
	// the file is not what the manifest says
	badHash := func(string) (string, int64, error) { return strings.Repeat("0", 64), 1234, nil }
	if err := CheckOwnImages(root, build(), ts, badHash, facts); err == nil {
		t.Fatal("a changed file was accepted")
	}
	missing := func(string) (string, int64, error) { return "", 0, os.ErrNotExist }
	if err := CheckOwnImages(root, build(), ts, missing, facts); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing file: %v", err)
	}
	// a record signed by a key the store does not trust
	if err := CheckOwnImages(root, build(), patch.NewTrustStore(), hash, facts); err == nil {
		t.Fatal("a record of an untrusted key was accepted")
	}
	// the manifest lists an archive the record does not name
	m = build()
	m.Releases[0].OwnImages = append(m.Releases[0].OwnImages, ownEntry("2.1.0", "amd64", "qubesight/extra:1", "x.tar.gz"))
	if err := CheckOwnImages(root, m, ts, hash, facts); err == nil {
		t.Fatal("an archive the signed record does not name was accepted")
	}
}
