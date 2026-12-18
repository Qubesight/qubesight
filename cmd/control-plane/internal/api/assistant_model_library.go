// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Model library (2.0.141): several models can be READY on a server, one is ACTIVE.
//
//	model.gguf         the active model (as before)
//	incoming/*.gguf    the READY models: files an operator dropped there AND every model that was active before and was replaced
//	.library.json      what is known about ready files (SHA-256, size, mtime): lets a ready model be activated again without hashing it once more
//	model.json.next    the manifest of the model that is being put in place (crash recovery, see activateFile)
//
// Replacing the active model A by B never loses A. Under the model lock activateFile does, in this order:
//
//  1. HARD-LINK model.gguf to incoming/<A's own file name>   (same filesystem: no second copy, no extra disk; A has two names, still active)
//  2. write the manifest of B to model.json.next             (nothing visible changes)
//  3. rename B onto model.gguf                               (atomic; model.gguf is never missing; A's data lives on under its incoming/ name)
//  4. write model.json (atomic) and drop model.json.next
//  5. bump .model-generation                                 (the wrapper restarts llama-server)
//
// A crash after 1 leaves A active (and listed under a second name that is hidden while it is active). A crash between 3 and 4 leaves B's file with A's manifest;
// recoverModelSwap (at start) finishes steps 4 and 5 because model.json.next names B's size and mtime. A crash before 3 leaves A and a leftover model.json.next that
// recovery removes. No file is ever removed by the replacement itself. If the volume cannot hard-link (a filesystem without links) the order is
// rename A -> incoming/, rename B -> model.gguf instead: A and B are both kept, but between the two renames model.gguf is missing (microseconds; a crash there
// leaves no active model and both files in place, and recovery completes the swap).

const (
	assistantLibraryFile  = ".library.json"
	assistantPendingFile  = "model.json.next"
	libraryNameTries      = 20
	libraryMaxEntries     = 4096
	errCodeAlreadyActive  = "already_active"
	errCodeModelIsActive  = "model_active"
	errCodeNoDeleteActive = "model_active_delete"
)

func (s *AssistantService) libraryPath() string { return filepath.Join(s.dir, assistantLibraryFile) }
func (s *AssistantService) pendingPath() string { return filepath.Join(s.dir, assistantPendingFile) }

// errAlreadyActive: the file is the active model (same file, or the same SHA-256): nothing is changed.
func errAlreadyActive() error {
	return upErr(http.StatusConflict, errCodeAlreadyActive,
		L("bu dosya zaten etkin model; hiçbir şey değişmedi", "this file is the active model already; nothing was changed"))
}

func isAlreadyActive(err error) bool {
	var ue *modelUploadErr
	return errors.As(err, &ue) && ue.code == errCodeAlreadyActive
}

// errActiveFile: a request would remove or replace the active model's own file.
func errActiveFile() error {
	return upErr(http.StatusConflict, errCodeModelIsActive,
		L("bu, etkin modelin kendisi; silinemez. Önce başka bir modeli etkinleştirin, sonra bunu hazır modeller listesinden silin",
			"this is the active model and cannot be deleted. Activate another model first, then delete this one from the ready list"))
}

// errActiveDelete: DELETE of the active model is refused.
func errActiveDelete() error {
	return upErr(http.StatusConflict, errCodeNoDeleteActive,
		L("etkin model silinemez. Modeli kapatmak için \"Devre dışı bırak\"ı kullanın (dosya hazır modellere döner), ya da önce başka bir modeli etkinleştirin; eski model hazır modeller listesinden silinebilir",
			"the active model cannot be deleted. To turn the model off use Deactivate (the file returns to the ready list), or activate another model first; the previous model can then be deleted from the ready list"))
}

// ---- library index ----

// libEntry is what was verified about a ready file; it counts only while the file still has this size and mtime.
type libEntry struct {
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	MTimeNS int64  `json:"mtime_ns"`
}

type libraryIndex struct {
	Files map[string]libEntry `json:"files"`
}

