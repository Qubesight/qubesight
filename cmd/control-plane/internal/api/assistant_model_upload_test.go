// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

func headSHA(data []byte) string {
	n := int64(len(data))
	if n > modelUploadHeadBytes {
		n = modelUploadHeadBytes
	}
	return mdlSHA(data[:n])
}

func upReq(name string, data []byte) ModelUploadRequest {
	return ModelUploadRequest{Filename: name, Size: int64(len(data)), HeadSHA256: headSHA(data)}
}

func sendChunk(s *AssistantService, id string, offset int64, part []byte, chunkSHA string) (ModelUploadView, error) {
	return s.uploadChunk(context.Background(), id, offset, int64(len(part)), bytes.NewReader(part), nil, chunkSHA)
}

func upCode(err error) string {
	var ue *modelUploadErr
	if errors.As(err, &ue) {
		return ue.code
	}
	return ""
}

func mustCreate(t *testing.T, s *AssistantService, name string, data []byte, who string) ModelUploadView {
	t.Helper()
	v, _, err := s.uploadCreate(upReq(name, data), who)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return v
}

// The whole protocol: create, two chunks, complete; the file is verified, renamed to model.gguf, the manifest and generation written, the staging gone.
func TestModelUploadFullFlow(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 4000)
	cut := int64(1500)
	v, resumed, err := s.uploadCreate(upReq("My Model-Q5.gguf", data), "alice")
	if err != nil || resumed || v.State != "receiving" || v.Received != 0 || v.Size != int64(len(data)) || !modelUploadIDRe.MatchString(v.ID) {
		t.Fatalf("create: %+v resumed=%v err=%v", v, resumed, err)
	}
	if v, err = sendChunk(s, v.ID, 0, data[:cut], mdlSHA(data[:cut])); err != nil || v.Received != cut {
		t.Fatalf("chunk 1: %+v %v", v, err)
	}
	if _, _, err := s.uploadComplete(context.Background(), v.ID, "alice", nil); upCode(err) != "incomplete" {
		t.Fatalf("complete with missing bytes must say incomplete: %v", err)
	}
	if v, err = sendChunk(s, v.ID, cut, data[cut:], ""); err != nil || v.Received != int64(len(data)) {
		t.Fatalf("chunk 2: %+v %v", v, err)
	}
	var doneCalls int
	m, uv, err := s.uploadComplete(context.Background(), v.ID, "alice", func(m *ModelManifest, _ ModelUploadView, err error) {
		doneCalls++
		if err != nil || m == nil {
			t.Errorf("onDone: %v", err)
		}
	})
	if err != nil || m == nil || uv.State != "done" {
		t.Fatalf("complete: %+v %v", uv, err)
	}
	if doneCalls != 1 {
		t.Fatalf("onDone must run once, ran %d times", doneCalls)
	}
	if m.Name != "My Model-Q5" || m.SHA256 != mdlSHA(data) || m.Source != "upload" || m.AddedBy != "alice" || m.Size != int64(len(data)) {
		t.Fatalf("manifest %+v", m)
	}
	if got, _ := os.ReadFile(s.modelPath()); !bytes.Equal(got, data) {
		t.Fatal("model.gguf content")
	}
	if _, err := os.Stat(filepath.Join(s.uploadsPath(), v.ID)); err == nil {
		t.Fatal("the staging directory must be removed")
	}
	if readGen(t, s) == "" {
		t.Fatal("a generation must be written")
	}
	// A second complete (the client retried) joins the finished result.
	m2, uv2, err := s.uploadComplete(context.Background(), v.ID, "alice", nil)
	if err != nil || m2 == nil || m2.SHA256 != m.SHA256 || uv2.State != "done" {
		t.Fatalf("repeated complete: %+v %v", m2, err)
	}
	if s.up.current() != nil {
		t.Fatal("a finished upload is not 'current'")
	}
}

func TestModelUploadResumeAfterAnInterruption(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 3000)
	v := mustCreate(t, s, "m.gguf", data, "alice")
	if _, err := sendChunk(s, v.ID, 0, data[:1000], ""); err != nil {
		t.Fatal(err)
	}
	// The same file again: the partial upload comes back with its offset.
	v2, resumed, err := s.uploadCreate(upReq("m.gguf", data), "alice")
	if err != nil || !resumed || v2.ID != v.ID || v2.Received != 1000 {
		t.Fatalf("resume: %+v resumed=%v err=%v", v2, resumed, err)
	}
	g, err := s.uploadGet(v.ID)
	if err != nil || g.Received != 1000 {
		t.Fatalf("get: %+v %v", g, err)
	}
	if _, err := sendChunk(s, v.ID, 1000, data[1000:], ""); err != nil {
		t.Fatal(err)
	}
	if m, _, err := s.uploadComplete(context.Background(), v.ID, "alice", nil); err != nil || m == nil || m.SHA256 != mdlSHA(data) {
		t.Fatalf("complete after resume: %v", err)
	}
}

