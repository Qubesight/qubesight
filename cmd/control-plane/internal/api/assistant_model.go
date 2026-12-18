// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// The local language model is supplied by the customer (2.0.141): the product neither ships nor downloads one. The models volume
// (QUBESIGHT_MODELS_DIR, default /var/lib/qubesight/models) holds a fixed contract that the assistant wrapper script, the installer and this code share:
//
//	model.gguf         the ACTIVE model (fixed name)
//	model.json         its manifest (ModelManifest); an installer-written manifest may lack fields and is completed here
//	.model-generation  text that changes whenever the active model changes; the wrapper restarts llama-server when it changes
//	incoming/          *.gguf files an operator dropped on the server; listed by the API, activated on request
//	uploads/           staging of browser uploads (same volume, so the final rename is atomic)
const (
	assistantModelFile       = "model.gguf"
	assistantManifestFile    = "model.json"
	assistantGenFile         = ".model-generation"
	assistantIncomingDir     = "incoming"
	assistantUploadsDir      = "uploads"
	assistantModelFallback   = "local model"
	assistantLegacyModelFile = "gemma-3-4b-it-Q4_K_M.gguf" // the file 2.0.140 and older put here: adopted by hard link, never downloaded again
)

// Model sources recorded in the manifest.
const (
	modelSourceUpload  = "upload"
	modelSourceServer  = "server"
	modelSourceInstall = "install"
	modelSourceAdopted = "adopted"
	modelSourcePeer    = "peer"
)

// ModelManifest describes the active model (model.json).
type ModelManifest struct {
	Name     string `json:"name"`                // original file base name without extension
	FileName string `json:"file_name,omitempty"` // original file name
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256,omitempty"`
	Source   string `json:"source,omitempty"` // upload | server | install | adopted | peer
	AddedAt  string `json:"added_at,omitempty"`
	AddedBy  string `json:"added_by,omitempty"`
}

func (s *AssistantService) modelPath() string    { return filepath.Join(s.dir, assistantModelFile) }
func (s *AssistantService) manifestPath() string { return filepath.Join(s.dir, assistantManifestFile) }
func (s *AssistantService) genPath() string      { return filepath.Join(s.dir, assistantGenFile) }
func (s *AssistantService) incomingPath() string { return filepath.Join(s.dir, assistantIncomingDir) }
func (s *AssistantService) uploadsPath() string  { return filepath.Join(s.dir, assistantUploadsDir) }

// containerRef is how the operator names THIS container in `docker cp` / `podman cp`. The compose files set no hostname, so inside the container the hostname is the
// short container ID (12 hex characters, Docker and Podman alike), which both tools accept as a container name. Anything else (a host-network container, a custom
// hostname) is not asserted: the empty result makes the UI describe the container instead of naming it. The host path of the models volume is deliberately NOT
// reported: /proc/self/mountinfo only gives the path inside the source filesystem (a bind mount from a separate partition, a named volume under a non-default
// Docker root, rootless Podman all differ), so any host path derived from it could be wrong.
func containerRef(hostname string) string {
	if len(hostname) != 12 {
		return ""
	}
	for _, c := range hostname {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return hostname
}

func readManifestFile(path string) (ModelManifest, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return ModelManifest{}, false
	}
	var m ModelManifest
	if json.Unmarshal(b, &m) != nil {
		return ModelManifest{}, false
	}
	m.SHA256 = strings.ToLower(strings.TrimSpace(m.SHA256))
	return m, true
}

func (s *AssistantService) writeManifest(m ModelManifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.manifestPath(), append(b, '\n'), 0o644)
}

// model returns the active model of this node: model.gguf exists and, when the manifest states a size, has exactly that size (a file still being
// copied is not present). A model.gguf without a manifest (or with an incomplete one) is present: size comes from the file.
func (s *AssistantService) model() (ModelManifest, bool) {
	if s == nil || s.dir == "" {
		return ModelManifest{}, false
	}
	fi, err := os.Stat(s.modelPath())
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return ModelManifest{}, false
	}
	m, _ := readManifestFile(s.manifestPath())
	if m.Size > 0 && m.Size != fi.Size() {
		return m, false
	}
	m.Size = fi.Size()
	return m, true
}

