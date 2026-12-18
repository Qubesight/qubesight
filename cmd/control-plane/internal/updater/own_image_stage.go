// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/ownimages"
)

// Staging of an own-image archive that the control plane downloaded from the update channel (docs/plans/INFRA_IMAGES_CHANNEL.md). The control plane holds the channel
// settings, the proxy and the download proof; this service holds the Docker socket and the install directory. The archive reaches <install dir>/infra-images/ the way a patch
// reaches the update service: in chunks that resume where they stopped, with a free-space check first. Nothing is loaded here and nothing is visible to the steps until the
// archive has passed everything at once:
//
//  1. the image must be listed by the signed record in force (a name the record does not list is refused: this endpoint cannot be used to put an arbitrary archive there);
//  2. the byte count and the SHA-256 the signed channel manifest announced;
//  3. the archive's own identity against the signed record: configuration digest and layer list (ownimages.VerifyArchive).
//
// Failure at 2 or 3 removes the partial file: nothing is staged. A staged archive is then found by the MinIO step as any archive of the offline package is ("tar" source: it is
// loaded, and the loaded image is checked against the signed record again before the step goes on).

const (
	ownStageDir      = ".incoming"
	ownStageChunkMax = 64 << 20
	ownStageMargin   = 512 << 20 // free space that must remain beyond the archive itself
	ownStageMaxBytes = 8 << 30
)

// ownStageErr is a refusal with a code and the text in both languages.
type ownStageErr struct {
	Status int
	Code   string
	TR, EN string
	// Received: for an offset error, where the file stands.
	Received int64
}

func (e *ownStageErr) Error() string { return e.EN }

func stageErr(status int, code, tr, en string) *ownStageErr {
	return &ownStageErr{Status: status, Code: code, TR: tr, EN: en}
}