// libMu guards .library.json (read-modify-write); it is a leaf lock.
var libMu sync.Mutex

func (s *AssistantService) readLibrary() libraryIndex {
	idx := libraryIndex{Files: map[string]libEntry{}}
	if b, err := os.ReadFile(s.libraryPath()); err == nil {
		_ = json.Unmarshal(b, &idx)
	}
	if idx.Files == nil {
		idx.Files = map[string]libEntry{}
	}
	return idx
}

func (s *AssistantService) writeLibrary(idx libraryIndex) {
	if len(idx.Files) > libraryMaxEntries {
		return
	}
	b, err := json.MarshalIndent(idx, "", "  ")
	if err == nil {
		err = writeFileAtomic(s.libraryPath(), append(b, '\n'), 0o644)
	}
	if err != nil {
		log.Printf("[assistant] could not write the model library index: %v", err)
	}
}

// libraryRemember records the SHA-256 of a ready file (called with the file's current stat).
func (s *AssistantService) libraryRemember(name, sha string, fi os.FileInfo) {
	if sha == "" || fi == nil {
		return
	}
	libMu.Lock()
	defer libMu.Unlock()
	idx := s.readLibrary()
	idx.Files[name] = libEntry{SHA256: strings.ToLower(sha), Size: fi.Size(), MTimeNS: fi.ModTime().UnixNano()}
	s.writeLibrary(idx)
}

func (s *AssistantService) libraryForget(name string) {
	libMu.Lock()
	defer libMu.Unlock()
	idx := s.readLibrary()
	if _, ok := idx.Files[name]; !ok {
		return
	}
	delete(idx.Files, name)
	s.writeLibrary(idx)
}

// libraryKnownSHA is the SHA-256 recorded for a ready file when the file is still the one recorded (same size and mtime); "" otherwise. Only the model library
// itself records entries, for files it kept; a file an operator dropped in has no entry and is hashed as before.
func (s *AssistantService) libraryKnownSHA(name string) string {
	fi, err := os.Lstat(filepath.Join(s.incomingPath(), name))
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	libMu.Lock()
	defer libMu.Unlock()
	e, ok := s.readLibrary().Files[name]
	if !ok || e.Size != fi.Size() || e.MTimeNS != fi.ModTime().UnixNano() {
		return ""
	}
	return e.SHA256
}

// ---- the active model's file ----

// activeFileInfo is the stat of model.gguf (nil when there is none).
func (s *AssistantService) activeFileInfo() os.FileInfo {
	fi, err := os.Lstat(s.modelPath())
	if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		return nil
	}
	return fi
}

// isActiveFile: the file at path IS the active model's data (a hard link of model.gguf).
func (s *AssistantService) isActiveFile(path string) bool {
	a := s.activeFileInfo()
	if a == nil {
		return false
	}
	fi, err := os.Lstat(path)
	return err == nil && os.SameFile(fi, a)
}

// readyNameFor is the file name a replaced model returns to the ready list under: its own original file name when that is a plain *.gguf name.
func readyNameFor(m ModelManifest, sha string) string {
	n := strings.ToValidUTF8(strings.TrimSpace(m.FileName), "")
	if checkIncomingName(n) != nil || !strings.HasSuffix(strings.ToLower(n), ".gguf") || strings.HasPrefix(n, ".") || n == assistantModelFile {
		stem := strings.TrimSpace(m.Name)
		if stem == "" || stem == assistantModelFallback {
			stem = "model"
		}
		n = modelNameOf(stem) + ".gguf"
		if checkIncomingName(n) != nil || strings.HasPrefix(n, ".") {
			n = "model.gguf"
		}
		if n == assistantModelFile && len(sha) >= 8 {
			n = "model-" + sha[:8] + ".gguf"
		}
	}
	return n
}

// distinctName keeps both files when a different file already uses the name: <stem>-<first 8 of the SHA-256>.gguf.
func distinctName(name, sha string, try int) string {
	stem := strings.TrimSuffix(name, name[len(name)-5:])
	suffix := sha
	if len(suffix) > 8 {
		suffix = suffix[:8]
	}
	if try > 0 {
		suffix = fmt.Sprintf("%s-%d", suffix, try+1)
	}
	return stem + "-" + suffix + ".gguf"
}

