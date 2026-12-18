// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// libService is a service whose volume holds the active model "A" (file my-model-q4.gguf, SHA-256 recorded) and an empty incoming/.
func libService(t *testing.T) (*AssistantService, []byte) {
	t.Helper()
	s := testModelService(t, "alpha")
	_ = os.MkdirAll(s.incomingPath(), 0o755)
	data, _ := os.ReadFile(s.modelPath())
	m, _ := readManifestFile(s.manifestPath())
	m.SHA256 = mdlSHA(data)
	m.FileName = "alpha.gguf"
	if err := s.writeManifest(m); err != nil {
		t.Fatal(err)
	}
	return s, data
}

// putReady drops a file into incoming/ with an old mtime (so it counts as settled).
func putReady(t *testing.T, s *AssistantService, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(s.incomingPath(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(p, old, old)
	return p
}

func activateReady(t *testing.T, s *AssistantService, name string, opt ...func(*activateOpts)) (ModelManifest, error) {
	t.Helper()
	o := activateOpts{FileName: name, Source: modelSourceServer, Actor: "tester"}
	for _, f := range opt {
		f(&o)
	}
	return s.activateFile(context.Background(), filepath.Join(s.incomingPath(), name), o)
}

func readyNames(t *testing.T, s *AssistantService) []string {
	t.Helper()
	l, err := s.readyFiles()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range l {
		out = append(out, f.Name)
	}
	return out
}

// The previous model returns to the ready list under its own file name, by the SAME inode (no copy), and the new model is active.
func TestActivateKeepsThePreviousModelInTheReadyList(t *testing.T) {
	s, dataA := libService(t)
	before, _ := os.Stat(s.modelPath())
	dataB := ggufBytes(3, 900)
	putReady(t, s, "beta.gguf", dataB)
	genBefore, _ := os.ReadFile(s.genPath())

	m, err := activateReady(t, s, "beta.gguf")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "beta" || m.SHA256 != mdlSHA(dataB) {
		t.Fatalf("manifest: %+v", m)
	}
	if got, _ := os.ReadFile(s.modelPath()); string(got) != string(dataB) {
		t.Fatal("model.gguf must hold B")
	}
	kept := filepath.Join(s.incomingPath(), "alpha.gguf")
	kfi, err := os.Stat(kept)
	if err != nil {
		t.Fatalf("A must be in the ready list under its own name: %v", err)
	}
	if !os.SameFile(before, kfi) {
		t.Fatal("A must be kept by link/rename (the same inode), not copied")
	}
	if got, _ := os.ReadFile(kept); string(got) != string(dataA) {
		t.Fatal("A's content changed")
	}
	if _, err := os.Stat(filepath.Join(s.incomingPath(), "beta.gguf")); !os.IsNotExist(err) {
		t.Fatal("B left the list when it became active")
	}
	if cur, _ := readManifestFile(s.manifestPath()); cur.Name != "beta" || cur.Size != int64(len(dataB)) {
		t.Fatalf("manifest on disk: %+v", cur)
	}
	if genAfter, _ := os.ReadFile(s.genPath()); string(genAfter) == string(genBefore) {
		t.Fatal("the generation must change so the wrapper restarts the server")
	}
	if _, err := os.Stat(s.pendingPath()); !os.IsNotExist(err) {
		t.Fatal("the swap record must be gone")
	}
	if got := readyNames(t, s); len(got) != 1 || got[0] != "alpha.gguf" {
		t.Fatalf("ready list: %v", got)
	}
	// The kept model is activated again without hashing it: its SHA-256 was recorded with size and mtime.
	if h := s.libraryKnownSHA("alpha.gguf"); h != mdlSHA(dataA) {
		t.Fatalf("library sha: %q", h)
	}
	hashed := false
	if _, err := activateReady(t, s, "alpha.gguf", func(o *activateOpts) {
		o.KnownSHA = s.libraryKnownSHA("alpha.gguf")
		o.Progress = func(int64) { hashed = true }
	}); err != nil {
		t.Fatal(err)
	}
	if hashed {
		t.Fatal("a known file must not be hashed again")
	}
	if got := readyNames(t, s); len(got) != 1 || got[0] != "beta.gguf" {
		t.Fatalf("after switching back, the ready list must hold B: %v", got)
	}
	if got, _ := os.ReadFile(s.modelPath()); string(got) != string(dataA) {
		t.Fatal("A is active again")
	}
}

// The library entry no longer counts when the file changed.
func TestLibraryShaIsIgnoredWhenTheFileChanged(t *testing.T) {
	s, _ := libService(t)
	putReady(t, s, "beta.gguf", ggufBytes(3, 900))
	if _, err := activateReady(t, s, "beta.gguf"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.incomingPath(), "alpha.gguf")
	if s.libraryKnownSHA("alpha.gguf") == "" {
		t.Fatal("entry expected")
	}
	// the same file is replaced by different bytes of the same size at a new mtime
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	putReady(t, s, "alpha.gguf", ggufBytes(2, 64))
	if h := s.libraryKnownSHA("alpha.gguf"); h != "" {
		t.Fatalf("a changed file must be hashed again, got %q", h)
	}
}

// The ready list does not show the active model's own data, and the list answer carries the active model.
func TestReadyListHidesTheActiveFileAndNamesTheActiveModel(t *testing.T) {
	s, _ := libService(t)
	putReady(t, s, "other.gguf", ggufBytes(3, 700))
	twin := filepath.Join(s.incomingPath(), "twin.gguf")
	if err := os.Link(s.modelPath(), twin); err != nil {
		t.Fatal(err)
	}
	r, err := s.readyModels()
	if err != nil {
		t.Fatal(err)
	}
	if r.Active == nil || r.Active.Name != "alpha" {
		t.Fatalf("active: %+v", r.Active)
	}
	if len(r.Files) != 1 || r.Files[0].Name != "other.gguf" {
		t.Fatalf("ready files: %+v", r.Files)
	}
	// activating the active model's own file is recognised at once (nothing is hashed or changed)
	_, err = activateReady(t, s, "twin.gguf")
	var ue *modelUploadErr
	if !errors.As(err, &ue) || ue.code != "already_active" {
		t.Fatalf("activating the active file: %v", err)
	}
}

// A different file under the active model's name is kept: the previous model gets a distinct name; the same content is not duplicated.
func TestPreviousModelNameConflicts(t *testing.T) {
	t.Run("different content", func(t *testing.T) {
		s, dataA := libService(t)
		other := ggufBytes(2, len(dataA)-24) // same size, different bytes
		putReady(t, s, "alpha.gguf", other)
		putReady(t, s, "beta.gguf", ggufBytes(3, 900))
		if _, err := activateReady(t, s, "beta.gguf"); err != nil {
			t.Fatal(err)
		}
		suffix := mdlSHA(dataA)[:8]
		got := readyNames(t, s)
		if len(got) != 2 || got[0] != "alpha-"+suffix+".gguf" || got[1] != "alpha.gguf" {
			t.Fatalf("both files must be kept: %v", got)
		}
		if b, _ := os.ReadFile(filepath.Join(s.incomingPath(), "alpha.gguf")); string(b) != string(other) {
			t.Fatal("the file that was already there must be untouched")
		}
		if b, _ := os.ReadFile(filepath.Join(s.incomingPath(), "alpha-"+suffix+".gguf")); string(b) != string(dataA) {
			t.Fatal("the previous model must be kept under the distinct name")
		}
	})
	t.Run("different size", func(t *testing.T) {
		s, dataA := libService(t)
		putReady(t, s, "alpha.gguf", ggufBytes(3, 5000))
		putReady(t, s, "beta.gguf", ggufBytes(3, 900))
		if _, err := activateReady(t, s, "beta.gguf"); err != nil {
			t.Fatal(err)
		}
		got := readyNames(t, s)
		if len(got) != 2 || !strings.HasPrefix(got[0], "alpha-") {
			t.Fatalf("both must be kept: %v", got)
		}
		_ = dataA
	})
	t.Run("same content", func(t *testing.T) {
		s, dataA := libService(t)
		putReady(t, s, "alpha.gguf", dataA) // a separate copy of the active model's bytes
		putReady(t, s, "beta.gguf", ggufBytes(3, 900))
		if _, err := activateReady(t, s, "beta.gguf"); err != nil {
			t.Fatal(err)
		}
		if got := readyNames(t, s); len(got) != 1 || got[0] != "alpha.gguf" {
			t.Fatalf("no duplicate expected: %v", got)
		}
	})
}

// Content equal to the active model's (another inode) is refused without a change; the file stays where it is.
func TestActivatingTheActiveContentIsRefused(t *testing.T) {
	s, dataA := libService(t)
	putReady(t, s, "copy.gguf", dataA)
	gen, _ := os.ReadFile(s.genPath())
	_, err := activateReady(t, s, "copy.gguf")
	var ue *modelUploadErr
	if !errors.As(err, &ue) || ue.code != "already_active" || ue.status != http.StatusConflict {
		t.Fatalf("error: %v", err)
	}
	if g, _ := os.ReadFile(s.genPath()); string(g) != string(gen) {
		t.Fatal("nothing may change")
	}
	if got := readyNames(t, s); len(got) != 1 || got[0] != "copy.gguf" {
		t.Fatalf("the file stays: %v", got)
	}
}

// A model that arrived by upload or by the cluster copy goes back to the list when it is replaced, like any other.
func TestUploadedAndPeerModelsReturnToTheList(t *testing.T) {
	for _, src := range []string{modelSourceUpload, modelSourcePeer} {
		s, _ := libService(t)
		staged := filepath.Join(s.uploadsPath(), "x.part")
		_ = os.MkdirAll(s.uploadsPath(), 0o755)
		dataU := ggufBytes(3, 1200)
		_ = os.WriteFile(staged, dataU, 0o644)
		if _, err := s.activateFile(context.Background(), staged, activateOpts{FileName: "uploaded.gguf", Source: src, Actor: "u", NoPublish: src == modelSourcePeer}); err != nil {
			t.Fatal(err)
		}
		if got := readyNames(t, s); len(got) != 1 || got[0] != "alpha.gguf" {
			t.Fatalf("%s: ready list %v", src, got)
		}
		// and the uploaded model, replaced in turn, returns under ITS name
		putReady(t, s, "gamma.gguf", ggufBytes(3, 333))
		if _, err := activateReady(t, s, "gamma.gguf"); err != nil {
			t.Fatal(err)
		}
		got := readyNames(t, s)
		if len(got) != 2 || got[0] != "alpha.gguf" || got[1] != "uploaded.gguf" {
			t.Fatalf("%s: ready list %v", src, got)
		}
		if b, _ := os.ReadFile(filepath.Join(s.incomingPath(), "uploaded.gguf")); string(b) != string(dataU) {
			t.Fatalf("%s: content", src)
		}
	}
}

// A volume that cannot hard-link: the previous model is moved (renamed) to the list; both files are kept.
func TestPreviousModelKeptWithoutHardLinks(t *testing.T) {
	s, dataA := libService(t)
	s.link = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	dataB := ggufBytes(3, 900)
	putReady(t, s, "beta.gguf", dataB)
	if _, err := activateReady(t, s, "beta.gguf"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(s.modelPath()); string(b) != string(dataB) {
		t.Fatal("B must be active")
	}
	if b, _ := os.ReadFile(filepath.Join(s.incomingPath(), "alpha.gguf")); string(b) != string(dataA) {
		t.Fatal("A must be in the list")
	}
	if cur, _ := readManifestFile(s.manifestPath()); cur.Name != "beta" {
		t.Fatalf("manifest %+v", cur)
	}
}

// If putting B in place fails after A was moved away (no-link order), A is put back.
func TestFailedSwapWithoutLinksPutsThePreviousModelBack(t *testing.T) {
	s, dataA := libService(t)
	s.link = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	// B lives outside the models volume's reach: the rename onto model.gguf fails (EXDEV is not simulated; a missing source is enough).
	src := filepath.Join(s.incomingPath(), "ghost.gguf")
	putReady(t, s, "ghost.gguf", ggufBytes(3, 900))
	bs := ggufBytes(3, 900)
	_ = bs
	// remove the source after the GGUF check by making activateFile's own rename fail: use a src that disappears via the Progress hook
	_, err := s.activateFile(context.Background(), src, activateOpts{FileName: "ghost.gguf", Source: modelSourceServer, Actor: "t",
		Phase: func(string) { _ = os.Remove(src) }})
	if err == nil {
		t.Fatal("expected a failure")
	}
	if b, _ := os.ReadFile(s.modelPath()); string(b) != string(dataA) {
		t.Fatal("A must still be the active model")
	}
	if _, err := os.Stat(s.pendingPath()); !os.IsNotExist(err) {
		t.Fatal("no swap record may stay")
	}
}

// Crash recovery: every interruption point leaves A or B active and no file lost.
func TestRecoverModelSwap(t *testing.T) {
	t.Run("crash after the rename, before the manifest", func(t *testing.T) {
		s, _ := libService(t)
		dataB := ggufBytes(3, 900)
		p := putReady(t, s, "beta.gguf", dataB)
		sfi, _ := os.Stat(p)
		mB := ModelManifest{Name: "beta", FileName: "beta.gguf", Size: int64(len(dataB)), SHA256: mdlSHA(dataB), Source: modelSourceServer}
		_ = os.Link(s.modelPath(), filepath.Join(s.incomingPath(), "alpha.gguf"))
		if err := s.writePending(pendingSwap{ModelManifest: mB, MTimeNS: sfi.ModTime().UnixNano(), Src: p}); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p, s.modelPath()); err != nil {
			t.Fatal(err)
		}
		// now: model.gguf = B, model.json = A's (size mismatch: no active model)
		if s.modelPresent() {
			t.Fatal("the half-done state must not look like a usable model")
		}
		gen, _ := os.ReadFile(s.genPath())
		s.recoverModelSwap()
		m, ok := s.model()
		if !ok || m.Name != "beta" {
			t.Fatalf("B must be active after recovery: %+v %v", m, ok)
		}
		if g, _ := os.ReadFile(s.genPath()); string(g) == string(gen) {
			t.Fatal("generation must change")
		}
		if _, err := os.Stat(s.pendingPath()); !os.IsNotExist(err) {
			t.Fatal("record must be gone")
		}
		if got := readyNames(t, s); len(got) != 1 || got[0] != "alpha.gguf" {
			t.Fatalf("A must be in the list: %v", got)
		}
	})
	t.Run("crash before the rename", func(t *testing.T) {
		s, _ := libService(t)
		p := putReady(t, s, "beta.gguf", ggufBytes(3, 900))
		sfi, _ := os.Stat(p)
		_ = s.writePending(pendingSwap{ModelManifest: ModelManifest{Name: "beta", Size: sfi.Size()}, MTimeNS: sfi.ModTime().UnixNano(), Src: p})
		s.recoverModelSwap()
		if m, ok := s.model(); !ok || m.Name != "alpha" {
			t.Fatalf("A must stay active: %+v", m)
		}
		if _, err := os.Stat(s.pendingPath()); !os.IsNotExist(err) {
			t.Fatal("record must be removed")
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatal("B's file must be untouched")
		}
	})
	t.Run("crash between the two renames without links", func(t *testing.T) {
		s, dataA := libService(t)
		dataB := ggufBytes(3, 900)
		p := putReady(t, s, "beta.gguf", dataB)
		sfi, _ := os.Stat(p)
		mB := ModelManifest{Name: "beta", FileName: "beta.gguf", Size: int64(len(dataB)), SHA256: mdlSHA(dataB)}
		_ = s.writePending(pendingSwap{ModelManifest: mB, MTimeNS: sfi.ModTime().UnixNano(), Src: p})
		if err := os.Rename(s.modelPath(), filepath.Join(s.incomingPath(), "alpha.gguf")); err != nil {
			t.Fatal(err)
		}
		s.recoverModelSwap()
		if m, ok := s.model(); !ok || m.Name != "beta" {
			t.Fatalf("B must be active: %+v %v", m, ok)
		}
		if b, _ := os.ReadFile(filepath.Join(s.incomingPath(), "alpha.gguf")); string(b) != string(dataA) {
			t.Fatal("A is kept")
		}
	})
	t.Run("a stray unreadable record", func(t *testing.T) {
		s, _ := libService(t)
		_ = os.WriteFile(s.pendingPath(), []byte("{not json"), 0o644)
		s.recoverModelSwap()
		if _, err := os.Stat(s.pendingPath()); !os.IsNotExist(err) {
			t.Fatal("removed")
		}
		if m, ok := s.model(); !ok || m.Name != "alpha" {
			t.Fatal("A stays")
		}
	})
}

func TestReadyNameFor(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	cases := []struct {
		m    ModelManifest
		want string
	}{
		{ModelManifest{FileName: "gemma-3-4b-it-Q4_K_M.gguf"}, "gemma-3-4b-it-Q4_K_M.gguf"},
		{ModelManifest{FileName: "model.gguf", Name: "model"}, "model-abababab.gguf"},
		{ModelManifest{FileName: "", Name: "My Model"}, "My Model.gguf"},
		{ModelManifest{FileName: ".hidden.gguf", Name: "m"}, "m.gguf"},
		{ModelManifest{FileName: "a/b.gguf", Name: "local model"}, "model-abababab.gguf"},
		{ModelManifest{FileName: "../x.gguf"}, ""}, // only usability is checked
	}
	for _, c := range cases {
		if got := readyNameFor(c.m, sha); c.want != "" && got != c.want {
			t.Errorf("%+v: got %q want %q", c.m, got, c.want)
		}
		if n := readyNameFor(c.m, sha); checkIncomingName(n) != nil || !strings.HasSuffix(strings.ToLower(n), ".gguf") || strings.HasPrefix(n, ".") {
			t.Errorf("%+v: unusable name %q", c.m, n)
		}
	}
}

func TestContainerRuntimeMarkers(t *testing.T) {
	dir := t.TempDir()
	old := containerMarkers
	t.Cleanup(func() { containerMarkers = old })
	containerMarkers.podman, containerMarkers.docker = filepath.Join(dir, "containerenv"), filepath.Join(dir, "dockerenv")
	if got := containerRuntime(); got != "" {
		t.Fatalf("none: %q", got)
	}
	_ = os.WriteFile(containerMarkers.docker, nil, 0o644)
	if got := containerRuntime(); got != "docker" {
		t.Fatalf("docker: %q", got)
	}
	_ = os.WriteFile(containerMarkers.podman, nil, 0o644)
	if got := containerRuntime(); got != "" {
		t.Fatalf("both: %q", got)
	}
	_ = os.Remove(containerMarkers.docker)
	if got := containerRuntime(); got != "podman" {
		t.Fatalf("podman: %q", got)
	}
}

// The list endpoint answers the active model, the ready files and the runtime; a delete of a ready file removes it and its library entry; a start-up
// with a half-done replacement finishes it.
func TestModelRoutesReadyListAndDelete(t *testing.T) {
	m := newModelAPI(t)
	s := m.s
	_ = os.MkdirAll(s.incomingPath(), 0o755)
	for _, n := range []string{"alpha.gguf", "beta.gguf"} {
		putReady(t, s, n, ggufBytes(3, 400+len(n)*100))
		b, _ := json.Marshal(map[string]string{"name": n})
		if w := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil); w.Code != http.StatusAccepted {
			t.Fatalf("activate: %d %s", w.Code, w.Body.String())
		}
		if a := waitActivation(t, s); a.State != "done" {
			t.Fatalf("activation: %+v", a)
		}
		s.act.mu.Lock()
		s.act.cur = nil
		s.act.mu.Unlock()
	}
	w := m.do(auth.RoleAdmin, "GET", modelBase+"/incoming", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	out := mdlJSON(t, w)
	act, _ := out["active"].(map[string]any)
	if act == nil || act["name"] != "beta" {
		t.Fatalf("active: %v", out)
	}
	files, _ := out["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("files: %v", out["files"])
	}
	name := files[0].(map[string]any)["name"].(string)
	if w := m.do(auth.RoleAdmin, "DELETE", modelBase+"/incoming?name="+name, nil, nil); w.Code != http.StatusOK {
		t.Fatalf("delete ready: %d %s", w.Code, w.Body.String())
	}
	if got := readyNames(t, s); len(got) != 0 {
		t.Fatalf("list after delete: %v", got)
	}
	if s.libraryKnownSHA(name) != "" {
		t.Fatal("library entry must go with the file")
	}
	if !s.modelPresent() {
		t.Fatal("the active model stays")
	}
}

// Deactivate: the model is turned off, the file returns to the ready list (same inode, nothing deleted), the generation changes, and the model can be
// activated again from the list or deleted there.
func TestDeactivateKeepsTheFileInTheReadyList(t *testing.T) {
	s, dataA := libService(t)
	before, _ := os.Stat(s.modelPath())
	gen, _ := os.ReadFile(s.genPath())
	m, err := s.deactivateModel(context.Background(), false)
	if err != nil || m.Name != "alpha" {
		t.Fatalf("deactivate: %+v %v", m, err)
	}
	if s.modelPresent() {
		t.Fatal("no model may be active")
	}
	if _, err := os.Stat(s.modelPath()); !os.IsNotExist(err) {
		t.Fatal("model.gguf must be gone")
	}
	if _, err := os.Stat(s.manifestPath()); !os.IsNotExist(err) {
		t.Fatal("model.json must be gone")
	}
	kept := filepath.Join(s.incomingPath(), "alpha.gguf")
	kfi, err := os.Stat(kept)
	if err != nil || !os.SameFile(before, kfi) {
		t.Fatalf("the file must be in the ready list by the same inode: %v", err)
	}
	if b, _ := os.ReadFile(kept); string(b) != string(dataA) {
		t.Fatal("content changed")
	}
	if g, _ := os.ReadFile(s.genPath()); string(g) == string(gen) {
		t.Fatal("the generation must change so the wrapper stops the server")
	}
	if _, err := s.deactivateModel(context.Background(), false); !errors.Is(err, errModelNone) {
		t.Fatalf("second deactivate: %v", err)
	}
	// it can be activated again without hashing (library entry), and then nothing is in the list
	if _, err := activateReady(t, s, "alpha.gguf", func(o *activateOpts) { o.KnownSHA = s.libraryKnownSHA("alpha.gguf") }); err != nil {
		t.Fatal(err)
	}
	if got := readyNames(t, s); len(got) != 0 || !s.modelPresent() {
		t.Fatalf("after re-activation: %v", got)
	}
}

func TestDeactivateWithoutHardLinks(t *testing.T) {
	s, dataA := libService(t)
	s.link = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	if _, err := s.deactivateModel(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.incomingPath(), "alpha.gguf")); string(b) != string(dataA) {
		t.Fatal("the file must be in the list")
	}
	if s.modelPresent() {
		t.Fatal("no active model")
	}
}

// The route: admin only, refuses an old start script, 404 without a model, and the file survives; DELETE of the active model still refuses and points to it.
func TestModelRouteDeactivate(t *testing.T) {
	m := newModelAPI(t)
	s := m.s
	_ = os.MkdirAll(s.incomingPath(), 0o755)
	putReady(t, s, "alpha.gguf", ggufBytes(3, 500))
	b, _ := json.Marshal(map[string]string{"name": "alpha.gguf"})
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil); w.Code != http.StatusAccepted {
		t.Fatalf("activate: %d %s", w.Code, w.Body.String())
	}
	if a := waitActivation(t, s); a.State != "done" {
		t.Fatalf("activation: %+v", a)
	}
	if w := m.do(auth.RoleViewer, "POST", modelBase+"/deactivate", nil, nil); w.Code != http.StatusForbidden {
		t.Fatalf("viewer: %d", w.Code)
	}
	if w := m.do(auth.RoleAdmin, "DELETE", modelBase, nil, nil); w.Code != http.StatusConflict || !strings.Contains(mdlJSON(t, w)["error_en"].(string), "Deactivate") {
		t.Fatalf("delete must point to Deactivate: %d %s", w.Code, w.Body.String())
	}
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/deactivate", nil, nil); w.Code != http.StatusOK || mdlJSON(t, w)["deactivated"] != true {
		t.Fatalf("deactivate: %d %s", w.Code, w.Body.String())
	}
	if s.modelPresent() {
		t.Fatal("no model may be active")
	}
	if got := readyNames(t, s); len(got) != 1 || got[0] != "alpha.gguf" {
		t.Fatalf("ready list: %v", got)
	}
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/deactivate", nil, nil); w.Code != http.StatusNotFound || mdlJSON(t, w)["code"] != "no_model" {
		t.Fatalf("second: %d %s", w.Code, w.Body.String())
	}
}

