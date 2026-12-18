// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/updater"
)

const testUpdaterToken = "updater-tok"

// fakeLogUpdater imitates the update service's live log endpoints (the contract is shared with updater.LogTarget / updater.LogEvent).
type fakeLogUpdater struct {
	srv       *httptest.Server
	targets   []updater.LogTarget
	events    []updater.LogEvent
	hold      bool          // after the events wait until the client leaves
	gone      chan struct{} // hold: closes when the client leaves
	status    int           // error response for the stream (0: stream)
	body      string        // body of the error response
	lastPath  atomic.Value
	lastToken atomic.Value
}

func newFakeLogUpdater(t *testing.T) *fakeLogUpdater {
	f := &fakeLogUpdater{gone: make(chan struct{})}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.lastPath.Store(r.URL.RequestURI())
		f.lastToken.Store(r.Header.Get(auth.HeaderInternalToken))
		if r.Header.Get(auth.HeaderInternalToken) != testUpdaterToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/logs" {
			writeJSON(w, http.StatusOK, map[string]any{"services": f.targets})
			return
		}
		if f.status != 0 {
			w.WriteHeader(f.status)
			io.WriteString(w, f.body)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		for _, ev := range f.events {
			b, _ := json.Marshal(ev)
			w.Write(append(b, '\n'))
			w.(http.Flusher).Flush()
		}
		if f.hold {
			<-r.Context().Done()
			close(f.gone)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newTestLogStreamer(base string) *LogStreamer {
	return &LogStreamer{p: &patchAdmin{base: base, token: testUpdaterToken, client: &http.Client{}}}
}

type sseMsg struct {
	event, data string
}

func parseSSE(body string) (msgs []sseMsg, retries []string) {
	for _, block := range strings.Split(body, "\n\n") {
		var m sseMsg
		for _, l := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(l, "event: "):
				m.event = strings.TrimPrefix(l, "event: ")
			case strings.HasPrefix(l, "data: "):
				m.data = strings.TrimPrefix(l, "data: ")
			case strings.HasPrefix(l, "retry: "):
				retries = append(retries, strings.TrimPrefix(l, "retry: "))
			}
		}
		if m.data != "" {
			msgs = append(msgs, m)
		}
	}
	return msgs, retries
}

func noticesOf(t *testing.T, msgs []sseMsg) []logNotice {
	t.Helper()
	var out []logNotice
	for _, m := range msgs {
		if m.event != "notice" {
			continue
		}
		var n logNotice
		if err := json.Unmarshal([]byte(m.data), &n); err != nil {
			t.Fatalf("notice %q: %v", m.data, err)
		}
		out = append(out, n)
	}
	return out
}

func streamLogs(t *testing.T, ls *LogStreamer, service string, mod ...func(*http.Request)) (int, []sseMsg, []string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs?service="+url.QueryEscape(service), nil)
	for _, m := range mod {
		m(req)
	}
	rec := httptest.NewRecorder()
	ls.StreamLogsHandler(rec, req)
	msgs, retries := parseSSE(rec.Body.String())
	return rec.Code, msgs, retries
}

func listLogServices(t *testing.T, ls *LogStreamer) logServicesResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	ls.ServicesHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/services", nil))
	var resp logServicesResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
		t.Fatalf("services: %d %s", rec.Code, rec.Body.String())
	}
	return resp
}

// The service list comes from the update service: only services installed on this node (MinIO, if not installed, is not in the list).
func TestLiveLogServicesComeFromTheUpdater(t *testing.T) {
	t.Setenv("WORKER_URL", "")
	t.Setenv("RESTORE_MYSQL_LOG_DSN", "")
	t.Setenv("QUBESIGHT_NODE_NAME", "node-1")
	f := newFakeLogUpdater(t)
	f.targets = []updater.LogTarget{
		{Service: "control-plane", Replica: "qubesight-control-plane-2", Running: true, State: "running"},
		{Service: "worker", Replica: "qubesight-node-worker-1", Running: false, State: "exited"},
	}
	resp := listLogServices(t, newTestLogStreamer(f.srv.URL))
	if resp.Status != "ok" || resp.Node != "node-1" || resp.Relayed || len(resp.Services) != 2 {
		t.Fatalf("services: %+v", resp)
	}
	if s := resp.Services[0]; s.Name != "control-plane" || s.Replica != "qubesight-control-plane-2" || !s.Running || s.Via != "updater" {
		t.Fatalf("control-plane: %+v", s)
	}
	if resp.Services[1].Running {
		t.Fatalf("stopped worker listed as running: %+v", resp.Services[1])
	}
	if f.lastToken.Load() != testUpdaterToken {
		t.Fatalf("updater token not sent: %v", f.lastToken.Load())
	}
}

