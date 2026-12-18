// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"regexp"
	"strings"
	"testing"
)

func TestTargetIsLocked(t *testing.T) {
	// the lock row is the BASE of the derived server image (ClickHouseBaseRef); the derived image itself is identified by the signed record of the release
	l, ok := LockedImageFor(ClickHouseBaseRef)
	if !ok {
		t.Fatalf("%s is not in deploy/images.lock (run scripts/release/image-lock.mjs gen-go)", ClickHouseBaseRef)
	}
	if _, ok := LockedImageFor(ClickHouseTargetRef); ok {
		t.Fatalf("%s is built by QubeSight: it must not be a row of deploy/images.lock", ClickHouseTargetRef)
	}
	if !IsDerivedClickHouse(ClickHouseTargetRef) || IsDerivedClickHouse(ClickHouseBaseRef) {
		t.Fatal("IsDerivedClickHouse must tell the derived image from the vendor image")
	}
	if tv, bv := ClickHouseTargetVersion(), func() Version { v, _ := ParseImageVersion(ClickHouseBaseRef); return v }(); tv != bv {
		t.Fatalf("the derived image carries the vendor version in its tag: %v != %v", tv, bv)
	}
	re := regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	for _, v := range []string{l.Digest, l.IDAmd64, l.IDArm64} {
		if !re.MatchString(v) {
			t.Fatalf("bad digest %q", v)
		}
	}
	if v, ok := ParseVersion(l.Version); !ok || v.Line() != ClickHouseTargetVersion().Line() {
		t.Fatalf("lock version %q does not match the target line", l.Version)
	}
	if got := l.PullRef(); got != "docker.io/clickhouse/clickhouse-server@"+l.Digest {
		t.Fatalf("%s", got)
	}
	if id, err := l.ID("x86_64"); err != nil || id != l.IDAmd64 {
		t.Fatal(id, err)
	}
	if _, err := l.ID("riscv64"); err == nil {
		t.Fatal("unknown architecture must be refused")
	}
	if _, ok := LockedImageFor("docker.io/" + ClickHouseBaseRef); !ok {
		t.Fatal("hub prefix is not part of the name")
	}
}

// Every locked row carries what a containerd-store host is compared by: the per-architecture manifest digest and the layer list (the generated table and
// images.lock stay in step: node scripts/release/image-lock.mjs check).
func TestLockedImagesCarryManifestAndLayers(t *testing.T) {
	for _, l := range LockedImages {
		for _, arch := range []string{"amd64", "arm64"} {
			id, err := l.Identity(arch)
			if err != nil {
				t.Errorf("%s %s: %v", l.Ref, arch, err)
				continue
			}
			if id.ManifestDigest == "" || id.ManifestDigest == l.Digest || len(id.Layers) == 0 || id.IndexDigest != l.Digest || len(id.Repos) != 2 {
				t.Errorf("%s %s: incomplete identity %+v", l.Ref, arch, id)
			}
		}
		if _, err := l.Identity("riscv64"); err == nil {
			t.Errorf("%s: an architecture the product does not ship has an identity", l.Ref)
		}
	}
	l, _ := LockedImageFor("mysql:8.4")
	id, _ := l.Identity("amd64")
	if id.Repos[0] != "mysql" || id.Repos[1] != "docker.io/library/mysql" {
		t.Fatalf("repos %v", id.Repos)
	}
}

