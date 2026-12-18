// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Resumable model upload (/api/v1/analysis/assistant/model/uploads), modelled on the signed-patch upload (patch_uploads.go, updater/uploads.go): create ->
// PUT chunks at an offset (optional X-Chunk-SHA256; a repeated chunk is compared with what is on disk and acknowledged) -> complete; GET resumes, DELETE
// cancels. One slot per node. A paused partial upload expires. Everything happens in this process on the models volume (uploads/ staging, so the
// final rename to model.gguf is atomic); the updater is not involved.

const (
	modelUploadMaxDefault   = int64(16) << 30
	modelUploadChunkMax     = int64(64) << 20
	modelUploadHeadBytes    = int64(1) << 20
	modelUploadIdleDefault  = 60 * time.Second
	modelUploadExpireDef    = 6 * time.Hour
	modelUploadResultKeep   = 15 * time.Minute
	modelUploadMarginMin    = int64(1) << 30
	modelUploadVerifyBudget = 6 * time.Hour
)

const (
	modelUpReceiving = "receiving"
	modelUpVerifying = "verifying"
	modelUpDone      = "done"
	modelUpFailed    = "failed"
)

// modelUploadIDRe: ids are "mu-" + 32 random hex characters (unguessable); every path under uploads/ is built from an id that matched this.
var modelUploadIDRe = regexp.MustCompile(`^mu-[0-9a-f]{32}$`)

// modelUploadErr is an upload failure with its HTTP status, a stable code and bilingual text.
type modelUploadErr struct {
	status int
	code   string
	loc    Loc
	extra  map[string]any
}

func (e *modelUploadErr) Error() string { return e.loc.TR }

func upErr(status int, code string, loc Loc, kv ...any) *modelUploadErr {
	e := &modelUploadErr{status: status, code: code, loc: loc}
	for i := 0; i+1 < len(kv); i += 2 {
		if e.extra == nil {
			e.extra = map[string]any{}
		}
		e.extra[fmt.Sprint(kv[i])] = kv[i+1]
	}
	return e
}

// modelError writes the standard bilingual error body plus a stable "code" (and optional extra fields).
func modelError(w http.ResponseWriter, status int, code string, msg Loc, extra map[string]any) {
	body := map[string]any{"status": "failed", "code": code, "error": msg.TR, "detail": msg.TR}
	if msg.EN != "" && msg.EN != msg.TR {
		body["error_en"], body["detail_en"] = msg.EN, msg.EN
	}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, body)
}

// writeModelErr maps any error to a response: an upload error keeps its status and code, a bilingual error a 422, anything else a 500.
func writeModelErr(w http.ResponseWriter, err error) {
	var ue *modelUploadErr
	if errors.As(err, &ue) {
		modelError(w, ue.status, ue.code, ue.loc, ue.extra)
		return
	}
	var lt locText
	if errors.As(err, &lt) {
		modelError(w, http.StatusUnprocessableEntity, "refused", locOfErr(err), nil)
		return
	}
	modelError(w, http.StatusInternalServerError, "internal", locOfErr(err), nil)
}

// ModelUploadLimits tells the client what an upload may be (the patch upload's field names).
type ModelUploadLimits struct {
	ChunkMaxBytes int64 `json:"chunk_max_bytes"`
	HeadBytes     int64 `json:"head_bytes"`
	MaxBytes      int64 `json:"max_upload_bytes"`
	IdleSeconds   int   `json:"idle_timeout_seconds"`
	ExpireSeconds int   `json:"expire_seconds"`
}

