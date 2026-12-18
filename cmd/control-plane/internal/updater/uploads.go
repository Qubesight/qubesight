// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"crypto/rand"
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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/qubesight/control-plane/internal/patch"
)

// Resumable patch uploads.
//
// A package of hundreds of megabytes used to arrive in one request: when the browser left the page or the network broke
// everything was lost, and a request that stayed open without bytes kept the "another upload is running" lock for hours.
// Now the browser sends the package in chunks. Each chunk is appended to a partial file on the updater's state volume
// (uploads/<id>/data) and the record (uploads/<id>/upload.json) remembers how many bytes are safely on disk, so a broken
// upload continues at that offset - also after the tab was closed, when the same file is selected again (matched by name,
// size and the SHA-256 of its first bytes). When the last byte is in, the partial file goes through the unchanged Stage
// path: signature, every digest and the optional pinned package SHA-256 are verified before anything is staged.
//
// The node has ONE upload slot and it is held here, where the patch is applied, not in the memory of a control plane that
// only relays. While bytes flow for one upload (or it is being verified) every other upload is refused with a BusyError
// that names who holds the slot. A body that delivers no byte for Idle (60 s) is cut, so a vanished client frees the slot
// within a minute; its partial file stays resumable until it has been idle for Expire (1 h) and is then removed. Starting a
// different upload while one is paused discards the paused one (one slot, one partial file). The original single-request
// upload (POST /v1/patches) takes the same slot and has the same idle limit.

const (
	// DefaultUploadIdle ends a request whose body delivers no byte for this long and frees the slot.
	DefaultUploadIdle = 60 * time.Second
	// DefaultUploadExpire removes a partial upload nobody has continued for this long.
	DefaultUploadExpire = time.Hour
	// DefaultChunkMax bounds one chunk request.
	DefaultChunkMax = 64 << 20
	// DefaultHeadBytes is how much of the beginning of the file identifies it for resuming (SHA-256 of the first MiB).
	DefaultHeadBytes = 1 << 20
	// uploadResultKeep keeps the outcome of a finished upload so a client that lost the answer can still read it.
	uploadResultKeep = 15 * time.Minute
)

// Upload states and kinds.
const (
	UploadReceiving = "receiving"
	UploadVerifying = "verifying"
	UploadDone      = "done"
	UploadFailed    = "failed"

	UploadChunked = "chunked"
	UploadStream  = "stream"
)

var (
	ErrUploadConflict    = errors.New("the chunk differs from the bytes already received at that offset")
	ErrUploadHead        = errors.New("the first bytes of the upload do not match the SHA-256 announced when it was created")
	ErrUploadChunkHash   = errors.New("the chunk does not match its X-Chunk-SHA256")
	ErrUploadVerifying   = errors.New("the upload is being verified")
	ErrUploadClosed      = errors.New("the upload no longer accepts data")
	ErrUploadPreempted   = errors.New("a newer request for the same upload took over")
	ErrUploadCancelled   = errors.New("the upload was cancelled")
	ErrUploadIdle        = errors.New("no data arrived within the idle timeout; the upload was paused")
	ErrUploadInterrupted = errors.New("the upload was interrupted while the data was being read")
	ErrLengthRequired    = errors.New("a chunk needs a Content-Length")
)

var uploadIDRe = regexp.MustCompile(`^u-[0-9]{14}-[0-9a-f]{8}$`)

// BusyError: the node's upload slot is taken; Upload is the upload that holds it.
type BusyError struct{ Upload UploadView }

func (e *BusyError) Error() string {
	return fmt.Sprintf("another patch upload is in progress (%s, started by %s)", e.Upload.Filename, e.Upload.StartedBy)
}

// OffsetError: the chunk does not continue the upload (a gap), or the upload is not complete yet; Received is where it stands.
type OffsetError struct {
	Received   int64
	Incomplete bool
}

func (e *OffsetError) Error() string {
	if e.Incomplete {
		return fmt.Sprintf("the upload is not complete: %d bytes received", e.Received)
	}
	return fmt.Sprintf("the chunk does not continue the upload: %d bytes received", e.Received)
}

// FailedError is the stored outcome of an upload whose package was rejected at completion.
type FailedError struct {
	Status        int
	Code, Message string
}

func (e *FailedError) Error() string { return e.Message }

// BadRequestError: the request itself is malformed.
type BadRequestError struct{ Msg string }