// OwnImageStageStart is the body of the call that opens (or resumes) the staging of one archive.
type OwnImageStageStart struct {
	Ref    string `json:"ref"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// OwnImageStageView is what the stage calls answer.
type OwnImageStageView struct {
	Ref      string `json:"ref"`
	File     string `json:"file"`
	Size     int64  `json:"size"`
	Received int64  `json:"received"`
	Done     bool   `json:"done,omitempty"`
	ImageID  string `json:"image_id,omitempty"`
}

type ownStageMeta struct {
	Ref    string `json:"ref"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ownStageFree is the free-space probe (a seam for the tests).
var ownStageFree = freeBytes

var ownStageSHARe = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ownStager struct{ mu sync.Mutex }

func (e *Engine) ownStageFiles(ref string) (dir, part, meta, final string) {
	file := ownimages.ArchiveFileName(ref)
	dir = filepath.Join(e.installPath(infraImagesDir), ownStageDir)
	return dir, filepath.Join(dir, file+".part"), filepath.Join(dir, file+".json"), filepath.Join(e.installPath(infraImagesDir), file)
}

func (e *Engine) ownStageSigned(ref string) (ownimages.Image, *ownStageErr) {
	im, ok := e.ownImage(ref)
	if !ok {
		return ownimages.Image{}, stageErr(http.StatusConflict, "own_image_no_record",
			"Bu imaj, sürümün imzalı kaydında yok; arşiv kabul edilmedi", "This image is not listed in the signed record of the release; the archive was not accepted")
	}
	return im, nil
}

func ownStageDiscard(part, meta string) {
	_ = os.Remove(part)
	_ = os.Remove(meta)
}

// OwnImageStageBegin opens the staging of the archive of ref (size and SHA-256 are what the signed channel manifest announced) or resumes it: Received says where to go on.
func (e *Engine) OwnImageStageBegin(req OwnImageStageStart) (OwnImageStageView, error) {
	e.ownStage.mu.Lock()
	defer e.ownStage.mu.Unlock()
	if _, serr := e.ownStageSigned(req.Ref); serr != nil {
		return OwnImageStageView{}, serr
	}
	req.SHA256 = strings.ToLower(req.SHA256)
	if req.Size <= 0 || req.Size > ownStageMaxBytes || !ownStageSHARe.MatchString(req.SHA256) {
		return OwnImageStageView{}, stageErr(http.StatusBadRequest, "own_image_request", "Arşiv boyutu ya da SHA-256 değeri geçersiz", "The archive size or SHA-256 is not valid")
	}
	dir, part, meta, _ := e.ownStageFiles(req.Ref)
	view := OwnImageStageView{Ref: req.Ref, File: ownimages.ArchiveFileName(req.Ref), Size: req.Size}
	// a partial file of the same archive resumes; anything else is discarded (one archive per image, one partial file)
	if b, err := os.ReadFile(meta); err == nil {
		var m ownStageMeta
		if json.Unmarshal(b, &m) == nil && m.Ref == req.Ref && m.Size == req.Size && m.SHA256 == req.SHA256 {
			if st, err := os.Stat(part); err == nil && st.Size() <= req.Size {
				view.Received = st.Size()
				return view, nil
			}
		}
		ownStageDiscard(part, meta)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return OwnImageStageView{}, stageErr(http.StatusInternalServerError, "own_image_io", "Hazırlık dizini oluşturulamadı: "+err.Error(), "The staging directory could not be created: "+err.Error())
	}
	free, err := ownStageFree(dir)
	if err == nil && free < uint64(req.Size)+ownStageMargin {
		return OwnImageStageView{}, stageErr(http.StatusInsufficientStorage, "own_image_disk",
			fmt.Sprintf("Diskte yer yok: arşiv %d MB ve %d MB boş yer kalmalı; kurulum diskinde %d MB boş", req.Size>>20, ownStageMargin>>20, free>>20),
			fmt.Sprintf("Not enough disk space: the archive is %d MB and %d MB must stay free; the install disk has %d MB free", req.Size>>20, ownStageMargin>>20, free>>20))
	}
	mb, _ := json.Marshal(ownStageMeta{Ref: req.Ref, Size: req.Size, SHA256: req.SHA256})
	if err := os.WriteFile(meta, mb, 0o600); err != nil {
		return OwnImageStageView{}, stageErr(http.StatusInternalServerError, "own_image_io", "Kayıt yazılamadı: "+err.Error(), "The record could not be written: "+err.Error())
	}
	if f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600); err == nil {
		_ = f.Close()
	} else {
		return OwnImageStageView{}, stageErr(http.StatusInternalServerError, "own_image_io", "Dosya açılamadı: "+err.Error(), "The file could not be opened: "+err.Error())
	}
	return view, nil
}

// OwnImageStageAppend appends one chunk at offset (it must be where the file stands).
func (e *Engine) OwnImageStageAppend(ref string, offset int64, body io.Reader) (OwnImageStageView, error) {
	e.ownStage.mu.Lock()
	defer e.ownStage.mu.Unlock()
	_, part, meta, _ := e.ownStageFiles(ref)
	var m ownStageMeta
	if b, err := os.ReadFile(meta); err != nil || json.Unmarshal(b, &m) != nil || m.Ref != ref {
		return OwnImageStageView{}, stageErr(http.StatusConflict, "own_image_not_open", "Bu arşiv için açık bir aktarım yok", "No transfer is open for this archive")
	}
	view := OwnImageStageView{Ref: ref, File: ownimages.ArchiveFileName(ref), Size: m.Size}
	f, err := os.OpenFile(part, os.O_WRONLY, 0o600)
	if err != nil {
		return OwnImageStageView{}, stageErr(http.StatusConflict, "own_image_not_open", "Bu arşiv için açık bir aktarım yok", "No transfer is open for this archive")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return OwnImageStageView{}, stageErr(http.StatusInternalServerError, "own_image_io", "Dosya okunamadı: "+err.Error(), "The file could not be read: "+err.Error())
	}
	if offset != st.Size() {
		view.Received = st.Size()
		oe := stageErr(http.StatusConflict, "own_image_offset", fmt.Sprintf("Parça kaldığı yerden devam etmiyor (%d bayt alındı)", st.Size()), fmt.Sprintf("The chunk does not continue the file (%d bytes received)", st.Size()))
		oe.Received = st.Size()
		return view, oe
	}
	if _, err := f.Seek(st.Size(), io.SeekStart); err != nil {
		return OwnImageStageView{}, stageErr(http.StatusInternalServerError, "own_image_io", "Dosya konumlanamadı: "+err.Error(), "The file could not be positioned: "+err.Error())
	}
	room := m.Size - st.Size()
	n, cerr := io.Copy(f, io.LimitReader(body, room+1))
	view.Received = st.Size() + n
	if n > room {
		_ = f.Truncate(m.Size)
		view.Received = m.Size
		return view, stageErr(http.StatusRequestEntityTooLarge, "own_image_size", "Arşiv bildirgedeki boyuttan büyük", "The archive is larger than the manifest says")
	}
	if cerr != nil {
		return view, stageErr(http.StatusBadRequest, "own_image_interrupted", "Parça okunurken bağlantı koptu; kaldığı yerden devam edilir", "The connection broke while the chunk was read; it resumes where it stopped")
	}
	if err := f.Sync(); err != nil {
		return view, stageErr(http.StatusInternalServerError, "own_image_io", "Dosya yazılamadı: "+err.Error(), "The file could not be written: "+err.Error())
	}
	return view, nil
}

