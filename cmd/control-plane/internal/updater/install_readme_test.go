// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 2.0.140 nodefix item 1: an install made by an older version has no README-DO-NOT-DELETE.txt; the first apply done by the new updater
// (and every updater start) writes it. The path of the installation never moves.
func TestPatchApplyWritesInstallReadmeIntoExistingInstall(t *testing.T) {
	h := newHarness(t)
	p := filepath.Join(h.stack, InstallReadmeName)
	if _, err := os.Stat(p); err == nil {
		t.Fatal("precondition: an older install has no marker")
	}
	rec := h.stage(h.buildPatch(patchOpts{}))
	if r := h.waitRun(h.start(rec).ID); r.State != RunSucceeded {
		t.Fatalf("run: %s %s", r.State, r.Error)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("the apply must write the marker: %v", err)
	}
	txt := string(b)
	for _, want := range []string{"[TR]", "[EN]", h.stack, "./uninstall.sh", "CANLI kurulum dizini", "LIVE install directory"} {
		if !strings.Contains(txt, want) {
			t.Errorf("marker lacks %q", want)
		}
	}
	if strings.Contains(txt, "{{DIR}}") {
		t.Error("placeholder left in the marker")
	}
}

func TestEnsureInstallReadmeIsIdempotentAndOnlyForInstallDirs(t *testing.T) {
	d := t.TempDir()
	if err := EnsureInstallReadme(d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, InstallReadmeName)); err == nil {
		t.Fatal("a directory without docker-compose.yml is not an install directory")
	}
	if err := os.WriteFile(filepath.Join(d, "docker-compose.yml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureInstallReadme(d); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, InstallReadmeName)
	st1, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureInstallReadme(d); err != nil {
		t.Fatal(err)
	}
	st2, _ := os.Stat(p)
	if !st2.ModTime().Equal(st1.ModTime()) {
		t.Error("unchanged marker must not be rewritten")
	}
	_ = os.WriteFile(p, []byte("edited"), 0o644)
	if err := EnsureInstallReadme(d); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != InstallReadme(d) {
		t.Error("a changed marker is restored")
	}
}