// A partial upload survives a control-plane restart (a fresh service on the same volume reads it back).
func TestModelUploadSurvivesARestart(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 2000)
	v := mustCreate(t, s, "m.gguf", data, "alice")
	if _, err := sendChunk(s, v.ID, 0, data[:700], ""); err != nil {
		t.Fatal(err)
	}
	s2 := NewAssistantService(nil)
	s2.dir = s.dir
	s2.mc.noAuto = true
	s2.up.start(s2)
	g, err := s2.uploadGet(v.ID)
	if err != nil || g.Received != 700 || g.State != "receiving" {
		t.Fatalf("after restart: %+v %v", g, err)
	}
	if _, err := sendChunk(s2, v.ID, 700, data[700:], ""); err != nil {
		t.Fatal(err)
	}
	if m, _, err := s2.uploadComplete(context.Background(), v.ID, "alice", nil); err != nil || m == nil {
		t.Fatalf("complete after restart: %v", err)
	}
}

// A repeated chunk is acknowledged (idempotent), an overlapping chunk extends the upload, different bytes at an old offset are a conflict, a gap is refused
// with the offset the upload stands at.
func TestModelUploadChunkOffsets(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 1000)
	v := mustCreate(t, s, "m.gguf", data, "alice")
	if v, _ = sendChunk(s, v.ID, 0, data[:300], ""); v.Received != 300 {
		t.Fatalf("received %d", v.Received)
	}
	if v, err := sendChunk(s, v.ID, 0, data[:300], ""); err != nil || v.Received != 300 {
		t.Fatalf("an exact repeat must be acknowledged: %+v %v", v, err)
	}
	if v, err := sendChunk(s, v.ID, 100, data[100:200], ""); err != nil || v.Received != 300 {
		t.Fatalf("a chunk inside what is there must be acknowledged: %+v %v", v, err)
	}
	if v, err := sendChunk(s, v.ID, 200, data[200:500], ""); err != nil || v.Received != 500 {
		t.Fatalf("an overlapping chunk must extend the upload: %+v %v", v, err)
	}
	other := append([]byte(nil), data[100:200]...)
	other[10] ^= 0xFF
	if _, err := sendChunk(s, v.ID, 100, other, ""); upCode(err) != "chunk_conflict" {
		t.Fatalf("different bytes at an old offset must conflict: %v", err)
	}
	_, err := sendChunk(s, v.ID, 900, data[900:950], "")
	var ue *modelUploadErr
	if !errors.As(err, &ue) || ue.code != "offset_mismatch" || ue.status != http.StatusConflict || ue.extra["received"] != int64(500) {
		t.Fatalf("a gap must be refused with the current offset: %v", err)
	}
	if _, err := sendChunk(s, v.ID, 990, ggufBytes(3, 100), ""); upCode(err) != "bad_request" {
		t.Fatalf("a chunk past the announced size: %v", err)
	}
	if g, _ := s.uploadGet(v.ID); g.Received != 500 {
		t.Fatalf("refused chunks must not move the offset: %d", g.Received)
	}
	if _, err := sendChunk(s, v.ID, 500, data[500:], ""); err != nil {
		t.Fatal(err)
	}
	if m, _, err := s.uploadComplete(context.Background(), v.ID, "alice", nil); err != nil || m == nil || m.SHA256 != mdlSHA(data) {
		t.Fatalf("complete: %v", err)
	}
}

func TestModelUploadChunkHash(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 600)
	v := mustCreate(t, s, "m.gguf", data, "alice")
	if _, err := sendChunk(s, v.ID, 0, data[:200], strings.Repeat("a", 64)); upCode(err) != "chunk_hash" {
		t.Fatalf("a wrong X-Chunk-SHA256 must be refused: %v", err)
	}
	if g, _ := s.uploadGet(v.ID); g.Received != 0 {
		t.Fatalf("a chunk with a wrong hash must not count: %d", g.Received)
	}
	if _, err := sendChunk(s, v.ID, 0, data[:200], "zz"); upCode(err) != "bad_request" {
		t.Fatalf("a malformed hash: %v", err)
	}
	if v, err := sendChunk(s, v.ID, 0, data[:200], strings.ToUpper(mdlSHA(data[:200]))); err != nil || v.Received != 200 {
		t.Fatalf("the right hash: %+v %v", v, err)
	}
}

func TestModelUploadSizeLimit(t *testing.T) {
	s := newModelDirService(t)
	s.up.maxBytes = 1000
	big := ggufBytes(3, 2000)
	_, _, err := s.uploadCreate(upReq("big.gguf", big), "alice")
	var ue *modelUploadErr
	if !errors.As(err, &ue) || ue.code != "too_large" || ue.status != http.StatusRequestEntityTooLarge {
		t.Fatalf("a file over the limit must be refused with 413: %v", err)
	}
	if got := s.up.limits().MaxBytes; got != 1000 {
		t.Fatalf("limits must report the active maximum: %d", got)
	}
	t.Setenv("QUBESIGHT_MODEL_UPLOAD_MAX_BYTES", "5000")
	s.up.maxBytes = 0
	if got := s.up.limits().MaxBytes; got != 5000 {
		t.Fatalf("the environment overrides the default: %d", got)
	}
	// One chunk larger than the chunk limit.
	s.up.chunkMax = 100
	v := mustCreate(t, s, "ok.gguf", ggufBytes(3, 300), "alice")
	if _, err := sendChunk(s, v.ID, 0, ggufBytes(3, 300)[:200], ""); upCode(err) != "chunk_too_large" {
		t.Fatalf("a chunk over the chunk limit: %v", err)
	}
}