// Stream: the update service's NDJSON is converted to SSE; lines are masked a second time; which replica is being watched is reported.
func TestLiveLogStreamRelaysTheUpdaterStreamAsSSE(t *testing.T) {
	f := newFakeLogUpdater(t)
	f.events = []updater.LogEvent{
		{Type: "start", Service: "control-plane", Replica: "qubesight-control-plane-2"},
		{Type: "line", Stream: "stdout", Line: "started"},
		{Type: "line", Stream: "stderr", Line: "dsn=postgres://u:Sup3rSecret@db:5432/x password=Sup3rSecret"},
		{Type: "ping"},
		{Type: "dropped", N: 12},
		{Type: "end", Reason: "max_duration"},
	}
	code, msgs, retries := streamLogs(t, newTestLogStreamer(f.srv.URL), "control-plane")
	if code != 200 || len(retries) == 0 || retries[0] != "5000" {
		t.Fatalf("code %d retries %v", code, retries)
	}
	if got := f.lastPath.Load(); got != "/v1/logs/control-plane?tail=50" {
		t.Fatalf("updater path %v", got)
	}
	var lines []string
	for _, m := range msgs {
		if m.event == "" {
			lines = append(lines, m.data)
		}
	}
	if len(lines) != 2 || lines[0] != "started" || strings.Contains(lines[1], "Sup3rSecret") {
		t.Fatalf("lines: %q", lines)
	}
	ns := noticesOf(t, msgs)
	if len(ns) != 3 || ns[0].Code != "streaming" || ns[0].Replica != "qubesight-control-plane-2" || ns[0].Via != "updater" ||
		ns[1].Code != "dropped" || ns[1].N != 12 || ns[2].Code != "stream_end" || ns[2].Reason != "max_duration" || ns[2].Final {
		t.Fatalf("notices: %+v", ns)
	}
}

// Errors arrive with readable codes (not the raw Go error); permanent ones are "final" (the browser does not retry).
func TestLiveLogStreamErrorsAreReadableCodes(t *testing.T) {
	t.Setenv("WORKER_URL", "")
	t.Setenv("RESTORE_MYSQL_LOG_DSN", "")
	cases := []struct {
		name, service string
		status        int
		body          string
		code          string
		final         bool
	}{
		{"not deployed", "vector", 404, `{"error":"not_deployed","message":"the service is not deployed on this node"}`, "not_deployed", true},
		{"not running", "worker", 409, `{"error":"not_running","message":"x"}`, "not_running", false},
		{"busy", "ui", 429, `{"error":"busy","message":"x"}`, "busy", false},
		{"old updater", "ui", 404, "404 page not found\n", "updater_outdated", true},
		{"docker down", "ui", 503, `{"error":"docker_unavailable","message":"x"}`, "docker_unavailable", false},
	}
	for _, c := range cases {
		f := newFakeLogUpdater(t)
		f.status, f.body = c.status, c.body
		_, msgs, _ := streamLogs(t, newTestLogStreamer(f.srv.URL), c.service)
		ns := noticesOf(t, msgs)
		if len(ns) != 1 || ns[0].Code != c.code || ns[0].Final != c.final || ns[0].Service != c.service {
			t.Errorf("%s: %+v", c.name, ns)
		}
	}
	// wrong token: the 401 that would log the session out is not relayed, it is reported as a configuration error
	f := newFakeLogUpdater(t)
	ls := newTestLogStreamer(f.srv.URL)
	ls.p.token = "wrong"
	code, msgs, _ := streamLogs(t, ls, "ui")
	if ns := noticesOf(t, msgs); code != 200 || len(ns) != 1 || ns[0].Code != "updater_rejected" || !ns[0].Final {
		t.Fatalf("rejected: %d %+v", code, ns)
	}
	if resp := listLogServices(t, ls); resp.Status != "updater_rejected" || !strings.Contains(resp.Message, "UPDATER_API_TOKEN") {
		t.Fatalf("services rejected: %+v", resp)
	}
	// unreachable update service: temporary, infrequent retry; the raw error (dial tcp ...) does not go to the screen
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadURL := "http://" + dead.Addr().String()
	dead.Close()
	_, msgs, retries := streamLogs(t, newTestLogStreamer(deadURL), "ui")
	ns := noticesOf(t, msgs)
	if len(ns) != 1 || ns[0].Code != "updater_unavailable" || ns[0].Final || retries[len(retries)-1] != "15000" {
		t.Fatalf("unreachable: %+v %v", ns, retries)
	}
	for _, m := range msgs {
		if strings.Contains(m.data, "dial") || strings.Contains(m.data, "connection refused") {
			t.Fatalf("raw Go error reached the screen: %q", m.data)
		}
	}
	if resp := listLogServices(t, newTestLogStreamer(deadURL)); resp.Status != "updater_unavailable" || strings.Contains(resp.Message, "dial") {
		t.Fatalf("services unreachable: %+v", resp)
	}
}

