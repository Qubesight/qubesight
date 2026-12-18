// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ownimages

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/patch"
)

func hexs(c string) string { return "sha256:" + strings.Repeat(c, 64) }

func sample() *Record {
	return &Record{Schema: Schema, Release: "2.0.141", Arch: "amd64", Commit: "abc1234", Images: []Image{
		{Ref: "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4", ID: hexs("1"), Layers: []string{hexs("a"), hexs("b")}},
		{Ref: "qubesight/keepalived:2.2.8", ID: hexs("2"), Layers: []string{hexs("c")}},
	}}
}

func keys(t *testing.T) (ed25519.PrivateKey, *patch.TrustStore) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ts := patch.NewTrustStore()
	ts.Add("test-release", pub)
	return priv, ts
}

func signed(t *testing.T, r *Record) (priv ed25519.PrivateKey, ts *patch.TrustStore, rec, sig []byte) {
	t.Helper()
	priv, ts = keys(t)
	rec, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, err = Sign(priv, rec)
	if err != nil {
		t.Fatal(err)
	}
	return priv, ts, rec, sig
}

func TestRoundTripAndLookup(t *testing.T) {
	_, ts, rec, sig := signed(t, sample())
	got, err := Verify(ts, rec, sig)
	if err != nil {
		t.Fatal(err)
	}
	im, ok := got.Lookup("docker.io/qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4")
	if !ok || im.ID != hexs("1") || im.LayerString() != strings.Repeat("a", 64)+","+strings.Repeat("b", 64)+"," {
		t.Fatalf("lookup: %+v %v", im, ok)
	}
	if _, ok := got.Lookup("qubesight/patroni:4.1.6-pg16"); ok {
		t.Fatal("an image that is not in the record must not be found")
	}
	// the canonical form is sorted: keepalived before minio
	if !strings.Contains(string(rec), `"qubesight/keepalived`) || strings.Index(string(rec), "keepalived") > strings.Index(string(rec), "minio") {
		t.Fatalf("canonical order: %s", rec)
	}
}

func TestVerifyRefusals(t *testing.T) {
	priv, ts, rec, sig := signed(t, sample())
	if _, err := Verify(ts, rec, nil); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("no signature: %v", err)
	}
	tampered := []byte(strings.Replace(string(rec), strings.Repeat("1", 64), strings.Repeat("9", 64), 1))
	if _, err := Verify(ts, tampered, sig); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("tampered record must not verify: %v", err)
	}
	other, _ := keys(t)
	otherSig, _ := Sign(other, rec)
	if _, err := Verify(ts, rec, otherSig); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("a key outside the trust store: %v", err)
	}
	// a signature made for a patch manifest (another purpose prefix) never verifies as a record
	manifestSig, _ := patch.Sign(priv, rec)
	if _, err := Verify(ts, rec, manifestSig); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("a manifest signature must not verify as an own-images record: %v", err)
	}
	// a revoked key is refused
	pub := priv.Public().(ed25519.PublicKey)
	ts.Revoke(patch.KeyID(pub), "test")
	if _, err := Verify(ts, rec, sig); !errors.Is(err, ErrUntrusted) {
		t.Fatalf("revoked key: %v", err)
	}
}

func TestParseStrict(t *testing.T) {
	good, _ := sample().Marshal()
	if _, err := Parse(good); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(string) string{
		"unknown field": func(s string) string { return strings.Replace(s, `"release"`, `"extra": 1, "release"`, 1) },
		"bad id":        func(s string) string { return strings.Replace(s, strings.Repeat("1", 64), "xyz", 1) },
		"bad arch":      func(s string) string { return strings.Replace(s, `"amd64"`, `"mips"`, 1) },
		"trailing":      func(s string) string { return s + "{}" },
		"no layers":     func(s string) string { return strings.Replace(s, `"layers": [`, `"layers": [], "x": [`, 1) },
		"newer schema":  func(s string) string { return strings.Replace(s, `"schema": 1`, `"schema": 2`, 1) },
		"bad release":   func(s string) string { return strings.Replace(s, "2.0.141", "v2.0.141", 1) },
	} {
		if _, err := Parse([]byte(mut(string(good)))); err == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
	dup := sample()
	dup.Images = append(dup.Images, Image{Ref: "docker.io/qubesight/keepalived:2.2.8", ID: hexs("3"), Layers: []string{hexs("d")}})
	if _, err := dup.Marshal(); err == nil {
		t.Fatal("the same image twice must be refused")
	}
}

func TestSaveLoadBestAndNewer(t *testing.T) {
	priv, ts := keys(t)
	mk := func(release string) ([]byte, []byte) {
		r := sample()
		r.Release = release
		rec, _ := r.Marshal()
		sig, _ := Sign(priv, rec)
		return rec, sig
	}
	root := t.TempDir()
	rec1, sig1 := mk("2.0.141")
	rec2, sig2 := mk("2.0.142")
	if err := Save(filepath.Join(root, "a"), rec1, sig1); err != nil {
		t.Fatal(err)
	}
	if err := Save(filepath.Join(root, "b"), rec2, sig2); err != nil {
		t.Fatal(err)
	}
	// a directory whose record was changed after signing is skipped, never used
	rec3, sig3 := mk("2.0.143")
	if err := Save(filepath.Join(root, "c"), []byte(strings.Replace(string(rec3), strings.Repeat("1", 64), strings.Repeat("7", 64), 1)), sig3); err != nil {
		t.Fatal(err)
	}
	r, _, _ := Best(ts, filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "c"), filepath.Join(root, "missing"))
	if r == nil || r.Release != "2.0.142" {
		t.Fatalf("Best: %+v", r)
	}
	if fi, err := os.Stat(filepath.Join(root, "a", RecordFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record mode: %v %v", fi, err)
	}
	if !Newer(r, nil) || Newer(nil, r) || Newer(r, r) {
		t.Fatal("Newer")
	}
}