// modelPresent reports whether this node has a usable model file.
func (s *AssistantService) modelPresent() bool {
	_, ok := s.model()
	return ok
}

// modelLabel is the model name shown in labels, run notes and usage records: the manifest's name, "local model" when there is none.
func (s *AssistantService) modelLabel() string {
	if s == nil || s.dir == "" {
		return assistantModelFallback
	}
	if m, ok := readManifestFile(s.manifestPath()); ok && strings.TrimSpace(m.Name) != "" {
		return m.Name
	}
	return assistantModelFallback
}

// modelNameOf derives the manifest name from an original file name: the base name without the .gguf extension, cleaned and bounded.
func modelNameOf(fileName string) string {
	n := filepath.Base(strings.ReplaceAll(strings.TrimSpace(fileName), "\\", "/"))
	if strings.HasSuffix(strings.ToLower(n), ".gguf") {
		n = n[:len(n)-5]
	}
	n = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(n, ""))
	n = strings.TrimSpace(n)
	if r := []rune(n); len(r) > 120 {
		n = string(r[:120])
	}
	if n == "" || n == "." || n == ".." {
		n = "model"
	}
	return n
}

// bumpGeneration writes a new value to .model-generation: the wrapper restarts llama-server when it changes.
func (s *AssistantService) bumpGeneration() error {
	err := writeFileAtomic(s.genPath(), []byte(fmt.Sprintf("%d-%s\n", time.Now().UnixNano(), randHex(4))), 0o644)
	s.resetRoute() // the model changed: the routing decision is made again at once (assistant_route_speed.go), not after its hold time
	return err
}

// ---- GGUF check ----

// GGUF header: "GGUF", uint32 version, uint64 tensor count, uint64 key/value count (little endian). llama.cpp reads versions 2 and 3.
const ggufHeaderMin = 24

var ggufVersions = map[uint32]bool{2: true, 3: true}

// checkGGUF accepts only a GGUF file: the magic bytes and a supported version number. No other format is taken.
func checkGGUF(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr [ggufHeaderMin]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return errL("dosya GGUF değil (başlık okunamadı)", "the file is not GGUF (the header could not be read)")
	}
	if string(hdr[:4]) != "GGUF" {
		return errL("dosya GGUF biçiminde değil (ilk baytlar \"GGUF\" değil)", "the file is not in GGUF format (the first bytes are not \"GGUF\")")
	}
	if v := binary.LittleEndian.Uint32(hdr[4:8]); !ggufVersions[v] {
		return errLf("desteklenmeyen GGUF sürümü: %d (desteklenen: 2, 3)", "unsupported GGUF version: %d (supported: 2, 3)", v)
	}
	return nil
}

// ctxReader stops a long copy when the context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// sha256FileCalls counts whole-file hashes (tests assert that a record-backed activation hashes nothing).
var sha256FileCalls atomic.Int64

// sha256File streams the file through SHA-256 (never reads it into memory).
func sha256File(ctx context.Context, path string) (string, error) {
	return sha256FileProgress(ctx, path, nil)
}

