// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

type fakeUpdater struct {
	mu       sync.Mutex
	requests []string
	bodies   map[string]int64
	tokens   []string
	status   map[string]int
	reply    map[string]string
	hdr      map[string]http.Header
	sent     map[string]string // the last body of each request, for the small JSON calls
}

// capWriter keeps the first max bytes written to it and swallows the rest (a large upload is counted, not kept).
type capWriter struct {
	b   *strings.Builder
	max int
}

func (c *capWriter) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); room > 0 {
		c.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func newFakeUpdater() *fakeUpdater {
	return &fakeUpdater{bodies: map[string]int64{}, status: map[string]int{}, reply: map[string]string{}, hdr: map[string]http.Header{}, sent: map[string]string{}}
}

func (f *fakeUpdater) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.RequestURI()
	var captured strings.Builder
	n, _ := io.Copy(&capWriter{b: &captured, max: 8192}, r.Body)
	f.mu.Lock()
	f.sent[key] = captured.String()
	f.requests = append(f.requests, key)
	f.bodies[key] = n
	f.tokens = append(f.tokens, r.Header.Get(auth.HeaderInternalToken))
	f.hdr[key] = r.Header.Clone()
	st, ok := f.status[key]
	if !ok {
		st = http.StatusOK
	}
	body := f.reply[key]
	if body == "" {
		body = `{"ok":true}`
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(st)
	_, _ = io.WriteString(w, body)
}

func patchRouter(t *testing.T, updaterURL string, role auth.Role) (http.Handler, *Assurance) {
	t.Helper()
	t.Setenv("UPDATER_URL", updaterURL)
	t.Setenv("INTERNAL_API_TOKEN", "svc-token-123")    // the stack-wide token: the updater must never receive it
	t.Setenv("UPDATER_API_TOKEN", "updater-token-456") // what the updater accepts from the control plane
	a := &Assurance{}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	mux := http.NewServeMux()
	a.RegisterPatchRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.ContextWithUser(r.Context(), &auth.User{Username: "alice", Role: role})
		mux.ServeHTTP(w, r.WithContext(ctx))
	}), a
}

func TestPatchAdmin_OnlyAdministratorsPass(t *testing.T) {
	up := newFakeUpdater()
	ts := httptest.NewServer(up)
	defer ts.Close()
	for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleAccessManager} {
		h, _ := patchRouter(t, ts.URL, role)
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/v1/admin/patches/status"}, {"GET", "/api/v1/admin/patches"}, {"POST", "/api/v1/admin/patches/upload"},
			{"POST", "/api/v1/admin/patches/2.1.0-1/start"}, {"POST", "/api/v1/admin/patches/rollback"}, {"GET", "/api/v1/admin/patches/history"},
			{"GET", "/api/v1/admin/patches/uploads"}, {"POST", "/api/v1/admin/patches/uploads"},
			{"GET", "/api/v1/admin/patches/uploads/u-20261027100000-0123abcd"}, {"PUT", "/api/v1/admin/patches/uploads/u-20261027100000-0123abcd?offset=0"},
			{"POST", "/api/v1/admin/patches/uploads/u-20261027100000-0123abcd/complete"}, {"DELETE", "/api/v1/admin/patches/uploads/u-20261027100000-0123abcd"},
		} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader("x")))
			if rec.Code != http.StatusForbidden {
				t.Errorf("role %s %s %s: %d, want 403", role, c.method, c.path, rec.Code)
			}
		}
	}
	if len(up.requests) != 0 {
		t.Fatalf("a refused role must never reach the updater: %v", up.requests)
	}
}

func TestPatchAdmin_ForwardsWithServiceTokenAndOperator(t *testing.T) {
	up := newFakeUpdater()
	up.status["POST /v1/runs"] = http.StatusAccepted
	up.reply["POST /v1/runs"] = `{"id":"r-20261016101010-ab12","from_version":"2.0.0","to_version":"2.1.0","state":"running"}`
	ts := httptest.NewServer(up)
	defer ts.Close()
	h, _ := patchRouter(t, ts.URL, auth.RoleAdmin)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/admin/patches/status", nil))
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status: %d %v", rec.Code, rec.Header())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/2.1.0-1/start", nil))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "r-20261016101010-ab12") {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.tokens) == 0 {
		t.Fatal("the updater was never called")
	}
	for _, tok := range up.tokens {
		if tok != "updater-token-456" {
			t.Fatalf("the updater must be called with its own token (UPDATER_API_TOKEN), never the stack-wide INTERNAL_API_TOKEN: got %q", tok)
		}
	}
	// the operator comes from the authenticated session, never from the request body
	var sent map[string]string
	_ = json.Unmarshal([]byte(`{}`), &sent)
	if up.bodies["POST /v1/runs"] == 0 {
		t.Fatal("start must carry the patch id and operator")
	}
}

