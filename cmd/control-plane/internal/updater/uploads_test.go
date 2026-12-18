// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The free-space check reserves the peak of a chunked upload: the whole partial file plus the copy verification extracts
// next to it (+20%). A new upload, a resumed one and completing a received one are each refused with disk_full (ENOSPC)
// before the volume would fill up; refusing to complete keeps the bytes, so it works once space is freed.
func TestUploads_FreeSpaceCoversPartialFileAndExtractedCopy(t *testing.T) {
	const size = 1000
	data := bytes.Repeat([]byte("q"), size)
	var free uint64
	u, err := OpenUploads(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	u.HeadBytes = 16
	u.free = func(string) (uint64, error) { return free, nil }
	req := UploadRequest{Filename: "big.qspatch", Size: size, HeadSHA256: sha(data[:16]), Operator: "alice"}

	free = 2*size + size/5 - 1 // enough for the package and its headroom, not for the extracted copy beside it
	_, _, err = u.Create(req)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("a new upload needs 2.2 × its size free: %v", err)
	}
	if _, code, _ := classifyError(err); code != "disk_full" {
		t.Fatalf("answered as %q, want disk_full", code)
	}
	free = 2*size + size/5
	v, _, err := u.Create(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append(context.Background(), v.ID, 0, 600, bytes.NewReader(data[:600]), nil, ""); err != nil {
		t.Fatal(err)
	}

	// resuming: the 400 bytes still to come + 1.2 x size for verification
	free = 400 + size + size/5 - 1
	if _, _, err := u.Create(req); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("resuming must check the space it still needs: %v", err)
	}
	free = 400 + size + size/5
	if re, resumed, err := u.Create(req); err != nil || !resumed || re.Received != 600 {
		t.Fatalf("resume with enough space: %+v %v %v", re, resumed, err)
	}
	if _, err := u.Append(context.Background(), v.ID, 600, 400, bytes.NewReader(data[600:]), nil, ""); err != nil {
		t.Fatal(err)
	}

	staged := 0
	stage := func(_ context.Context, body io.Reader, _, _, _ string) (*PatchRecord, error) {
		staged++
		if n, _ := io.Copy(io.Discard, body); n != size {
			t.Errorf("stage read %d bytes", n)
		}
		return &PatchRecord{ID: "2.0.4-1"}, nil
	}
	free = size + size/5 - 1 // the space went elsewhere meanwhile
	got, _, err := u.Complete(context.Background(), v.ID, "alice", stage)
	if !errors.Is(err, syscall.ENOSPC) || staged != 0 {
		t.Fatalf("completing without room for the extracted copy must not start verification: %v (staged %d)", err, staged)
	}
	if got.State != UploadReceiving || got.Received != size {
		t.Fatalf("the received bytes must stay for another try: %+v", got)
	}
	if fi, err := os.Stat(u.dataPath(v.ID)); err != nil || fi.Size() != size {
		t.Fatalf("partial file: %v %v", fi, err)
	}
	free = size + size/5
	got, rec, err := u.Complete(context.Background(), v.ID, "alice", stage)
	if err != nil || rec == nil || rec.ID != "2.0.4-1" || got.State != UploadDone || staged != 1 {
		t.Fatalf("complete after freeing space: %+v %+v %v (staged %d)", got, rec, err, staged)
	}
}

type uploadClient struct {
	t   *testing.T
	url string
}

type uploadResp struct {
	Upload   UploadView   `json:"upload"`
	Resumed  bool         `json:"resumed"`
	Limits   UploadLimits `json:"limits"`
	Patch    *PatchRecord `json:"patch"`
	Error    string       `json:"error"`
	Message  string       `json:"message"`
	Received *int64       `json:"received"`
	Uploads  []UploadView `json:"uploads"`
}