// keepPrevious puts the active model back into the ready list under its own name (step 1 above). It returns the name, whether the data is already
// in the list under a name (so nothing is linked), and whether the hard link was impossible (the caller then renames instead). Called with modelMu held.
func (s *AssistantService) keepPrevious(ctx context.Context, prev ModelManifest, fi os.FileInfo) (kept string, linked, noLink bool, err error) {
	if err := os.MkdirAll(s.incomingPath(), 0o755); err != nil {
		return "", false, false, err
	}
	sha := prev.SHA256
	if prev.Size > 0 && prev.Size != fi.Size() {
		prev, sha = ModelManifest{Name: prev.Name}, "" // a manifest that does not describe the file
	}
	getSHA := func() (string, error) {
		if sha == "" {
			var e error
			if sha, e = sha256File(ctx, s.modelPath()); e != nil {
				return "", e
			}
		}
		return sha, nil
	}
	name := readyNameFor(prev, sha)
	for try := 0; try < libraryNameTries; try++ {
		target := filepath.Join(s.incomingPath(), name)
		tfi, terr := os.Lstat(target)
		switch {
		case terr != nil && errors.Is(terr, os.ErrNotExist):
			if lerr := s.linkFn()(s.modelPath(), target); lerr != nil {
				if errors.Is(lerr, os.ErrExist) {
					continue
				}
				log.Printf("[assistant] could not hard-link the active model into %s (%v); it will be renamed instead", assistantIncomingDir, lerr)
				return name, false, true, nil
			}
			if sha != "" { // never hash a large file just to note it down: the index is an optimisation
				if nfi, e := os.Lstat(target); e == nil {
					s.libraryRemember(name, sha, nfi)
				}
			}
			return name, true, false, nil
		case terr != nil:
			return "", false, false, terr
		case os.SameFile(tfi, fi):
			if sha != "" && s.libraryKnownSHA(name) == "" {
				s.libraryRemember(name, sha, tfi)
			}
			return name, true, false, nil
		case tfi.Mode().IsRegular() && tfi.Size() == fi.Size():
			// Same size under the same name: the same content is not duplicated, different content gets a distinct name.
			want, herr := getSHA()
			if herr != nil {
				return "", false, false, herr
			}
			got := s.libraryKnownSHA(name)
			if got == "" {
				if got, herr = sha256File(ctx, target); herr != nil {
					return "", false, false, herr
				}
			}
			if got == want {
				s.libraryRemember(name, got, tfi)
				return name, true, false, nil
			}
			fallthrough
		default:
			h, herr := getSHA()
			if herr != nil {
				return "", false, false, herr
			}
			name = distinctName(readyNameFor(prev, sha), h, try)
		}
	}
	return "", false, false, errL("hazır modeller listesinde önceki model için boş bir ad bulunamadı", "no free name for the previous model in the ready list")
}

// linkFn is the hard-link call (replaceable in tests to simulate a filesystem without links).
func (s *AssistantService) linkFn() func(oldname, newname string) error {
	if s.link != nil {
		return s.link
	}
	return os.Link
}

// ---- the swap record (crash recovery) ----

// pendingSwap is model.json.next: the manifest of the model being put in place plus the identity of its file.
type pendingSwap struct {
	ModelManifest
	MTimeNS int64  `json:"mtime_ns"`
	Src     string `json:"src,omitempty"` // where the file comes from, for the no-hard-link order
}

func (s *AssistantService) writePending(p pendingSwap) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(s.pendingPath(), append(b, '\n'), 0o644)
}

func (s *AssistantService) readPending() (pendingSwap, bool) {
	b, err := os.ReadFile(s.pendingPath())
	if err != nil {
		return pendingSwap{}, false
	}
	var p pendingSwap
	if json.Unmarshal(b, &p) != nil || p.Size <= 0 {
		return pendingSwap{}, false
	}
	return p, true
}