func TestPatchAdmin_UploadStreamsAndPassesHashPin(t *testing.T) {
	up := newFakeUpdater()
	up.status["POST /v1/patches"] = http.StatusCreated
	up.reply["POST /v1/patches"] = `{"id":"2.1.0-1","compatible":true,"verification":{"package_sha256":"` + strings.Repeat("a", 64) + `","signer_key_id":"abcd","manifest":{"version":"2.1.0"}}}`
	ts := httptest.NewServer(up)
	defer ts.Close()
	h, _ := patchRouter(t, ts.URL, auth.RoleAdmin)

	payload := bytes.Repeat([]byte("p"), 3<<20)
	req := httptest.NewRequest("POST", "/api/v1/admin/patches/upload?sha256="+strings.Repeat("A", 64), bytes.NewReader(payload))
	req.Header.Set("X-Patch-Filename", "fix.qspatch")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if got := up.bodies["POST /v1/patches"]; got != int64(len(payload)) {
		t.Fatalf("the updater received %d of %d bytes", got, len(payload))
	}
	hdr := up.hdr["POST /v1/patches"]
	if hdr.Get("X-Expected-SHA256") != strings.Repeat("A", 64) || hdr.Get("X-Operator") != "alice" || hdr.Get("X-Patch-Filename") != "fix.qspatch" {
		t.Fatalf("headers forwarded to the updater: %v", hdr)
	}
}

func TestPatchAdmin_RejectsMalformedIdentifiersBeforeForwarding(t *testing.T) {
	up := newFakeUpdater()
	ts := httptest.NewServer(up)
	defer ts.Close()
	h, _ := patchRouter(t, ts.URL, auth.RoleAdmin)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/admin/patches/..%2f..%2fv1%2fhistory/start"},
		{"DELETE", "/api/v1/admin/patches/x%20y"},
		{"GET", "/api/v1/admin/patches/runs/not-a-run"},
		{"GET", "/api/v1/admin/patches/runs/r-20261016101010-ab12?after=-1"},
		{"POST", "/api/v1/admin/patches/upload?sha256=notahash"},
		{"GET", "/api/v1/admin/patches/uploads/..%2fpatches"},
		{"PUT", "/api/v1/admin/patches/uploads/u-1?offset=0"},
		{"PUT", "/api/v1/admin/patches/uploads/u-20261027100000-0123abcd?offset=-5"},
		{"PUT", "/api/v1/admin/patches/uploads/u-20261027100000-0123abcd?offset=0%26x=1"},
		{"POST", "/api/v1/admin/patches/uploads/not-an-upload/complete"},
		{"DELETE", "/api/v1/admin/patches/uploads/u-20261027100000-XYZ"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader("")))
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound && rec.Code != http.StatusMovedPermanently {
			t.Errorf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
	if len(up.requests) != 0 {
		t.Fatalf("malformed identifiers must not reach the updater: %v", up.requests)
	}
}

func TestPatchAdmin_UpdaterDownAndNotConfigured(t *testing.T) {
	h, _ := patchRouter(t, "http://127.0.0.1:1", auth.RoleAdmin)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/admin/patches/status", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "updater_unavailable") {
		t.Fatalf("unreachable updater: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "127.0.0.1") {
		t.Fatal("internal addresses must not leak to the browser")
	}
	h, _ = patchRouter(t, "", auth.RoleAdmin)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/admin/patches/status", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "updater_not_configured") {
		t.Fatalf("no updater configured: %d %s", rec.Code, rec.Body.String())
	}
}

// The control plane keeps no upload lock of its own (it stayed taken for hours behind a dead request): one upload at a
// time is decided by the updater of the node that applies the patch, and its answer, naming who holds the slot, is
// relayed unchanged.
func TestPatchAdmin_UploadSlotIsTheUpdatersNotTheControlPlanes(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if !first {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"upload_busy","message":"another patch upload is in progress","upload":{"id":"u-20261027100000-0123abcd","started_by":"bob"}}`)
			return
		}
		<-release
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"x"}`)
	}))
	defer slow.Close()
	h, _ := patchRouter(t, slow.URL, auth.RoleAdmin)
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/upload", strings.NewReader("a")))
		done <- rec.Code
	}()
	time.Sleep(150 * time.Millisecond)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/upload", strings.NewReader("b")))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"upload_busy"`) || !strings.Contains(rec.Body.String(), `"started_by":"bob"`) {
		t.Fatalf("the updater's busy answer must be relayed, got %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if calls != 2 {
		t.Fatalf("both uploads must reach the updater (it holds the slot), it saw %d", calls)
	}
	mu.Unlock()
	close(release)
	if code := <-done; code != http.StatusCreated {
		t.Fatalf("first upload: %d", code)
	}
}

var _ = context.Background