func TestModelUploadRefusesNonGGUF(t *testing.T) {
	s := newModelDirService(t)
	for _, name := range []string{"model.bin", "model.safetensors", "model.gguf.exe", "", "   "} {
		if _, _, err := s.uploadCreate(ModelUploadRequest{Filename: name, Size: 100, HeadSHA256: strings.Repeat("a", 64)}, "alice"); err == nil {
			t.Errorf("%q must be refused", name)
		}
	}
	// A .gguf name with other content: refused as soon as the header is here, and nothing is kept.
	bad := append([]byte("GGML"), bytes.Repeat([]byte{7}, 500)...)
	v := mustCreate(t, s, "fake.gguf", bad, "alice")
	if _, err := sendChunk(s, v.ID, 0, bad[:100], ""); upCode(err) != "not_gguf" {
		t.Fatalf("bad magic must be refused on the first chunk: %v", err)
	}
	if _, err := s.uploadGet(v.ID); upCode(err) != "not_found" {
		t.Fatalf("the refused upload must be gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.uploadsPath(), v.ID)); err == nil {
		t.Fatal("its staging must be removed")
	}
	if s.modelPresent() {
		t.Fatal("nothing may be activated")
	}
	// An unsupported version number is refused too.
	v2 := mustCreate(t, s, "v9.gguf", ggufBytes(9, 200), "alice")
	if _, err := sendChunk(s, v2.ID, 0, ggufBytes(9, 200)[:64], ""); upCode(err) != "not_gguf" {
		t.Fatalf("an unsupported GGUF version: %v", err)
	}
}

// A first chunk shorter than the header is accepted; the header check runs when the bytes are there.
func TestModelUploadHeaderCheckWaitsForTheHeader(t *testing.T) {
	s := newModelDirService(t)
	data := ggufBytes(3, 200)
	v := mustCreate(t, s, "m.gguf", data, "alice")
	if _, err := sendChunk(s, v.ID, 0, data[:10], ""); err != nil {
		t.Fatalf("a short first chunk: %v", err)
	}
	if _, err := sendChunk(s, v.ID, 10, data[10:], ""); err != nil {
		t.Fatalf("the rest: %v", err)
	}
	if m, _, err := s.uploadComplete(context.Background(), v.ID, "alice", nil); err != nil || m == nil {
		t.Fatalf("complete: %v", err)
	}
}

func TestModelUploadFreeSpaceRefusal(t *testing.T) {
	s := newModelDirService(t)
	var asked string
	free := uint64(10)
	s.up.free = func(dir string) (uint64, error) { asked = dir; return free, nil }
	data := ggufBytes(3, 500)
	_, _, err := s.uploadCreate(upReq("m.gguf", data), "alice")
	var ue *modelUploadErr
	if !errors.As(err, &ue) || ue.code != "disk_full" || ue.status != http.StatusInsufficientStorage {
		t.Fatalf("a full volume must answer 507 disk_full: %v", err)
	}
	if asked != s.dir {
		t.Fatalf("the free space of the models volume must be measured, not %q", asked)
	}
	if ue.extra["free_bytes"] != uint64(10) || ue.extra["needed_bytes"].(uint64) <= uint64(len(data)) {
		t.Fatalf("the answer must carry the numbers: %+v", ue.extra)
	}
	if list, _ := os.ReadDir(s.uploadsPath()); len(list) != 0 {
		t.Fatal("nothing may be staged when the space is short")
	}
	free = uint64(len(data)) + uint64(modelUploadMarginMin) + 1
	if _, _, err := s.uploadCreate(upReq("m.gguf", data), "alice"); err != nil {
		t.Fatalf("size plus margin is enough: %v", err)
	}
}

// One slot: while an upload is flowing another administrator's different upload is refused; after it is cancelled the slot is free.
func TestModelUploadSingleSlotAndCancel(t *testing.T) {
	s := newModelDirService(t)
	a := ggufBytes(3, 300)
	b := ggufBytes(3, 301)
	va := mustCreate(t, s, "a.gguf", a, "alice")
	if _, err := sendChunk(s, va.ID, 0, a[:100], ""); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.uploadCreate(upReq("b.gguf", b), "bob")
	var ue *modelUploadErr
	if !errors.As(err, &ue) || ue.code != "upload_busy" || ue.status != http.StatusConflict {
		t.Fatalf("the slot is taken: %v", err)
	}
	if _, _, err := s.uploadCreate(upReq("a.gguf", a), "bob"); upCode(err) != "upload_busy" {
		t.Fatalf("another administrator's flowing upload of the same file stays theirs: %v", err)
	}
	if cur := s.up.current(); cur == nil || cur.ID != va.ID {
		t.Fatalf("current upload: %+v", cur)
	}
	if _, err := s.uploadCancel("mu-" + strings.Repeat("0", 32)); upCode(err) != "not_found" {
		t.Fatalf("cancelling an unknown upload: %v", err)
	}
	if _, err := s.uploadCancel("../x"); upCode(err) != "bad_id" {
		t.Fatalf("a malformed id: %v", err)
	}
	if _, err := s.uploadCancel(va.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.uploadsPath(), va.ID)); err == nil {
		t.Fatal("cancel must delete what was received")
	}
	if _, err := sendChunk(s, va.ID, 100, a[100:], ""); upCode(err) != "not_found" {
		t.Fatalf("a cancelled upload takes no more data: %v", err)
	}
	if _, _, err := s.uploadCreate(upReq("b.gguf", b), "bob"); err != nil {
		t.Fatalf("the slot must be free after the cancel: %v", err)
	}
}