// ---- 2.0.141 lab findings: record-backed activation (F-hash) and duplicate copies (F-dup) ----

func hashCalls() int64 { return sha256FileCalls.Load() }

// A file the product itself moved to the ready list is activated again without hashing it: the library record (size + mtime) backs it, with NO KnownSHA given.
func TestProductMovedFileIsReactivatedWithoutHashing(t *testing.T) {
	s, dataA := libService(t)
	putReady(t, s, "beta.gguf", ggufBytes(3, 900))
	before := hashCalls()
	if _, err := activateReady(t, s, "beta.gguf"); err != nil { // beta was placed by a person: hashed once
		t.Fatal(err)
	}
	if d := hashCalls() - before; d != 1 {
		t.Fatalf("a hand-placed file is hashed exactly once, got %d", d)
	}
	before = hashCalls()
	var progress int64
	if _, err := activateReady(t, s, "alpha.gguf", func(o *activateOpts) { o.Progress = func(n int64) { progress = n } }); err != nil { // the product's own switch back
		t.Fatal(err)
	}
	if d := hashCalls() - before; d != 0 {
		t.Fatalf("switching back to a kept model must not hash it again, got %d hashes", d)
	}
	if progress != int64(len(dataA)) {
		t.Fatalf("the progress must jump to the full size, got %d", progress)
	}
	if got, _ := os.ReadFile(s.modelPath()); string(got) != string(dataA) {
		t.Fatal("A is active again")
	}
	// and back to beta once more: still no hash (beta was kept by the product, recorded from its manifest)
	before = hashCalls()
	if _, err := activateReady(t, s, "beta.gguf"); err != nil {
		t.Fatal(err)
	}
	if d := hashCalls() - before; d != 0 {
		t.Fatalf("second switch hashed %d times", d)
	}
}

