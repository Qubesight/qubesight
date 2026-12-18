// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"archive/tar"
	"bytes"
	"strings"
	"testing"
)

const sampleCompose = `# comment
services:
  postgres:
    image: postgres:16-alpine
  clickhouse:
    image: clickhouse/clickhouse-server:24.3   # pinned
    restart: unless-stopped
    environment:
      image: not-this
  worker:
    image: ${WORKER_IMAGE:-qubesight/worker:2.0.0}
volumes:
  image: nope
`

func TestComposeImageEditIsSurgical(t *testing.T) {
	ref, err := ComposeServiceImage(sampleCompose, "clickhouse")
	if err != nil || ref != "clickhouse/clickhouse-server:24.3" {
		t.Fatalf("%q %v", ref, err)
	}
	out, old, err := SetComposeServiceImage(sampleCompose, "clickhouse", ClickHouseTargetRef)
	if err != nil || old != "clickhouse/clickhouse-server:24.3" {
		t.Fatalf("%q %v", old, err)
	}
	want := strings.Replace(sampleCompose, "clickhouse/clickhouse-server:24.3   # pinned", "qubesight/log-db:26.8.65.19-qs1   # pinned", 1)
	if out != want {
		t.Fatalf("only the image line may change:\n%s", out)
	}
	if _, err := ComposeServiceImage(sampleCompose, "worker"); err != ErrImageNotLiteral {
		t.Fatalf("a ${VAR} image is not edited: %v", err)
	}
	if _, err := ComposeServiceImage(sampleCompose, "absent"); err != ErrImageNotLiteral {
		t.Fatal("missing service")
	}
	if _, _, err := SetComposeServiceImage(sampleCompose, "clickhouse", "bad ref; rm"); err == nil {
		t.Fatal("reference is validated")
	}
	if ref, _ := ComposeServiceImage(sampleCompose, "postgres"); ref != "postgres:16-alpine" {
		t.Fatalf("a neighbour service must not be confused: %q", ref)
	}
}

func tarWith(files map[string]string) *bytes.Reader {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for n, c := range files {
		_ = w.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c))})
		_, _ = w.Write([]byte(c))
	}
	_ = w.Close()
	return bytes.NewReader(b.Bytes())
}

func TestReadTarImageID(t *testing.T) {
	id := strings.Repeat("ab", 32)
	got, err := readTarImageID(tarWith(map[string]string{"manifest.json": `[{"Config":"` + id + `.json","RepoTags":["x:1"],"Layers":[]}]`}))
	if err != nil || got != "sha256:"+id {
		t.Fatalf("%q %v", got, err)
	}
	got, err = readTarImageID(tarWith(map[string]string{"manifest.json": `[{"Config":"blobs/sha256/` + id + `"}]`}))
	if err != nil || got != "sha256:"+id {
		t.Fatalf("%q %v", got, err)
	}
	for name, files := range map[string]map[string]string{
		"two images":  {"manifest.json": `[{"Config":"` + id + `.json"},{"Config":"` + id + `.json"}]`},
		"no manifest": {"x": "y"},
		"oci index":   {"index.json": `{}`},
		"odd config":  {"manifest.json": `[{"Config":"abc.json"}]`},
	} {
		if _, err := readTarImageID(tarWith(files)); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
}

func TestHostFacts(t *testing.T) {
	if has, known := HasAVX2("processor : 0\nflags\t\t: fpu sse4_2 avx avx2 bmi2\n"); !has || !known {
		t.Fatal("avx2 present")
	}
	if has, known := HasAVX2("flags : fpu sse4_2 avx\n"); has || !known {
		t.Fatal("avx2 absent but known")
	}
	if _, known := HasAVX2("model name : x"); known {
		t.Fatal("no flags line = unknown (arm64 reports Features; AVX2 is irrelevant there)")
	}
	if has, known := HasAVX2("Features : fp asimd"); has || known {
		t.Fatal("arm64 is not judged")
	}
	tot, free, ok := ParseDF("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda1 1000 400 600 40% /data\n")
	if !ok || tot != 1000<<10 || free != 600<<10 {
		t.Fatalf("%d %d %v", tot, free, ok)
	}
	if _, _, ok := ParseDF("garbage"); ok {
		t.Fatal("garbage")
	}
}