// A paused partial upload expires; a different file may take over a paused (not flowing) slot.
func TestModelUploadExpiryAndTakeOverOfAPausedSlot(t *testing.T) {
	s := newModelDirService(t)
	clock := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	s.up.now = func() time.Time { return clock }
	s.up.expire = time.Hour
	s.up.idle = time.Minute
	a := ggufBytes(3, 300)
	va := mustCreate(t, s, "a.gguf", a, "alice")
	if _, err := sendChunk(s, va.ID, 0, a[:100], ""); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(10 * time.Minute) // paused: no chunk for ten minutes
	b := ggufBytes(3, 301)
	vb, _, err := s.uploadCreate(upReq("b.gguf", b), "bob")
	if err != nil {
		t.Fatalf("a paused slot must give way: %v", err)
	}
	if _, err := s.uploadGet(va.ID); upCode(err) != "not_found" {
		t.Fatalf("the paused partial upload is dropped: %v", err)
	}
	clock = clock.Add(2 * time.Hour)
	_, list, err := s.uploadList()
	if err != nil || len(list) != 0 {
		t.Fatalf("the expired upload must be swept: %+v %v", list, err)
	}
	if _, err := os.Stat(filepath.Join(s.uploadsPath(), vb.ID)); err == nil {
		t.Fatal("the expired staging must be removed")
	}
}

func TestModelUploadCompleteChecksTheAnnouncedSHA(t *testing.T) {
	s := newModelDirService(t)
	writeTestModel(t, s.dir, "keep-me")
	data := ggufBytes(3, 300)
	req := upReq("m.gguf", data)
	req.ExpectedSHA256 = strings.Repeat("b", 64)
	v, _, err := s.uploadCreate(req, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sendChunk(s, v.ID, 0, data, ""); err != nil {
		t.Fatal(err)
	}
	_, uv, err := s.uploadComplete(context.Background(), v.ID, "alice", nil)
	if upCode(err) != "sha_mismatch" || uv.State != "failed" || uv.Error != "sha_mismatch" {
		t.Fatalf("complete must fail with sha_mismatch: %+v %v", uv, err)
	}
	if m, _ := readManifestFile(s.manifestPath()); m.Name != "keep-me" {
		t.Fatalf("the active model must stay: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(s.uploadsPath(), v.ID)); err == nil {
		t.Fatal("a failed upload's staging must be removed")
	}
	// The failed record is kept for a while so a poll can read the reason; the slot is free.
	if g, err := s.uploadGet(v.ID); err != nil || g.State != "failed" {
		t.Fatalf("the failed record: %+v %v", g, err)
	}
	if _, _, err := s.uploadCreate(upReq("n.gguf", ggufBytes(3, 50)), "bob"); err != nil {
		t.Fatalf("the slot must be free after a failure: %v", err)
	}
}

// Activation while a model is active replaces it; the previous file is gone unless it is the legacy hard link.
func TestModelUploadReplacesTheActiveModel(t *testing.T) {
	s := newModelDirService(t)
	oldData := ggufBytes(3, 100)
	legacy := writeLegacy(t, s, oldData)
	s.adoptLegacy()
	data := ggufBytes(3, 2500)
	v := mustCreate(t, s, "new-model.gguf", data, "alice")
	if _, err := sendChunk(s, v.ID, 0, data, ""); err != nil {
		t.Fatal(err)
	}
	if m, _, err := s.uploadComplete(context.Background(), v.ID, "alice", nil); err != nil || m == nil || m.Name != "new-model" {
		t.Fatalf("complete: %v", err)
	}
	if got, _ := os.ReadFile(s.modelPath()); !bytes.Equal(got, data) {
		t.Fatal("model.gguf must be the new model")
	}
	if kept, _ := os.ReadFile(legacy); !bytes.Equal(kept, oldData) {
		t.Fatal("the hard-linked legacy name must be left alone")
	}
	if s.modelLabel() != "new-model" {
		t.Fatalf("label %q", s.modelLabel())
	}
}

func TestModelUploadNeedsAModelsVolume(t *testing.T) {
	s := NewAssistantService(nil)
	s.dir = filepath.Join(t.TempDir(), "absent")
	if _, _, err := s.uploadCreate(upReq("m.gguf", ggufBytes(3, 50)), "alice"); upCode(err) != "no_models_volume" {
		t.Fatalf("%v", err)
	}
	if _, err := s.uploadGet("mu-" + strings.Repeat("0", 32)); upCode(err) != "no_models_volume" {
		t.Fatalf("%v", err)
	}
}

// ---- HTTP: admin only, request validation, the same flow over the routes ----

type modelAPI struct {
	t   *testing.T
	s   *AssistantService
	mux *http.ServeMux
}

func newModelAPI(t *testing.T) *modelAPI {
	t.Helper()
	s := newModelDirService(t)
	a := &Assurance{Assistant: s}
	mux := http.NewServeMux()
	a.registerAssistantModelRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	return &modelAPI{t: t, s: s, mux: mux}
}

func (m *modelAPI) do(role auth.Role, method, path string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	m.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if role != "" {
		req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "tester-" + string(role), Role: role})))
	}
	w := httptest.NewRecorder()
	m.mux.ServeHTTP(w, req)
	return w
}

func mdlJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("not JSON (%d): %s", w.Code, w.Body.String())
	}
	return out
}

const modelBase = "/api/v1/analysis/assistant/model"

func TestModelRoutesAreAdminOnly(t *testing.T) {
	m := newModelAPI(t)
	routes := []struct{ method, path string }{
		{"GET", modelBase + "/uploads"}, {"POST", modelBase + "/uploads"}, {"GET", modelBase + "/uploads/mu-" + strings.Repeat("0", 32)},
		{"PUT", modelBase + "/uploads/mu-" + strings.Repeat("0", 32) + "?offset=0"}, {"POST", modelBase + "/uploads/mu-" + strings.Repeat("0", 32) + "/complete"},
		{"DELETE", modelBase + "/uploads/mu-" + strings.Repeat("0", 32)}, {"GET", modelBase + "/incoming"}, {"POST", modelBase + "/incoming/activate"},
		{"DELETE", modelBase + "/incoming?name=x.gguf"},
		{"DELETE", modelBase}, {"POST", modelBase + "/check"},
	}
	for _, r := range routes {
		if w := m.do("", r.method, r.path, []byte("{}"), nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a session: %d", r.method, r.path, w.Code)
		}
		for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleAuditor, auth.RoleDBA} {
			if w := m.do(role, r.method, r.path, []byte("{}"), nil); w.Code != http.StatusForbidden {
				t.Errorf("%s %s as %s: %d (want 403)", r.method, r.path, role, w.Code)
			}
		}
	}
}

func TestModelRoutesUploadFlowAndValidation(t *testing.T) {
	m := newModelAPI(t)
	data := ggufBytes(3, 3000)
	body, _ := json.Marshal(map[string]any{"filename": "Route-Model.gguf", "size": len(data), "head_sha256": headSHA(data)})

	w := m.do(auth.RoleAdmin, "POST", modelBase+"/uploads", []byte("not json"), nil)
	if w.Code != http.StatusBadRequest || mdlJSON(t, w)["code"] != "bad_request" {
		t.Fatalf("a bad body: %d %s", w.Code, w.Body.String())
	}
	w = m.do(auth.RoleAdmin, "POST", modelBase+"/uploads", body, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	up := mdlJSON(t, w)["upload"].(map[string]any)
	id := up["id"].(string)
	if mdlJSON(t, w)["limits"].(map[string]any)["max_upload_bytes"].(float64) != float64(modelUploadMaxDefault) {
		t.Fatal("create must return the limits")
	}
	// Chunk validation.
	chunkPath := modelBase + "/uploads/" + id
	if w := m.do(auth.RoleAdmin, "PUT", chunkPath+"?offset=abc", data[:10], nil); w.Code != http.StatusBadRequest {
		t.Fatalf("a bad offset: %d", w.Code)
	}
	if w := m.do(auth.RoleAdmin, "PUT", modelBase+"/uploads/not-an-id?offset=0", data[:10], nil); w.Code != http.StatusBadRequest || mdlJSON(t, w)["code"] != "bad_id" {
		t.Fatalf("a bad id: %d", w.Code)
	}
	if w := m.do(auth.RoleAdmin, "PUT", chunkPath+"?offset=0", data[:10], map[string]string{"X-Chunk-SHA256": "xyz"}); w.Code != http.StatusBadRequest {
		t.Fatalf("a bad chunk hash header: %d", w.Code)
	}
	req := httptest.NewRequest("PUT", chunkPath+"?offset=0", io.NopCloser(bytes.NewReader(data[:10])))
	req.ContentLength = -1
	req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "root", Role: auth.RoleAdmin})))
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusLengthRequired {
		t.Fatalf("a chunk without Content-Length: %d", rec.Code)
	}
	// The chunks, then GET shows the offset.
	if w := m.do(auth.RoleAdmin, "PUT", chunkPath+"?offset=0", data[:2000], map[string]string{"X-Chunk-SHA256": mdlSHA(data[:2000])}); w.Code != http.StatusOK {
		t.Fatalf("chunk 1: %d %s", w.Code, w.Body.String())
	}
	w = m.do(auth.RoleAdmin, "GET", chunkPath, nil, nil)
	if w.Code != http.StatusOK || mdlJSON(t, w)["received"].(float64) != 2000 {
		t.Fatalf("get: %d %s", w.Code, w.Body.String())
	}
	w = m.do(auth.RoleAdmin, "PUT", chunkPath+"?offset=2500", data[2000:2100], nil)
	if w.Code != http.StatusConflict || mdlJSON(t, w)["code"] != "offset_mismatch" || mdlJSON(t, w)["received"].(float64) != 2000 {
		t.Fatalf("a gap: %d %s", w.Code, w.Body.String())
	}
	if w := m.do(auth.RoleAdmin, "POST", chunkPath+"/complete", nil, nil); w.Code != http.StatusConflict || mdlJSON(t, w)["code"] != "incomplete" {
		t.Fatalf("complete too early: %d %s", w.Code, w.Body.String())
	}
	if w := m.do(auth.RoleAdmin, "PUT", chunkPath+"?offset=2000", data[2000:], nil); w.Code != http.StatusOK {
		t.Fatalf("chunk 2: %d %s", w.Code, w.Body.String())
	}
	w = m.do(auth.RoleAdmin, "POST", chunkPath+"/complete", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", w.Code, w.Body.String())
	}
	model := mdlJSON(t, w)["model"].(map[string]any)
	if model["name"] != "Route-Model" || model["sha256"] != mdlSHA(data) || model["source"] != "upload" || model["added_by"] != "tester-admin" {
		t.Fatalf("model: %+v", model)
	}
	// The status shows it; the ACTIVE model cannot be deleted (409 model_active_delete, nothing changes); once nothing is active a delete is a 404 with a code.
	if st := m.s.status(context.Background()); !st.ModelFile || st.ModelName != "Route-Model" {
		t.Fatalf("status after upload: %+v", st)
	}
	if w := m.do(auth.RoleAdmin, "DELETE", modelBase, nil, nil); w.Code != http.StatusConflict || mdlJSON(t, w)["code"] != "model_active_delete" || mdlJSON(t, w)["error_en"] == "" {
		t.Fatalf("delete of the active model: %d %s", w.Code, w.Body.String())
	}
	if !m.s.modelPresent() {
		t.Fatal("the active model must stay")
	}
	if err := m.s.deleteModel(context.Background()); err != nil { // the cluster's deletion path
		t.Fatal(err)
	}
	if m.s.modelPresent() {
		t.Fatal("the model must be gone")
	}
	if w := m.do(auth.RoleAdmin, "DELETE", modelBase, nil, nil); w.Code != http.StatusNotFound || mdlJSON(t, w)["code"] != "no_model" {
		t.Fatalf("second delete: %d %s", w.Code, w.Body.String())
	}
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/check", nil, nil); w.Code != http.StatusConflict || mdlJSON(t, w)["code"] != "no_model" {
		t.Fatalf("check without a model: %d %s", w.Code, w.Body.String())
	}
}