// A file a person put there is hashed once and recorded at once: a refused attempt (here: the same content as the active model) leaves a record, the next try is free.
func TestHandPlacedFileIsHashedOnceThenRecorded(t *testing.T) {
	s, dataA := libService(t)
	putReady(t, s, "copy-of-alpha.gguf", dataA) // another inode, same content as the active model
	before := hashCalls()
	if _, err := activateReady(t, s, "copy-of-alpha.gguf"); !isAlreadyActive(err) {
		t.Fatalf("want already_active, got %v", err)
	}
	if d := hashCalls() - before; d != 1 {
		t.Fatalf("first try hashes once, got %d", d)
	}
	if s.libraryKnownSHA("copy-of-alpha.gguf") != mdlSHA(dataA) {
		t.Fatal("the hashed file must be recorded")
	}
	before = hashCalls()
	_, _ = activateReady(t, s, "copy-of-alpha.gguf")
	if d := hashCalls() - before; d != 0 {
		t.Fatalf("second try must use the record, hashed %d times", d)
	}
}

// Safety: a changed mtime (or size) means the record is void and the file is hashed.
func TestChangedMtimeIsHashedAgain(t *testing.T) {
	s, _ := libService(t)
	putReady(t, s, "beta.gguf", ggufBytes(3, 900))
	if _, err := activateReady(t, s, "beta.gguf"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.incomingPath(), "alpha.gguf")
	if s.libraryKnownSHA("alpha.gguf") == "" {
		t.Fatal("entry expected")
	}
	later := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	before := hashCalls()
	if _, err := activateReady(t, s, "alpha.gguf"); err != nil {
		t.Fatal(err)
	}
	if d := hashCalls() - before; d != 1 {
		t.Fatalf("a file with another mtime must be hashed, got %d", d)
	}
}

