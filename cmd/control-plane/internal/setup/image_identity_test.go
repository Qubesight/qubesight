// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// idDocker answers `docker image inspect` with a chosen ID and layer list, like a runtime would for the image it holds under the name.
type idDocker struct {
	*fakeDocker
	id, layers string
}

func (d *idDocker) Run(ctx context.Context, dir, name string, args ...string) ([]byte, []byte, int, error) {
	if len(args) >= 4 && args[0] == "image" && args[1] == "inspect" && args[2] == "--format" {
		d.fakeDocker.mu.Lock()
		d.fakeDocker.calls = append(d.fakeDocker.calls, append([]string{}, args...))
		d.fakeDocker.mu.Unlock()
		switch {
		case strings.Contains(args[3], "RootFS.Layers"):
			return []byte(d.layers + "\n"), nil, 0, nil
		case strings.Contains(args[3], ".Id"):
			return []byte(d.id + "\n"), nil, 0, nil
		}
	}
	return d.fakeDocker.Run(ctx, dir, name, args...)
}

func (d *idDocker) RunWithInput(ctx context.Context, dir string, stdin []byte, name string, args ...string) ([]byte, []byte, int, error) {
	return d.Run(ctx, dir, name, args...)
}

// imageArchive is a docker-save archive of one image: the configuration document names the layers; its SHA-256 is the image ID.
func imageArchive(t *testing.T, tag string, diffIDs ...string) ([]byte, string) {
	t.Helper()
	var q []string
	for _, d := range diffIDs {
		q = append(q, `"sha256:`+d+`"`)
	}
	cfg := []byte(`{"architecture":"amd64","rootfs":{"type":"layers","diff_ids":[` + strings.Join(q, ",") + `]}}`)
	sum := sha256.Sum256(cfg)
	id := fmt.Sprintf("%x", sum[:])
	man, _ := json.Marshal([]map[string]any{{"Config": id + ".json", "RepoTags": []string{tag}, "Layers": []string{"l/layer.tar"}}})
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range []struct {
		n string
		b []byte
	}{{"l/layer.tar", bytes.Repeat([]byte("x"), 4096)}, {id + ".json", cfg}, {"manifest.json", man}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.n, Mode: 0o644, Size: int64(len(f.b)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(f.b)
	}
	_ = tw.Close()
	return buf.Bytes(), id
}

func writeArchive(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func verify(t *testing.T, id, layers string, entry ImageEntry, archive, loadedID string) (string, error) {
	t.Helper()
	docker := &idDocker{fakeDocker: newFakeDocker(), id: id, layers: layers}
	executor, _, stackDir, _, _ := deployExecutor(t, docker.fakeDocker)
	executor.localDeploy.Runner = docker
	return executor.verifyLoadedImageIdentity(context.Background(), executor.localDeployOptions(), stackDir, entry, archive, loadedID)
}

func TestOfflineImageIdentity(t *testing.T) {
	const tag = "qubesight/control-plane:2.0.0"
	data, id := imageArchive(t, tag, "aa11", "bb22")
	archive := writeArchive(t, data)
	entry := ImageEntry{Repository: "qubesight/control-plane", Tag: "2.0.0", Filename: "control-plane.tar", Digest: "sha256:" + id}
	other := strings.Repeat("9", 64)

	// the runtime reports the ID of the archive's configuration (classic store, Podman, with or without prefix): accepted without reading the archive
	for _, got := range []string{"sha256:" + id, id, "SHA256:" + strings.ToUpper(id)} {
		if w, err := verify(t, got, "", entry, filepath.Join(t.TempDir(), "absent.tar"), got); err != nil || w != "" {
			t.Fatalf("equal ID %q: warning %q err %v", got, w, err)
		}
	}
	// Docker on the containerd image store: another ID (the manifest digest) but the archive's layers is the same image
	if _, err := verify(t, other, "aa11,bb22,", entry, archive, "sha256:"+other); err != nil {
		t.Fatalf("containerd store (manifest digest as ID, same layers) must be accepted: %v", err)
	}
	// a different image under the name: refused, and the message names the image
	if _, err := verify(t, other, "aa11,cc33,", entry, archive, "sha256:"+other); err == nil || !strings.Contains(err.Error(), "not the image of the archive") || !strings.Contains(err.Error(), tag) {
		t.Fatalf("other layers under the name must be refused: %v", err)
	}
	if _, err := verify(t, other, "", entry, archive, "sha256:"+other); err == nil {
		t.Fatal("an unreadable layer list on a different ID must be refused")
	}
	// the manifest declares a digest the archive does not carry
	wrong := entry
	wrong.Digest = "sha256:" + other
	if _, err := verify(t, other+"0", "aa11,bb22,", wrong, archive, "sha256:"+id); err == nil || !strings.Contains(err.Error(), "declares") {
		t.Fatalf("archive and manifest disagree: %v", err)
	}
	// an archive that cannot be read while the ID differs
	if _, err := verify(t, other, "aa11,bb22,", entry, writeArchive(t, []byte("junk")), "sha256:"+other); err == nil || !strings.Contains(err.Error(), "could not be used") {
		t.Fatalf("unreadable archive: %v", err)
	}
	// an entry without a digest (older bundle) is accepted with a visible warning
	noDigest := entry
	noDigest.Digest = ""
	if w, err := verify(t, other, "", noDigest, archive, "sha256:"+other); err != nil || !strings.Contains(w, "without a digest check") || !strings.Contains(w, tag) {
		t.Fatalf("older bundle: warning %q err %v", w, err)
	}
	if !imageIDMatchesDigest("sha256:"+id, entry.Digest) || imageIDMatchesDigest("sha256:"+other, entry.Digest) || imageIDMatchesDigest("x", "") {
		t.Fatal("imageIDMatchesDigest")
	}
}

// digestBundle is a signed bundle of one image whose archive is real (so its identity can be read) and whose manifest declares digest.
func digestBundle(t *testing.T, digest func(archiveID string) string) (string, ed25519.PublicKey, string) {
	t.Helper()
	bundleDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(bundleDir, "images"), 0o700); err != nil {
		t.Fatal(err)
	}
	entries := []ImageEntry{{Repository: "qubesight/control-plane", Tag: "2.0.0", Filename: "control-plane.tar"}}
	data, id := imageArchive(t, "qubesight/control-plane:2.0.0", "aa11")
	if err := os.WriteFile(filepath.Join(bundleDir, "images", entries[0].Filename), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	entries[0].SHA256, entries[0].SizeBytes, entries[0].Digest = fmt.Sprintf("%x", sum[:]), int64(len(data)), digest(id)
	manifest := &BundleManifest{
		FormatVersion: "1.0.0", Release: "2.0.0", CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Target: TargetSpec{OS: "ubuntu", SupportedReleases: []string{"24.04"}, Architecture: "amd64"},
		Images: entries,
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := SignManifest(manifest, "digest-test", priv); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(bundleDir, "manifest.json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	return bundleDir, pub, id
}

// The step as the installer runs it: the loaded image must be the one the signed manifest declares.
func TestStepLoadLocalImagesChecksTheDigest(t *testing.T) {
	run := func(t *testing.T, layers string, digest func(string) string, loadedID func(archiveID string) string) (error, []JournalEvent) {
		bundleDir, pub, id := digestBundle(t, digest)
		docker := &idDocker{fakeDocker: newFakeDocker(), id: loadedID(id), layers: layers}
		docker.images = []string{"qubesight/control-plane:2.0.0"}
		executor, _, _, _, _ := deployExecutor(t, docker.fakeDocker)
		executor.localDeploy.Runner = docker
		executor.SetOfflineBundle(bundleDir, pub)
		err := runDeploy(t, executor)
		_, _, _, ev := executor.GetProgress()
		return err, ev
	}
	same := func(id string) string { return "sha256:" + id }
	t.Run("loaded image has the declared digest", func(t *testing.T) {
		if err, ev := run(t, "aa11,", same, same); err != nil {
			t.Fatalf("%v", err)
		} else {
			for _, e := range ev {
				if e.Status == "warning" && strings.Contains(e.Message, "digest check") {
					t.Fatalf("no warning expected: %+v", e)
				}
			}
		}
	})
	t.Run("another image under the name stops the install", func(t *testing.T) {
		err, _ := run(t, "zz99,", same, func(string) string { return "sha256:" + strings.Repeat("7", 64) })
		if err == nil || !strings.Contains(err.Error(), "must not be trusted") {
			t.Fatalf("expected a refusal, got %v", err)
		}
	})
	t.Run("containerd store: other ID, same layers is accepted", func(t *testing.T) {
		if err, _ := run(t, "aa11,", same, func(string) string { return "sha256:" + strings.Repeat("7", 64) }); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("manifest without digest warns and loads", func(t *testing.T) {
		err, ev := run(t, "aa11,", func(string) string { return "" }, func(string) string { return "sha256:" + strings.Repeat("7", 64) })
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, e := range ev {
			if e.Status == "warning" && strings.Contains(e.Message, "without a digest check") {
				found = true
			}
		}
		if !found {
			t.Fatalf("the missing digest must be reported as a warning event: %+v", ev)
		}
	})
}