func TestModelRoutesIncomingAndPathTricks(t *testing.T) {
	m := newModelAPI(t)
	in := filepath.Join(m.s.dir, assistantIncomingDir)
	_ = os.MkdirAll(in, 0o755)
	good := ggufBytes(3, 400)
	p := filepath.Join(in, "from-disk.gguf")
	_ = os.WriteFile(p, good, 0o644)
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(p, old, old)

	w := m.do(auth.RoleAdmin, "GET", modelBase+"/incoming", nil, nil)
	files := mdlJSON(t, w)["files"].([]any)
	if w.Code != http.StatusOK || len(files) != 1 || files[0].(map[string]any)["name"] != "from-disk.gguf" || files[0].(map[string]any)["size"].(float64) != float64(len(good)) {
		t.Fatalf("incoming: %d %s", w.Code, w.Body.String())
	}
	for _, name := range []string{"../uploads/x.gguf", "sub/from-disk.gguf", "", "..", "nope.gguf"} {
		b, _ := json.Marshal(map[string]string{"name": name})
		w := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil)
		if w.Code != http.StatusUnprocessableEntity || mdlJSON(t, w)["code"] != "refused" {
			t.Errorf("%q: %d %s", name, w.Code, w.Body.String())
		}
	}
	if m.s.modelPresent() {
		t.Fatal("refused names must activate nothing")
	}
	b, _ := json.Marshal(map[string]string{"name": "from-disk.gguf"})
	w = m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil)
	if w.Code != http.StatusAccepted || mdlJSON(t, w)["started"] != true {
		t.Fatalf("activate: %d %s", w.Code, w.Body.String())
	}
	if a := waitActivation(t, m.s); a.State != "done" || a.Model != "from-disk" {
		t.Fatalf("activation: %+v", a)
	}
	if mf, ok := m.s.model(); !ok || mf.Source != "server" {
		t.Fatalf("manifest: %+v", mf)
	}
	if got, _ := os.ReadFile(m.s.modelPath()); !bytes.Equal(got, good) {
		t.Fatal("model content")
	}
}