func newUploadServer(t *testing.T, h *harness, tune func(*Uploads)) *uploadClient {
	t.Helper()
	up, err := OpenUploads(h.store.UploadsDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	up.ChunkMax, up.HeadBytes = 4096, 512
	if tune != nil {
		tune(up)
	}
	srv := &Server{Eng: h.eng, Token: "tok-xyz", MaxUpload: 1 << 20, Uploads: up}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &uploadClient{t: t, url: ts.URL}
}

func (c *uploadClient) do(method, path string, body io.Reader, size int64, hdr ...string) (int, uploadResp) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.url+path, body)
	if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("X-Internal-Token", "tok-xyz")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out uploadResp
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (c *uploadClient) create(name string, data []byte, head int, operator, pin string) (int, uploadResp) {
	c.t.Helper()
	if head > len(data) {
		head = len(data)
	}
	sum := sha256.Sum256(data[:head])
	body, _ := json.Marshal(UploadRequest{Filename: name, Size: int64(len(data)), HeadSHA256: hex.EncodeToString(sum[:]), ExpectedSHA256: pin, Operator: operator})
	return c.do("POST", "/v1/uploads", bytes.NewReader(body), int64(len(body)))
}

func (c *uploadClient) chunk(id string, off int64, b []byte, hdr ...string) (int, uploadResp) {
	c.t.Helper()
	return c.do("PUT", fmt.Sprintf("/v1/uploads/%s?offset=%d", id, off), bytes.NewReader(b), int64(len(b)), hdr...)
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// A package arrives in chunks, survives repeats, overlaps, gaps and a "same file selected again", and is verified and
// staged through the unchanged Stage path only when the last byte is in.
func TestUploads_ChunkedUploadResumesAndStages(t *testing.T) {
	h := newHarness(t)
	c := newUploadServer(t, h, nil)
	pkg := h.buildPatch(patchOpts{})
	if len(pkg) < 6000 {
		t.Fatalf("the test package is too small to cut: %d", len(pkg))
	}

	code, r := c.create("fix.qspatch", pkg, 512, "alice", "")
	if code != http.StatusCreated || r.Resumed || r.Upload.Received != 0 || r.Upload.StartedBy != "alice" || !uploadIDRe.MatchString(r.Upload.ID) || r.Limits.HeadBytes != 512 {
		t.Fatalf("create: %d %+v", code, r)
	}
	id := r.Upload.ID

	if code, r = c.chunk(id, 0, pkg[:1000], "X-Chunk-SHA256", sha(pkg[:1000])); code != 200 || r.Upload.Received != 1000 {
		t.Fatalf("first chunk: %d %+v", code, r)
	}
	// the same chunk again (the answer was lost): acknowledged, nothing appended twice
	if code, r = c.chunk(id, 0, pkg[:1000]); code != 200 || r.Upload.Received != 1000 {
		t.Fatalf("repeated chunk: %d %+v", code, r)
	}
	// a gap is refused with the offset the upload stands at
	if code, r = c.chunk(id, 3000, pkg[3000:4000]); code != http.StatusConflict || r.Error != "upload_offset" || r.Received == nil || *r.Received != 1000 {
		t.Fatalf("gap: %d %+v", code, r)
	}
	// an overlapping chunk only adds what is new
	if code, r = c.chunk(id, 500, pkg[500:2000]); code != 200 || r.Upload.Received != 2000 {
		t.Fatalf("overlap: %d %+v", code, r)
	}
	// bytes that differ from what is already on disk are refused, nothing changes
	other := append([]byte(nil), pkg[:100]...)
	other[10] ^= 0xff
	if code, r = c.chunk(id, 0, other); code != http.StatusConflict || r.Error != "upload_conflict" || r.Upload.Received != 2000 {
		t.Fatalf("conflicting chunk: %d %+v", code, r)
	}
	// a chunk that does not match its own hash is not kept
	if code, r = c.chunk(id, 2000, pkg[2000:3000], "X-Chunk-SHA256", sha(pkg[:10])); code != http.StatusUnprocessableEntity || r.Error != "upload_chunk_hash" || r.Upload.Received != 2000 {
		t.Fatalf("chunk hash: %d %+v", code, r)
	}
	if code, r = c.chunk(id, 2000, make([]byte, 5000)); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a chunk above the chunk limit: %d %+v", code, r)
	}

	// The tab was closed: selecting the same file again continues the same upload at its offset.
	code, r = c.create("fix.qspatch", pkg, 512, "alice", "")
	if code != http.StatusOK || !r.Resumed || r.Upload.ID != id || r.Upload.Received != 2000 {
		t.Fatalf("resume: %d %+v", code, r)
	}
	// While it flows, a different upload is refused and told who holds the slot.
	if code, r = c.create("other.qspatch", pkg[:5000], 512, "bob", ""); code != http.StatusConflict || r.Error != "upload_busy" || r.Upload.ID != id || r.Upload.StartedBy != "alice" {
		t.Fatalf("second upload while one flows: %d %+v", code, r)
	}
	// ... and so is the old single-request upload: the slot is shared.
	if code, r = c.do("POST", "/v1/patches", bytes.NewReader(pkg), int64(len(pkg))); code != http.StatusConflict || r.Error != "upload_busy" {
		t.Fatalf("single-request upload while a chunked one flows: %d %+v", code, r)
	}
	if code, r = c.do("POST", "/v1/uploads/"+id+"/complete", nil, 0); code != http.StatusConflict || r.Error != "upload_incomplete" || r.Received == nil || *r.Received != 2000 {
		t.Fatalf("complete before the last byte: %d %+v", code, r)
	}

	for off := int64(2000); off < int64(len(pkg)); off += 4000 {
		end := min(off+4000, int64(len(pkg)))
		if code, r = c.chunk(id, off, pkg[off:end]); code != 200 || r.Upload.Received != end {
			t.Fatalf("chunk at %d: %d %+v", off, code, r)
		}
	}
	code, r = c.do("POST", "/v1/uploads/"+id+"/complete", strings.NewReader(`{"operator":"alice"}`), -1)
	if code != http.StatusCreated || r.Patch == nil || r.Patch.ID != newVersion+"-1" || !r.Patch.Compatible || r.Upload.State != UploadDone || r.Patch.UploadedBy != "alice" {
		t.Fatalf("complete: %d %+v", code, r)
	}
	if r.Patch.Verification.PackageSHA256 != sha(pkg) {
		t.Fatalf("the staged package is not the uploaded file: %s", r.Patch.Verification.PackageSHA256)
	}
	if _, err := os.Stat(h.store.UploadsDir() + "/" + id + "/data"); !os.IsNotExist(err) {
		t.Fatalf("the partial file must be gone once staged: %v", err)
	}
	// The answer of complete was lost: asking again returns the same outcome.
	if code, r = c.do("POST", "/v1/uploads/"+id+"/complete", nil, 0); code != http.StatusCreated || r.Patch == nil || r.Patch.ID != newVersion+"-1" {
		t.Fatalf("complete again: %d %+v", code, r)
	}
	if recs, _ := h.store.ListPatches(); len(recs) != 1 {
		t.Fatalf("staged patches: %d", len(recs))
	}
	// A finished upload holds no slot.
	if code, r = c.create("other.qspatch", pkg[:5000], 512, "bob", ""); code != http.StatusCreated {
		t.Fatalf("a new upload after the first finished: %d %+v", code, r)
	}
}