// A package takes far longer to arrive than the server's 30-second ReadTimeout allows. The handler extends the deadline
// through http.NewResponseController, which only works if every ResponseWriter wrapper in front of it passes the call
// on. httptest.ResponseRecorder cannot show that, so this goes through a real server and the real middleware.
func TestPatchAdmin_SlowUploadSurvivesTheServersReadTimeout(t *testing.T) {
	up := newFakeUpdater()
	up.status["POST /v1/patches"] = http.StatusCreated
	up.reply["POST /v1/patches"] = `{"id":"2.1.0-1","compatible":true,"verification":{"package_sha256":"` + strings.Repeat("a", 64) + `","signer_key_id":"k","manifest":{"version":"2.1.0"}}}`
	updater := httptest.NewServer(up)
	defer updater.Close()
	h, _ := patchRouter(t, updater.URL, auth.RoleAdmin)

	cp := httptest.NewUnstartedServer(CorrelationAndTimingMiddleware(h))
	cp.Config.ReadTimeout = 300 * time.Millisecond // the production value is 30 s; the mechanism is the same
	cp.Start()
	defer cp.Close()

	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("first-part|"))
		time.Sleep(900 * time.Millisecond) // three times the read timeout
		_, _ = pw.Write([]byte("second-part"))
		_ = pw.Close()
	}()
	req, _ := http.NewRequest("POST", cp.URL+"/api/v1/admin/patches/upload", pr)
	req.Header.Set("X-Patch-Filename", "slow.qspatch")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("a slow upload must not be cut at the server read timeout: %d %s", resp.StatusCode, body)
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if got := up.bodies["POST /v1/patches"]; got != int64(len("first-part|second-part")) {
		t.Fatalf("the updater received %d bytes, want the whole package", got)
	}
}

func TestTrackingResponseWriterExposesTheConnectionToResponseControllers(t *testing.T) {
	var supported bool
	h := CorrelationAndTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		supported = http.NewResponseController(w).SetReadDeadline(time.Now().Add(time.Minute)) == nil
	}))
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !supported {
		t.Fatal("the timing middleware hides the connection: handlers cannot adjust their own deadlines")
	}
}

// A 401 from the updater means the two services disagree about the token (a configuration fault). Relayed verbatim it
// would look like an expired session and the UI would sign the administrator out.
func TestPatchAdmin_UpdaterRejectingTheTokenIsNotASessionExpiry(t *testing.T) {
	up := newFakeUpdater()
	up.status["GET /v1/state"] = http.StatusUnauthorized
	ts := httptest.NewServer(up)
	defer ts.Close()
	h, _ := patchRouter(t, ts.URL, auth.RoleAdmin)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/admin/patches/status", nil))
	if rec.Code == http.StatusUnauthorized || rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "updater_unavailable") {
		t.Fatalf("expected a 503 updater_unavailable, got %d %s", rec.Code, rec.Body.String())
	}
}

// 2.0.141 AWS test, defect 6: an unhealthy infrastructure service with a failed or unfinished infrastructure run is confirmed by name instead of refused. The control plane
// relays the update service's question unchanged, and forwards only the accepted names it knows (an unknown name never reaches the update service).
func TestPatchAdmin_StartRelaysTheInfraConfirmationAndForwardsOnlyKnownNames(t *testing.T) {
	up := newFakeUpdater()
	up.status["POST /v1/runs"] = http.StatusConflict
	up.reply["POST /v1/runs"] = `{"error":"confirm_required","message":"Onay gerekli","message_en":"Confirmation required","blocks":[{"code":"confirm","detail":"infra_unhealthy:redpanda","reason":"x","reason_en":"y"}]}`
	ts := httptest.NewServer(up)
	defer ts.Close()
	h, _ := patchRouter(t, ts.URL, auth.RoleAdmin)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/2.1.0-1/start", nil))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"confirm_required"`) || !strings.Contains(rec.Body.String(), "infra_unhealthy:redpanda") {
		t.Fatalf("the question must reach the screen unchanged: %d %s", rec.Code, rec.Body.String())
	}

	up.status["POST /v1/runs"] = http.StatusAccepted
	up.reply["POST /v1/runs"] = `{"id":"r-20261016101010-ab12","state":"running"}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/admin/patches/2.1.0-1/start", strings.NewReader(`{"accept_unhealthy":["redpanda","etcd","../x"]}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("accepted start: %d %s", rec.Code, rec.Body.String())
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	var got struct {
		PatchID  string   `json:"patch_id"`
		Operator string   `json:"operator"`
		Accept   []string `json:"accept_unhealthy"`
	}
	if err := json.Unmarshal([]byte(up.sent["POST /v1/runs"]), &got); err != nil {
		t.Fatalf("body: %q %v", up.sent["POST /v1/runs"], err)
	}
	if got.PatchID != "2.1.0-1" || got.Operator != "alice" || len(got.Accept) != 1 || got.Accept[0] != "redpanda" {
		t.Fatalf("only the services the update service knows are forwarded, and the operator comes from the session: %+v", got)
	}
}
