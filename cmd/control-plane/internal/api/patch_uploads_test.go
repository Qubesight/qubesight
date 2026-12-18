// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

const testUploadID = "u-20261027100000-0123abcd"

// The chunked upload API forwards to the updater with its own token; the operator comes from the session, never from the
// request; a chunk is streamed through and gets no self-audit record of its own.
func TestPatchUploads_ForwardedToTheUpdater(t *testing.T) {
	up := newFakeUpdater()
	up.status["POST /v1/uploads"] = http.StatusCreated
	up.reply["POST /v1/uploads"] = `{"upload":{"id":"` + testUploadID + `","filename":"fix.qspatch","size":3145728,"received":0,"started_by":"alice"},"resumed":false}`
	up.status["POST /v1/uploads/"+testUploadID+"/complete"] = http.StatusCreated
	up.reply["POST /v1/uploads/"+testUploadID+"/complete"] = `{"upload":{"id":"` + testUploadID + `","state":"done"},"patch":{"id":"2.1.0-1","compatible":true,"verification":{"package_sha256":"` + strings.Repeat("b", 64) + `","signer_key_id":"k","manifest":{"version":"2.1.0"}}}}`
	ts := httptest.NewServer(up)
	defer ts.Close()
	h, _ := patchRouter(t, ts.URL, auth.RoleAdmin)

	create := `{"filename":"fix.qspatch","size":3145728,"head_sha256":"` + strings.Repeat("C", 64) + `","sha256":"` + strings.Repeat("D", 64) + `","operator":"mallory"}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/uploads", strings.NewReader(create)))
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), testUploadID) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}

	chunk := bytes.Repeat([]byte("p"), 1<<20)
	req := httptest.NewRequest("PUT", "/api/v1/admin/patches/uploads/"+testUploadID+"?offset=2097152", bytes.NewReader(chunk))
	req.Header.Set("X-Chunk-SHA256", strings.Repeat("e", 64))
	req.Header.Set("X-Request-ID", "req-chunk-1")
	req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk: %d %s", rec.Code, rec.Body.String())
	}
	if !auth.RequestAuditSuppressed(req) {
		t.Fatal("a chunk must not get a self-audit record of its own (thousands per package)")
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/uploads/"+testUploadID+"/complete", nil))
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"2.1.0-1"`) {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/admin/patches/uploads"}, {"GET", "/api/v1/admin/patches/uploads/" + testUploadID}, {"DELETE", "/api/v1/admin/patches/uploads/" + testUploadID},
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	up.mu.Lock()
	defer up.mu.Unlock()
	for _, tok := range up.tokens {
		if tok != "updater-token-456" {
			t.Fatalf("the updater must be called with UPDATER_API_TOKEN, got %q", tok)
		}
	}
	key := "PUT /v1/uploads/" + testUploadID + "?offset=2097152"
	if up.bodies[key] != int64(len(chunk)) || up.hdr[key].Get("X-Chunk-SHA256") != strings.Repeat("e", 64) {
		t.Fatalf("chunk forwarded: %d bytes, headers %v (requests %v)", up.bodies[key], up.hdr[key], up.requests)
	}
	want := []string{
		"POST /v1/uploads", key, "POST /v1/uploads/" + testUploadID + "/complete", "GET /v1/uploads", "GET /v1/uploads/" + testUploadID, "DELETE /v1/uploads/" + testUploadID,
	}
	if strings.Join(up.requests, "|") != strings.Join(want, "|") {
		t.Fatalf("updater calls:\n got %v\nwant %v", up.requests, want)
	}
}