// progressReader reports the bytes read so far.
type progressReader struct {
	r    io.Reader
	n    int64
	note func(int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	p.note(p.n)
	return n, err
}

// sha256FileProgress is sha256File that also reports the bytes hashed so far (note may be nil).
func sha256FileProgress(ctx context.Context, path string, note func(int64)) (string, error) {
	sha256FileCalls.Add(1)
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	var src io.Reader = ctxReader{ctx, f}
	if note != nil {
		src = &progressReader{r: src, note: note}
	}
	if _, err := io.Copy(h, src); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ---- adoption of the 2.0.140 file ----

// adoptLegacy gives an upgraded install its model without downloading anything: when model.gguf does not exist and the pinned file of 2.0.140
// does, model.gguf becomes a HARD LINK to it (the old name stays, so a rollback to 2.0.140 still finds its file); only when linking fails
// is the file renamed. It only runs while .model-generation does not exist: that file appears with the first adoption, activation or deletion, so a
// deleted model never comes back from the old file. Idempotent and race-safe (the assistant wrapper does the same with `ln`).
func (s *AssistantService) adoptLegacy() bool {
	if s == nil || !s.localDir() {
		return false
	}
	if _, err := os.Lstat(s.modelPath()); err == nil {
		return false
	}
	if _, err := os.Lstat(s.genPath()); err == nil {
		return false
	}
	legacy := filepath.Join(s.dir, assistantLegacyModelFile)
	fi, err := os.Lstat(legacy)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return false
	}
	if err := os.Link(legacy, s.modelPath()); err != nil && !errors.Is(err, os.ErrExist) {
		log.Printf("[assistant] could not hard-link the previous model file (%v); renaming it to %s instead (a rollback to 2.0.140 would have to fetch its model again)", err, assistantModelFile)
		if rerr := os.Rename(legacy, s.modelPath()); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			log.Printf("[assistant] could not adopt the previous model file: %v", rerr)
			return false
		}
	} else if err == nil {
		log.Printf("[assistant] the previous model file was adopted as %s (hard link; the old name is kept)", assistantModelFile)
	}
	if _, ok := readManifestFile(s.manifestPath()); !ok {
		_ = s.writeManifest(ModelManifest{Name: modelNameOf(assistantLegacyModelFile), FileName: assistantLegacyModelFile, Size: fi.Size(),
			Source: modelSourceAdopted, AddedAt: time.Now().UTC().Format(time.RFC3339), AddedBy: "system"})
	}
	if _, err := os.Lstat(s.genPath()); err != nil {
		_ = s.bumpGeneration()
	}
	return true
}

// completeManifest fills what an installer-written (or missing) manifest lacks: name, file name, source, time and, by hashing the file, the SHA-256.
// The hash is computed without holding the model lock; the result is written only if the file did not change meanwhile.
func (s *AssistantService) completeManifest(ctx context.Context) {
	if s == nil || !s.localDir() {
		return
	}
	fi, err := os.Stat(s.modelPath())
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return
	}
	m, have := readManifestFile(s.manifestPath())
	if m.Size > 0 && m.Size != fi.Size() {
		return // a different file than the manifest describes is being put in place
	}
	changed := !have
	legacySame := false
	if lfi, lerr := os.Stat(filepath.Join(s.dir, assistantLegacyModelFile)); lerr == nil && os.SameFile(fi, lfi) {
		legacySame = true
	}
	if m.Size != fi.Size() {
		m.Size, changed = fi.Size(), true
	}
	if m.FileName == "" {
		m.FileName, changed = assistantModelFile, true
		if legacySame {
			m.FileName = assistantLegacyModelFile
		}
	}
	if m.Name == "" {
		m.Name, changed = modelNameOf(m.FileName), true
	}
	if m.Source == "" {
		m.Source, changed = modelSourceInstall, true
		if legacySame {
			m.Source = modelSourceAdopted
		}
	}
	if m.AddedAt == "" {
		m.AddedAt, changed = fi.ModTime().UTC().Format(time.RFC3339), true
	}
	if m.AddedBy == "" {
		m.AddedBy, changed = "system", true
	}
	if m.SHA256 == "" {
		sum, err := sha256File(ctx, s.modelPath())
		if err != nil {
			return
		}
		fi2, err := os.Stat(s.modelPath())
		if err != nil || !os.SameFile(fi, fi2) || fi2.Size() != fi.Size() || !fi2.ModTime().Equal(fi.ModTime()) {
			return
		}
		m.SHA256, changed = sum, true
	}
	if !changed {
		return
	}
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	if fi3, err := os.Stat(s.modelPath()); err != nil || !os.SameFile(fi, fi3) {
		return
	}
	if err := s.writeManifest(m); err != nil {
		log.Printf("[assistant] could not complete the model manifest: %v", err)
		return
	}
	s.clusterModelEnsure(ctx, m)
}