// A node told to take model X uses its own ready copy: record-backed (no hash), or one hash for a hand-placed file; wrong size is not even read.
func TestActivateOwnReadyUsesTheLocalCopy(t *testing.T) {
	s, dataA := libService(t)
	dataB := ggufBytes(3, 900)
	old := time.Now().Add(-time.Hour) // a settled file (the test model was written just now)
	_ = os.Chtimes(s.modelPath(), old, old)
	putReady(t, s, "beta.gguf", dataB)
	if _, err := activateReady(t, s, "beta.gguf"); err != nil { // alpha goes to the ready list, recorded
		t.Fatal(err)
	}
	before := hashCalls()
	m, found, err := s.activateOwnReady(context.Background(), ownReadyWant{SHA256: mdlSHA(dataA), Size: int64(len(dataA)), FileName: "alpha.gguf", AddedAt: "2026-12-01T10:00:00Z"})
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if d := hashCalls() - before; d != 0 {
		t.Fatalf("a record-backed copy must not be hashed, got %d", d)
	}
	if m.SHA256 != mdlSHA(dataA) || m.Source != modelSourcePeer || m.AddedAt != "2026-12-01T10:00:00Z" {
		t.Fatalf("manifest: %+v", m)
	}
	if got, _ := os.ReadFile(s.modelPath()); string(got) != string(dataA) {
		t.Fatal("A must be active")
	}

	// hand-placed: hashed once, not copied from anyone
	dataC := ggufBytes(3, 1300)
	putReady(t, s, "gamma.gguf", dataC)
	before = hashCalls()
	if _, found, err = s.activateOwnReady(context.Background(), ownReadyWant{SHA256: mdlSHA(dataC), Size: int64(len(dataC))}); err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if d := hashCalls() - before; d != 1 {
		t.Fatalf("a hand-placed copy is hashed once, got %d", d)
	}

	// unknown model: nothing matches, nothing is read when the size differs, and the files stay
	before = hashCalls()
	if _, found, err = s.activateOwnReady(context.Background(), ownReadyWant{SHA256: mdlSHA([]byte("other")), Size: 99999}); err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if d := hashCalls() - before; d != 0 {
		t.Fatalf("files of another size must not be hashed, got %d", d)
	}
	// same size, different content: hashed, not taken
	putReady(t, s, "delta.gguf", ggufBytes(2, 1300))
	if _, found, _ = s.activateOwnReady(context.Background(), ownReadyWant{SHA256: mdlSHA([]byte("other")), Size: int64(len(dataC))}); found {
		t.Fatal("a file with another content must not be taken")
	}
	if _, err := os.Stat(filepath.Join(s.incomingPath(), "delta.gguf")); err != nil {
		t.Fatal("the file must stay")
	}
}