// A node with no update service and no cluster: "no live log on this node"; the socketless special paths (worker HTTP) stay in the list.
func TestLiveLogsWithoutUpdaterSayNoLiveLogsOnThisNode(t *testing.T) {
	t.Setenv("RESTORE_MYSQL_LOG_DSN", "")
	t.Setenv("WORKER_URL", "")
	ls, _ := NewLogStreamer()
	resp := listLogServices(t, ls)
	if resp.Status != "no_updater" || len(resp.Services) != 0 || !strings.Contains(resp.Message, "Bu düğümde canlı log yok") {
		t.Fatalf("services: %+v", resp)
	}
	_, msgs, _ := streamLogs(t, ls, "control-plane")
	if ns := noticesOf(t, msgs); len(ns) != 1 || ns[0].Code != "no_updater" || !ns[0].Final {
		t.Fatalf("stream: %+v", ns)
	}

	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: worker says token=abc123\n\n")
	}))
	defer worker.Close()
	t.Setenv("WORKER_URL", worker.URL)
	resp = listLogServices(t, ls)
	if len(resp.Services) != 1 || resp.Services[0].Name != "worker" || resp.Services[0].Via != "worker" {
		t.Fatalf("worker fallback not listed: %+v", resp)
	}
	_, msgs, _ = streamLogs(t, ls, "worker")
	ns := noticesOf(t, msgs)
	if len(ns) != 1 || ns[0].Code != "streaming" || ns[0].Via != "worker" {
		t.Fatalf("worker fallback: %+v", ns)
	}
	for _, m := range msgs {
		if strings.Contains(m.data, "abc123") {
			t.Fatalf("worker line not redacted: %q", m.data)
		}
	}
}

// Only services on the allow list; an auditor cannot watch raw logs.
func TestLiveLogsAllowListAndAuditor(t *testing.T) {
	f := newFakeLogUpdater(t)
	ls := newTestLogStreamer(f.srv.URL)
	for _, bad := range []string{"data-init", "minio-init", "postgres", "docker"} {
		if code, _, _ := streamLogs(t, ls, bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	if f.lastPath.Load() != nil {
		t.Fatalf("a refused service reached the updater: %v", f.lastPath.Load())
	}
	asAuditor := func(r *http.Request) {
		*r = *r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "aud", Role: auth.RoleAuditor}))
	}
	if code, _, _ := streamLogs(t, ls, "ui", asAuditor); code != http.StatusForbidden {
		t.Fatalf("auditor stream: %d", code)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/services", nil)
	asAuditor(req)
	ls.ServicesHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("auditor services: %d", rec.Code)
	}
}

// When the browser leaves, the stream at the update service closes too.
func TestLiveLogStreamStopsWhenTheBrowserGoes(t *testing.T) {
	f := newFakeLogUpdater(t)
	f.hold = true
	f.events = []updater.LogEvent{{Type: "start", Service: "ui", Replica: "qubesight-ui-1"}, {Type: "line", Stream: "stdout", Line: "hello"}}
	cp := httptest.NewServer(http.HandlerFunc(newTestLogStreamer(f.srv.URL).StreamLogsHandler))
	defer cp.Close()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, cp.URL+"/api/v1/system/logs?service=ui", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(l, "hello") {
			break
		}
	}
	cancel()
	resp.Body.Close()
	select {
	case <-f.gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the updater stream stayed open after the browser left")
	}
}