// ---- activation / deletion ----

var (
	errModelNone = errL("etkin model yok", "there is no active model")
)

// activateOpts describe a file that is put in place as the active model.
type activateOpts struct {
	FileName, Source, Actor string
	KnownSHA                string // a hash already computed while the file was received
	WantSHA                 string // when given, the file must hash to it
	AddedAt                 string // keep the origin's time (a copy from a peer); empty: now
	NoPublish               bool   // the cluster row already says it (a copy from a peer)
	// Progress (bytes hashed so far) and Phase ("hashing", then "installing") report a long activation to its caller; both optional.
	Progress func(int64)
	Phase    func(string)
}

// activateFile verifies a staged file (GGUF header, SHA-256) and puts it in place as the active model. The previous active model is NOT lost: it returns to the
// ready list (incoming/) under its own file name by a hard link taken first (assistant_model_library.go has the exact order and its crash analysis):
// link A, write the new manifest aside, atomic rename onto model.gguf, the manifest, new generation. src must be a regular file inside the
// models volume. A file whose content is the active model's already is refused (409 already_active) without changing anything.
func (s *AssistantService) activateFile(ctx context.Context, src string, o activateOpts) (ModelManifest, error) {
	fileName, source, actor, knownSHA, wantSHA := o.FileName, o.Source, o.Actor, o.KnownSHA, o.WantSHA
	if !s.localDir() {
		return ModelManifest{}, errLf("bu düğümde modeller birimi yok (%s)", "this node has no models volume (%s)", s.dir)
	}
	fi, err := os.Lstat(src)
	if err != nil {
		return ModelManifest{}, err
	}
	if !fi.Mode().IsRegular() {
		return ModelManifest{}, errL("model dosyası düz bir dosya olmalı", "the model must be a regular file")
	}
	if fi.Size() < ggufHeaderMin {
		return ModelManifest{}, errL("dosya GGUF değil (çok küçük)", "the file is not GGUF (too small)")
	}
	if err := checkGGUF(src); err != nil {
		return ModelManifest{}, err
	}
	if s.isActiveFile(src) {
		return ModelManifest{}, errAlreadyActive()
	}
	sum := strings.ToLower(knownSHA)
	inIncoming := filepath.Dir(src) == s.incomingPath()
	if sum == "" && inIncoming {
		// A ready file the library itself recorded (same size and mtime as when it was verified) is not hashed again: the product's own switch is
		// record-backed. A file a person put there has no record: it is hashed once here and recorded at once, so a retry or a later switch back is free.
		sum = s.libraryKnownSHA(filepath.Base(src))
		if sum != "" && o.Progress != nil {
			o.Progress(fi.Size())
		}
	}
	if sum == "" {
		if sum, err = sha256FileProgress(ctx, src, o.Progress); err != nil {
			return ModelManifest{}, err
		}
		if inIncoming {
			if fi2, e := os.Lstat(src); e == nil && fi2.Size() == fi.Size() && fi2.ModTime().Equal(fi.ModTime()) {
				s.libraryRemember(filepath.Base(src), sum, fi2)
			}
		}
	}
	if wantSHA != "" && !strings.EqualFold(wantSHA, sum) {
		return ModelManifest{}, errLf("SHA-256 uyuşmuyor: %s", "SHA-256 mismatch: %s", sum)
	}
	m := ModelManifest{Name: modelNameOf(fileName), FileName: strings.ToValidUTF8(filepath.Base(fileName), ""), Size: fi.Size(), SHA256: sum, Source: source,
		AddedAt: time.Now().UTC().Format(time.RFC3339), AddedBy: actor}
	if o.AddedAt != "" {
		m.AddedAt = o.AddedAt
	}
	if r := []rune(m.FileName); len(r) > 200 {
		m.FileName = string(r[:200])
	}
	if o.Phase != nil {
		o.Phase("installing")
	}
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	if prev, ok := readManifestFile(s.manifestPath()); ok && prev.SHA256 == sum && prev.Size == fi.Size() && s.activeFileInfo() != nil {
		return ModelManifest{}, errAlreadyActive()
	}
	if err := os.Chmod(src, 0o644); err != nil {
		return ModelManifest{}, err
	}
	// The file that is about to become model.gguf (its mtime survives the rename and identifies it after a crash).
	sfi, err := os.Lstat(src)
	if err != nil {
		return ModelManifest{}, err
	}
	// 1. the previous model returns to the ready list (no copy: a hard link, or a rename on a volume that cannot link).
	var moveAway string
	if pfi := s.activeFileInfo(); pfi != nil {
		prev, _ := readManifestFile(s.manifestPath())
		kept, _, noLink, kerr := s.keepPrevious(ctx, prev, pfi)
		if kerr != nil {
			return ModelManifest{}, kerr
		}
		if noLink {
			moveAway = filepath.Join(s.incomingPath(), kept)
		}
	}
	// 2. the new manifest is written aside; 3. the file replaces model.gguf; 4. the manifest replaces model.json; 5. the generation changes.
	if err := s.writePending(pendingSwap{ModelManifest: m, MTimeNS: sfi.ModTime().UnixNano(), Src: src}); err != nil {
		return ModelManifest{}, err
	}
	if moveAway != "" {
		if err := os.Rename(s.modelPath(), moveAway); err != nil {
			_ = os.Remove(s.pendingPath())
			return ModelManifest{}, errLf("önceki model hazır listeye alınamadı: %v", "the previous model could not be moved to the ready list: %v", err)
		}
	}
	if err := os.Rename(src, s.modelPath()); err != nil {
		if moveAway != "" {
			_ = os.Rename(moveAway, s.modelPath()) // put the previous model back
		}
		_ = os.Remove(s.pendingPath())
		return ModelManifest{}, errLf("model yerine konamadı: %v", "the model could not be put in place: %v", err)
	}
	if err := s.writeManifest(m); err != nil {
		return ModelManifest{}, err
	}
	if err := s.bumpGeneration(); err != nil {
		return ModelManifest{}, err
	}
	_ = os.Remove(s.pendingPath())
	if inIncoming {
		s.libraryForget(filepath.Base(src))
	}
	s.modelPublished(ctx, m, false, !o.NoPublish)
	return m, nil
}