// The create request names the operator from the session and passes the pinned hash lower-cased; a size above the
// limit never reaches the updater.
func TestPatchUploads_CreateCarriesTheSessionOperator(t *testing.T) {
	var got map[string]any
	upd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"upload":{"id":"`+testUploadID+`"}}`)
	}))
	defer upd.Close()
	h, _ := patchRouter(t, upd.URL, auth.RoleAdmin)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/uploads", strings.NewReader(
		`{"filename":"a.qspatch","size":10,"head_sha256":"`+strings.Repeat("a", 64)+`","sha256":"`+strings.Repeat("F", 64)+`","operator":"mallory"}`)))
	if rec.Code != http.StatusCreated || got["operator"] != "alice" || got["expected_sha256"] != strings.Repeat("f", 64) || got["filename"] != "a.qspatch" {
		t.Fatalf("create: %d %s; forwarded %v", rec.Code, rec.Body.String(), got)
	}
	got = nil
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/uploads", strings.NewReader(
		`{"filename":"a.qspatch","size":`+itoa64(16<<30)+`,"head_sha256":"`+strings.Repeat("a", 64)+`"}`)))
	if rec.Code != http.StatusRequestEntityTooLarge || got != nil {
		t.Fatalf("a size above the limit: %d %s (forwarded %v)", rec.Code, rec.Body.String(), got)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/v1/admin/patches/uploads/"+testUploadID+"?offset=0", strings.NewReader(strings.Repeat("x", 10))))
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("chunk: %d", rec.Code)
	}
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// pausedBody sends the first part, waits, then the rest; with stall it never sends the rest.
type pausedBody struct {
	first, rest []byte
	pause       time.Duration
	stall       chan struct{}
	paused      bool
}

func (b *pausedBody) Read(p []byte) (int, error) {
	if len(b.first) > 0 {
		n := copy(p, b.first)
		b.first = b.first[n:]
		return n, nil
	}
	if !b.paused {
		b.paused = true
		if b.stall != nil {
			<-b.stall
			return 0, io.ErrUnexpectedEOF
		}
		time.Sleep(b.pause)
	}
	if len(b.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.rest)
	b.rest = b.rest[n:]
	return n, nil
}

// Through the real server (30 s read timeout in production, 300 ms here) a slow chunk still arrives whole, while a chunk
// whose body stops is cut at the idle limit instead of holding the request (and the updater's slot) open.
func TestPatchUploads_ChunkIdleLimitNotReadTimeout(t *testing.T) {
	old := patchBodyIdle
	patchBodyIdle = 1200 * time.Millisecond
	defer func() { patchBodyIdle = old }()

	up := newFakeUpdater()
	updater := httptest.NewServer(up)
	defer updater.Close()
	h, _ := patchRouter(t, updater.URL, auth.RoleAdmin)
	cp := httptest.NewUnstartedServer(CorrelationAndTimingMiddleware(h))
	cp.Config.ReadTimeout = 300 * time.Millisecond
	cp.Start()
	defer cp.Close()

	send := func(body io.Reader, size int64) (int, string, time.Duration) {
		req, _ := http.NewRequest("PUT", cp.URL+"/api/v1/admin/patches/uploads/"+testUploadID+"?offset=0", body)
		req.ContentLength = size
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error(), time.Since(start)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), time.Since(start)
	}

	code, body, _ := send(&pausedBody{first: []byte("first|"), rest: []byte("second"), pause: 900 * time.Millisecond}, 12)
	if code != http.StatusOK {
		t.Fatalf("a slow chunk must not be cut at the server's read timeout: %d %s", code, body)
	}
	up.mu.Lock()
	got := up.bodies["PUT /v1/uploads/"+testUploadID+"?offset=0"]
	up.mu.Unlock()
	if got != 12 {
		t.Fatalf("the updater received %d of 12 bytes", got)
	}

	stall := make(chan struct{})
	defer close(stall)
	code, body, took := send(&pausedBody{first: []byte("first|"), stall: stall}, 12)
	if took > 5*time.Second || took < time.Second {
		t.Fatalf("a stalled chunk must be cut by the idle limit (1.2 s here), it took %s", took)
	}
	if code != 0 && (code != http.StatusRequestTimeout || !strings.Contains(body, "upload_idle")) {
		t.Fatalf("a stalled chunk must end with upload_idle: %d %s", code, body)
	}
}

// A chunk's silence is a mark on that request, set only after it passed validation: another request carrying the same
// (client-chosen) X-Request-ID keeps its generic audit record, and a refused chunk is still audited.
func TestPatchUploads_ChunkSilenceIsPerRequestAndAfterValidation(t *testing.T) {
	up := newFakeUpdater()
	ts := httptest.NewServer(up)
	defer ts.Close()
	h, a := patchRouter(t, ts.URL, auth.RoleAdmin)
	events := make(chan AuditEvent, 16)
	a.Audit.queue = events
	sess := &auth.Session{Username: "alice", Role: auth.RoleAdmin}
	// send runs the request the way the auth middleware does: its own mark, then the generic hook once it is answered.
	send := func(method, target string, body io.Reader) int {
		req := httptest.NewRequest(method, target, body)
		req.Header.Set("X-Request-ID", "shared-id")
		req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		a.requestHook(req, sess, rec.Code)
		return rec.Code
	}
	audited := func() []AuditEvent {
		var out []AuditEvent
		for {
			select {
			case ev := <-events:
				out = append(out, ev)
			default:
				return out
			}
		}
	}

	if code := send("PUT", "/api/v1/admin/patches/uploads/"+testUploadID+"?offset=0", strings.NewReader("chunk")); code != http.StatusOK {
		t.Fatalf("chunk: %d", code)
	}
	if got := audited(); len(got) != 0 {
		t.Fatalf("a chunk is not audited on its own: %+v", got)
	}
	// A mutation that relies on the generic hook (no record of its own), with the chunk's X-Request-ID.
	other := httptest.NewRequest("POST", "/api/v1/assurance/notifications/channels", nil)
	other.Header.Set("X-Request-ID", "shared-id")
	other = other.WithContext(auth.ContextWithAuditMark(other.Context()))
	a.requestHook(other, sess, http.StatusOK)
	if got := audited(); len(got) != 1 || got[0].RequestID != "shared-id" || got[0].HTTPPath != other.URL.Path {
		t.Fatalf("another request with the same X-Request-ID must keep its own record: %+v", got)
	}
	if code := send("PUT", "/api/v1/admin/patches/uploads/"+testUploadID+"?offset=x", strings.NewReader("chunk")); code != http.StatusBadRequest {
		t.Fatalf("bad offset: %d", code)
	}
	if got := audited(); len(got) != 1 || got[0].Outcome != "failure" {
		t.Fatalf("a refused chunk is audited by the generic hook: %+v", got)
	}
}

// An updater older than 2.0.4 has no /v1/uploads (its router answers a plain-text 404): the UI gets 501 updater_outdated
// and sends the package through the single-request path, which the old updater serves. A current updater's own JSON 404
// (an unknown upload) is relayed unchanged.
func TestPatchUploads_OutdatedUpdaterIsNamed(t *testing.T) {
	old := http.NewServeMux()
	old.HandleFunc("GET /v1/state", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	old.HandleFunc("POST /v1/patches", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"2.0.4-1","compatible":true}`)
	})
	ts := httptest.NewServer(old)
	defer ts.Close()
	h, _ := patchRouter(t, ts.URL, auth.RoleAdmin)

	create := `{"filename":"fix.qspatch","size":10,"head_sha256":"` + strings.Repeat("c", 64) + `"}`
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/v1/admin/patches/uploads", ""},
		{"POST", "/api/v1/admin/patches/uploads", create},
		{"GET", "/api/v1/admin/patches/uploads/" + testUploadID, ""},
		{"PUT", "/api/v1/admin/patches/uploads/" + testUploadID + "?offset=0", "0123456789"},
		{"POST", "/api/v1/admin/patches/uploads/" + testUploadID + "/complete", ""},
		{"DELETE", "/api/v1/admin/patches/uploads/" + testUploadID, ""},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)))
		var e updaterError
		if rec.Code != http.StatusNotImplemented || json.Unmarshal(rec.Body.Bytes(), &e) != nil || e.Code != "updater_outdated" {
			t.Fatalf("%s %s with an old updater: %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/upload", strings.NewReader("0123456789")))
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"2.0.4-1"`) {
		t.Fatalf("the single-request path must still work with an old updater: %d %s", rec.Code, rec.Body.String())
	}

	up := newFakeUpdater()
	up.status["GET /v1/uploads/"+testUploadID] = http.StatusNotFound
	up.reply["GET /v1/uploads/"+testUploadID] = `{"error":"not_found","message":"upload not found"}`
	cur := httptest.NewServer(up)
	defer cur.Close()
	h, _ = patchRouter(t, cur.URL, auth.RoleAdmin)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/admin/patches/uploads/"+testUploadID, nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"not_found"`) {
		t.Fatalf("an unknown upload on a current updater: %d %s", rec.Code, rec.Body.String())
	}
}