func TestModelRoutesIncomingDelete(t *testing.T) {
	m := newModelAPI(t)
	in := filepath.Join(m.s.dir, assistantIncomingDir)
	_ = os.MkdirAll(in, 0o755)
	put := func(name string, data []byte, age time.Duration) string {
		p := filepath.Join(in, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-age)
		_ = os.Chtimes(p, old, old)
		return p
	}
	del := func(role auth.Role, name string) *httptest.ResponseRecorder {
		return m.do(role, "DELETE", modelBase+"/incoming?name="+url.QueryEscape(name), nil, nil)
	}
	victim := put("victim.gguf", ggufBytes(3, 400), time.Hour)
	other := put("other.gguf", ggufBytes(3, 300), time.Hour)
	fresh := put("copying.gguf", ggufBytes(3, 300), 0)
	notModel := put("notes.txt", []byte("keep me"), time.Hour)
	outside := filepath.Join(m.s.dir, "outside.gguf")
	_ = os.WriteFile(outside, ggufBytes(3, 100), 0o644)
	_ = os.Symlink(outside, filepath.Join(in, "link.gguf"))

	// role: only an administrator
	for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleAuditor, auth.RoleDBA} {
		if w := del(role, "victim.gguf"); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", role, w.Code)
		}
	}
	if _, err := os.Stat(victim); err != nil {
		t.Fatal("a refused role must remove nothing")
	}
	// path tricks and non-gguf names are refused and touch nothing
	for _, name := range []string{"", "..", ".", "../outside.gguf", "sub/victim.gguf", "..\\victim.gguf", "/etc/passwd", "notes.txt", ".hidden.gguf", "model.json"} {
		w := del(auth.RoleAdmin, name)
		if w.Code != http.StatusUnprocessableEntity || mdlJSON(t, w)["code"] != "refused" {
			t.Errorf("%q: %d %s", name, w.Code, w.Body.String())
		}
	}
	for _, p := range []string{victim, other, notModel, outside} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s must survive: %v", p, err)
		}
	}
	// a symlink in incoming/ is not a model file: not found, its target stays
	if w := del(auth.RoleAdmin, "link.gguf"); w.Code != http.StatusNotFound {
		t.Errorf("symlink: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("the symlink target must survive")
	}
	// missing file: a clean 404
	if w := del(auth.RoleAdmin, "nope.gguf"); w.Code != http.StatusNotFound || mdlJSON(t, w)["code"] != "not_found" {
		t.Errorf("missing: %d %s", w.Code, w.Body.String())
	}
	// a file that may still be copied in is refused
	if w := del(auth.RoleAdmin, "copying.gguf"); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("fresh: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a file still being written must stay")
	}
	// the delete works, only that file goes
	w := del(auth.RoleAdmin, "victim.gguf")
	if w.Code != http.StatusOK || mdlJSON(t, w)["deleted"] != true {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatal("victim must be gone")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("the neighbour must stay")
	}
	if w := del(auth.RoleAdmin, "victim.gguf"); w.Code != http.StatusNotFound {
		t.Errorf("second delete: %d", w.Code)
	}
}

// The active model cannot be deleted through the ready list either: a name that is the active model's own data (a hard link of model.gguf) is refused
// (409 model_active) and nothing is removed.
func TestModelRoutesIncomingDeleteRefusesTheActiveModel(t *testing.T) {
	m := newModelAPI(t)
	in := filepath.Join(m.s.dir, assistantIncomingDir)
	_ = os.MkdirAll(in, 0o755)
	data := ggufBytes(3, 400)
	p := filepath.Join(in, "twin.gguf")
	_ = os.WriteFile(p, data, 0o644)
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(p, old, old)
	b, _ := json.Marshal(map[string]string{"name": "twin.gguf"})
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil); w.Code != http.StatusAccepted {
		t.Fatalf("activate: %d %s", w.Code, w.Body.String())
	}
	if a := waitActivation(t, m.s); a.State != "done" {
		t.Fatalf("activation: %+v", a)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("activation moves the file out of incoming/")
	}
	// an operator-made hard link of the active model under incoming/
	if err := os.Link(m.s.modelPath(), p); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, old, old)
	w := m.do(auth.RoleAdmin, "DELETE", modelBase+"/incoming?name=twin.gguf", nil, nil)
	if w.Code != http.StatusConflict || mdlJSON(t, w)["code"] != "model_active" || mdlJSON(t, w)["error_en"] == "" {
		t.Fatalf("delete twin: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("the name must stay")
	}
	if got, _ := os.ReadFile(m.s.modelPath()); !bytes.Equal(got, data) {
		t.Fatal("the active model must be intact")
	}
	if !m.s.modelPresent() {
		t.Fatal("the active model must still be present")
	}
}

