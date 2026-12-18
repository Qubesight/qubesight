// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T, h *harness) (*httptest.Server, func(method, path string, body []byte, hdr ...string) (int, []byte)) {
	t.Helper()
	srv := &Server{Eng: h.eng, Token: "tok-xyz", MaxUpload: 1 << 20}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	do := func(method, path string, body []byte, hdr ...string) (int, []byte) {
		req, _ := http.NewRequest(method, ts.URL+path, bytes.NewReader(body))
		req.Header.Set("X-Internal-Token", "tok-xyz")
		for i := 0; i+1 < len(hdr); i += 2 {
			if hdr[i+1] == "" {
				req.Header.Del(hdr[i])
			} else {
				req.Header.Set(hdr[i], hdr[i+1])
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	return ts, do
}

func TestServer_AuthAndPublicEndpoints(t *testing.T) {
	h := newHarness(t)
	_, do := newTestServer(t, h)
	if code, _ := do("GET", "/v1/state", nil, "X-Internal-Token", ""); code != http.StatusUnauthorized {
		t.Fatalf("missing token: %d", code)
	}
	if code, _ := do("GET", "/v1/state", nil, "X-Internal-Token", "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", code)
	}
	if code, _ := do("POST", "/v1/patches", []byte("x"), "X-Internal-Token", ""); code != http.StatusUnauthorized {
		t.Fatalf("upload without token: %d", code)
	}
	code, body := do("GET", "/public/status", nil, "X-Internal-Token", "")
	if code != 200 || !strings.Contains(string(body), `"idle"`) {
		t.Fatalf("public status must work without a token: %d %s", code, body)
	}
	for _, leak := range []string{"version", "2.0.0", "qubesight/"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("the public status must stay coarse, it leaks %q: %s", leak, body)
		}
	}
	if code, _ := do("GET", "/healthz", nil, "X-Internal-Token", ""); code != 200 {
		t.Fatalf("healthz: %d", code)
	}
	code, body = do("GET", "/v1/state", nil)
	var st State
	if code != 200 || json.Unmarshal(body, &st) != nil || st.InstalledVersion != oldVersion || !st.DockerOK || len(st.Services) == 0 {
		t.Fatalf("state: %d %s", code, body)
	}
}