// Every "no image" refusal of the infrastructure set names the one command of the offline package and the exact file it loads (2.0.141).
func TestNoImageRefusalsNameTheStageCommandAndFile(t *testing.T) {
	cases := map[string]Text{
		"clickhouse":      BlockText(Block{Code: CHBlockNoImage}, true),
		"clickhouse-node": BlockText(Block{Code: CHBlockNoImage, Node: "n1"}, false),
		"vector":          VectorBlockText("n1", "no_image", ""),
		"redpanda":        RedpandaBlockText("n1", "no_image", ""),
		"minio":           MinioLocalBlockText("minio_no_image", ""),
	}
	files := map[string]string{
		"clickhouse": "qubesight_log-db_26.8.65.19-qs1.tar.gz", "clickhouse-node": "qubesight_log-db_26.8.65.19-qs1.tar.gz",
		"vector": "timberio_vector_0.64.0-alpine.tar.gz", "redpanda": "docker.redpanda.com_redpandadata_redpanda_v26.2.8.tar.gz", "minio": "qubesight_minio_RELEASE.2025-10-15T17-29-55Z-qs4.tar.gz",
	}
	for name, tx := range cases {
		for lang, s := range map[string]string{"TR": tx.TR, "EN": tx.EN} {
			if !strings.Contains(s, "./install.sh --stage-infra-images") || !strings.Contains(s, "images/"+files[name]) {
				t.Errorf("%s %s: refusal does not name the command and images/%s: %q", name, lang, files[name], s)
			}
		}
	}
	if got := OfflineArchiveName("qubesight/minio:x@y"); got != "qubesight_minio_x_y.tar.gz" {
		t.Errorf("OfflineArchiveName = %q", got)
	}
}

// A failed delivery names its cause; a plain "not there" keeps the short text.
func TestVectorBlockText_NoImageShowsTheDeliveryError(t *testing.T) {
	plain := VectorBlockText("n1", "no_image", VectorTargetRef)
	if strings.Contains(plain.EN, "Detail:") {
		t.Fatalf("the plain text must not carry a detail: %s", plain.EN)
	}
	d := VectorBlockText("n1", "no_image", "the image could not be named x: boom")
	if !strings.Contains(d.EN, "Detail: the image could not be named x: boom") || !strings.Contains(d.TR, "Ayrıntı: ") {
		t.Fatalf("EN %q TR %q", d.EN, d.TR)
	}
}

// Podman cannot resolve a short name without a terminal: every pull reference names its registry.
func TestPullNameQualifiesDockerHubReferencesOnly(t *testing.T) {
	for in, want := range map[string]string{
		"alpine:3.25.0":                                     "docker.io/library/alpine:3.25.0",
		"alpine@sha256:abc":                                 "docker.io/library/alpine@sha256:abc",
		"timberio/vector:0.64.0-alpine":                     "docker.io/timberio/vector:0.64.0-alpine",
		"clickhouse/clickhouse-keeper:26.8":                 "docker.io/clickhouse/clickhouse-keeper:26.8",
		"docker.io/library/alpine:3":                        "docker.io/library/alpine:3",
		"quay.io/coreos/etcd:v3.5.37":                       "quay.io/coreos/etcd:v3.5.37",
		"docker.redpanda.com/redpandadata/redpanda:v26.2.8": "docker.redpanda.com/redpandadata/redpanda:v26.2.8",
		"registry.local:5000/x/y:1":                         "registry.local:5000/x/y:1",
		"localhost/qubesight/x:1":                           "localhost/qubesight/x:1",
	} {
		if got := PullName(in); got != want {
			t.Errorf("PullName(%q) = %q, want %q", in, got, want)
		}
	}
	for _, ref := range []string{"alpine:3.25.0", "timberio/vector:0.64.0-alpine", "clickhouse/clickhouse-keeper:26.8.65.19", "docker.redpanda.com/redpandadata/redpanda:v26.2.8", "quay.io/coreos/etcd:v3.5.37"} {
		l, ok := LockedImageFor(ref)
		if !ok {
			t.Fatalf("%s is not in the lock", ref)
		}
		pr := l.PullRef()
		if first, _, _ := strings.Cut(pr, "/"); !strings.ContainsAny(first, ".:") || !strings.HasSuffix(pr, "@"+l.Digest) {
			t.Errorf("%s: the pull reference %q must name its registry and the locked digest", ref, pr)
		}
	}
}