// deleteModel removes the active model (file, manifest) and bumps the generation so the wrapper stops the server. A hard-linked legacy name stays.
func (s *AssistantService) deleteModel(ctx context.Context) error {
	if !s.localDir() {
		return errLf("bu düğümde modeller birimi yok (%s)", "this node has no models volume (%s)", s.dir)
	}
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	return s.deleteModelLocked(ctx, true)
}

func (s *AssistantService) deleteModelLocked(ctx context.Context, publish bool) error {
	m, had := readManifestFile(s.manifestPath())
	if _, err := os.Lstat(s.modelPath()); err != nil && !had {
		return errModelNone
	}
	if err := os.Remove(s.modelPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(s.manifestPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := s.bumpGeneration(); err != nil {
		return err
	}
	s.forgetCheck(ctx)
	if publish {
		s.modelPublished(ctx, m, true, true)
	}
	return nil
}

// ---- incoming/ ----

// IncomingFile is a *.gguf file an operator placed in the incoming/ directory of the models volume.
type IncomingFile struct {
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified_at"`
}

// incomingSettle: a file modified more recently than this may still be being copied; activation refuses it.
const incomingSettle = 5 * time.Second

func (s *AssistantService) listIncoming() ([]IncomingFile, error) {
	out := []IncomingFile{}
	if !s.localDir() {
		return out, nil
	}
	ents, err := os.ReadDir(s.incomingPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".gguf") {
			continue
		}
		fi, err := os.Lstat(filepath.Join(s.incomingPath(), name))
		if err != nil || !fi.Mode().IsRegular() {
			continue // a symlink or directory is not a model file
		}
		out = append(out, IncomingFile{Name: name, Size: fi.Size(), ModifiedAt: fi.ModTime().UTC()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// checkIncomingName accepts only a plain file name: no separators, no "." / "..", no NUL. Activation and removal share it.
func checkIncomingName(name string) error {
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, "/\\\x00") || name == "." || name == ".." {
		return errL("geçersiz dosya adı", "invalid file name")
	}
	return nil
}

// assistantLabelOf is the local model's label for code that holds only the Assurance (nil-safe).
func assistantLabelOf(a *Assurance) string {
	if a == nil {
		return assistantModelFallback
	}
	return a.Assistant.modelLabel()
}

// localModelUsable: can a request to the built-in local model work from this node? A node that hosts the models volume needs a model file (a
// cluster peer's assistant or a configured address count as usable: localModelMissing); a nil service (unit tests, no assistant wired) is usable.
func (s *AssistantService) localModelUsable(ctx context.Context) bool {
	if s == nil {
		return true
	}
	return !s.localModelMissing(ctx)
}

// errNoLocalModel is the answer when something needs the built-in local model and none is loaded.
var errNoLocalModel = errL("yerel model yok: Analiz motoru ekranından bir GGUF modeli yükleyin", "there is no local model: upload a GGUF model on the Analysis engine screen")

// IncomingRemoved describes a file removed from incoming/ (the ready list).
type IncomingRemoved struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

var errIncomingGone = &modelUploadErr{status: http.StatusNotFound, code: "not_found", loc: L("dosya incoming/ klasöründe yok", "the file is not in the incoming/ folder")}

// removeIncoming deletes ONE ready model (*.gguf file of incoming/). The path is built from the matching directory-listing entry (a regular file, never a
// symlink), never from the request. The active model is never deleted: a name that is the active model's own data (a hard link of model.gguf) is refused
// (409 model_active). The model lock keeps it apart from an activation.
func (s *AssistantService) removeIncoming(name string) (IncomingRemoved, error) {
	if !s.localDir() {
		return IncomingRemoved{}, errLf("bu düğümde modeller birimi yok (%s)", "this node has no models volume (%s)", s.dir)
	}
	if err := checkIncomingName(name); err != nil {
		return IncomingRemoved{}, err
	}
	if !strings.HasSuffix(strings.ToLower(name), ".gguf") || strings.HasPrefix(name, ".") {
		return IncomingRemoved{}, errL("yalnız .gguf dosyaları silinebilir", "only .gguf files can be removed")
	}
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	if s.act.runningFile() == name {
		return IncomingRemoved{}, errL("bu dosya şu anda etkinleştiriliyor", "this file is being activated right now")
	}
	list, err := s.listIncoming()
	if err != nil {
		return IncomingRemoved{}, err
	}
	for _, f := range list {
		if f.Name != name {
			continue
		}
		if time.Since(f.ModifiedAt) < incomingSettle {
			return IncomingRemoved{}, errL("dosya hâlâ yazılıyor olabilir; birkaç saniye sonra yeniden deneyin", "the file may still be being written; try again in a few seconds")
		}
		p := filepath.Join(s.incomingPath(), f.Name)
		out := IncomingRemoved{Name: f.Name, Size: f.Size}
		if s.isActiveFile(p) {
			return IncomingRemoved{}, errActiveFile()
		}
		if err := os.Remove(p); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return IncomingRemoved{}, errIncomingGone
			}
			return IncomingRemoved{}, err
		}
		s.libraryForget(f.Name)
		return out, nil
	}
	return IncomingRemoved{}, errIncomingGone
}
