// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSyncVersionFile(t *testing.T) {
	dir := t.TempDir()
	// no VERSION file: nothing is created
	if err := syncVersionFile(dir, "2.0.115"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "VERSION")); !os.IsNotExist(err) {
		t.Fatal("must not create a VERSION file where none existed")
	}
	p := filepath.Join(dir, "VERSION")
	if err := os.WriteFile(p, []byte("2.0.112\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := syncVersionFile(dir, "2.0.114"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	fi, _ := os.Stat(p)
	if string(b) != "2.0.114\n" || fi.Mode().Perm() != 0o640 {
		t.Fatalf("content %q mode %v", b, fi.Mode().Perm())
	}
	// already current: untouched; empty inputs: no-op
	if err := syncVersionFile(dir, "2.0.114"); err != nil || syncVersionFile("", "x") != nil || syncVersionFile(dir, " ") != nil {
		t.Fatal("no-op cases")
	}
	// unwritable directory: an error is returned (the caller logs it, the patch continues)
	ro := t.TempDir()
	_ = os.WriteFile(filepath.Join(ro, "VERSION"), []byte("1\n"), 0o644)
	if os.Geteuid() != 0 {
		_ = os.Chmod(ro, 0o500)
		defer os.Chmod(ro, 0o700)
		if err := syncVersionFile(ro, "2"); err == nil {
			t.Fatal("expected an error in a read-only directory")
		}
	}
}

// 2.0.115 -> 2.0.116: a patch applied by an older updater left VERSION at the old version; the engine corrects it at start from the release record.
func TestEngineStartHealsAStaleVersionFile(t *testing.T) {
	stack := t.TempDir()
	vf := filepath.Join(stack, "VERSION")
	if err := os.WriteFile(vf, []byte("2.0.112\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// no release record yet (never patched): untouched
	NewEngine(t.Context(), Config{StackDir: stack}, st, nil, nil, nil)
	if b, _ := os.ReadFile(vf); string(b) != "2.0.112\n" {
		t.Fatalf("no release: %q", b)
	}
	if err := st.SaveRelease(&Release{Version: "2.0.115"}); err != nil {
		t.Fatal(err)
	}
	NewEngine(t.Context(), Config{StackDir: stack}, st, nil, nil, nil)
	if b, _ := os.ReadFile(vf); string(b) != "2.0.115\n" {
		t.Fatalf("healed: %q", b)
	}
	// garbage in the record never reaches the file; an install without a VERSION file does not get one
	_ = st.SaveRelease(&Release{Version: "2.0.115; rm -rf /"})
	NewEngine(t.Context(), Config{StackDir: stack}, st, nil, nil, nil)
	if b, _ := os.ReadFile(vf); string(b) != "2.0.115\n" {
		t.Fatalf("garbage: %q", b)
	}
	none := t.TempDir()
	_ = st.SaveRelease(&Release{Version: "2.0.116"})
	NewEngine(t.Context(), Config{StackDir: none}, st, nil, nil, nil)
	if _, err := os.Stat(filepath.Join(none, "VERSION")); !os.IsNotExist(err) {
		t.Fatal("must not create the file")
	}
}
