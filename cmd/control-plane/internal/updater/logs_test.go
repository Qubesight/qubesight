// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type logRec struct{ stream, text string }

// logDocker adds a scripted log follower to the simulated Docker.
type logDocker struct {
	*fakeDocker
	lines    []logRec
	hold     bool // after the lines, follow until the stream is cancelled
	mu       sync.Mutex
	followed []string // container ids followed
	tails    []int
	stopped  chan struct{}
}

func (d *logDocker) FollowLogs(ctx context.Context, id string, tail int, emit func(stream, line string) error) error {
	d.mu.Lock()
	d.followed, d.tails = append(d.followed, id), append(d.tails, tail)
	d.mu.Unlock()
	for _, l := range d.lines {
		if err := emit(l.stream, l.text); err != nil {
			return err
		}
	}
	if !d.hold {
		return nil
	}
	<-ctx.Done()
	if d.stopped != nil {
		close(d.stopped)
	}
	return nil
}

func newLogServer(t *testing.T, lim LogLimits, lines []logRec, hold bool) (*harness, *logDocker, *Server, *httptest.Server) {
	t.Helper()
	h := newHarness(t)
	ld := &logDocker{fakeDocker: h.d, lines: lines, hold: hold, stopped: make(chan struct{})}
	h.eng.Docker = ld
	srv := &Server{Eng: h.eng, Token: "tok-xyz", MaxUpload: 1 << 20, LogLimits: lim}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return h, ld, srv, ts
}

func logGet(t *testing.T, ctx context.Context, url, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if token != "" {
		req.Header.Set("X-Internal-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func readEvents(t *testing.T, r io.Reader) []LogEvent {
	t.Helper()
	var out []LogEvent
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		var ev LogEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("bad NDJSON record %q: %v", sc.Text(), err)
		}
		out = append(out, ev)
	}
	return out
}

func apiCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	var e APIError
	_ = json.NewDecoder(resp.Body).Decode(&e)
	return e.Code
}

func TestLogs_TokenIsRequired(t *testing.T) {
	_, _, _, ts := newLogServer(t, LogLimits{}, nil, false)
	for _, p := range []string{"/v1/logs", "/v1/logs/control-plane"} {
		for _, tok := range []string{"", "wrong", "tok-xy"} {
			resp := logGet(t, context.Background(), ts.URL+p, tok)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s with token %q: %d, want 401", p, tok, resp.StatusCode)
			}
		}
	}
}

func TestLogs_OnlyAllowListedServices(t *testing.T) {
	h, ld, _, ts := newLogServer(t, LogLimits{}, nil, false)
	// containers of the project that are not product services (one-off helpers) exist but are refused
	h.d.add("data-init", "qubesight/worker:2.0.0", fakeID("init"), "", "")
	h.d.add("minio-init", "minio/mc:1", fakeID("mc"), "", "")
	for _, bad := range []string{"data-init", "minio-init", "docker", "qubesight_control_plane", "control-plane-2", "..%2fstate"} {
		resp := logGet(t, context.Background(), ts.URL+"/v1/logs/"+bad, "tok-xyz")
		if code := apiCode(t, resp); resp.StatusCode != http.StatusNotFound || code != "unknown_service" {
			t.Fatalf("%s: %d %q, want 404 unknown_service", bad, resp.StatusCode, code)
		}
	}
	if len(ld.followed) != 0 {
		t.Fatalf("no log may be followed for a refused service: %v", ld.followed)
	}
	for _, s := range LogServices {
		if strings.Contains(s, "init") {
			t.Fatalf("helper container %q is in the allow-list", s)
		}
	}
}