// OwnImageStageComplete verifies the whole archive (size, SHA-256, identity against the signed record) and only then puts it into infra-images/ with a SHA256SUMS line.
// On any failure the partial file is removed and nothing is staged.
func (e *Engine) OwnImageStageComplete(ctx context.Context, ref string) (OwnImageStageView, error) {
	e.ownStage.mu.Lock()
	defer e.ownStage.mu.Unlock()
	im, serr := e.ownStageSigned(ref)
	if serr != nil {
		return OwnImageStageView{}, serr
	}
	_, part, meta, final := e.ownStageFiles(ref)
	var m ownStageMeta
	if b, err := os.ReadFile(meta); err != nil || json.Unmarshal(b, &m) != nil || m.Ref != ref {
		return OwnImageStageView{}, stageErr(http.StatusConflict, "own_image_not_open", "Bu arşiv için açık bir aktarım yok", "No transfer is open for this archive")
	}
	st, err := os.Stat(part)
	if err != nil {
		return OwnImageStageView{}, stageErr(http.StatusConflict, "own_image_not_open", "Bu arşiv için açık bir aktarım yok", "No transfer is open for this archive")
	}
	view := OwnImageStageView{Ref: ref, File: ownimages.ArchiveFileName(ref), Size: m.Size, Received: st.Size()}
	if st.Size() != m.Size {
		return view, stageErr(http.StatusConflict, "own_image_incomplete", fmt.Sprintf("Arşiv tamamlanmadı (%d/%d bayt)", st.Size(), m.Size), fmt.Sprintf("The archive is not complete (%d/%d bytes)", st.Size(), m.Size))
	}
	if err := ctx.Err(); err != nil {
		return view, err
	}
	sum, err := fileSHA256Ctx(ctx, part)
	if err != nil {
		return view, stageErr(http.StatusInternalServerError, "own_image_io", "Arşiv okunamadı: "+err.Error(), "The archive could not be read: "+err.Error())
	}
	if sum != m.SHA256 {
		ownStageDiscard(part, meta)
		return view, stageErr(http.StatusUnprocessableEntity, "own_image_sha256",
			"İndirilen arşivin SHA-256 değeri imzalı kanal bildirgesindekiyle tutmuyor; hiçbir şey yüklenmedi, dosya silindi",
			"The SHA-256 of the downloaded archive does not match the signed channel manifest; nothing was loaded and the file was removed")
	}
	if verr := ownimages.VerifyArchive(part, ref, im); verr != nil {
		ownStageDiscard(part, meta)
		code, tr, en := "own_image_identity", "", ""
		var ae *ownimages.ArchiveError
		if errors.As(verr, &ae) {
			if ae.Kind == ownimages.ArchiveUnreadable {
				code = "own_image_unreadable"
			}
			tr, en = ae.Text()
		} else {
			tr, en = verr.Error(), verr.Error()
		}
		return view, stageErr(http.StatusUnprocessableEntity, code, tr+"; hiçbir şey yüklenmedi, dosya silindi", en+"; nothing was loaded and the file was removed")
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return view, stageErr(http.StatusInternalServerError, "own_image_io", "infra-images dizini oluşturulamadı: "+err.Error(), "infra-images could not be created: "+err.Error())
	}
	if err := os.Rename(part, final); err != nil {
		return view, stageErr(http.StatusInternalServerError, "own_image_io", "Arşiv yerine konamadı: "+err.Error(), "The archive could not be put in place: "+err.Error())
	}
	_ = os.Chmod(final, 0o644)
	_ = os.Remove(meta)
	if err := writeSumsLine(filepath.Join(filepath.Dir(final), "SHA256SUMS"), filepath.Base(final), sum); err != nil {
		_ = os.Remove(final)
		return view, stageErr(http.StatusInternalServerError, "own_image_io", "SHA256SUMS yazılamadı: "+err.Error(), "SHA256SUMS could not be written: "+err.Error())
	}
	view.Done, view.ImageID = true, im.ID
	return view, nil
}