// recoverModelSwap finishes or drops an interrupted replacement (see the order above). Idempotent; runs once at start, before anything reads the model.
func (s *AssistantService) recoverModelSwap() {
	if s == nil || !s.localDir() {
		return
	}
	if _, err := os.Lstat(s.pendingPath()); err != nil {
		return
	}
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	p, ok := s.readPending()
	if !ok {
		_ = os.Remove(s.pendingPath())
		return
	}
	same := func(path string) bool {
		fi, err := os.Lstat(path)
		return err == nil && fi.Mode().IsRegular() && fi.Size() == p.Size && fi.ModTime().UnixNano() == p.MTimeNS
	}
	switch {
	case same(s.modelPath()):
		// Step 3 happened: finish 4 and 5.
		if err := s.writeManifest(p.ModelManifest); err != nil {
			log.Printf("[assistant] could not finish the interrupted model replacement: %v", err)
			return
		}
		_ = s.bumpGeneration()
		_ = os.Remove(s.pendingPath())
		log.Printf("[assistant] finished an interrupted model replacement: %s is the active model", p.Name)
	case s.activeFileInfo() == nil && p.Src != "" && same(p.Src):
		// No-hard-link order: the previous model was moved away, the new file never arrived.
		if err := os.Rename(p.Src, s.modelPath()); err != nil {
			log.Printf("[assistant] could not finish the interrupted model replacement: %v", err)
			return
		}
		if err := s.writeManifest(p.ModelManifest); err == nil {
			_ = s.bumpGeneration()
			_ = os.Remove(s.pendingPath())
			log.Printf("[assistant] finished an interrupted model replacement: %s is the active model", p.Name)
		}
	default:
		_ = os.Remove(s.pendingPath()) // step 3 never happened: the active model is untouched
	}
}

// ---- deactivation ----

// deactivateModel turns the local model off WITHOUT deleting it: the active model returns to the ready list under its own name (the same hard link as a switch;
// a rename on a volume that cannot link), then model.gguf and model.json are removed and the generation changes, so the assistant service stops the server and
// waits for a model. Order (every point leaves the model in the ready list or still active, no file is lost): 1. link model.gguf -> incoming/<name> (still active);
// 2. remove model.gguf (the data lives on under its incoming/ name); 3. remove model.json (model.gguf first: a lone manifest is only stale, while a lone model.gguf
// would be adopted as an active model again); 4. bump the generation. Without a link step 1 and 2 are one rename.
func (s *AssistantService) deactivateModel(ctx context.Context, publish bool) (ModelManifest, error) {
	if !s.localDir() {
		return ModelManifest{}, errLf("bu düğümde modeller birimi yok (%s)", "this node has no models volume (%s)", s.dir)
	}
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	return s.deactivateLocked(ctx, publish)
}

func (s *AssistantService) deactivateLocked(ctx context.Context, publish bool) (ModelManifest, error) {
	fi := s.activeFileInfo()
	if fi == nil {
		return ModelManifest{}, errModelNone
	}
	prev, _ := readManifestFile(s.manifestPath())
	kept, _, noLink, err := s.keepPrevious(ctx, prev, fi)
	if err != nil {
		return ModelManifest{}, err
	}
	if noLink {
		if err := os.Rename(s.modelPath(), filepath.Join(s.incomingPath(), kept)); err != nil {
			return ModelManifest{}, err
		}
	} else if err := os.Remove(s.modelPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ModelManifest{}, err
	}
	if err := os.Remove(s.manifestPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return ModelManifest{}, err
	}
	if err := s.bumpGeneration(); err != nil {
		return ModelManifest{}, err
	}
	s.forgetCheck(ctx)
	if publish {
		s.modelPublished(ctx, prev, true, true)
	}
	return prev, nil
}

// ---- the ready list ----