func TestLogs_TargetsListOnlyDeployedServices(t *testing.T) {
	h, _, _, ts := newLogServer(t, LogLimits{}, nil, false)
	h.d.add("data-init", "qubesight/worker:2.0.0", fakeID("init"), "", "")
	for _, c := range h.d.cs {
		if c.service == "worker" {
			c.state, c.health = "exited", ""
		}
	}
	resp := logGet(t, context.Background(), ts.URL+"/v1/logs", "tok-xyz")
	defer resp.Body.Close()
	var body struct {
		Services []LogTarget `json:"services"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&body) != nil {
		t.Fatalf("targets: %d", resp.StatusCode)
	}
	got := map[string]LogTarget{}
	for _, s := range body.Services {
		got[s.Service] = s
	}
	for _, want := range []string{"control-plane", "worker", "ui", "gateway", "snmp-trap", "redpanda", "clickhouse", "metadata-db", "updater"} {
		if _, ok := got[want]; !ok {
			t.Errorf("deployed service %s is missing: %+v", want, body.Services)
		}
	}
	// not deployed in the harness: never offered (the UI used to list "minio" on installations without MinIO)
	for _, absent := range []string{"minio", "vector", "restore-mysql", "data-init"} {
		if _, ok := got[absent]; ok {
			t.Errorf("%s is listed although it is not deployed (or not a product service)", absent)
		}
	}
	if w := got["worker"]; w.Running || w.State != "exited" {
		t.Errorf("a stopped service is listed as not running: %+v", w)
	}
	if cp := got["control-plane"]; !cp.Running || cp.Replica == "" {
		t.Errorf("control-plane: %+v", cp)
	}
}

func TestLogs_StreamFollowsTheCurrentReplicaAndRedacts(t *testing.T) {
	long := strings.Repeat("x", 300)
	h, ld, _, ts := newLogServer(t, LogLimits{MaxLine: 100}, []logRec{
		{"stdout", "listening on :8080"},
		{"stderr", "connect failed: POSTGRES_PASSWORD=hunter2 dsn postgres://qs:s3cret@db/x"},
		{"stdout", long},
	}, false)
	// blue/green: the old replica still runs, the newer one is healthy and takes over; a newer exited one is ignored
	newRep := h.d.add("control-plane", "qubesight/control-plane:2.1.0", fakeID("new-cp"), "", "healthy")
	dead := h.d.add("control-plane", "qubesight/control-plane:2.1.0", fakeID("new-cp"), "", "")
	dead.state = "exited"

	resp := logGet(t, context.Background(), ts.URL+"/v1/logs/control-plane?tail=20", "tok-xyz")
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	evs := readEvents(t, resp.Body)
	if len(evs) != 5 || evs[0].Type != "start" || evs[0].Replica != newRep.name || evs[0].Service != "control-plane" {
		t.Fatalf("events: %+v", evs)
	}
	if ld.followed[0] != newRep.id || ld.tails[0] != 20 {
		t.Fatalf("followed %v tail %v, want %s/20", ld.followed, ld.tails, newRep.id)
	}
	if evs[1].Stream != "stdout" || evs[1].Line != "listening on :8080" || evs[2].Stream != "stderr" {
		t.Fatalf("streams are not kept apart: %+v", evs[1:3])
	}
	for _, leak := range []string{"hunter2", "s3cret"} {
		if strings.Contains(evs[2].Line, leak) {
			t.Fatalf("secret %q left the updater: %q", leak, evs[2].Line)
		}
	}
	if len(evs[3].Line) > 110 || !strings.HasSuffix(evs[3].Line, "…") {
		t.Fatalf("long line not cut: %d bytes", len(evs[3].Line))
	}
	if evs[4].Type != "end" || evs[4].Reason != "exited" {
		t.Fatalf("end: %+v", evs[4])
	}
}

func TestLogs_TailIsBounded(t *testing.T) {
	_, ld, _, ts := newLogServer(t, LogLimits{}, nil, false)
	for q, want := range map[string]int{"": defaultLogTail, "?tail=0": 0, "?tail=100000": maxLogTail} {
		resp := logGet(t, context.Background(), ts.URL+"/v1/logs/worker"+q, "tok-xyz")
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if got := ld.tails[len(ld.tails)-1]; got != want {
			t.Fatalf("tail %q: %d, want %d", q, got, want)
		}
	}
	resp := logGet(t, context.Background(), ts.URL+"/v1/logs/worker?tail=-1", "tok-xyz")
	if code := apiCode(t, resp); resp.StatusCode != 400 || code != "bad_request" {
		t.Fatalf("negative tail: %d %s", resp.StatusCode, code)
	}
}

func TestLogs_NotDeployedAndNotRunning(t *testing.T) {
	h, _, _, ts := newLogServer(t, LogLimits{}, nil, false)
	resp := logGet(t, context.Background(), ts.URL+"/v1/logs/vector", "tok-xyz")
	if code := apiCode(t, resp); resp.StatusCode != 404 || code != "not_deployed" {
		t.Fatalf("vector: %d %s", resp.StatusCode, code)
	}
	for _, c := range h.d.cs {
		if c.service == "worker" {
			c.state, c.health = "exited", ""
		}
	}
	resp = logGet(t, context.Background(), ts.URL+"/v1/logs/worker", "tok-xyz")
	if code := apiCode(t, resp); resp.StatusCode != 409 || code != "not_running" {
		t.Fatalf("worker: %d %s", resp.StatusCode, code)
	}
}

func TestLogs_RateAndSizeAreBounded(t *testing.T) {
	var lines []logRec
	for i := 0; i < 50; i++ {
		lines = append(lines, logRec{"stdout", "line"})
	}
	_, _, _, ts := newLogServer(t, LogLimits{Rate: 0.001, Burst: 5}, lines, false)
	resp := logGet(t, context.Background(), ts.URL+"/v1/logs/ui", "tok-xyz")
	evs := readEvents(t, resp.Body)
	resp.Body.Close()
	n, dropped := 0, 0
	for _, e := range evs {
		switch e.Type {
		case "line":
			n++
		case "dropped":
			dropped += e.N
		}
	}
	if n != 5 || dropped != 45 {
		t.Fatalf("rate limit: %d lines, %d dropped (want 5/45): %+v", n, dropped, evs)
	}

	_, _, _, ts = newLogServer(t, LogLimits{MaxBytes: 300}, lines, false)
	resp = logGet(t, context.Background(), ts.URL+"/v1/logs/ui", "tok-xyz")
	evs = readEvents(t, resp.Body)
	resp.Body.Close()
	if last := evs[len(evs)-1]; last.Type != "end" || last.Reason != "max_bytes" || len(evs) > 12 {
		t.Fatalf("size limit: %d events, last %+v", len(evs), evs[len(evs)-1])
	}
}

func TestLogs_StreamStopsWhenTheClientGoesAndSlotsAreBounded(t *testing.T) {
	_, ld, srv, ts := newLogServer(t, LogLimits{MaxStreams: 1, Ping: 20 * time.Millisecond}, []logRec{{"stdout", "hello"}}, true)
	ctx, cancel := context.WithCancel(context.Background())
	resp := logGet(t, ctx, ts.URL+"/v1/logs/clickhouse", "tok-xyz")
	br := bufio.NewReader(resp.Body)
	for i := 0; i < 3; i++ { // start, line, at least one ping
		if _, err := br.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	// a second stream over the limit is refused while the first is open
	busy := logGet(t, context.Background(), ts.URL+"/v1/logs/worker", "tok-xyz")
	if code := apiCode(t, busy); busy.StatusCode != http.StatusTooManyRequests || code != "busy" {
		t.Fatalf("second stream: %d %s", busy.StatusCode, code)
	}
	cancel()
	resp.Body.Close()
	select {
	case <-ld.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the docker log follower kept running after the client went away")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		srv.logs.mu.Lock()
		open := srv.logs.open
		srv.logs.mu.Unlock()
		if open == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stream slot not released: %d open", open)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLogs_ExternalInfraIsFollowedByContainerName(t *testing.T) {
	h, ld, _, ts := newLogServer(t, LogLimits{}, nil, false)
	ext := h.d.add("ext-ch", "clickhouse/clickhouse-server:24", fakeID("ext-ch"), "", "healthy")
	ext.name = "corp_clickhouse"
	h.eng.Cfg.ExternalInfra = map[string]string{"clickhouse": "corp_clickhouse"}
	resp := logGet(t, context.Background(), ts.URL+"/v1/logs/clickhouse", "tok-xyz")
	evs := readEvents(t, resp.Body)
	resp.Body.Close()
	if len(evs) == 0 || evs[0].Replica != "corp_clickhouse" || ld.followed[0] != ext.id {
		t.Fatalf("external clickhouse: %+v %v", evs, ld.followed)
	}
}

func TestCLI_FollowLogsDemuxesAndStopsOnCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in for docker")
	}
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\necho \"$@\" > " + argsFile + "\necho out-1\necho err-1 >&2\necho out-2\nexec sleep 30\n"
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &CLI{R: ExecRunner{}, Project: "qs", StackDir: dir, DockerBin: bin}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	got := map[string][]string{}
	done := make(chan error, 1)
	go func() {
		done <- c.FollowLogs(ctx, "0123456789abcdef", 40, func(stream, line string) error {
			mu.Lock()
			got[stream] = append(got[stream], line)
			n := len(got["stdout"]) + len(got["stderr"])
			mu.Unlock()
			if n == 3 {
				cancel()
			}
			return nil
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("follow: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("FollowLogs did not stop when its context was cancelled")
	}
	if strings.Join(got["stdout"], ",") != "out-1,out-2" || strings.Join(got["stderr"], ",") != "err-1" {
		t.Fatalf("streams: %v", got)
	}
	args, _ := os.ReadFile(argsFile)
	if strings.TrimSpace(string(args)) != "logs --follow --tail 40 0123456789abcdef" {
		t.Fatalf("argv: %q", args)
	}
	if err := c.FollowLogs(context.Background(), "../etc", 10, nil); err == nil {
		t.Fatal("an invalid container id must be refused")
	}
}

func TestScanLinesCutsLongLines(t *testing.T) {
	in := "short\r\n" + strings.Repeat("a", 50) + "\nlast-no-newline"
	var got []string
	scanLines(strings.NewReader(in), 20, func(l string) bool { got = append(got, l); return true })
	if len(got) != 3 || got[0] != "short" || got[1] != strings.Repeat("a", 20)+" …" || got[2] != "last-no-newline" {
		t.Fatalf("lines: %q", got)
	}
	// longer than the reader's buffer
	got = nil
	scanLines(strings.NewReader(strings.Repeat("b", 40<<10)+"\nnext\n"), 64<<10, func(l string) bool { got = append(got, l); return true })
	if len(got) != 2 || len(got[0]) != 40<<10 || got[1] != "next" {
		t.Fatalf("buffer-sized line: %d lines, first %d bytes", len(got), len(got[0]))
	}
}