// ModelUploadView is the public form of an upload.
type ModelUploadView struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind"`
	Filename     string     `json:"filename"`
	Size         int64      `json:"size"`
	Received     int64      `json:"received"`
	StartedBy    string     `json:"started_by"`
	StartedAt    time.Time  `json:"started_at"`
	LastActivity time.Time  `json:"last_activity"`
	State        string     `json:"state"` // receiving | verifying | done | failed
	Active       bool       `json:"active"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	Error        string     `json:"error,omitempty"` // failed: code
	Message      string     `json:"message,omitempty"`
	MessageEN    string     `json:"message_en,omitempty"`
}

type modelUploadRec struct {
	ID             string    `json:"id"`
	Filename       string    `json:"filename"`
	Size           int64     `json:"size"`
	HeadSHA256     string    `json:"head_sha256"`
	ExpectedSHA256 string    `json:"expected_sha256,omitempty"`
	StartedBy      string    `json:"started_by"`
	StartedAt      time.Time `json:"started_at"`
	LastActivity   time.Time `json:"last_activity"`
	Received       int64     `json:"received"`
	State          string    `json:"state"`
}

type modelUpload struct {
	rec      modelUploadRec
	work     chan struct{} // capacity 1: the request that writes
	reader   *modelChunkReader
	gone     bool
	activity atomic.Int64
	done     chan struct{} // closed when verification ends
	result   *ModelManifest
	failure  *modelUploadErr
	endedAt  time.Time
}

// modelUploads is the upload slot of this node. The zero value works; free, now and the limits are replaced in tests.
type modelUploads struct {
	mu       sync.Mutex
	svc      *AssistantService
	loaded   bool
	items    map[string]*modelUpload
	free     func(dir string) (uint64, error)
	now      func() time.Time
	maxBytes int64
	chunkMax int64
	idle     time.Duration
	expire   time.Duration
}

func statfsFree(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

func (m *modelUploads) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *modelUploads) maxSize() int64 {
	if m.maxBytes > 0 {
		return m.maxBytes
	}
	if v := parseInt64(os.Getenv("QUBESIGHT_MODEL_UPLOAD_MAX_BYTES")); v > 0 {
		return v
	}
	return modelUploadMaxDefault
}

func (m *modelUploads) chunkLimit() int64 {
	if m.chunkMax > 0 {
		return m.chunkMax
	}
	return modelUploadChunkMax
}

func (m *modelUploads) idleFor() time.Duration {
	if m.idle > 0 {
		return m.idle
	}
	return modelUploadIdleDefault
}

func (m *modelUploads) expireAfter() time.Duration {
	if m.expire > 0 {
		return m.expire
	}
	return modelUploadExpireDef
}

func (m *modelUploads) limits() ModelUploadLimits {
	return ModelUploadLimits{ChunkMaxBytes: m.chunkLimit(), HeadBytes: modelUploadHeadBytes, MaxBytes: m.maxSize(),
		IdleSeconds: int(m.idleFor() / time.Second), ExpireSeconds: int(m.expireAfter() / time.Second)}
}

// start binds the slot to its service and loads partial uploads left on disk (resumable after a control-plane restart).
func (m *modelUploads) start(s *AssistantService) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked(s)
}

func (m *modelUploads) ensureLocked(s *AssistantService) {
	if m.loaded {
		return
	}
	m.loaded, m.svc = true, s
	if m.items == nil {
		m.items = map[string]*modelUpload{}
	}
	ents, err := os.ReadDir(s.uploadsPath())
	if err != nil {
		return
	}
	for _, e := range ents {
		id := e.Name()
		if !e.IsDir() || !modelUploadIDRe.MatchString(id) {
			continue // not ours (the peer copy's partial file lives here too)
		}
		b, err := os.ReadFile(filepath.Join(s.uploadsPath(), id, "meta.json"))
		var rec modelUploadRec
		if err != nil || json.Unmarshal(b, &rec) != nil || rec.ID != id || rec.State != modelUpReceiving {
			_ = os.RemoveAll(filepath.Join(s.uploadsPath(), id))
			continue
		}
		if fi, err := os.Stat(filepath.Join(s.uploadsPath(), id, "data")); err != nil || fi.Size() < rec.Received {
			_ = os.RemoveAll(filepath.Join(s.uploadsPath(), id))
			continue
		} else if fi.Size() > rec.Received {
			_ = os.Truncate(filepath.Join(s.uploadsPath(), id, "data"), rec.Received)
		}
		m.items[id] = &modelUpload{rec: rec, work: make(chan struct{}, 1)}
	}
}

func (m *modelUploads) dir(id string) string  { return filepath.Join(m.svc.uploadsPath(), id) }
func (m *modelUploads) data(id string) string { return filepath.Join(m.svc.uploadsPath(), id, "data") }

func (m *modelUploads) save(e *modelUpload) error {
	b, err := json.Marshal(e.rec)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(m.dir(e.rec.ID), "meta.json"), b, 0o600)
}

func (m *modelUploads) activeLocked(e *modelUpload, now time.Time) bool {
	if e.reader != nil {
		return true
	}
	return e.rec.State == modelUpReceiving && now.Sub(time.Unix(0, e.activity.Load())) < m.idleFor()+5*time.Second
}

func (m *modelUploads) viewLocked(e *modelUpload, now time.Time) ModelUploadView {
	v := ModelUploadView{ID: e.rec.ID, Kind: "chunked", Filename: e.rec.Filename, Size: e.rec.Size, Received: e.rec.Received, StartedBy: e.rec.StartedBy,
		StartedAt: e.rec.StartedAt, LastActivity: e.rec.LastActivity, State: e.rec.State, Active: m.activeLocked(e, now)}
	if e.rec.State == modelUpReceiving {
		t := e.rec.LastActivity.Add(m.expireAfter())
		v.ExpiresAt = &t
	}
	if e.failure != nil {
		v.Error, v.Message, v.MessageEN = e.failure.code, e.failure.loc.TR, e.failure.loc.EN
	}
	return v
}

func (m *modelUploads) removeLocked(e *modelUpload) {
	e.gone = true
	if e.reader != nil {
		e.reader.interrupt(errUploadCancelled)
	}
	delete(m.items, e.rec.ID)
	_ = os.RemoveAll(m.dir(e.rec.ID))
}

func (m *modelUploads) sortedLocked() []*modelUpload {
	out := make([]*modelUpload, 0, len(m.items))
	for _, e := range m.items {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rec.StartedAt.Before(out[j].rec.StartedAt) })
	return out
}

// sweepLocked drops paused partial uploads past their expiry and old finished records.
func (m *modelUploads) sweepLocked(now time.Time) {
	for _, e := range m.sortedLocked() {
		switch e.rec.State {
		case modelUpReceiving:
			if !m.activeLocked(e, now) && now.Sub(e.rec.LastActivity) > m.expireAfter() {
				m.removeLocked(e)
			}
		case modelUpDone, modelUpFailed:
			if now.Sub(e.endedAt) > modelUploadResultKeep {
				delete(m.items, e.rec.ID)
			}
		}
	}
}

func (s *AssistantService) startUploadSweeper(ctx context.Context) {
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.up.mu.Lock()
				if s.up.loaded {
					s.up.sweepLocked(s.up.clock())
				}
				s.up.mu.Unlock()
			}
		}
	}()
}

var (
	errUploadCancelled   = errors.New("upload cancelled")
	errUploadPreempted   = errors.New("a newer request for the same upload took over")
	errUploadInterrupted = errors.New("upload interrupted")
)

func sanitizeUploadName(n string) string {
	n = strings.ToValidUTF8(strings.TrimSpace(n), "")
	n = strings.ReplaceAll(n, "\\", "/")
	if i := strings.LastIndex(n, "/"); i >= 0 {
		n = n[i+1:]
	}
	n = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, n)
	if r := []rune(n); len(r) > 200 {
		n = string(r[:200])
	}
	return n
}

// roomFor refuses when the volume cannot take the rest of an upload plus a margin (the model is renamed in place, so nothing more is needed at the end).
func (m *modelUploads) roomFor(dir string, size, received int64) *modelUploadErr {
	free := m.free
	if free == nil {
		free = statfsFree
	}
	if received < 0 || received > size {
		received = 0
	}
	margin := max(modelUploadMarginMin, size/20)
	need := uint64(size-received) + uint64(margin)
	have, err := free(dir)
	if err != nil || need <= have {
		return nil
	}
	return upErr(http.StatusInsufficientStorage, "disk_full",
		Lf("modeller biriminde yeterli boş alan yok: %d MiB gerekli, %d MiB boş", "not enough free space on the models volume: %d MiB needed, %d MiB free", need>>20, have>>20),
		"needed_bytes", need, "free_bytes", have)
}

func isHex64(s string) bool { return sha256Re.MatchString(s) }

// ---- API (used by the handlers) ----

func (s *AssistantService) uploadList() (ModelUploadLimits, []ModelUploadView, error) {
	if !s.localDir() {
		return s.up.limits(), nil, noVolumeErr(s)
	}
	m := &s.up
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked(s)
	now := m.clock()
	m.sweepLocked(now)
	out := []ModelUploadView{}
	for _, e := range m.sortedLocked() {
		out = append(out, m.viewLocked(e, now))
	}
	return m.limits(), out, nil
}

func noVolumeErr(s *AssistantService) *modelUploadErr {
	return upErr(http.StatusConflict, "no_models_volume",
		Lf("bu düğümde modeller birimi yok (%s): modeli asistan servisinin çalıştığı düğümde yükleyin", "this node has no models volume (%s): upload the model on the node that runs the assistant service", s.dir))
}

// current is the upload (not yet finished) the status response shows.
func (m *modelUploads) current() *ModelUploadView {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.loaded {
		return nil
	}
	now := m.clock()
	for _, e := range m.sortedLocked() {
		if e.rec.State == modelUpReceiving || e.rec.State == modelUpVerifying {
			v := m.viewLocked(e, now)
			return &v
		}
	}
	return nil
}

func (s *AssistantService) uploadGet(id string) (ModelUploadView, error) {
	if !modelUploadIDRe.MatchString(id) {
		return ModelUploadView{}, upErr(http.StatusBadRequest, "bad_id", L("geçersiz yükleme kimliği", "invalid upload id"))
	}
	if !s.localDir() {
		return ModelUploadView{}, noVolumeErr(s)
	}
	m := &s.up
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked(s)
	e := m.items[id]
	if e == nil {
		return ModelUploadView{}, errUploadNotFound()
	}
	return m.viewLocked(e, m.clock()), nil
}

func errUploadNotFound() *modelUploadErr {
	return upErr(http.StatusNotFound, "not_found", L("yükleme bulunamadı (süresi dolmuş ya da vazgeçilmiş olabilir)", "upload not found (it may have expired or been cancelled)"))
}

// ModelUploadRequest starts (or resumes) an upload.
type ModelUploadRequest struct {
	Filename       string `json:"filename"`
	Size           int64  `json:"size"`
	HeadSHA256     string `json:"head_sha256"`
	ExpectedSHA256 string `json:"sha256"`
}

func (s *AssistantService) uploadCreate(req ModelUploadRequest, operator string) (ModelUploadView, bool, error) {
	req.Filename = sanitizeUploadName(req.Filename)
	req.HeadSHA256 = strings.ToLower(strings.TrimSpace(req.HeadSHA256))
	req.ExpectedSHA256 = strings.ToLower(strings.TrimSpace(req.ExpectedSHA256))
	switch {
	case req.Filename == "":
		return ModelUploadView{}, false, upErr(http.StatusBadRequest, "bad_request", L("dosya adı gerekli", "a file name is required"))
	case !strings.HasSuffix(strings.ToLower(req.Filename), ".gguf"):
		return ModelUploadView{}, false, upErr(http.StatusUnprocessableEntity, "not_gguf", L("yalnız .gguf dosyaları kabul edilir", "only .gguf files are accepted"))
	case req.Size <= 0:
		return ModelUploadView{}, false, upErr(http.StatusBadRequest, "bad_request", L("dosya boyutu pozitif olmalı", "the file size must be positive"))
	case !isHex64(req.HeadSHA256):
		return ModelUploadView{}, false, upErr(http.StatusBadRequest, "bad_request", L("head_sha256 64 onaltılık karakter olmalı", "head_sha256 must be 64 hexadecimal characters"))
	case req.ExpectedSHA256 != "" && !isHex64(req.ExpectedSHA256):
		return ModelUploadView{}, false, upErr(http.StatusBadRequest, "bad_request", L("sha256 64 onaltılık karakter olmalı", "sha256 must be 64 hexadecimal characters"))
	}
	if !s.localDir() {
		return ModelUploadView{}, false, noVolumeErr(s)
	}
	m := &s.up
	if req.Size > m.maxSize() {
		return ModelUploadView{}, false, upErr(http.StatusRequestEntityTooLarge, "too_large",
			Lf("dosya izin verilen en büyük boyutu aşıyor (%d GiB)", "the file exceeds the largest allowed size (%d GiB)", m.maxSize()>>30), "max_upload_bytes", m.maxSize())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked(s)
	now := m.clock()
	m.sweepLocked(now)
	for _, e := range m.sortedLocked() {
		r := e.rec
		if r.State != modelUpReceiving || r.Filename != req.Filename || r.Size != req.Size || r.HeadSHA256 != req.HeadSHA256 {
			continue
		}
		if r.StartedBy != operator && m.activeLocked(e, now) {
			return ModelUploadView{}, false, m.busyErr(e, now)
		}
		if err := m.roomFor(s.dir, r.Size, r.Received); err != nil {
			return ModelUploadView{}, false, err
		}
		e.rec.ExpectedSHA256, e.rec.LastActivity = req.ExpectedSHA256, now
		e.activity.Store(now.UnixNano())
		if err := m.save(e); err != nil {
			return ModelUploadView{}, false, err
		}
		return m.viewLocked(e, now), true, nil
	}
	for _, e := range m.sortedLocked() {
		if e.rec.State == modelUpVerifying || (e.rec.State == modelUpReceiving && m.activeLocked(e, now)) {
			return ModelUploadView{}, false, m.busyErr(e, now)
		}
	}
	for _, e := range m.sortedLocked() { // paused partial uploads of other files give way
		if e.rec.State == modelUpReceiving {
			m.removeLocked(e)
		}
	}
	if err := m.roomFor(s.dir, req.Size, 0); err != nil {
		return ModelUploadView{}, false, err
	}
	id := "mu-" + randHex(16)
	if err := os.MkdirAll(m.dir(id), 0o700); err != nil {
		return ModelUploadView{}, false, err
	}
	if err := os.WriteFile(m.data(id), nil, 0o600); err != nil {
		_ = os.RemoveAll(m.dir(id))
		return ModelUploadView{}, false, err
	}
	e := &modelUpload{work: make(chan struct{}, 1), rec: modelUploadRec{ID: id, Filename: req.Filename, Size: req.Size, HeadSHA256: req.HeadSHA256,
		ExpectedSHA256: req.ExpectedSHA256, StartedBy: operator, StartedAt: now, LastActivity: now, State: modelUpReceiving}}
	e.activity.Store(now.UnixNano())
	if err := m.save(e); err != nil {
		_ = os.RemoveAll(m.dir(id))
		return ModelUploadView{}, false, err
	}
	m.items[id] = e
	return m.viewLocked(e, now), false, nil
}

func (m *modelUploads) busyErr(e *modelUpload, now time.Time) *modelUploadErr {
	return upErr(http.StatusConflict, "upload_busy",
		Lf("başka bir model yüklemesi sürüyor (%s)", "another model upload is in progress (%s)", e.rec.StartedBy), "upload", m.viewLocked(e, now))
}

// modelChunkReader is the body of one chunk request; interrupt makes a pending read fail at once (a newer request for the same upload takes over).
type modelChunkReader struct {
	body io.Reader
	rc   *http.ResponseController
	mu   sync.Mutex
	why  error
}

func (t *modelChunkReader) stopped() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.why
}

func (t *modelChunkReader) interrupt(reason error) {
	t.mu.Lock()
	if t.why == nil {
		t.why = reason
	}
	t.mu.Unlock()
	if t.rc != nil {
		_ = t.rc.SetReadDeadline(time.Now())
	}
}

func (t *modelChunkReader) Read(p []byte) (int, error) {
	if err := t.stopped(); err != nil {
		return 0, err
	}
	n, err := t.body.Read(p)
	if err != nil && err != io.EOF {
		if e := t.stopped(); e != nil {
			err = e
		}
	}
	return n, err
}

// sameBytes reads n bytes from a and b and reports a conflict at the first difference.
func sameBytes(a, b io.Reader, n int64) error {
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for n > 0 {
		k := int64(len(bufA))
		if n < k {
			k = n
		}
		if _, err := io.ReadFull(a, bufA[:k]); err != nil {
			return err
		}
		if _, err := io.ReadFull(b, bufB[:k]); err != nil {
			return err
		}
		if string(bufA[:k]) != string(bufB[:k]) {
			return upErr(http.StatusConflict, "chunk_conflict", L("parça, bu ofsette daha önce alınan baytlardan farklı", "the chunk differs from the bytes already received at that offset"))
		}
		n -= k
	}
	return nil
}

// uploadChunk writes one chunk of n bytes starting at offset. A chunk that ends inside what is already on disk is compared with it and acknowledged (a
// repeated chunk is harmless); a chunk that would leave a gap is refused with the offset the upload stands at.
func (s *AssistantService) uploadChunk(ctx context.Context, id string, offset, n int64, body io.Reader, rc *http.ResponseController, chunkSHA string) (ModelUploadView, error) {
	chunkSHA = strings.ToLower(strings.TrimSpace(chunkSHA))
	if !modelUploadIDRe.MatchString(id) {
		return ModelUploadView{}, upErr(http.StatusBadRequest, "bad_id", L("geçersiz yükleme kimliği", "invalid upload id"))
	}
	if chunkSHA != "" && !isHex64(chunkSHA) {
		return ModelUploadView{}, upErr(http.StatusBadRequest, "bad_request", L("X-Chunk-SHA256 64 onaltılık karakter olmalı", "X-Chunk-SHA256 must be 64 hexadecimal characters"))
	}
	m := &s.up
	if n <= 0 {
		return ModelUploadView{}, upErr(http.StatusLengthRequired, "length_required", L("parça Content-Length ile gönderilmeli", "a chunk must carry a Content-Length"))
	}
	if n > m.chunkLimit() {
		return ModelUploadView{}, upErr(http.StatusRequestEntityTooLarge, "chunk_too_large", L("parça çok büyük", "the chunk is too large"), "chunk_max_bytes", m.chunkLimit())
	}
	if !s.localDir() {
		return ModelUploadView{}, noVolumeErr(s)
	}
	m.mu.Lock()
	m.ensureLocked(s)
	now := m.clock()
	m.sweepLocked(now)
	e := m.items[id]
	if e == nil {
		m.mu.Unlock()
		return ModelUploadView{}, errUploadNotFound()
	}
	if err := m.receivingErrLocked(e); err != nil {
		v := m.viewLocked(e, now)
		m.mu.Unlock()
		return v, err
	}
	if offset < 0 || offset+n > e.rec.Size {
		v := m.viewLocked(e, now)
		m.mu.Unlock()
		return v, upErr(http.StatusBadRequest, "bad_request", Lf("parça [%d, %d) bildirilen boyutun (%d) dışında", "the chunk [%d, %d) lies outside the announced size (%d)", offset, offset+n, e.rec.Size))
	}
	if offset > e.rec.Received {
		v := m.viewLocked(e, now)
		m.mu.Unlock()
		return v, upErr(http.StatusConflict, "offset_mismatch", Lf("ofset uyuşmuyor: yükleme %d baytta", "offset mismatch: the upload stands at %d bytes", e.rec.Received), "received", e.rec.Received, "upload", v)
	}
	// The newest request for an upload wins: a request left hanging by a broken connection would otherwise hold it until its idle timeout.
	if e.reader != nil {
		e.reader.interrupt(errUploadPreempted)
	}
	tr := &modelChunkReader{body: body, rc: rc}
	e.reader = tr
	e.activity.Store(now.UnixNano())
	m.mu.Unlock()

	// Wait for the previous request to leave.
	acquired := false
	t := time.NewTimer(m.idleFor() + 5*time.Second)
	select {
	case e.work <- struct{}{}:
		acquired = true
	case <-ctx.Done():
	case <-t.C:
	}
	t.Stop()
	finish := func(err error) (ModelUploadView, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if e.reader == tr {
			e.reader = nil
		}
		return m.viewLocked(e, m.clock()), err
	}
	if !acquired {
		return finish(upErr(http.StatusConflict, "upload_preempted", L("aynı yükleme için daha yeni bir istek devraldı", "a newer request for the same upload took over")))
	}
	defer func() { <-e.work }()

	m.mu.Lock()
	err := tr.stopped()
	if err == nil {
		err = m.receivingErrLocked(e)
	}
	if err == nil && offset > e.rec.Received {
		err = upErr(http.StatusConflict, "offset_mismatch", Lf("ofset uyuşmuyor: yükleme %d baytta", "offset mismatch: the upload stands at %d bytes", e.rec.Received), "received", e.rec.Received)
	}
	received := e.rec.Received
	m.mu.Unlock()
	if err != nil {
		if errors.Is(err, errUploadPreempted) {
			err = upErr(http.StatusConflict, "upload_preempted", L("aynı yükleme için daha yeni bir istek devraldı", "a newer request for the same upload took over"))
		}
		return finish(err)
	}

	end, werr := m.write(e, received, offset, n, tr, chunkSHA)

	m.mu.Lock()
	defer m.mu.Unlock()
	if e.reader == tr {
		e.reader = nil
	}
	if e.gone {
		return m.viewLocked(e, m.clock()), upErr(http.StatusGone, "cancelled", L("yüklemeden vazgeçildi", "the upload was cancelled"))
	}
	var ue *modelUploadErr
	if werr != nil {
		switch {
		case errors.As(werr, &ue):
			if ue.code == "head_mismatch" {
				e.rec.Received = 0
				_ = m.save(e)
			}
			if ue.code == "not_gguf" { // the first bytes are not a GGUF header: nothing more is accepted
				m.removeLocked(e)
			}
			return m.viewLocked(e, m.clock()), werr
		case errors.Is(werr, errUploadPreempted):
			return m.viewLocked(e, m.clock()), upErr(http.StatusConflict, "upload_preempted", L("aynı yükleme için daha yeni bir istek devraldı", "a newer request for the same upload took over"))
		case errors.Is(werr, errUploadCancelled):
			return m.viewLocked(e, m.clock()), upErr(http.StatusGone, "cancelled", L("yüklemeden vazgeçildi", "the upload was cancelled"))
		case errors.Is(werr, os.ErrDeadlineExceeded):
			return m.viewLocked(e, m.clock()), upErr(http.StatusRequestTimeout, "upload_idle", L("yükleme verisi gelmiyor; yükleme duraklatıldı, aynı dosya seçilince kaldığı yerden sürer", "no upload data arrives; the upload is paused, selecting the same file continues where it stopped"))
		case errors.Is(werr, syscall.ENOSPC):
			return m.viewLocked(e, m.clock()), upErr(http.StatusInsufficientStorage, "disk_full", L("modeller biriminde boş alan kalmadı", "the models volume ran out of free space"))
		}
		return m.viewLocked(e, m.clock()), upErr(http.StatusBadRequest, "upload_interrupted", L("yükleme verisi okunurken bağlantı kesildi", "the connection broke while the upload data was being read"))
	}
	e.rec.Received = end
	e.rec.LastActivity = m.clock()
	e.activity.Store(e.rec.LastActivity.UnixNano())
	if err := m.save(e); err != nil {
		return m.viewLocked(e, m.clock()), err
	}
	return m.viewLocked(e, m.clock()), nil
}

func (m *modelUploads) receivingErrLocked(e *modelUpload) error {
	switch {
	case e.gone:
		return upErr(http.StatusGone, "cancelled", L("yüklemeden vazgeçildi", "the upload was cancelled"))
	case e.rec.State == modelUpVerifying:
		return upErr(http.StatusConflict, "upload_verifying", L("yükleme doğrulanıyor", "the upload is being verified"))
	case e.rec.State != modelUpReceiving:
		return upErr(http.StatusConflict, "upload_closed", L("yükleme artık veri kabul etmiyor", "the upload no longer accepts data"))
	}
	return nil
}

// write does the disk work of uploadChunk and returns the new number of bytes on disk.
func (m *modelUploads) write(e *modelUpload, received, offset, n int64, src io.Reader, chunkSHA string) (int64, error) {
	path := m.data(e.rec.ID)
	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return received, err
	}
	defer f.Close()
	h := sha256.New()
	rd := io.TeeReader(src, h)
	overlap := int64(0)
	if offset < received {
		overlap = min(received, offset+n) - offset
		if err := sameBytes(rd, io.NewSectionReader(f, offset, overlap), overlap); err != nil {
			return received, err
		}
	}
	end := received
	if rest := n - overlap; rest > 0 {
		if err := f.Truncate(received); err != nil {
			return received, err
		}
		if _, err := f.Seek(received, io.SeekStart); err != nil {
			return received, err
		}
		w, err := io.CopyN(f, rd, rest)
		if err != nil {
			_ = f.Truncate(received)
			if errors.Is(err, io.EOF) {
				err = errUploadInterrupted
			}
			return received, err
		}
		end = received + w
	}
	if chunkSHA != "" && hex.EncodeToString(h.Sum(nil)) != chunkSHA {
		_ = f.Truncate(received)
		return received, upErr(http.StatusUnprocessableEntity, "chunk_hash", L("parça, X-Chunk-SHA256 değeriyle uyuşmuyor", "the chunk does not match its X-Chunk-SHA256"))
	}
	if end == received {
		return received, nil
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(received)
		return received, err
	}
	// The first bytes are what a later "same file" is recognised by, so they must be the announced ones.
	if head := min(e.rec.Size, modelUploadHeadBytes); received < head && end >= head {
		sum := sha256.New()
		if _, err := io.Copy(sum, io.NewSectionReader(f, 0, head)); err != nil {
			return received, err
		}
		if hex.EncodeToString(sum.Sum(nil)) != e.rec.HeadSHA256 {
			_ = f.Truncate(0)
			return 0, upErr(http.StatusConflict, "head_mismatch", L("dosyanın ilk baytları, yükleme başlatılırken bildirilenle uyuşmuyor", "the first bytes of the file do not match what was announced when the upload was created"))
		}
	}
	// Refuse a non-GGUF file as soon as its header is here, not after gigabytes.
	if received < ggufHeaderMin && end >= ggufHeaderMin {
		if err := checkGGUF(path); err != nil {
			return received, upErr(http.StatusUnprocessableEntity, "not_gguf", locOfErr(err))
		}
	}
	return end, nil
}

// uploadComplete verifies the received file (size, GGUF header, SHA-256 streamed) and activates it. Verification runs to its end even if the client goes away;
// onDone (if given) is called exactly once by the goroutine that did the work. A second call while verifying (or after) joins the same result.
func (s *AssistantService) uploadComplete(ctx context.Context, id, actor string, onDone func(*ModelManifest, ModelUploadView, error)) (*ModelManifest, ModelUploadView, error) {
	if !modelUploadIDRe.MatchString(id) {
		return nil, ModelUploadView{}, upErr(http.StatusBadRequest, "bad_id", L("geçersiz yükleme kimliği", "invalid upload id"))
	}
	if !s.localDir() {
		return nil, ModelUploadView{}, noVolumeErr(s)
	}
	m := &s.up
	m.mu.Lock()
	m.ensureLocked(s)
	e := m.items[id]
	if e == nil {
		m.mu.Unlock()
		return nil, ModelUploadView{}, errUploadNotFound()
	}
	if e.rec.State == modelUpReceiving {
		if e.rec.Received != e.rec.Size {
			v := m.viewLocked(e, m.clock())
			m.mu.Unlock()
			return nil, v, upErr(http.StatusConflict, "incomplete", Lf("yükleme tamamlanmadı: %d / %d bayt alındı", "the upload is not complete: %d of %d bytes received", v.Received, v.Size), "received", v.Received, "size", v.Size)
		}
		e.rec.State = modelUpVerifying
		e.done = make(chan struct{})
		if e.reader != nil {
			e.reader.interrupt(errUploadPreempted)
		}
		_ = m.save(e)
		go m.verify(e, actor, onDone)
	}
	done := e.done
	m.mu.Unlock()
	if done == nil { // done or failed earlier and the record is still kept
		m.mu.Lock()
		defer m.mu.Unlock()
		return e.result, m.viewLocked(e, m.clock()), e.endErr()
	}
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ModelUploadView{}, upErr(http.StatusAccepted, "verifying", L("doğrulama sürüyor; durumu yükleme kimliğiyle sorgulayın", "verification continues; poll the upload by its id"))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.result, m.viewLocked(e, m.clock()), e.endErr()
}

func (e *modelUpload) endErr() error {
	if e.failure != nil {
		return e.failure
	}
	return nil
}

// verify runs in its own goroutine: wait for the writer, hash, check the header, activate.
func (m *modelUploads) verify(e *modelUpload, actor string, onDone func(*ModelManifest, ModelUploadView, error)) {
	s := m.svc
	fail := func(ue *modelUploadErr) {
		m.mu.Lock()
		e.rec.State, e.failure, e.endedAt = modelUpFailed, ue, m.clock()
		_ = os.RemoveAll(m.dir(e.rec.ID))
		v := m.viewLocked(e, m.clock())
		m.mu.Unlock()
		log.Printf("[assistant] model upload %s refused: %s", e.rec.ID, ue.loc.EN)
		if onDone != nil {
			onDone(nil, v, ue)
		}
		m.mu.Lock()
		close(e.done)
		m.mu.Unlock()
	}
	// A writer that was still inside a chunk must leave before the file is read.
	select {
	case e.work <- struct{}{}:
		<-e.work
	case <-time.After(m.idleFor() + 10*time.Second):
	}
	ctx, cancel := context.WithTimeout(context.Background(), modelUploadVerifyBudget)
	defer cancel()
	path := m.data(e.rec.ID)
	fi, err := os.Stat(path)
	if err != nil || fi.Size() != e.rec.Size {
		fail(upErr(http.StatusConflict, "incomplete", L("alınan dosya bildirilen boyutta değil", "the received file does not have the announced size")))
		return
	}
	if err := checkGGUF(path); err != nil {
		fail(upErr(http.StatusUnprocessableEntity, "not_gguf", locOfErr(err)))
		return
	}
	sum, err := sha256File(ctx, path)
	if err != nil {
		fail(upErr(http.StatusInternalServerError, "internal", locOfErr(err)))
		return
	}
	if want := e.rec.ExpectedSHA256; want != "" && want != sum {
		fail(upErr(http.StatusUnprocessableEntity, "sha_mismatch", Lf("SHA-256 uyuşmuyor: %s", "SHA-256 mismatch: %s", sum), "sha256", sum))
		return
	}
	man, err := s.activateFile(ctx, path, activateOpts{FileName: e.rec.Filename, Source: modelSourceUpload, Actor: actor, KnownSHA: sum})
	if err != nil {
		var ue *modelUploadErr
		if !errors.As(err, &ue) {
			ue = upErr(http.StatusUnprocessableEntity, "refused", locOfErr(err))
		}
		fail(ue)
		return
	}
	m.mu.Lock()
	e.rec.State, e.result, e.endedAt = modelUpDone, &man, m.clock()
	_ = os.RemoveAll(m.dir(e.rec.ID))
	v := m.viewLocked(e, m.clock())
	m.mu.Unlock()
	if onDone != nil {
		onDone(&man, v, nil)
	}
	m.mu.Lock()
	close(e.done)
	m.mu.Unlock()
}

// uploadCancel stops an upload (also another administrator's) and deletes what it received.
func (s *AssistantService) uploadCancel(id string) (ModelUploadView, error) {
	if !modelUploadIDRe.MatchString(id) {
		return ModelUploadView{}, upErr(http.StatusBadRequest, "bad_id", L("geçersiz yükleme kimliği", "invalid upload id"))
	}
	if !s.localDir() {
		return ModelUploadView{}, noVolumeErr(s)
	}
	m := &s.up
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked(s)
	e := m.items[id]
	if e == nil {
		return ModelUploadView{}, errUploadNotFound()
	}
	v := m.viewLocked(e, m.clock())
	if e.rec.State == modelUpVerifying {
		return v, upErr(http.StatusConflict, "upload_verifying", L("yükleme doğrulanıyor, vazgeçilemez", "the upload is being verified and cannot be cancelled"))
	}
	if e.rec.State == modelUpReceiving {
		m.removeLocked(e)
	} else {
		delete(m.items, id)
	}
	return v, nil
}