func TestServer_UploadVerifyStartFollow(t *testing.T) {
	h := newHarness(t)
	_, do := newTestServer(t, h)
	pkg := h.buildPatch(patchOpts{})

	// a flipped byte in the payload is rejected with a machine-readable code
	bad := append([]byte(nil), pkg...)
	bad[len(bad)-4000] ^= 0x55
	code, body := do("POST", "/v1/patches", bad, "X-Patch-Filename", "x.qspatch", "X-Operator", "alice")
	var apiErr APIError
	_ = json.Unmarshal(body, &apiErr)
	if code != http.StatusUnprocessableEntity || apiErr.Code != "digest_mismatch" {
		t.Fatalf("tampered upload: %d %s", code, body)
	}
	// wrong pinned hash
	code, body = do("POST", "/v1/patches", pkg, "X-Expected-SHA256", strings.Repeat("a", 64))
	_ = json.Unmarshal(body, &apiErr)
	if code != http.StatusUnprocessableEntity || apiErr.Code != "package_hash_mismatch" {
		t.Fatalf("pinned hash: %d %s", code, body)
	}

	code, body = do("POST", "/v1/patches", pkg, "X-Patch-Filename", "../../etc/passwd.qspatch", "X-Operator", "alice")
	var rec PatchRecord
	if code != http.StatusCreated || json.Unmarshal(body, &rec) != nil || !rec.Compatible || rec.UploadedBy != "alice" {
		t.Fatalf("upload: %d %s", code, body)
	}
	if strings.Contains(rec.Filename, "/") || strings.Contains(rec.Filename, "..") {
		t.Fatalf("file name must be sanitized: %q", rec.Filename)
	}
	if rec.Verification.PackageSHA256 == "" || rec.Verification.SignerKeyID == "" || len(rec.Plan) < 10 {
		t.Fatalf("record is missing verification details or the plan: %+v", rec)
	}

	code, body = do("POST", "/v1/runs", []byte(`{"patch_id":"`+rec.ID+`","operator":"alice"}`))
	var run Run
	if code != http.StatusAccepted || json.Unmarshal(body, &run) != nil || run.ID == "" {
		t.Fatalf("start: %d %s", code, body)
	}
	if code, _ := do("POST", "/v1/runs", []byte(`{"patch_id":"`+rec.ID+`"}`)); code != http.StatusConflict && code != http.StatusAccepted {
		t.Fatalf("a second start must be refused while running (or race past completion): %d", code)
	}
	deadline := time.Now().Add(15 * time.Second)
	after := 0
	var seen []Event
	for time.Now().Before(deadline) {
		code, body = do("GET", "/v1/runs/"+run.ID+"?after="+itoa(after), nil)
		var resp struct {
			Run    Run     `json:"run"`
			Events []Event `json:"events"`
		}
		if code != 200 || json.Unmarshal(body, &resp) != nil {
			t.Fatalf("poll: %d %s", code, body)
		}
		for _, e := range resp.Events {
			if e.Seq <= after {
				t.Fatalf("cursor must only return newer events")
			}
			after = e.Seq
		}
		seen = append(seen, resp.Events...)
		if resp.Run.Terminal() {
			if resp.Run.State != RunSucceeded {
				t.Fatalf("run: %s %s", resp.Run.State, resp.Run.Error)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(seen) < 10 {
		t.Fatalf("too few journal events followed: %d", len(seen))
	}
	code, body = do("GET", "/v1/history", nil)
	var hist []HistoryEntry
	if code != 200 || json.Unmarshal(body, &hist) != nil || len(hist) != 1 || hist[0].State != RunSucceeded {
		t.Fatalf("history: %d %s", code, body)
	}
	if code, _ := do("DELETE", "/v1/patches/"+rec.ID, nil); code != 200 {
		t.Fatalf("delete staged patch: %d", code)
	}
	if code, _ := do("GET", "/v1/patches/"+rec.ID, nil); code != http.StatusNotFound {
		t.Fatalf("deleted patch must be gone: %d", code)
	}
	if code, _ := do("GET", "/v1/runs/not-a-run", nil); code != http.StatusNotFound {
		t.Fatalf("unknown run: %d", code)
	}
}

func TestServer_UploadLimit(t *testing.T) {
	h := newHarness(t)
	srv := &Server{Eng: h.eng, Token: "tok-xyz", MaxUpload: 6000}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	pkg := h.buildPatch(patchOpts{})
	req, _ := http.NewRequest("POST", ts.URL+"/v1/patches", bytes.NewReader(pkg))
	req.Header.Set("X-Internal-Token", "tok-xyz")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("a package above the upload limit must be refused with 413, got %d %s", resp.StatusCode, b)
	}
	if recs, _ := h.store.ListPatches(); len(recs) != 0 {
		t.Fatal("nothing may be staged")
	}
}

func TestServer_RollbackAndAbortErrors(t *testing.T) {
	h := newHarness(t)
	_, do := newTestServer(t, h)
	code, body := do("POST", "/v1/rollback", []byte(`{"operator":"alice"}`))
	var apiErr APIError
	_ = json.Unmarshal(body, &apiErr)
	if code != http.StatusConflict || apiErr.Code != "incompatible" {
		t.Fatalf("rollback without history: %d %s", code, body)
	}
	if code, _ := do("POST", "/v1/runs/r-20261016000000-abcd/abort", nil); code != http.StatusNotFound {
		t.Fatalf("abort of unknown run: %d", code)
	}
	if code, _ := do("POST", "/v1/runs", []byte(`{"patch_id":"nope"}`)); code != http.StatusNotFound {
		t.Fatalf("start of unknown patch: %d", code)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// the control plane sends the release's own files with every Update-infrastructure request (docker-compose.yml alone is ~50 KB): the 64 KiB of the other
// routes cut that body off mid-document, so every preview and start of a real install answered "invalid JSON body" (2.0.141 test on AWS)
func TestServer_InfraBodyHoldsTheReleaseFiles(t *testing.T) {
	h := newHarness(t)
	_, do := newTestServer(t, h)
	big := func(n int) []byte {
		b, _ := json.Marshal(map[string]any{"services": []string{"assistant"}, "confirm": []string{},
			"config_files": map[string]string{"docker-compose.yml": strings.Repeat("x: y\n", n/5)}})
		return b
	}
	for _, path := range []string{"/v1/infra/preview", "/v1/infra/start"} {
		code, body := do("POST", path, big(100<<10))
		if code == http.StatusBadRequest && strings.Contains(string(body), "invalid JSON body") {
			t.Fatalf("%s: a 100 KB request must be read whole: %d %s", path, code, body)
		}
		if code, body = do("POST", path, big(2<<20)); code != http.StatusBadRequest || !strings.Contains(string(body), "invalid JSON body") {
			t.Fatalf("%s: a request above the limit must still be refused: %d %s", path, code, body)
		}
	}
	// the other routes keep the small limit
	if code, body := do("POST", "/v1/rollback", big(100<<10)); code != http.StatusBadRequest {
		t.Fatalf("rollback keeps 64 KiB: %d %s", code, body)
	}
}