// In a cluster a node without an update service forwards the request to the source node (TLS verified with the cluster's root certificate); the source node says in its response that
// it was relayed, the UI says "no live log on this node; logs of the source node".
func TestLiveLogsRelayToTheSourceNode(t *testing.T) {
	t.Setenv("WORKER_URL", "")
	t.Setenv("RESTORE_MYSQL_LOG_DSN", "")
	t.Setenv("QUBESIGHT_NODE_NAME", "node-1")
	f := newFakeLogUpdater(t)
	f.targets = []updater.LogTarget{{Service: "control-plane", Replica: "qubesight-control-plane-1", Running: true}}
	f.events = []updater.LogEvent{{Type: "start", Service: "control-plane", Replica: "qubesight-control-plane-1"}, {Type: "line", Stream: "stdout", Line: "from source"}}
	srcLS := newTestLogStreamer(f.srv.URL)
	var forwarded atomic.Int32
	mux := http.NewServeMux()
	wrap := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(patchForwardedHeader) == "1" {
				forwarded.Add(1)
			}
			srcLS.viaSource(h, strings.HasSuffix(r.URL.Path, "/logs"))(w, r)
		}
	}
	mux.HandleFunc("GET /api/v1/system/logs", wrap(srcLS.StreamLogsHandler))
	mux.HandleFunc("GET /api/v1/system/logs/services", wrap(srcLS.ServicesHandler))
	source := httptest.NewTLSServer(mux)
	defer source.Close()
	pool := x509.NewCertPool()
	pool.AddCert(source.Certificate())
	srcURL, _ := url.Parse(source.URL)

	// local node: no update service, the source node is another server
	local := &LogStreamer{p: &patchAdmin{}, sourceTarget: func(ctx context.Context) (*url.URL, *tls.Config, error) {
		return srcURL, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
	}}
	rec := httptest.NewRecorder()
	local.viaSource(local.ServicesHandler, false)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/services", nil))
	var resp logServicesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Status != "ok" || !resp.Relayed || resp.Node != "node-1" || len(resp.Services) != 1 {
		t.Fatalf("relayed services: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	local.viaSource(local.StreamLogsHandler, true)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/logs?service=control-plane", nil))
	msgs, _ := parseSSE(rec.Body.String())
	ns := noticesOf(t, msgs)
	if len(ns) < 1 || ns[0].Code != "streaming" || !ns[0].Relayed || ns[0].Node != "node-1" || !strings.Contains(rec.Body.String(), "data: from source") {
		t.Fatalf("relayed stream: %s", rec.Body.String())
	}
	if forwarded.Load() != 2 {
		t.Fatalf("forwarded requests: %d (the source must see the loop-guard header)", forwarded.Load())
	}

	// source node unreachable: readable status, no raw error
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadURL, _ := url.Parse("https://" + dead.Addr().String())
	dead.Close()
	local.sourceTarget = func(ctx context.Context) (*url.URL, *tls.Config, error) {
		return deadURL, &tls.Config{RootCAs: pool}, nil
	}
	rec = httptest.NewRecorder()
	local.viaSource(local.ServicesHandler, false)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/services", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Status != "relay_unreachable" || strings.Contains(rec.Body.String(), "dial") {
		t.Fatalf("unreachable source: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	local.viaSource(local.StreamLogsHandler, true)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/logs?service=ui", nil))
	msgs, _ = parseSSE(rec.Body.String())
	if ns := noticesOf(t, msgs); len(ns) != 1 || ns[0].Code != "relay_unreachable" || ns[0].Service != "ui" {
		t.Fatalf("unreachable source stream: %s", rec.Body.String())
	}

	// node without a cluster (no source): local response
	local.sourceTarget = func(ctx context.Context) (*url.URL, *tls.Config, error) { return nil, nil, nil }
	rec = httptest.NewRecorder()
	local.viaSource(local.ServicesHandler, false)(rec, httptest.NewRequest(http.MethodGet, "/api/v1/system/logs/services", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Status != "no_updater" || resp.Relayed {
		t.Fatalf("no cluster: %s", rec.Body.String())
	}
}
