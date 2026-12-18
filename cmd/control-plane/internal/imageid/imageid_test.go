// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package imageid

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archive(_ testing.TB, files map[string]string, order ...string) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, n := range order {
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(files[n])), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(files[n]))
	}
	_ = tw.Close()
	return buf.Bytes()
}

const idA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func docker(tag string) []byte {
	return archive(nil, map[string]string{
		"big/layer.tar": strings.Repeat("x", 5000),
		idA + ".json":   `{"rootfs":{"diff_ids":["sha256:L1","sha256:L2"]}}`,
		"manifest.json": `[{"Config":"` + idA + `.json","RepoTags":["` + tag + `"]}]`,
	}, "big/layer.tar", idA+".json", "manifest.json")
}

func TestNormalise(t *testing.T) {
	if NormID(" SHA256:ABC\nxyz") != "abc" || NormID("abc") != "abc" || NormID("") != "" {
		t.Fatal("NormID")
	}
	if NormLayers("sha256:A,sha256:B,\nignored") != "a,b," || JoinLayers([]string{"A", "sha256:b"}) != "a,b," || JoinLayers(nil) != "" {
		t.Fatal("layers")
	}
	if !SameRef("localhost/qubesight/minio:qs4", "docker.io/qubesight/minio:qs4") || SameRef("a/b:1", "a/b:2") {
		t.Fatal("SameRef")
	}
}

func TestMatches(t *testing.T) {
	a := Image{ConfigID: idA, Layers: []string{"L1", "l2"}}
	if err := Matches(a, "sha256:"+idA, ""); err != nil {
		t.Fatal(err)
	}
	if err := Matches(a, "other", "sha256:l1,sha256:l2,"); err != nil {
		t.Fatalf("containerd store: %v", err)
	}
	for _, c := range []struct {
		id, layers string
		kind       Kind
	}{{"other", "", KindMismatch}, {"other", "l1,l9,", KindMismatch}, {"", "l1,l2,", KindLoadedUnreadable}} {
		var e *Error
		if err := Matches(a, c.id, c.layers); !errors.As(err, &e) || e.Kind != c.kind {
			t.Errorf("%+v: %v", c, err)
		}
	}
	var e *Error
	if err := Matches(Image{}, idA, ""); !errors.As(err, &e) || e.Kind != KindArchiveNoID {
		t.Errorf("no archive ID: %v", err)
	}
	if err := Matches(Image{ConfigID: idA}, "other", "l1,"); err == nil {
		t.Error("an archive without layers must not accept a layer match")
	}
}

func TestReadFilePlainGzipAndFailures(t *testing.T) {
	dir := t.TempDir()
	plain := docker("docker.io/qubesight/minio:qs4")
	write := func(n string, b []byte) string {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	_, _ = zw.Write(plain)
	_ = zw.Close()
	for name, p := range map[string]string{"plain": write("a.tar", plain), "gzip": write("b.tgz", z.Bytes())} {
		f, err := ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		img, err := f.Image("localhost/qubesight/minio:qs4")
		if err != nil || img.ConfigID != idA || strings.Join(img.Layers, ",") != "l1,l2" {
			t.Fatalf("%s: %+v %v", name, img, err)
		}
	}
	f, _ := ReadFile(write("c.tar", plain))
	var e *Error
	if _, err := f.Image("other/image:1"); !errors.As(err, &e) || e.Kind != KindNotContained || !strings.Contains(err.Error(), "it holds: docker.io/qubesight/minio:qs4") {
		t.Fatalf("other image: %v", err)
	}
	f, _ = ReadFile(write("d.tar", archive(t, map[string]string{"x": "y"}, "x")))
	if _, err := f.Image("a:b"); !errors.As(err, &e) || e.Kind != KindNoManifest {
		t.Fatalf("no manifest: %v", err)
	}
	f, _ = ReadFile(write("e.tar", []byte("not a tar archive")))
	if _, err := f.Image("a:b"); err == nil {
		t.Fatal("garbage must not give an identity")
	}
	if _, err := ReadFile(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("absent file")
	}
}

func TestSniffPassesTheStreamUnchanged(t *testing.T) {
	data := docker("qubesight/minio:qs4")
	r, f := Sniff(bytes.NewReader(data))
	got, err := io.ReadAll(r)
	f.Finish()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("the stream was altered")
	}
	if img, err := f.Image("docker.io/qubesight/minio:qs4"); err != nil || img.ConfigID != idA {
		t.Fatalf("%+v %v", img, err)
	}
}

func TestSameImage(t *testing.T) {
	for _, c := range []struct {
		wid, wl, gid, gl string
		want             bool
	}{
		{"sha256:" + idA, "", idA, "", true},
		{"a", "l1,l2,", "b", "sha256:l1,sha256:l2,", true}, // containerd store
		{"a", "l1,l2,", "b", "l1,l9,", false},
		{"a", "", "b", "", false}, // no layers on either side: different IDs are different images
		{"", "l1,", "b", "l1,", false},
		{"a", "l1,", "", "l1,", false},
	} {
		if got := SameImage(c.wid, c.wl, c.gid, c.gl); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}

func TestSoleImageOfAnArchive(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "one.tar")
	if err := os.WriteFile(p, docker("clickhouse/clickhouse-server:26.8"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	img, err := f.Sole()
	if err != nil || img.ConfigID != idA || JoinLayers(img.Layers) != "l1,l2," {
		t.Fatalf("sole: %+v %v", img, err)
	}
	two := archive(nil, map[string]string{
		"manifest.json": `[{"Config":"a.json","RepoTags":["a:1"]},{"Config":"b.json","RepoTags":["b:1"]}]`,
	}, "manifest.json")
	p2 := filepath.Join(dir, "two.tar")
	if err := os.WriteFile(p2, two, 0o644); err != nil {
		t.Fatal(err)
	}
	f2, _ := ReadFile(p2)
	var ie *Error
	if _, err := f2.Sole(); !errors.As(err, &ie) || ie.Kind != KindBadManifest {
		t.Fatalf("two images must be refused: %v", err)
	}
	p3 := filepath.Join(dir, "none.tar")
	_ = os.WriteFile(p3, archive(nil, map[string]string{"x": "y"}, "x"), 0o644)
	f3, _ := ReadFile(p3)
	if _, err := f3.Sole(); !errors.As(err, &ie) || ie.Kind != KindNoManifest {
		t.Fatalf("no manifest: %v", err)
	}
}