func (e *BadRequestError) Error() string { return e.Msg }

// Upload is the durable record of one upload (uploads/<id>/upload.json); a single-request upload lives in memory only.
type Upload struct {
	ID             string    `json:"id"`
	Kind           string    `json:"kind"`
	Filename       string    `json:"filename"`
	Size           int64     `json:"size"`
	HeadSHA256     string    `json:"head_sha256,omitempty"`
	ExpectedSHA256 string    `json:"expected_sha256,omitempty"`
	Received       int64     `json:"received"`
	StartedBy      string    `json:"started_by"`
	StartedAt      time.Time `json:"started_at"`
	LastActivity   time.Time `json:"last_activity"`
	State          string    `json:"state"`
	PatchID        string    `json:"patch_id,omitempty"`
	Error          string    `json:"error,omitempty"`
	Message        string    `json:"message,omitempty"`
	ErrorStatus    int       `json:"error_status,omitempty"`
}

// UploadView is what the API shows: the record, whether it holds the slot right now and when a paused one expires.
type UploadView struct {
	Upload
	Active    bool   `json:"active"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// UploadLimits tells a client how to cut the file.
type UploadLimits struct {
	ChunkMaxBytes      int64 `json:"chunk_max_bytes"`
	HeadBytes          int64 `json:"head_bytes"`
	MaxUploadBytes     int64 `json:"max_upload_bytes"`
	IdleTimeoutSeconds int   `json:"idle_timeout_seconds"`
	ExpireSeconds      int   `json:"expire_seconds"`
}

// UploadRequest creates (or resumes) a chunked upload.
type UploadRequest struct {
	Filename       string `json:"filename"`
	Size           int64  `json:"size"`
	HeadSHA256     string `json:"head_sha256"`
	ExpectedSHA256 string `json:"expected_sha256"`
	Operator       string `json:"operator"`
}

// StageFunc stages a package read from body (Engine.Stage).
type StageFunc func(ctx context.Context, body io.Reader, filename, operator, wantSHA256 string) (*PatchRecord, error)

type uploadEntry struct {
	rec      Upload
	activity atomic.Int64 // unix nanos of the newest byte read for this upload (fresher than rec.LastActivity while a body flows)
	moving   atomic.Int64 // bytes read by the request in flight (the whole package for a single-request upload)
	work     chan struct{}
	// guarded by Uploads.mu
	reader *transfer // the newest request that reads a body for this upload
	gone   bool      // removed (cancelled / expired / replaced): an in-flight request must not write its record back
}

func (e *uploadEntry) lastActive() time.Time {
	t := e.rec.LastActivity
	if a := e.activity.Load(); a > t.UnixNano() {
		return time.Unix(0, a).UTC()
	}
	return t
}

// Uploads keeps the node's uploads. The zero values of the knobs mean the defaults above.
type Uploads struct {
	Dir       string
	Idle      time.Duration
	Expire    time.Duration
	ChunkMax  int64
	HeadBytes int64
	MaxSize   int64

	now  func() time.Time
	free func(dir string) (uint64, error)

	mu    sync.Mutex
	items map[string]*uploadEntry
}

// OpenUploads loads the uploads kept in dir. An upload that was being verified when the process stopped goes back to
// "receiving" with all its bytes: completing it again repeats the verification.
func OpenUploads(dir string, maxSize int64) (*Uploads, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	m := &Uploads{Dir: dir, MaxSize: maxSize, now: func() time.Time { return time.Now().UTC() }, free: freeBytes, items: map[string]*uploadEntry{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, de := range entries {
		if !de.IsDir() || !uploadIDRe.MatchString(de.Name()) {
			continue
		}
		var rec Upload
		data, err := os.ReadFile(filepath.Join(dir, de.Name(), "upload.json"))
		if err != nil || json.Unmarshal(data, &rec) != nil || rec.ID != de.Name() || rec.Kind != UploadChunked {
			_ = os.RemoveAll(filepath.Join(dir, de.Name()))
			continue
		}
		e := &uploadEntry{rec: rec, work: make(chan struct{}, 1)}
		if rec.State == UploadVerifying || rec.State == UploadReceiving {
			e.rec.State = UploadReceiving
			if fi, err := os.Stat(m.dataPath(rec.ID)); err != nil {
				e.rec.Received = 0
				_ = os.WriteFile(m.dataPath(rec.ID), nil, 0o600)
			} else if fi.Size() < rec.Received {
				e.rec.Received = fi.Size()
			}
			_ = m.saveLocked(e)
		}
		m.items[rec.ID] = e
	}
	return m, nil
}

func (m *Uploads) idle() time.Duration {
	if m.Idle > 0 {
		return m.Idle
	}
	return DefaultUploadIdle
}

func (m *Uploads) expire() time.Duration {
	if m.Expire > 0 {
		return m.Expire
	}
	return DefaultUploadExpire
}

func (m *Uploads) chunkMax() int64 {
	if m.ChunkMax > 0 {
		return m.ChunkMax
	}
	return DefaultChunkMax
}

func (m *Uploads) headBytes() int64 {
	if m.HeadBytes > 0 {
		return m.HeadBytes
	}
	return DefaultHeadBytes
}

func (m *Uploads) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now().UTC()
}

// Limits returns what a client needs to cut the file.
func (m *Uploads) Limits() UploadLimits {
	return UploadLimits{ChunkMaxBytes: m.chunkMax(), HeadBytes: m.headBytes(), MaxUploadBytes: m.MaxSize,
		IdleTimeoutSeconds: int(m.idle() / time.Second), ExpireSeconds: int(m.expire() / time.Second)}
}

func (m *Uploads) uploadDir(id string) string { return filepath.Join(m.Dir, id) }
func (m *Uploads) dataPath(id string) string  { return filepath.Join(m.Dir, id, "data") }

func (m *Uploads) saveLocked(e *uploadEntry) error {
	if e.rec.Kind != UploadChunked || e.gone {
		return nil
	}
	return writeJSON(filepath.Join(m.uploadDir(e.rec.ID), "upload.json"), e.rec, 0o600)
}

// activeLocked: bytes are flowing for e (or it is being verified), so it holds the node's upload slot.
func (m *Uploads) activeLocked(e *uploadEntry, now time.Time) bool {
	switch e.rec.State {
	case UploadVerifying:
		return true
	case UploadReceiving:
		return e.reader != nil && e.reader.open() || now.Sub(e.lastActive()) < m.idle()
	}
	return false
}

func (m *Uploads) viewLocked(e *uploadEntry, now time.Time) UploadView {
	v := UploadView{Upload: e.rec, Active: m.activeLocked(e, now)}
	v.LastActivity = e.lastActive()
	if e.rec.Kind == UploadStream {
		v.Received = e.moving.Load()
	}
	if e.rec.Kind == UploadChunked && e.rec.State == UploadReceiving && !v.Active {
		v.ExpiresAt = v.LastActivity.Add(m.expire()).UTC().Format(time.RFC3339)
	}
	return v
}

// blockingLocked returns the upload that holds the slot, if any (except skip).
func (m *Uploads) blockingLocked(now time.Time, skip *uploadEntry) *uploadEntry {
	for _, e := range m.sortedLocked() {
		if e != skip && m.activeLocked(e, now) {
			return e
		}
	}
	return nil
}

func (m *Uploads) sortedLocked() []*uploadEntry {
	out := make([]*uploadEntry, 0, len(m.items))
	for _, e := range m.items {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rec.StartedAt.After(out[j].rec.StartedAt) })
	return out
}

// removeLocked forgets e and deletes its files. It returns false (and keeps e) when a request is working on it.
func (m *Uploads) removeLocked(e *uploadEntry) bool {
	select {
	case e.work <- struct{}{}:
	default:
		return false
	}
	defer func() { <-e.work }()
	e.gone = true
	delete(m.items, e.rec.ID)
	if e.rec.Kind == UploadChunked {
		_ = os.RemoveAll(m.uploadDir(e.rec.ID))
	}
	return true
}

// sweepLocked removes partial uploads idle for longer than Expire and finished ones whose outcome nobody asked for.
func (m *Uploads) sweepLocked(now time.Time) {
	for _, e := range m.sortedLocked() {
		if e.rec.Kind != UploadChunked || (e.reader != nil && e.reader.open()) {
			continue
		}
		idle := now.Sub(e.lastActive())
		switch e.rec.State {
		case UploadReceiving:
			if idle >= m.expire() {
				m.removeLocked(e)
			}
		case UploadDone, UploadFailed:
			if idle >= uploadResultKeep {
				m.removeLocked(e)
			}
		}
	}
}

// dropPausedLocked: one slot, one partial file. A paused upload of another file gives way to a new one.
func (m *Uploads) dropPausedLocked(now time.Time) {
	for _, e := range m.sortedLocked() {
		if e.rec.Kind == UploadChunked && e.rec.State == UploadReceiving && !m.activeLocked(e, now) {
			m.removeLocked(e)
		}
	}
}

// Sweep applies the expiry now (Run calls it every minute; every API call does it too).
func (m *Uploads) Sweep() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sweepLocked(m.clock())
}

// Run sweeps expired uploads until ctx ends.
func (m *Uploads) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Sweep()
		}
	}
}

// List returns every known upload, newest first.
func (m *Uploads) List() []UploadView {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	m.sweepLocked(now)
	out := []UploadView{}
	for _, e := range m.sortedLocked() {
		out = append(out, m.viewLocked(e, now))
	}
	return out
}

// Get returns one upload.
func (m *Uploads) Get(id string) (UploadView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	m.sweepLocked(now)
	e := m.items[id]
	if e == nil {
		return UploadView{}, fmt.Errorf("upload %q: %w", id, ErrNotFound)
	}
	return m.viewLocked(e, now), nil
}

func newUploadID(now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "u-" + now.UTC().Format("20060102150405") + "-" + hex.EncodeToString(b[:])
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Create starts a chunked upload, or returns the partial upload of the same file (name, size and the SHA-256 of its first
// HeadBytes) so the client continues at its Received offset (resumed = true).
func (m *Uploads) Create(req UploadRequest) (v UploadView, resumed bool, err error) {
	req.Filename = sanitizeFilename(req.Filename)
	req.HeadSHA256 = strings.ToLower(strings.TrimSpace(req.HeadSHA256))
	req.ExpectedSHA256 = strings.ToLower(strings.TrimSpace(req.ExpectedSHA256))
	req.Operator = cleanOperator(req.Operator)
	switch {
	case req.Filename == "":
		return v, false, &BadRequestError{"filename is required"}
	case req.Size <= 0:
		return v, false, &BadRequestError{"size must be positive"}
	case !isHex64(req.HeadSHA256):
		return v, false, &BadRequestError{"head_sha256 must be 64 hexadecimal characters"}
	case req.ExpectedSHA256 != "" && !isHex64(req.ExpectedSHA256):
		return v, false, &BadRequestError{"expected_sha256 must be 64 hexadecimal characters"}
	}
	if m.MaxSize > 0 && req.Size > m.MaxSize {
		return v, false, patch.ErrTooLarge
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	m.sweepLocked(now)
	for _, e := range m.sortedLocked() {
		r := e.rec
		if r.Kind != UploadChunked || (r.State != UploadReceiving && r.State != UploadVerifying) ||
			r.Filename != req.Filename || r.Size != req.Size || r.HeadSHA256 != req.HeadSHA256 {
			continue
		}
		// Another administrator's upload of the same file that is flowing right now stays theirs.
		if r.State == UploadReceiving && r.StartedBy != req.Operator && m.activeLocked(e, now) {
			return v, false, &BusyError{Upload: m.viewLocked(e, now)}
		}
		if r.State == UploadReceiving {
			if err := m.roomFor(r.Size, r.Received); err != nil {
				return v, false, err
			}
			e.rec.ExpectedSHA256 = req.ExpectedSHA256
			e.rec.LastActivity = now
			if err := m.saveLocked(e); err != nil {
				return v, false, err
			}
		}
		return m.viewLocked(e, now), true, nil
	}
	if b := m.blockingLocked(now, nil); b != nil {
		return v, false, &BusyError{Upload: m.viewLocked(b, now)}
	}
	m.dropPausedLocked(now)
	if err := m.roomFor(req.Size, 0); err != nil {
		return v, false, err
	}
	id := newUploadID(now)
	if err := os.MkdirAll(m.uploadDir(id), 0o700); err != nil {
		return v, false, err
	}
	if err := os.WriteFile(m.dataPath(id), nil, 0o600); err != nil {
		_ = os.RemoveAll(m.uploadDir(id))
		return v, false, err
	}
	e := &uploadEntry{work: make(chan struct{}, 1), rec: Upload{
		ID: id, Kind: UploadChunked, Filename: req.Filename, Size: req.Size, HeadSHA256: req.HeadSHA256, ExpectedSHA256: req.ExpectedSHA256,
		StartedBy: req.Operator, StartedAt: now, LastActivity: now, State: UploadReceiving,
	}}
	if err := m.saveLocked(e); err != nil {
		_ = os.RemoveAll(m.uploadDir(id))
		return v, false, err
	}
	m.items[id] = e
	return m.viewLocked(e, now), false, nil
}

// roomFor refuses (ENOSPC -> 507 disk_full) when the state volume cannot take the rest of an upload of size bytes of which
// received are on disk. The peak is at verification: the whole partial file is still there while Stage extracts every
// payload file into tmp/ (about size bytes again), plus 20% headroom as the single-request path keeps. So a new upload needs
// 2.2 x size, a resumed one the bytes still to come plus 1.2 x size, and completing a full one 1.2 x size. Refusing up
// front keeps the shared volume (and what else lives on it) from filling up mid-verification.
func (m *Uploads) roomFor(size, received int64) error {
	if m.free == nil || size <= 0 {
		return nil
	}
	if received < 0 || received > size {
		received = 0
	}
	need := uint64(size-received) + uint64(size) + uint64(size)/5
	free, err := m.free(m.Dir)
	if err != nil || need <= free {
		return nil
	}
	return fmt.Errorf("not enough free space for a %d MiB package (%d MiB needed, %d MiB free): %w", size>>20, need>>20, free>>20, syscall.ENOSPC)
}

// acquire waits for the request working on e to leave (a preempted reader fails at once; a verifying one may take a while).
func (m *Uploads) acquire(ctx context.Context, e *uploadEntry) bool {
	t := time.NewTimer(m.idle() + 5*time.Second)
	defer t.Stop()
	select {
	case e.work <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	case <-t.C:
		return false
	}
}

// Append writes one chunk of n bytes that starts at offset. A chunk that ends inside what is already on disk is compared
// with it and acknowledged (a repeated chunk is harmless); a chunk that would leave a gap is refused with the offset the
// upload stands at. The bytes count only once they are flushed to disk and the record says so.
func (m *Uploads) Append(ctx context.Context, id string, offset, n int64, body io.Reader, rc *http.ResponseController, chunkSHA string) (UploadView, error) {
	chunkSHA = strings.ToLower(strings.TrimSpace(chunkSHA))
	if chunkSHA != "" && !isHex64(chunkSHA) {
		return UploadView{}, &BadRequestError{"X-Chunk-SHA256 must be 64 hexadecimal characters"}
	}
	if n <= 0 {
		return UploadView{}, ErrLengthRequired
	}
	if n > m.chunkMax() {
		return UploadView{}, fmt.Errorf("%w: a chunk may carry at most %d bytes", patch.ErrTooLarge, m.chunkMax())
	}

	m.mu.Lock()
	now := m.clock()
	m.sweepLocked(now)
	e := m.items[id]
	if e == nil || e.rec.Kind != UploadChunked {
		m.mu.Unlock()
		return UploadView{}, fmt.Errorf("upload %q: %w", id, ErrNotFound)
	}
	if err := m.receivingLocked(e); err != nil {
		v := m.viewLocked(e, now)
		m.mu.Unlock()
		return v, err
	}
	if offset < 0 || offset+n > e.rec.Size {
		v := m.viewLocked(e, now)
		m.mu.Unlock()
		return v, &BadRequestError{fmt.Sprintf("the chunk [%d, %d) lies outside the announced size %d", offset, offset+n, e.rec.Size)}
	}
	if offset > e.rec.Received {
		v := m.viewLocked(e, now)
		m.mu.Unlock()
		return v, &OffsetError{Received: e.rec.Received}
	}
	// The newest request for an upload wins: a request left hanging by a broken connection would otherwise hold it
	// until its idle timeout.
	if e.reader != nil {
		e.reader.interrupt(ErrUploadPreempted)
	}
	tr := &transfer{body: body, rc: rc, idle: m.idle(), e: e, now: m.clock}
	e.reader = tr
	e.activity.Store(now.UnixNano())
	m.mu.Unlock()
	defer tr.close()

	release := func() {}
	if m.acquire(ctx, e) {
		release = func() { <-e.work }
	} else {
		tr.interrupt(ErrUploadPreempted)
	}
	defer release()

	m.mu.Lock()
	var received int64
	err := tr.stopped()
	if err == nil {
		err = m.receivingLocked(e)
	}
	if err == nil && offset > e.rec.Received {
		err = &OffsetError{Received: e.rec.Received}
	}
	received = e.rec.Received
	if err != nil {
		if e.reader == tr {
			e.reader = nil
		}
		v := m.viewLocked(e, m.clock())
		m.mu.Unlock()
		return v, err
	}
	m.mu.Unlock()

	end, werr := m.write(e, received, offset, n, tr, chunkSHA)

	m.mu.Lock()
	defer m.mu.Unlock()
	if e.reader == tr {
		e.reader = nil
	}
	if e.gone {
		return m.viewLocked(e, m.clock()), ErrUploadCancelled
	}
	if werr != nil {
		if errors.Is(werr, ErrUploadHead) {
			e.rec.Received = 0
			_ = m.saveLocked(e)
		}
		return m.viewLocked(e, m.clock()), werr
	}
	e.rec.Received = end
	e.rec.LastActivity = m.clock()
	if err := m.saveLocked(e); err != nil {
		return m.viewLocked(e, m.clock()), err
	}
	return m.viewLocked(e, m.clock()), nil
}

func (m *Uploads) receivingLocked(e *uploadEntry) error {
	switch {
	case e.gone:
		return ErrUploadCancelled
	case e.rec.State == UploadVerifying:
		return ErrUploadVerifying
	case e.rec.State != UploadReceiving:
		return ErrUploadClosed
	}
	return nil
}

// write does the disk work of Append; it returns the new number of bytes on disk.
func (m *Uploads) write(e *uploadEntry, received, offset, n int64, tr *transfer, chunkSHA string) (int64, error) {
	f, err := os.OpenFile(m.dataPath(e.rec.ID), os.O_RDWR, 0o600)
	if err != nil {
		return received, err
	}
	defer f.Close()
	h := sha256.New()
	src := io.TeeReader(tr, h)

	overlap := int64(0)
	if offset < received {
		overlap = min(received, offset+n) - offset
		if err := sameBytes(src, io.NewSectionReader(f, offset, overlap), overlap); err != nil {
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
		w, err := io.CopyN(f, src, rest)
		if err != nil {
			_ = f.Truncate(received)
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("%w: the chunk ended after %d of %d bytes", ErrUploadInterrupted, overlap+w, n)
			}
			return received, err
		}
		end = received + w
	}
	if chunkSHA != "" && hex.EncodeToString(h.Sum(nil)) != chunkSHA {
		_ = f.Truncate(received)
		return received, ErrUploadChunkHash
	}
	if end == received {
		return received, nil
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(received)
		return received, err
	}
	// The first bytes are what a later "same file" is recognised by, so they must really be the announced ones.
	if head := min(e.rec.Size, m.headBytes()); received < head && end >= head {
		sum := sha256.New()
		if _, err := io.Copy(sum, io.NewSectionReader(f, 0, head)); err != nil {
			return received, err
		}
		if hex.EncodeToString(sum.Sum(nil)) != e.rec.HeadSHA256 {
			_ = f.Truncate(0)
			return 0, ErrUploadHead
		}
	}
	return end, nil
}

// sameBytes reads n bytes from a and b and reports ErrUploadConflict at the first difference.
func sameBytes(a, b io.Reader, n int64) error {
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for n > 0 {
		k := int64(len(bufA))
		if n < k {
			k = n
		}
		if _, err := io.ReadFull(a, bufA[:k]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return fmt.Errorf("%w: the chunk ended early", ErrUploadInterrupted)
			}
			return err
		}
		if _, err := io.ReadFull(b, bufB[:k]); err != nil {
			return err
		}
		if string(bufA[:k]) != string(bufB[:k]) {
			return ErrUploadConflict
		}
		n -= k
	}
	return nil
}

// packageRejected: the bytes themselves are not an acceptable package; keeping them for another attempt is pointless.
// A wrong pinned SHA-256 is not among them: the operator may have pasted the wrong value and can correct it.
func packageRejected(err error) bool {
	for _, target := range []error{patch.ErrTooLarge, patch.ErrUntrusted, patch.ErrBadSignature, patch.ErrUnsigned, patch.ErrDigestMismatch, patch.ErrFormat} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// Complete verifies and stages a fully received upload. The verification runs to its end even when the caller goes
// away; its outcome stays readable (Get) for a while, and calling Complete again returns it.
func (m *Uploads) Complete(ctx context.Context, id, operator string, stage StageFunc) (UploadView, *PatchRecord, error) {
	m.mu.Lock()
	now := m.clock()
	m.sweepLocked(now)
	e := m.items[id]
	if e == nil || e.rec.Kind != UploadChunked {
		m.mu.Unlock()
		return UploadView{}, nil, fmt.Errorf("upload %q: %w", id, ErrNotFound)
	}
	if v, done, err := m.outcomeLocked(e, now); done {
		m.mu.Unlock()
		return v, nil, err
	}
	if e.rec.Received < e.rec.Size {
		v := m.viewLocked(e, now)
		m.mu.Unlock()
		return v, nil, &OffsetError{Received: e.rec.Received, Incomplete: true}
	}
	if e.reader != nil {
		e.reader.interrupt(ErrUploadPreempted)
	}
	m.mu.Unlock()

	if !m.acquire(ctx, e) {
		v, _ := m.Get(id)
		return v, nil, ErrUploadVerifying
	}
	defer func() { <-e.work }()

	m.mu.Lock()
	if v, done, err := m.outcomeLocked(e, m.clock()); done {
		m.mu.Unlock()
		return v, nil, err
	}
	if e.rec.Received < e.rec.Size {
		v := m.viewLocked(e, m.clock())
		m.mu.Unlock()
		return v, nil, &OffsetError{Received: e.rec.Received, Incomplete: true}
	}
	// The space may have gone since the upload began: verify only if the extracted copy fits next to the partial file
	// (the bytes stay; completing again after freeing space needs no new transfer).
	if err := m.roomFor(e.rec.Size, e.rec.Received); err != nil {
		v := m.viewLocked(e, m.clock())
		m.mu.Unlock()
		return v, nil, err
	}
	e.rec.State, e.rec.LastActivity = UploadVerifying, m.clock()
	if err := m.saveLocked(e); err != nil {
		e.rec.State = UploadReceiving
		v := m.viewLocked(e, m.clock())
		m.mu.Unlock()
		return v, nil, err
	}
	filename, expected := e.rec.Filename, e.rec.ExpectedSHA256
	if operator == "" || operator == "unknown" {
		operator = e.rec.StartedBy
	}
	m.mu.Unlock()

	var rec *PatchRecord
	f, err := os.Open(m.dataPath(id))
	if err == nil {
		rec, err = stage(context.WithoutCancel(ctx), io.LimitReader(f, e.rec.Size), filename, operator, expected)
		f.Close()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	e.rec.LastActivity = m.clock()
	switch {
	case err == nil:
		e.rec.State, e.rec.PatchID = UploadDone, rec.ID
		_ = os.Remove(m.dataPath(id))
	case packageRejected(err):
		status, code, msg := classifyError(err)
		e.rec.State, e.rec.ErrorStatus, e.rec.Error, e.rec.Message = UploadFailed, status, code, msg
		_ = os.Remove(m.dataPath(id))
	default:
		e.rec.State = UploadReceiving // the bytes are fine: completing can be tried again
	}
	_ = m.saveLocked(e)
	return m.viewLocked(e, m.clock()), rec, err
}

// outcomeLocked handles an upload that is no longer receiving: done -> its view, failed -> the stored error,
// verifying -> ErrUploadVerifying.
func (m *Uploads) outcomeLocked(e *uploadEntry, now time.Time) (UploadView, bool, error) {
	v := m.viewLocked(e, now)
	switch {
	case e.gone:
		return v, true, ErrUploadCancelled
	case e.rec.State == UploadDone:
		return v, true, nil
	case e.rec.State == UploadFailed:
		return v, true, &FailedError{Status: e.rec.ErrorStatus, Code: e.rec.Error, Message: e.rec.Message}
	case e.rec.State == UploadVerifying:
		return v, true, ErrUploadVerifying
	}
	return v, false, nil
}

// Cancel stops an upload and deletes what it received. An upload under verification cannot be cancelled (it ends by itself).
func (m *Uploads) Cancel(ctx context.Context, id string) (UploadView, error) {
	m.mu.Lock()
	now := m.clock()
	e := m.items[id]
	if e == nil {
		m.mu.Unlock()
		return UploadView{}, fmt.Errorf("upload %q: %w", id, ErrNotFound)
	}
	v := m.viewLocked(e, now)
	if e.rec.State == UploadVerifying {
		m.mu.Unlock()
		return v, ErrUploadVerifying
	}
	e.gone = true
	delete(m.items, id)
	if e.reader != nil {
		e.reader.interrupt(ErrUploadCancelled)
	}
	m.mu.Unlock()
	if e.rec.Kind == UploadChunked {
		// Wait for a request that is still writing to let go before the files go away.
		if m.acquire(ctx, e) {
			defer func() { <-e.work }()
		}
		_ = os.RemoveAll(m.uploadDir(id))
	}
	return v, nil
}

// BeginStream takes the slot for a single-request upload (POST /v1/patches) and returns the body to read: it carries
// the same idle limit and can be cancelled through the API. end releases the slot.
func (m *Uploads) BeginStream(filename, operator string, size int64, body io.Reader, rc *http.ResponseController) (*transfer, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	m.sweepLocked(now)
	if b := m.blockingLocked(now, nil); b != nil {
		return nil, nil, &BusyError{Upload: m.viewLocked(b, now)}
	}
	m.dropPausedLocked(now)
	e := &uploadEntry{work: make(chan struct{}, 1), rec: Upload{
		ID: newUploadID(now), Kind: UploadStream, Filename: sanitizeFilename(filename), Size: size, StartedBy: cleanOperator(operator),
		StartedAt: now, LastActivity: now, State: UploadReceiving,
	}}
	tr := &transfer{body: body, rc: rc, idle: m.idle(), e: e, now: m.clock}
	e.reader = tr
	m.items[e.rec.ID] = e
	end := func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.items[e.rec.ID] == e {
			delete(m.items, e.rec.ID)
		}
		tr.close()
	}
	return tr, end, nil
}

// transfer reads one request body for an upload. Every read re-arms the connection's read deadline, so only a stall (no
// byte for idle) cuts it, never a slow but steady transfer; interrupt makes a blocked read fail at once.
type transfer struct {
	body io.Reader
	rc   *http.ResponseController
	idle time.Duration
	e    *uploadEntry
	now  func() time.Time
	n    int64

	stop   atomic.Pointer[error] // why the transfer was interrupted (preempted, cancelled)
	failed atomic.Pointer[error] // the first error the body produced
	// mu orders deadline changes (a re-armed deadline must not undo an interrupt) and keeps rc from being used after the
	// request ended: by then the connection may serve the next request.
	mu     sync.Mutex
	closed bool
}

func (t *transfer) Read(p []byte) (int, error) {
	t.mu.Lock()
	if errp := t.stop.Load(); errp != nil {
		t.mu.Unlock()
		return 0, *errp
	}
	if t.rc != nil && t.idle > 0 && !t.closed {
		_ = t.rc.SetReadDeadline(time.Now().Add(t.idle))
	}
	t.mu.Unlock()
	n, err := t.body.Read(p)
	if n > 0 {
		t.n += int64(n)
		t.e.activity.Store(t.now().UnixNano())
		t.e.moving.Store(t.n)
	}
	if err != nil && err != io.EOF {
		switch {
		case t.stop.Load() != nil:
			err = *t.stop.Load()
		case errors.Is(err, os.ErrDeadlineExceeded):
			err = ErrUploadIdle
		default:
			var mbe *http.MaxBytesError
			if !errors.As(err, &mbe) {
				err = fmt.Errorf("%w: %v", ErrUploadInterrupted, err)
			}
		}
		t.failed.CompareAndSwap(nil, &err)
	}
	return n, err
}

// interrupt ends the transfer: the next (or the blocked) read fails with reason.
func (t *transfer) interrupt(reason error) {
	if !t.stop.CompareAndSwap(nil, &reason) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.rc != nil && !t.closed {
		_ = t.rc.SetReadDeadline(time.Now())
	}
}

// stopped returns the interrupt reason, if any.
func (t *transfer) stopped() error {
	if errp := t.stop.Load(); errp != nil {
		return *errp
	}
	return nil
}

// cause returns why reading the body failed (idle, cancelled, interrupted), or nil when the body was read fine.
func (t *transfer) cause() error {
	if errp := t.failed.Load(); errp != nil {
		return *errp
	}
	return t.stopped()
}

// open: the request is still reading and nobody interrupted it.
func (t *transfer) open() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.closed && t.stop.Load() == nil
}

// close marks the end of the request; the transfer never touches its connection again.
func (t *transfer) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
}