// waitActivation waits until the background activation has ended and returns its state.
func waitActivation(t *testing.T, s *AssistantService) ModelActivation {
	t.Helper()
	for i := 0; i < 600; i++ {
		if v := s.act.view(); v != nil && v.State != "running" {
			return *v
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the activation did not finish")
	return ModelActivation{}
}

// Regression (lab, 2.0.141 build 9): the browser gave up on the activation request after 15 s and the request context cancelled the hashing of a 5.5 GB
// file. The work now runs on its own context: a request that is already cancelled still starts and finishes the activation.
func TestModelRoutesIncomingActivateSurvivesTheClientGoingAway(t *testing.T) {
	m := newModelAPI(t)
	in := filepath.Join(m.s.dir, assistantIncomingDir)
	_ = os.MkdirAll(in, 0o755)
	data := ggufBytes(3, 400)
	p := filepath.Join(in, "big.gguf")
	_ = os.WriteFile(p, data, 0o644)
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(p, old, old)

	release := make(chan struct{})
	m.s.act.hold = func() { <-release }
	ctx, cancel := context.WithCancel(context.Background())
	b, _ := json.Marshal(map[string]string{"name": "big.gguf"})
	req := httptest.NewRequest("POST", modelBase+"/incoming/activate", bytes.NewReader(b)).WithContext(ctx)
	req = req.WithContext(auth.ContextWithAuditMark(auth.ContextWithUser(req.Context(), &auth.User{Username: "tester-admin", Role: auth.RoleAdmin})))
	w := httptest.NewRecorder()
	m.mux.ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	cancel() // the browser went away

	// While it runs the status says so, and a second activation (or a removal of that file) is refused.
	st := m.s.status(context.Background())
	if st.ModelActivation == nil || st.ModelActivation.State != "running" || st.ModelActivation.File != "big.gguf" || st.ModelActivation.TotalBytes != int64(len(data)) {
		t.Fatalf("running state: %+v", st.ModelActivation)
	}
	w2 := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil)
	if w2.Code != http.StatusConflict || mdlJSON(t, w2)["code"] != "activation_running" || mdlJSON(t, w2)["error"] == "" || mdlJSON(t, w2)["error_en"] == "" {
		t.Fatalf("second activation: %d %s", w2.Code, w2.Body.String())
	}
	if w3 := m.do(auth.RoleAdmin, "DELETE", modelBase+"/incoming?name=big.gguf", nil, nil); w3.Code != http.StatusUnprocessableEntity {
		t.Fatalf("delete while activating: %d %s", w3.Code, w3.Body.String())
	}
	if m.s.modelPresent() {
		t.Fatal("nothing is replaced before the file is verified")
	}
	close(release)
	if a := waitActivation(t, m.s); a.State != "done" || a.Model != "big" || a.HashedBytes != a.TotalBytes {
		t.Fatalf("done state: %+v", a)
	}
	if got, _ := os.ReadFile(m.s.modelPath()); !bytes.Equal(got, data) {
		t.Fatal("the model must be activated although the client was gone")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("the file moves out of incoming/")
	}
	// the outcome stays visible for a while, then goes
	if m.s.status(context.Background()).ModelActivation == nil {
		t.Fatal("a finished activation stays in the status")
	}
	now := time.Now().Add(modelActivationKeep + time.Minute)
	m.s.act.clock = func() time.Time { return now }
	if m.s.act.view() != nil {
		t.Fatal("a finished activation is dropped after the keep time")
	}
}

// A failed activation leaves the old model active and the incoming file where it was; the state names the error in both languages.
func TestModelRoutesIncomingActivateFailureKeepsOldModel(t *testing.T) {
	m := newModelAPI(t)
	in := filepath.Join(m.s.dir, assistantIncomingDir)
	_ = os.MkdirAll(in, 0o755)
	oldData := ggufBytes(3, 300)
	op := filepath.Join(in, "old.gguf")
	_ = os.WriteFile(op, oldData, 0o644)
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(op, old, old)
	if _, err := activateIncomingWait(m.s, "old.gguf", "tester"); err != nil {
		t.Fatal(err)
	}
	m.s.act.cur = nil

	// not a GGUF file (large enough to pass the size check)
	bad := filepath.Join(in, "bad.gguf")
	_ = os.WriteFile(bad, bytes.Repeat([]byte("x"), 400), 0o644)
	_ = os.Chtimes(bad, old, old)
	b, _ := json.Marshal(map[string]string{"name": "bad.gguf"})
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil); w.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	a := waitActivation(t, m.s)
	if a.State != "failed" || a.Error == "" || a.ErrorEN == "" || a.Error == a.ErrorEN || a.Code == "" {
		t.Fatalf("failed state: %+v", a)
	}
	if got, _ := os.ReadFile(m.s.modelPath()); !bytes.Equal(got, oldData) {
		t.Fatal("the old model must stay active")
	}
	if _, err := os.Stat(bad); err != nil {
		t.Fatal("the incoming file stays")
	}

	// the file vanishes while it is being verified
	gone := filepath.Join(in, "gone.gguf")
	_ = os.WriteFile(gone, ggufBytes(3, 300), 0o644)
	_ = os.Chtimes(gone, old, old)
	m.s.act.hold = func() { _ = os.Remove(gone) }
	b, _ = json.Marshal(map[string]string{"name": "gone.gguf"})
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil); w.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	a = waitActivation(t, m.s)
	if a.State != "failed" || a.Error == "" || a.ErrorEN == "" || a.Error == a.ErrorEN {
		t.Fatalf("vanished file: %+v", a)
	}
	if got, _ := os.ReadFile(m.s.modelPath()); !bytes.Equal(got, oldData) {
		t.Fatal("the old model must stay active")
	}
	// a new activation is possible after a failure
	m.s.act.hold = nil
	b, _ = json.Marshal(map[string]string{"name": "bad.gguf"})
	if w := m.do(auth.RoleAdmin, "POST", modelBase+"/incoming/activate", b, nil); w.Code != http.StatusAccepted {
		t.Fatalf("retry: %d %s", w.Code, w.Body.String())
	}
	waitActivation(t, m.s)
}

// containerRef names this container for `docker cp` only when the hostname has the shape of a short container ID (compose sets no hostname).
func TestContainerRefOnlyForShortContainerID(t *testing.T) {
	for in, want := range map[string]string{
		"3f2a1b4c5d6e":     "3f2a1b4c5d6e", // Docker and Podman default hostname
		"":                 "",
		"qubesight-host":   "", // host network or custom hostname: not asserted
		"3F2A1B4C5D6E":     "",
		"3f2a1b4c5d6":      "",
		"3f2a1b4c5d6e0":    "",
		"zz2a1b4c5d6e":     "",
		"lab-node-1.local": "",
	} {
		if got := containerRef(in); got != want {
			t.Errorf("containerRef(%q) = %q, want %q", in, got, want)
		}
	}
}
