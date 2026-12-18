// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newModelDirService is an assistant service on an empty models volume (no database, no fitness check on activation).
func newModelDirService(t testing.TB) *AssistantService {
	t.Helper()
	s := NewAssistantService(nil)
	s.dir = t.TempDir()
	s.envURL = "http://127.0.0.1:1" // nothing listens: status() fails fast instead of waiting for a DNS lookup
	s.mc.noAuto = true
	return s
}

func mdlSHA(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func readGen(t testing.TB, s *AssistantService) string {
	t.Helper()
	b, err := os.ReadFile(s.genPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeLegacy(t testing.TB, s *AssistantService, content []byte) string {
	t.Helper()
	p := filepath.Join(s.dir, assistantLegacyModelFile)
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// An installer-written manifest lacks fields: it is tolerated and completed (file name, time, who added it, the SHA-256 by hashing).
func TestModelManifestFromInstallerIsToleratedAndCompleted(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 100)
	if err := os.WriteFile(s.modelPath(), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.manifestPath(), []byte(`{"name":"qwen-7b-q4","size":`+strconv.Itoa(len(data))+`,"source":"install"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m, ok := s.model()
	if !ok || m.Name != "qwen-7b-q4" || m.Size != int64(len(data)) {
		t.Fatalf("the model must be present with the manifest's name: %+v %v", m, ok)
	}
	s.completeManifest(context.Background())
	m, _ = readManifestFile(s.manifestPath())
	if m.SHA256 != mdlSHA(data) || m.AddedAt == "" || m.AddedBy != "system" || m.FileName == "" || m.Source != modelSourceInstall || m.Name != "qwen-7b-q4" {
		t.Fatalf("the manifest was not completed as expected: %+v", m)
	}
}

// A model.gguf without any manifest is present (size from the file); a manifest that states another size than the file means "still being copied".
func TestModelPresenceFollowsTheManifestSize(t *testing.T) {
	s := newModelDirService(t)
	if s.modelPresent() {
		t.Fatal("an empty volume has no model")
	}
	data := ggufBytes(3, 50)
	_ = os.WriteFile(s.modelPath(), data, 0o644)
	if m, ok := s.model(); !ok || m.Size != int64(len(data)) {
		t.Fatalf("model.gguf without a manifest must be present: %+v %v", m, ok)
	}
	if err := s.writeManifest(ModelManifest{Name: "x", Size: int64(len(data)) + 5}); err != nil {
		t.Fatal(err)
	}
	if s.modelPresent() {
		t.Fatal("a manifest with another size than the file must not count as a present model")
	}
	_ = os.WriteFile(s.modelPath(), nil, 0o644)
	if s.modelPresent() {
		t.Fatal("an empty file is not a model")
	}
}

func TestModelLabelComesFromTheManifest(t *testing.T) {
	s := newModelDirService(t)
	if got := s.modelLabel(); got != assistantModelFallback {
		t.Fatalf("no manifest: want %q, got %q", assistantModelFallback, got)
	}
	writeTestModel(t, s.dir, "phi-4-mini-q5")
	if got := s.modelLabel(); got != "phi-4-mini-q5" {
		t.Fatalf("label %q", got)
	}
	if got := assistantLabelOf(&Assurance{Assistant: s}); got != "phi-4-mini-q5" {
		t.Fatalf("label via Assurance %q", got)
	}
	var nilSvc *AssistantService
	if nilSvc.modelLabel() != assistantModelFallback || assistantLabelOf(nil) != assistantModelFallback || assistantLabelOf(&Assurance{}) != assistantModelFallback {
		t.Fatal("a missing service must give the fallback label")
	}
}

func TestModelNameOf(t *testing.T) {
	for in, want := range map[string]string{
		"gemma-3-4b-it-Q4_K_M.gguf": "gemma-3-4b-it-Q4_K_M",
		"Model.GGUF":                "Model",
		"dir/sub/x.gguf":            "x",
		`C:\models\y.gguf`:          "y",
		"":                          "model",
		".gguf":                     "model",
		"a\x00b\n.gguf":             "ab",
	} {
		if got := modelNameOf(in); got != want {
			t.Errorf("modelNameOf(%q) = %q, want %q", in, got, want)
		}
	}
	if n := []rune(modelNameOf(strings.Repeat("é", 500) + ".gguf")); len(n) != 120 {
		t.Fatalf("a long name must be cut to 120 characters, got %d", len(n))
	}
}

// Upgrade adoption: the old pinned file becomes model.gguf by HARD LINK; the old name stays (a rollback to 2.0.140 still works).
func TestAdoptLegacyModelByHardLink(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 300)
	legacy := writeLegacy(t, s, data)
	if !s.adoptLegacy() {
		t.Fatal("the legacy file must be adopted")
	}
	a, err1 := os.Stat(s.modelPath())
	b, err2 := os.Stat(legacy)
	if err1 != nil || err2 != nil || !os.SameFile(a, b) {
		t.Fatalf("model.gguf must be a hard link of the legacy file: %v %v", err1, err2)
	}
	m, ok := readManifestFile(s.manifestPath())
	if !ok || m.Source != modelSourceAdopted || m.FileName != assistantLegacyModelFile || m.Name != "gemma-3-4b-it-Q4_K_M" || m.Size != int64(len(data)) {
		t.Fatalf("manifest of an adopted model: %+v", m)
	}
	if readGen(t, s) == "" {
		t.Fatal("a generation must be written after adoption")
	}
	if s.adoptLegacy() {
		t.Fatal("adoption must be idempotent: model.gguf exists now")
	}
	s.completeManifest(context.Background())
	if m, _ = readManifestFile(s.manifestPath()); m.SHA256 != mdlSHA(data) {
		t.Fatalf("the SHA-256 of the adopted model: %q", m.SHA256)
	}
}

// If the assistant wrapper linked the file first (no manifest yet), completing the manifest recognises the adoption.
func TestCompleteManifestRecognisesWrapperAdoption(t *testing.T) {
	s := newModelDirService(t)
	legacy := writeLegacy(t, s, ggufBytes(3, 80))
	if err := os.Link(legacy, s.modelPath()); err != nil {
		t.Fatal(err)
	}
	s.completeManifest(context.Background())
	m, ok := readManifestFile(s.manifestPath())
	if !ok || m.Source != modelSourceAdopted || m.FileName != assistantLegacyModelFile || m.SHA256 == "" {
		t.Fatalf("%+v %v", m, ok)
	}
}

// Once a generation file exists (a model was activated or deleted) the old file is not adopted again: a deleted model never comes back.
func TestAdoptDoesNotResurrectADeletedModel(t *testing.T) {
	s := newModelDirService(t)
	writeLegacy(t, s, ggufBytes(3, 80))
	if !s.adoptLegacy() {
		t.Fatal("first adoption")
	}
	if err := s.deleteModel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.adoptLegacy() || s.modelPresent() {
		t.Fatal("the deleted model must not be adopted again")
	}
	if _, err := os.Stat(filepath.Join(s.dir, assistantLegacyModelFile)); err != nil {
		t.Fatal("the legacy name must be left alone by a deletion")
	}
}

func TestAdoptNeedsALegacyFileAndNoModel(t *testing.T) {
	s := newModelDirService(t)
	if s.adoptLegacy() {
		t.Fatal("nothing to adopt")
	}
	writeTestModel(t, s.dir, "mine")
	writeLegacy(t, s, ggufBytes(3, 10))
	if s.adoptLegacy() {
		t.Fatal("an existing model.gguf must never be replaced by adoption")
	}
	if m, _ := readManifestFile(s.manifestPath()); m.Name != "mine" {
		t.Fatalf("manifest changed: %+v", m)
	}
}

func TestCheckGGUFHeader(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, b, 0o644)
		return p
	}
	be := ggufBytes(3, 10)
	binary.BigEndian.PutUint32(be[4:], 3) // a big-endian file: the version reads as 0x03000000 little endian
	cases := []struct {
		name string
		data []byte
		ok   bool
	}{
		{"v3", ggufBytes(3, 10), true},
		{"v2", ggufBytes(2, 10), true},
		{"v1", ggufBytes(1, 10), false},
		{"v4", ggufBytes(4, 10), false},
		{"v0", ggufBytes(0, 10), false},
		{"big-endian", be, false},
		{"bad magic", append([]byte("GGML"), ggufBytes(3, 40)[4:]...), false},
		{"short", []byte("GGUF\x03\x00\x00\x00"), false},
		{"empty", nil, false},
		{"text", []byte(strings.Repeat("hello world ", 10)), false},
		{"safetensors-like", append([]byte{0x10, 0, 0, 0, 0, 0, 0, 0}, []byte(`{"__metadata__":{}}`)...), false},
	}
	for _, c := range cases {
		err := checkGGUF(write(c.name, c.data))
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
		if err != nil {
			var lt locText
			if !errors.As(err, &lt) {
				t.Errorf("%s: the refusal must be a bilingual error: %v", c.name, err)
			}
		}
	}
}

func mdlStage(t testing.TB, s *AssistantService, rel string, data []byte) string {
	t.Helper()
	p := filepath.Join(s.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Activation replaces the active model atomically and leaves a hard-linked legacy name alone; the manifest and the generation follow.
func TestActivateFileReplacesTheActiveModelAndKeepsTheLegacyName(t *testing.T) {
	s := newModelDirService(t)
	oldData := ggufBytes(3, 200)
	legacy := writeLegacy(t, s, oldData)
	s.adoptLegacy()
	genBefore := readGen(t, s)
	newData := ggufBytes(3, 500)
	src := mdlStage(t, s, "uploads/x/data", newData)
	time.Sleep(2 * time.Millisecond)
	m, err := s.activateFile(context.Background(), src, activateOpts{FileName: "llama-3.2-3b-q4.gguf", Source: modelSourceUpload, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(s.modelPath())
	if !bytes.Equal(got, newData) {
		t.Fatal("model.gguf must hold the new model")
	}
	if kept, _ := os.ReadFile(legacy); !bytes.Equal(kept, oldData) {
		t.Fatal("the legacy file must be untouched")
	}
	if _, err := os.Stat(src); err == nil {
		t.Fatal("the staged file must have been moved")
	}
	if m.Name != "llama-3.2-3b-q4" || m.FileName != "llama-3.2-3b-q4.gguf" || m.SHA256 != mdlSHA(newData) || m.Size != int64(len(newData)) || m.Source != "upload" || m.AddedBy != "alice" || m.AddedAt == "" {
		t.Fatalf("manifest: %+v", m)
	}
	if disk, _ := readManifestFile(s.manifestPath()); disk != m {
		t.Fatalf("manifest on disk differs: %+v vs %+v", disk, m)
	}
	if g := readGen(t, s); g == "" || g == genBefore {
		t.Fatalf("the generation must change: %q -> %q", genBefore, g)
	}
	if info, _ := os.Stat(s.modelPath()); info.Mode().Perm()&0o044 == 0 {
		t.Fatalf("the model must be readable by the server: %v", info.Mode())
	}
}

func TestActivateFileRefusesWhatIsNotGGUF(t *testing.T) {
	s := newModelDirService(t)
	writeTestModel(t, s.dir, "keep-me")
	before, _ := os.ReadFile(s.modelPath())
	for name, data := range map[string][]byte{"junk": []byte(strings.Repeat("x", 100)), "tiny": []byte("GGUF"), "wrongver": ggufBytes(9, 40)} {
		src := mdlStage(t, s, "uploads/"+name, data)
		if _, err := s.activateFile(context.Background(), src, activateOpts{FileName: name + ".gguf", Source: modelSourceUpload, Actor: "a"}); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	after, _ := os.ReadFile(s.modelPath())
	if !bytes.Equal(before, after) {
		t.Fatal("a refused file must not touch the active model")
	}
	if m, _ := readManifestFile(s.manifestPath()); m.Name != "keep-me" {
		t.Fatalf("manifest changed: %+v", m)
	}
	// A directory or a symlink is not a model file either.
	dir := filepath.Join(s.dir, "uploads", "adir")
	_ = os.MkdirAll(dir, 0o755)
	if _, err := s.activateFile(context.Background(), dir, activateOpts{FileName: "a.gguf", Source: "upload", Actor: "a"}); err == nil {
		t.Fatal("a directory must be refused")
	}
	real := mdlStage(t, s, "uploads/real", ggufBytes(3, 40))
	link := filepath.Join(s.dir, "uploads", "link")
	_ = os.Symlink(real, link)
	if _, err := s.activateFile(context.Background(), link, activateOpts{FileName: "a.gguf", Source: "upload", Actor: "a"}); err == nil {
		t.Fatal("a symlink must be refused")
	}
}

func TestActivateFileChecksTheExpectedSHA(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 64)
	src := mdlStage(t, s, "uploads/a", data)
	if _, err := s.activateFile(context.Background(), src, activateOpts{FileName: "a.gguf", Source: "upload", Actor: "a", WantSHA: strings.Repeat("0", 64)}); err == nil {
		t.Fatal("a wrong expected SHA-256 must be refused")
	}
	if s.modelPresent() {
		t.Fatal("nothing may be activated")
	}
	if _, err := s.activateFile(context.Background(), src, activateOpts{FileName: "a.gguf", Source: "upload", Actor: "a", WantSHA: strings.ToUpper(mdlSHA(data))}); err != nil {
		t.Fatalf("the right SHA-256 (any case) must pass: %v", err)
	}
}

func TestDeleteModel(t *testing.T) {
	s := newModelDirService(t)
	if err := s.deleteModel(context.Background()); !errors.Is(err, errModelNone) {
		t.Fatalf("deleting nothing: %v", err)
	}
	legacy := writeLegacy(t, s, ggufBytes(3, 90))
	s.adoptLegacy()
	genBefore := readGen(t, s)
	time.Sleep(2 * time.Millisecond)
	if err := s.deleteModel(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{s.modelPath(), s.manifestPath()} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s must be gone", p)
		}
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatal("the legacy file must stay")
	}
	if g := readGen(t, s); g == "" || g == genBefore {
		t.Fatalf("the generation must change on deletion: %q -> %q", genBefore, g)
	}
	if s.modelLabel() != assistantModelFallback {
		t.Fatal("the label must fall back once the model is deleted")
	}
}

func TestIncomingListAndActivate(t *testing.T) {
	s := newModelDirService(t)
	in := filepath.Join(s.dir, assistantIncomingDir)
	_ = os.MkdirAll(in, 0o755)
	old := time.Now().Add(-time.Minute)
	put := func(name string, data []byte) string {
		p := filepath.Join(in, name)
		_ = os.WriteFile(p, data, 0o644)
		_ = os.Chtimes(p, old, old)
		return p
	}
	good := ggufBytes(3, 120)
	put("good.gguf", good)
	put("notes.txt", []byte("x"))
	put(".hidden.gguf", good)
	put("Upper.GGUF", ggufBytes(2, 10))
	put("bad.gguf", []byte(strings.Repeat("z", 64)))
	_ = os.MkdirAll(filepath.Join(in, "dir.gguf"), 0o755)
	outside := mdlStage(t, s, "outside.gguf", good)
	_ = os.Symlink(outside, filepath.Join(in, "link.gguf"))
	fresh := filepath.Join(in, "fresh.gguf")
	_ = os.WriteFile(fresh, good, 0o644)

	list, err := s.listIncoming()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range list {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "Upper.GGUF,bad.gguf,fresh.gguf,good.gguf" {
		t.Fatalf("listing: %v", names)
	}
	for _, f := range list {
		if f.Name == "good.gguf" && f.Size != int64(len(good)) {
			t.Fatalf("size %d", f.Size)
		}
	}
	// Names that are not plain listed file names are refused (no path tricks).
	for _, bad := range []string{"", ".", "..", "../outside.gguf", "sub/good.gguf", `..\good.gguf`, "/etc/passwd", "good.gguf\x00.txt", "dir.gguf", "link.gguf", "notes.txt", ".hidden.gguf", "missing.gguf", filepath.Join(in, "good.gguf")} {
		if _, err := activateIncomingWait(s, bad, "alice"); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
	if s.modelPresent() {
		t.Fatal("a refused name must activate nothing")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("a file outside incoming/ must be untouched")
	}
	if _, err := activateIncomingWait(s, "fresh.gguf", "alice"); err == nil {
		t.Fatal("a file that was just written may still be copying: refused")
	}
	if _, err := activateIncomingWait(s, "bad.gguf", "alice"); err == nil {
		t.Fatal("a non-GGUF file in incoming/ must be refused")
	}
	if _, err := os.Stat(filepath.Join(in, "bad.gguf")); err != nil {
		t.Fatal("a refused file stays where it is")
	}
	m, err := activateIncomingWait(s, "good.gguf", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if m.Source != modelSourceServer || m.Name != "good" || m.SHA256 != mdlSHA(good) || m.AddedBy != "alice" {
		t.Fatalf("manifest: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(in, "good.gguf")); err == nil {
		t.Fatal("the activated file must be moved out of incoming/")
	}
	if got, _ := os.ReadFile(s.modelPath()); !bytes.Equal(got, good) {
		t.Fatal("model.gguf content")
	}
}

func TestIncomingWithoutFolderIsEmpty(t *testing.T) {
	s := newModelDirService(t)
	list, err := s.listIncoming()
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("%v %v", list, err)
	}
	ghost := &AssistantService{dir: filepath.Join(t.TempDir(), "nope")}
	if list, err := ghost.listIncoming(); err != nil || len(list) != 0 {
		t.Fatalf("a node without a models volume: %v %v", list, err)
	}
}

func TestParseMemBytes(t *testing.T) {
	for in, want := range map[string]int64{"6G": 6 << 30, "6g": 6 << 30, "6GiB": 6 << 30, "6144M": 6144 << 20, "6144m": 6144 << 20, "1.5G": 3 << 29, "1024": 1024, "": 0, "x": 0, "-1G": 0, " 2 G ": 2 << 30} {
		if got := parseMemBytes(in); got != want {
			t.Errorf("parseMemBytes(%q) = %d, want %d", in, got, want)
		}
	}
}

// Every caller that needs the local model behaves without one: the node that hosts the models volume is "not usable", a nil service is.
func TestLocalModelUsableNeedsAModelOnTheHostingNode(t *testing.T) {
	ctx := context.Background()
	var nilSvc *AssistantService
	if !nilSvc.localModelUsable(ctx) {
		t.Fatal("no service wired: usable (unit-test default)")
	}
	s := newModelDirService(t)
	s.envURL = "" // the compose service address, no settings
	if s.localModelUsable(ctx) {
		t.Fatal("an empty models volume: the local model is not usable")
	}
	if !s.localModelMissing(ctx) {
		t.Fatal("localModelMissing must say so (warm-up skip)")
	}
	writeTestModel(t, s.dir, "m")
	if !s.localModelUsable(ctx) || s.localModelMissing(ctx) {
		t.Fatal("with a model present it is usable")
	}
	ghost := &AssistantService{dir: filepath.Join(t.TempDir(), "absent")}
	if !ghost.localModelUsable(ctx) {
		t.Fatal("a node without the models volume cannot judge: the server is elsewhere")
	}
}

// status() reports the active model from the manifest; the retired download field stays constant.
func TestStatusReportsTheActiveModel(t *testing.T) {
	s := newModelDirService(t)
	s.envURL = "http://127.0.0.1:1" // nothing listens: Problem is set, the rest is still reported
	st := s.status(context.Background())
	if st.ModelFile || st.ModelName != "" || st.ModelSize != 0 || st.ActiveModel != nil || st.Download.State != "idle" || st.ModelLimits.MaxBytes != modelUploadMaxDefault {
		t.Fatalf("no model: %+v", st)
	}
	data := ggufBytes(3, 77)
	src := mdlStage(t, s, "uploads/q", data)
	if _, err := s.activateFile(context.Background(), src, activateOpts{FileName: "granite-3.3-8b.gguf", Source: modelSourceUpload, Actor: "bob"}); err != nil {
		t.Fatal(err)
	}
	st = s.status(context.Background())
	if !st.ModelFile || st.ModelName != "granite-3.3-8b" || st.ModelSize != int64(len(data)) || st.ActiveModel == nil || st.ActiveModel.SHA256 != mdlSHA(data) ||
		st.ActiveModel.Source != "upload" || st.ActiveModel.AddedBy != "bob" || st.Download.State != "idle" || st.ModelNotes != "" {
		t.Fatalf("with a model: %+v", st)
	}
}

// activateIncomingWait starts the background activation of an incoming/ file and waits for its outcome (what the HTTP handler leaves to a poll).
func activateIncomingWait(s *AssistantService, name, actor string) (ModelManifest, error) {
	type res struct {
		m   *ModelManifest
		err error
	}
	ch := make(chan res, 1)
	if _, err := s.startIncomingActivation(name, actor, func(m *ModelManifest, err error) { ch <- res{m, err} }); err != nil {
		return ModelManifest{}, err
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return ModelManifest{}, r.err
		}
		return *r.m, nil
	case <-time.After(30 * time.Second):
		return ModelManifest{}, errors.New("activation did not finish")
	}
}