// After a copy, a ready file with the same content as the new active model is not kept twice; different content, a lying manifest and files of another size stay.
func TestMergeDuplicateReady(t *testing.T) {
	s, dataA := libService(t)
	putReady(t, s, "dup.gguf", dataA)                  // same content, own inode
	putReady(t, s, "twin-size.gguf", ggufBytes(2, 64)) // same size, different content
	putReady(t, s, "bigger.gguf", ggufBytes(3, 900))   // another size
	merged := s.mergeDuplicateReady(context.Background())
	if len(merged) != 1 || merged[0] != "dup.gguf" {
		t.Fatalf("merged: %v", merged)
	}
	afi, _ := os.Stat(s.modelPath())
	dfi, err := os.Stat(filepath.Join(s.incomingPath(), "dup.gguf"))
	if err != nil || !os.SameFile(afi, dfi) {
		t.Fatalf("the duplicate must now be a hard link of model.gguf: %v", err)
	}
	if got, _ := os.ReadFile(s.modelPath()); string(got) != string(dataA) {
		t.Fatal("model.gguf changed")
	}
	for _, n := range []string{"twin-size.gguf", "bigger.gguf"} {
		if _, err := os.Stat(filepath.Join(s.incomingPath(), n)); err != nil {
			t.Fatalf("%s must stay: %v", n, err)
		}
	}
	if got := readyNames(t, s); len(got) != 2 {
		t.Fatalf("the merged name is hidden while active: %v", got)
	}
	// switching away later still returns A under a ready name with no extra disk (same inode)
	if _, err := activateReady(t, s, "bigger.gguf"); err != nil {
		t.Fatal(err)
	}
	if k, err := os.Stat(filepath.Join(s.incomingPath(), "dup.gguf")); err != nil || !os.SameFile(afi, k) {
		t.Fatalf("A stays under its one inode: %v", err)
	}
}