// The first bytes identify the file for resuming, so they must be the announced ones.
func TestUploads_HeadMustMatchTheAnnouncedFile(t *testing.T) {
	h := newHarness(t)
	c := newUploadServer(t, h, nil)
	data := bytes.Repeat([]byte("a"), 3000)
	code, r := c.create("x.qspatch", data, 512, "alice", "")
	if code != http.StatusCreated {
		t.Fatalf("create: %d %+v", code, r)
	}
	other := bytes.Repeat([]byte("b"), 1000)
	if code, r = c.chunk(r.Upload.ID, 0, other); code != http.StatusUnprocessableEntity || r.Error != "upload_head_mismatch" || r.Upload.Received != 0 {
		t.Fatalf("wrong head: %d %+v", code, r)
	}
}

// A package that fails verification is reported, its bytes are dropped, and the outcome stays readable; a wrong pinned
// hash keeps the bytes so that the corrected pin can be applied without sending the file again.
func TestUploads_RejectedPackageAndWrongPin(t *testing.T) {
	h := newHarness(t)
	c := newUploadServer(t, h, nil)
	pkg := h.buildPatch(patchOpts{})
	send := func(data []byte, pin string) string {
		t.Helper()
		code, r := c.create("p.qspatch", data, 512, "alice", pin)
		if code != http.StatusCreated && code != http.StatusOK {
			t.Fatalf("create: %d %+v", code, r)
		}
		for off := r.Upload.Received; off < int64(len(data)); off += 4000 {
			end := min(off+4000, int64(len(data)))
			if code, r := c.chunk(r.Upload.ID, off, data[off:end]); code != 200 {
				t.Fatalf("chunk: %d %+v", code, r)
			}
		}
		return r.Upload.ID
	}

	bad := append([]byte(nil), pkg...)
	bad[len(bad)-4000] ^= 0x55
	id := send(bad, "")
	code, r := c.do("POST", "/v1/uploads/"+id+"/complete", nil, 0)
	if code != http.StatusUnprocessableEntity || r.Error != "digest_mismatch" || r.Upload.State != UploadFailed {
		t.Fatalf("tampered package: %d %+v", code, r)
	}
	if code, r = c.do("POST", "/v1/uploads/"+id+"/complete", nil, 0); code != http.StatusUnprocessableEntity || r.Error != "digest_mismatch" {
		t.Fatalf("the outcome must stay readable: %d %+v", code, r)
	}
	if _, err := os.Stat(h.store.UploadsDir() + "/" + id + "/data"); !os.IsNotExist(err) {
		t.Fatal("a rejected package must not stay on disk")
	}
	if recs, _ := h.store.ListPatches(); len(recs) != 0 {
		t.Fatal("nothing may be staged")
	}

	id = send(pkg, strings.Repeat("a", 64))
	if code, r = c.do("POST", "/v1/uploads/"+id+"/complete", nil, 0); code != http.StatusUnprocessableEntity || r.Error != "package_hash_mismatch" || r.Upload.State != UploadReceiving || r.Upload.Received != int64(len(pkg)) {
		t.Fatalf("wrong pin: %d %+v", code, r)
	}
	// the operator corrects the pin and selects the file again: nothing is sent twice
	code, r = c.create("p.qspatch", pkg, 512, "alice", sha(pkg))
	if code != http.StatusOK || r.Upload.ID != id || r.Upload.Received != int64(len(pkg)) {
		t.Fatalf("resume with the corrected pin: %d %+v", code, r)
	}
	if code, r = c.do("POST", "/v1/uploads/"+id+"/complete", nil, 0); code != http.StatusCreated || r.Patch == nil {
		t.Fatalf("complete with the corrected pin: %d %+v", code, r)
	}
}