// OwnImageStageCancel drops a partial transfer.
func (e *Engine) OwnImageStageCancel(ref string) {
	e.ownStage.mu.Lock()
	defer e.ownStage.mu.Unlock()
	_, part, meta, _ := e.ownStageFiles(ref)
	ownStageDiscard(part, meta)
}

// writeSumsLine puts "<sha>  <file>" into the SHA256SUMS next to the archives (an older line for the same file is replaced; every other line stays).
func writeSumsLine(sumsPath, file, sum string) error {
	old, _ := os.ReadFile(sumsPath)
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(old), "\n"), "\n") {
		f := strings.Fields(l)
		if l == "" || (len(f) == 2 && strings.TrimPrefix(f[1], "*") == file) {
			continue
		}
		out = append(out, l)
	}
	out = append(out, sum+"  "+file)
	tmp := sumsPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(out, "\n")+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, sumsPath)
}

func fileSHA256Ctx(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		h.Write(buf[:n])
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ---- HTTP ----

func (s *Server) ownStageError(w http.ResponseWriter, err error) {
	var se *ownStageErr
	if errors.As(err, &se) {
		body := map[string]any{"error": se.Code, "message": se.TR, "message_en": se.EN}
		if se.Code == "own_image_offset" {
			body["received"] = se.Received
		}
		respondJSON(w, se.Status, body)
		return
	}
	respondJSON(w, http.StatusInternalServerError, infraAPIError{Code: "own_image_io", Message: "Beklenmeyen hata: " + err.Error(), MessageEN: "Unexpected error: " + err.Error()})
}

func (s *Server) handleOwnImageStageBegin(w http.ResponseWriter, r *http.Request) {
	var req OwnImageStageStart
	if !decodeBodyMax(w, r, &req, 16<<10) {
		return
	}
	v, err := s.Eng.OwnImageStageBegin(req)
	if err != nil {
		s.ownStageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, v)
}

func (s *Server) handleOwnImageStageChunk(w http.ResponseWriter, r *http.Request) {
	offset, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || offset < 0 {
		writeErr(w, http.StatusBadRequest, "bad_request", "offset must be a non-negative integer")
		return
	}
	body := http.MaxBytesReader(w, r.Body, ownStageChunkMax)
	v, err := s.Eng.OwnImageStageAppend(r.URL.Query().Get("ref"), offset, body)
	if err != nil {
		s.ownStageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, v)
}

func (s *Server) handleOwnImageStageComplete(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	v, err := s.Eng.OwnImageStageComplete(ctx, r.URL.Query().Get("ref"))
	if err != nil {
		s.ownStageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, v)
}

func (s *Server) handleOwnImageStageCancel(w http.ResponseWriter, r *http.Request) {
	s.Eng.OwnImageStageCancel(r.URL.Query().Get("ref"))
	respondJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