func TestMergeDuplicateReadyNeverRemovesTheOnlyCopy(t *testing.T) {
	// a manifest that does not describe model.gguf (wrong sha): nothing may be merged or removed
	s, dataA := libService(t)
	m, _ := readManifestFile(s.manifestPath())
	m.SHA256 = strings.Repeat("0", 64)
	_ = s.writeManifest(m)
	putReady(t, s, "dup.gguf", dataA)
	if got := s.mergeDuplicateReady(context.Background()); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	if _, err := os.Stat(filepath.Join(s.incomingPath(), "dup.gguf")); err != nil {
		t.Fatal("the file must stay")
	}
	// no active model at all: the ready file is the only copy
	s2, dataA2 := libService(t)
	_ = os.Remove(s2.modelPath())
	putReady(t, s2, "dup.gguf", dataA2)
	if got := s2.mergeDuplicateReady(context.Background()); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	if _, err := os.Stat(filepath.Join(s2.incomingPath(), "dup.gguf")); err != nil {
		t.Fatal("the only copy must stay")
	}
}

func TestMergeDuplicateReadyWithoutHardLinksRemovesTheDuplicate(t *testing.T) {
	s, dataA := libService(t)
	s.link = func(string, string) error { return syscall.EPERM }
	putReady(t, s, "dup.gguf", dataA)
	if got := s.mergeDuplicateReady(context.Background()); len(got) != 1 {
		t.Fatalf("merged %v", got)
	}
	if _, err := os.Stat(filepath.Join(s.incomingPath(), "dup.gguf")); !os.IsNotExist(err) {
		t.Fatal("the duplicate must be gone")
	}
	if got, _ := os.ReadFile(s.modelPath()); string(got) != string(dataA) {
		t.Fatal("model.gguf must be intact")
	}
}