// stalledBody sends the first part, then nothing until released (or the request is torn down).
type stalledBody struct {
	first   []byte
	release chan struct{}
	rest    []byte
}

func (s *stalledBody) Read(p []byte) (int, error) {
	if len(s.first) > 0 {
		n := copy(p, s.first)
		s.first = s.first[n:]
		return n, nil
	}
	if s.release != nil {
		<-s.release
		s.release = nil
	}
	if len(s.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

// The lock that made "another upload is running" stick for hours: a body that stops arriving is cut after the idle
// timeout and the slot is free again; the partial upload stays resumable.
func TestUploads_IdleBodyReleasesTheSlot(t *testing.T) {
	h := newHarness(t)
	c := newUploadServer(t, h, func(u *Uploads) { u.Idle = 400 * time.Millisecond })
	pkg := h.buildPatch(patchOpts{})
	code, r := c.create("a.qspatch", pkg, 512, "alice", "")
	if code != http.StatusCreated {
		t.Fatalf("create: %d %+v", code, r)
	}
	id := r.Upload.ID
	release := make(chan struct{})
	defer close(release)

	type result struct {
		code int
		r    uploadResp
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		code, r := c.do("PUT", "/v1/uploads/"+id+"?offset=0", &stalledBody{first: pkg[:1000], release: release, rest: pkg[1000:3000]}, 3000)
		done <- result{code, r}
	}()
	time.Sleep(150 * time.Millisecond)
	// while the body is open the slot is taken
	if code, r := c.create("b.qspatch", pkg[:4000], 512, "bob", ""); code != http.StatusConflict || r.Error != "upload_busy" || r.Upload.ID != id || !r.Upload.Active {
		t.Fatalf("a second upload while the first body is open: %d %+v", code, r)
	}
	var res result
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a body that stopped arriving must be cut at the idle timeout")
	}
	if res.code != http.StatusRequestTimeout || res.r.Error != "upload_idle" || res.r.Upload.Received != 0 {
		t.Fatalf("stalled chunk: %d %+v", res.code, res.r)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the stalled body was cut after %s, want about the idle timeout", took)
	}
	time.Sleep(450 * time.Millisecond)
	code, r = c.do("GET", "/v1/uploads", nil, -1)
	if code != 200 || len(r.Uploads) != 1 || r.Uploads[0].Active || r.Uploads[0].ExpiresAt == "" {
		t.Fatalf("the paused upload must be listed as resumable and not active: %d %+v", code, r)
	}
	// the slot is free: a different upload replaces the paused one
	if code, r = c.create("b.qspatch", pkg[:4000], 512, "bob", ""); code != http.StatusCreated {
		t.Fatalf("after the idle timeout a new upload must be accepted: %d %+v", code, r)
	}
	if code, _ := c.do("GET", "/v1/uploads/"+id, nil, -1); code != http.StatusNotFound {
		t.Fatalf("the paused upload of another file must give way: %d", code)
	}
}

// The single-request upload (CLI/API compatibility) has the same idle limit and shows in the upload list.
func TestUploads_SingleRequestUploadIdleAndCancel(t *testing.T) {
	h := newHarness(t)
	c := newUploadServer(t, h, func(u *Uploads) { u.Idle = 400 * time.Millisecond })
	pkg := h.buildPatch(patchOpts{})
	release := make(chan struct{})
	defer close(release)
	done := make(chan uploadResp, 1)
	codes := make(chan int, 1)
	go func() {
		code, r := c.do("POST", "/v1/patches", &stalledBody{first: pkg[:2000], release: release, rest: pkg[2000:]}, int64(len(pkg)), "X-Operator", "carol", "X-Patch-Filename", "s.qspatch")
		codes <- code
		done <- r
	}()
	time.Sleep(150 * time.Millisecond)
	code, r := c.do("GET", "/v1/uploads", nil, -1)
	if code != 200 || len(r.Uploads) != 1 || r.Uploads[0].Kind != UploadStream || r.Uploads[0].StartedBy != "carol" || !r.Uploads[0].Active || r.Uploads[0].Received != 2000 {
		t.Fatalf("the running single-request upload must be visible: %d %+v", code, r)
	}
	select {
	case code := <-codes:
		if code != http.StatusRequestTimeout {
			t.Fatalf("stalled single-request upload: %d %+v", code, <-done)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a single-request upload whose body stopped must be cut at the idle timeout")
	}
	if code, r = c.do("GET", "/v1/uploads", nil, -1); len(r.Uploads) != 0 {
		t.Fatalf("the slot must be released: %d %+v", code, r)
	}
	if recs, _ := h.store.ListPatches(); len(recs) != 0 {
		t.Fatal("nothing may be staged")
	}

	// cancelling a running single-request upload ends it at once
	c2 := newUploadServer(t, newHarness(t), func(u *Uploads) { u.Idle = 30 * time.Second })
	release2 := make(chan struct{})
	defer close(release2)
	go func() {
		code, _ := c2.do("POST", "/v1/patches", &stalledBody{first: pkg[:2000], release: release2}, int64(len(pkg)))
		codes <- code
	}()
	time.Sleep(150 * time.Millisecond)
	_, r = c2.do("GET", "/v1/uploads", nil, -1)
	if len(r.Uploads) != 1 {
		t.Fatalf("uploads: %+v", r)
	}
	if code, r := c2.do("DELETE", "/v1/uploads/"+r.Uploads[0].ID, nil, -1); code != 200 {
		t.Fatalf("cancel: %d %+v", code, r)
	}
	select {
	case code := <-codes:
		if code != http.StatusConflict {
			t.Fatalf("cancelled single-request upload: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelling must end the running upload at once, not at the idle timeout")
	}
}

// Cancel ends the request that is reading, deletes the partial file and frees the slot; a newer request for the same
// upload takes over from one left hanging by a broken connection.
func TestUploads_CancelAndPreempt(t *testing.T) {
	h := newHarness(t)
	c := newUploadServer(t, h, func(u *Uploads) { u.Idle = 30 * time.Second })
	pkg := h.buildPatch(patchOpts{})
	_, r := c.create("a.qspatch", pkg, 512, "alice", "")
	id := r.Upload.ID

	release := make(chan struct{})
	defer close(release)
	type result struct {
		code int
		r    uploadResp
	}
	hanging := make(chan result, 1)
	go func() {
		code, r := c.do("PUT", "/v1/uploads/"+id+"?offset=0", &stalledBody{first: pkg[:700], release: release, rest: pkg[700:2000]}, 2000)
		hanging <- result{code, r}
	}()
	time.Sleep(150 * time.Millisecond)
	start := time.Now()
	if code, r := c.chunk(id, 0, pkg[:2000]); code != 200 || r.Upload.Received != 2000 {
		t.Fatalf("the newer request must take over: %d %+v", code, r)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the newer request waited %s for the hanging one", took)
	}
	select {
	case res := <-hanging:
		if res.code != http.StatusConflict || res.r.Error != "upload_preempted" {
			t.Fatalf("the hanging request: %d %+v", res.code, res.r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hanging request was not ended")
	}

	go func() {
		code, r := c.do("PUT", fmt.Sprintf("/v1/uploads/%s?offset=2000", id), &stalledBody{first: pkg[2000:2500], release: release, rest: pkg[2500:3000]}, 1000)
		hanging <- result{code, r}
	}()
	time.Sleep(150 * time.Millisecond)
	if code, r := c.do("DELETE", "/v1/uploads/"+id, nil, -1); code != 200 || r.Upload.Received != 2000 {
		t.Fatalf("cancel: %d %+v", code, r)
	}
	select {
	case res := <-hanging:
		if res.code != http.StatusConflict || res.r.Error != "upload_cancelled" {
			t.Fatalf("the request of a cancelled upload: %d %+v", res.code, res.r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel must end the request that is reading")
	}
	if _, err := os.Stat(h.store.UploadsDir() + "/" + id); !os.IsNotExist(err) {
		t.Fatalf("the cancelled upload's files must be gone: %v", err)
	}
	if code, _ := c.do("GET", "/v1/uploads/"+id, nil, -1); code != http.StatusNotFound {
		t.Fatalf("cancelled upload: %d", code)
	}
	if code, r := c.create("b.qspatch", pkg[:3000], 512, "bob", ""); code != http.StatusCreated {
		t.Fatalf("the slot must be free after cancel: %d %+v", code, r)
	}
}

// A partial upload survives an updater restart (also one that stopped during verification) and is removed once nobody
// continued it for the expiry time.
func TestUploads_SurviveRestartAndExpire(t *testing.T) {
	dir := t.TempDir()
	clock := time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	advance := func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() }

	open := func() *Uploads {
		u, err := OpenUploads(dir, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		u.now, u.HeadBytes, u.free = now, 16, nil
		return u
	}
	data := bytes.Repeat([]byte("0123456789abcdef"), 100)
	u := open()
	v, _, err := u.Create(UploadRequest{Filename: "r.qspatch", Size: int64(len(data)), HeadSHA256: sha(data[:16]), Operator: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Append(context.Background(), v.ID, 0, 600, bytes.NewReader(data[:600]), nil, ""); err != nil {
		t.Fatal(err)
	}
	// "restart": the record says 600 bytes; a verification cut short by the restart counts as receiving again
	rec := u.items[v.ID].rec
	rec.State = UploadVerifying
	if err := writeJSON(u.uploadDir(v.ID)+"/upload.json", rec, 0o600); err != nil {
		t.Fatal(err)
	}
	u = open()
	got, err := u.Get(v.ID)
	if err != nil || got.Received != 600 || got.State != UploadReceiving {
		t.Fatalf("after restart: %+v %v", got, err)
	}
	// right after the restart the upload still counts as flowing: another administrator cannot take it over yet
	if _, _, err := u.Create(UploadRequest{Filename: "r.qspatch", Size: int64(len(data)), HeadSHA256: sha(data[:16]), Operator: "bob"}); err == nil {
		t.Fatal("an upload that was flowing a moment ago belongs to its administrator")
	}
	advance(2 * time.Minute)
	re, resumed, err := u.Create(UploadRequest{Filename: "r.qspatch", Size: int64(len(data)), HeadSHA256: sha(data[:16]), Operator: "bob"})
	if err != nil || !resumed || re.ID != v.ID || re.Received != 600 {
		t.Fatalf("resume after restart: %+v %v %v", re, resumed, err)
	}

	advance(DefaultUploadExpire - time.Minute)
	u.Sweep()
	if _, err := u.Get(v.ID); err != nil {
		t.Fatalf("not expired yet: %v", err)
	}
	advance(2 * time.Minute)
	u.Sweep()
	if _, err := u.Get(v.ID); err == nil {
		t.Fatal("an upload idle for longer than the expiry must be removed")
	}
	if _, err := os.Stat(u.uploadDir(v.ID)); !os.IsNotExist(err) {
		t.Fatalf("its files must be removed: %v", err)
	}
}