// ReadyModels is what the model card lists: the active model and the ready files.
type ReadyModels struct {
	Dir       string         `json:"dir"`
	Container string         `json:"container,omitempty"`
	Runtime   string         `json:"runtime,omitempty"` // docker | podman | "" (not known)
	Active    *ModelManifest `json:"active,omitempty"`
	Files     []IncomingFile `json:"files"`
}

// readyFiles lists the ready models: the files of incoming/ except the one that is the active model's own data (a hard link of model.gguf).
func (s *AssistantService) readyFiles() ([]IncomingFile, error) {
	list, err := s.listIncoming()
	if err != nil {
		return nil, err
	}
	out := list[:0]
	for _, f := range list {
		if s.isActiveFile(s.incomingFilePath(f.Name)) {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

// containerRuntime tells Docker from Podman by the marker file each runtime puts in a container; "" when neither (or both) is found.
var containerMarkers = struct{ podman, docker string }{"/run/.containerenv", "/.dockerenv"}

func containerRuntime() string {
	_, perr := os.Stat(containerMarkers.podman)
	_, derr := os.Stat(containerMarkers.docker)
	switch {
	case perr == nil && derr != nil:
		return "podman"
	case derr == nil && perr != nil:
		return "docker"
	}
	return ""
}

// readyModels is what the list endpoint answers.
func (s *AssistantService) readyModels() (ReadyModels, error) {
	files, err := s.readyFiles()
	if err != nil {
		return ReadyModels{}, err
	}
	host, _ := os.Hostname()
	out := ReadyModels{Dir: s.incomingPath(), Container: containerRef(host), Runtime: containerRuntime(), Files: files}
	if m, ok := s.model(); ok {
		out.Active = &m
	}
	return out, nil
}

// ---- the same content on one node (cluster follow-ups) ----

// ownReadyWant names the model a node is told to take (the cluster record): its SHA-256 and what is known besides.
type ownReadyWant struct {
	SHA256   string
	Size     int64  // 0: not known
	FileName string // the cluster's file name for the model (the node's display name); empty: the ready file's own name
	AddedAt  string // the cluster's time of the model (keeps the newest-wins comparison stable)
}

// readyFileSHA is the SHA-256 of a settled ready file: from the library record while size and mtime still match, else by hashing it ONCE and recording it.
// ok=false when the file changed while it was being hashed (nothing is recorded then).
func (s *AssistantService) readyFileSHA(ctx context.Context, name string) (string, bool, error) {
	if sum := s.libraryKnownSHA(name); sum != "" {
		return sum, true, nil
	}
	p := s.incomingFilePath(name)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false, err
	}
	sum, err := sha256File(ctx, p)
	if err != nil {
		return "", false, err
	}
	fi2, err := os.Lstat(p)
	if err != nil || fi2.Size() != fi.Size() || !fi2.ModTime().Equal(fi.ModTime()) {
		return "", false, nil
	}
	s.libraryRemember(name, sum, fi2)
	return sum, true, nil
}

// activateOwnReady is the first thing a node does when the cluster says "take model X": it looks for X in its OWN ready list and activates that file instead of
// copying 5 GB from the peer. Rule: a ready file counts when it is a settled regular file, is not being activated, has the wanted size (when known) and its
// SHA-256 equals the wanted one; the SHA-256 comes from the library record (same size and mtime) and otherwise from hashing the file once (recorded afterwards).
// Candidates of another size are never read. found=false when no ready file matches (the caller copies from a peer).
func (s *AssistantService) activateOwnReady(ctx context.Context, w ownReadyWant) (m ModelManifest, found bool, err error) {
	want := strings.ToLower(w.SHA256)
	if want == "" || !s.localDir() {
		return ModelManifest{}, false, nil
	}
	files, err := s.readyFiles()
	if err != nil {
		return ModelManifest{}, false, err
	}
	for _, f := range files {
		if (w.Size > 0 && f.Size != w.Size) || time.Since(f.ModifiedAt) < incomingSettle || s.act.runningFile() == f.Name {
			continue
		}
		sum, ok, herr := s.readyFileSHA(ctx, f.Name)
		if herr != nil {
			if errors.Is(herr, os.ErrNotExist) {
				continue
			}
			return ModelManifest{}, false, herr
		}
		if !ok || sum != want {
			continue
		}
		name := f.Name
		if n := strings.TrimSpace(w.FileName); n != "" && checkIncomingName(n) == nil {
			name = n
		}
		m, err = s.activateFile(ctx, s.incomingFilePath(f.Name), activateOpts{FileName: name, Source: modelSourcePeer, Actor: "system", KnownSHA: sum, WantSHA: want,
			AddedAt: w.AddedAt, NoPublish: true})
		if errors.Is(err, os.ErrNotExist) {
			continue // the file went away meanwhile
		}
		return m, true, err
	}
	return ModelManifest{}, false, nil
}

// mergeDuplicateReady runs after a model was copied from a peer: a ready file with the SAME CONTENT as the new active model but another inode is not kept twice.
// Rule (every condition must hold, else nothing is touched):
//   - the active manifest names a SHA-256 and model.gguf has exactly that size;
//   - the candidate is a settled regular file of incoming/ with that size, not the active inode, not being activated, whose SHA-256 (record or one hash) equals it;
//   - under the model lock it is still the file that was hashed (size, mtime) and model.gguf still is the model that was checked.
//
// The duplicate is then replaced by a HARD LINK to model.gguf under the same name (same data, no extra disk; the name stays in the ready list for later), by
// link-then-rename so the name is never missing; on a volume without links the duplicate is removed instead, because model.gguf holds the identical bytes (the
// only copy is never deleted: model.gguf is verified first). A file of different content is never touched. Returns the names merged.
func (s *AssistantService) mergeDuplicateReady(ctx context.Context) []string {
	if !s.localDir() {
		return nil
	}
	am, ok := readManifestFile(s.manifestPath())
	afi := s.activeFileInfo()
	if !ok || afi == nil || am.SHA256 == "" || am.Size != afi.Size() {
		return nil
	}
	want := strings.ToLower(am.SHA256)
	files, err := s.readyFiles()
	if err != nil {
		return nil
	}
	var merged []string
	for _, f := range files {
		if f.Size != afi.Size() || time.Since(f.ModifiedAt) < incomingSettle || s.act.runningFile() == f.Name {
			continue
		}
		sum, ok, herr := s.readyFileSHA(ctx, f.Name)
		if herr != nil || !ok || sum != want {
			continue
		}
		if s.replaceDuplicateLocked(f, am) {
			merged = append(merged, f.Name)
		}
	}
	return merged
}

func (s *AssistantService) replaceDuplicateLocked(f IncomingFile, am ModelManifest) bool {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	cur, ok := readManifestFile(s.manifestPath())
	afi := s.activeFileInfo()
	if !ok || afi == nil || !strings.EqualFold(cur.SHA256, am.SHA256) || afi.Size() != f.Size || s.act.runningFile() == f.Name {
		return false
	}
	p := s.incomingFilePath(f.Name)
	dfi, err := os.Lstat(p)
	if err != nil || !dfi.Mode().IsRegular() || os.SameFile(dfi, afi) || dfi.Size() != f.Size || !dfi.ModTime().Equal(f.ModifiedAt) {
		return false
	}
	tmp := filepath.Join(s.incomingPath(), ".dedupe-"+f.Name+".tmp")
	_ = os.Remove(tmp)
	if lerr := s.linkFn()(s.modelPath(), tmp); lerr == nil {
		if rerr := os.Rename(tmp, p); rerr != nil {
			_ = os.Remove(tmp)
			return false
		}
	} else if rerr := os.Remove(p); rerr != nil { // no links on this volume: model.gguf holds the same bytes
		return false
	}
	s.libraryForget(f.Name)
	if nfi, e := os.Lstat(p); e == nil {
		s.libraryRemember(f.Name, am.SHA256, nfi)
	}
	log.Printf("[assistant] the ready file %s held the same model as the one just copied; it is not kept twice", f.Name)
	return true
}
