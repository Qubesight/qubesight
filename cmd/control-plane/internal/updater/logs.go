// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Live logs (Operations -> Live Logs). The updater is the only container with the Docker socket, so the control plane asks it
// for the log stream of a product service instead of dialling a socket it does not have. Only the services below can be
// streamed, always the replica that is running now (blue/green renames the containers, so they are found by their compose
// labels, never by a fixed name). Every line is redacted here, before it leaves the updater.

// LogServices is the allow-list of streamable services: the product's own compose services. Anything else (a one-off
// helper container, a container of another project on the host) is refused.
var LogServices = []string{
	"control-plane", "worker", "ui", "gateway", "snmp-trap", "vector", "redpanda", "clickhouse", "metadata-db",
	"restore-mysql", "minio", "updater",
}

func isLogService(name string) bool {
	for _, s := range LogServices {
		if s == name {
			return true
		}
	}
	return false
}

// LogFollower is the streaming part of the Docker surface: it follows a container's log and calls emit for every line
// ("stdout" or "stderr") until ctx ends, the container's log ends or emit returns an error.
type LogFollower interface {
	FollowLogs(ctx context.Context, id string, tail int, emit func(stream, line string) error) error
}

// LogLimits bounds one log stream.
type LogLimits struct {
	MaxStreams  int           // concurrent streams per updater
	MaxDuration time.Duration // a stream ends after this; the client reconnects
	MaxBytes    int64         // bytes written per stream before it ends
	MaxLine     int           // longer lines are cut
	Rate        float64       // lines per second (sustained); more are dropped and counted
	Burst       int           // lines allowed at once (covers the initial tail)
	Ping        time.Duration // keep-alive while the container is quiet
}

// DefaultLogLimits are the production limits.
func DefaultLogLimits() LogLimits {
	return LogLimits{MaxStreams: 16, MaxDuration: 30 * time.Minute, MaxBytes: 32 << 20, MaxLine: 8 << 10, Rate: 200, Burst: 600, Ping: 15 * time.Second}
}

const (
	defaultLogTail = 50
	maxLogTail     = 500
)

// LogTarget is one streamable service as the control plane lists it.
type LogTarget struct {
	Service string `json:"service"`
	Replica string `json:"replica,omitempty"` // container that a stream would follow now
	State   string `json:"state,omitempty"`
	Health  string `json:"health,omitempty"`
	Running bool   `json:"running"`
}

// LogEvent is one NDJSON record of a stream: "start" (the replica followed), "line", "dropped" (lines over the rate),
// "ping" (keep-alive) and "end" (why the stream stopped).
type LogEvent struct {
	Type    string `json:"t"`
	Stream  string `json:"s,omitempty"`
	Line    string `json:"l,omitempty"`
	N       int    `json:"n,omitempty"`
	Service string `json:"service,omitempty"`
	Replica string `json:"replica,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

var (
	errLogNotDeployed = errors.New("the service is not deployed on this node")
	errLogNotRunning  = errors.New("the service has no running container")
)

// logReplicas returns the containers of a streamable service (infrastructure may live outside the compose project).
func (e *Engine) logReplicas(ctx context.Context, service string) ([]Replica, error) {
	for _, s := range infraServices {
		if s == service {
			return e.infraReplicas(ctx, service)
		}
	}
	return e.Docker.Replicas(ctx, service)
}

// currentReplica picks the replica a log stream follows: a running one, ready before merely running, the newest first (in
// the middle of a blue/green switch the new replica is the one that takes over).
func currentReplica(reps []Replica) *Replica {
	var best *Replica
	for i := range reps {
		r := &reps[i]
		if !r.Running() {
			continue
		}
		if best == nil || (r.Ready() && !best.Ready()) || (r.Ready() == best.Ready() && r.Created.After(best.Created)) {
			best = r
		}
	}
	return best
}

// LogReplica resolves the replica to follow for service.
func (e *Engine) LogReplica(ctx context.Context, service string) (*Replica, error) {
	reps, err := e.logReplicas(ctx, service)
	if err != nil {
		return nil, err
	}
	if len(reps) == 0 {
		return nil, errLogNotDeployed
	}
	r := currentReplica(reps)
	if r == nil {
		return nil, errLogNotRunning
	}
	return r, nil
}

// LogTargets lists the allow-listed services that are deployed on this node (a container exists, running or not).
func (e *Engine) LogTargets(ctx context.Context) ([]LogTarget, error) {
	if _, err := e.Docker.Ping(ctx); err != nil {
		return nil, err
	}
	out := []LogTarget{}
	for _, s := range LogServices {
		reps, err := e.logReplicas(ctx, s)
		if err != nil || len(reps) == 0 {
			continue
		}
		t := LogTarget{Service: s}
		if r := currentReplica(reps); r != nil {
			t.Replica, t.State, t.Health, t.Running = r.Name, r.State, r.Health, true
		} else {
			sort.Slice(reps, func(i, j int) bool { return reps[i].Created.After(reps[j].Created) })
			t.Replica, t.State, t.Health = reps[0].Name, reps[0].State, reps[0].Health
		}
		out = append(out, t)
	}
	return out, nil
}

// ---- HTTP ----

// logState counts the open streams of a server and caches the target list briefly (it runs docker ps/inspect per service).
type logState struct {
	mu   sync.Mutex
	open int

	targetsMu sync.Mutex
	targets   []LogTarget
	targetsAt time.Time
}

const logTargetsTTL = 10 * time.Second

func (l *logState) acquire(max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open >= max {
		return false
	}
	l.open++
	return true
}

func (l *logState) release() {
	l.mu.Lock()
	l.open--
	l.mu.Unlock()
}

func (s *Server) logLimits() LogLimits {
	l, d := s.LogLimits, DefaultLogLimits()
	if l.MaxStreams <= 0 {
		l.MaxStreams = d.MaxStreams
	}
	if l.MaxDuration <= 0 {
		l.MaxDuration = d.MaxDuration
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = d.MaxBytes
	}
	if l.MaxLine <= 0 {
		l.MaxLine = d.MaxLine
	}
	if l.Rate <= 0 {
		l.Rate = d.Rate
	}
	if l.Burst <= 0 {
		l.Burst = d.Burst
	}
	if l.Ping <= 0 {
		l.Ping = d.Ping
	}
	return l
}

// handleLogTargets: GET /v1/logs - the streamable services deployed on this node.
func (s *Server) handleLogTargets(w http.ResponseWriter, r *http.Request) {
	l := &s.logs
	l.targetsMu.Lock()
	defer l.targetsMu.Unlock()
	ts := l.targets
	if ts == nil || time.Since(l.targetsAt) > logTargetsTTL {
		var err error
		if ts, err = s.Eng.LogTargets(r.Context()); err != nil {
			if s.Log != nil {
				s.Log.Printf("[updater] logs: docker is not reachable: %v", redact(err.Error()))
			}
			writeErr(w, http.StatusServiceUnavailable, "docker_unavailable", "the Docker daemon is not reachable")
			return
		}
		l.targets, l.targetsAt = ts, time.Now()
	}
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, map[string]any{"services": ts, "allowed": LogServices})
}

// handleLogStream: GET /v1/logs/{service}?tail=N - follows the current replica's log as NDJSON (LogEvent per line).
func (s *Server) handleLogStream(w http.ResponseWriter, r *http.Request) {
	service := r.PathValue("service")
	if !isLogService(service) {
		writeErr(w, http.StatusNotFound, "unknown_service", "logs can be streamed only for the product's services")
		return
	}
	fol, ok := s.Eng.Docker.(LogFollower)
	if !ok {
		writeErr(w, http.StatusNotImplemented, "unsupported", "this updater cannot stream logs")
		return
	}
	tail := defaultLogTail
	if v := r.URL.Query().Get("tail"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "bad_request", "tail must be a non-negative integer")
			return
		}
		tail = min(n, maxLogTail)
	}
	rep, err := s.Eng.LogReplica(r.Context(), service)
	switch {
	case errors.Is(err, errLogNotDeployed):
		writeErr(w, http.StatusNotFound, "not_deployed", err.Error())
		return
	case errors.Is(err, errLogNotRunning):
		writeErr(w, http.StatusConflict, "not_running", err.Error())
		return
	case err != nil:
		if s.Log != nil {
			s.Log.Printf("[updater] logs: cannot resolve %s: %v", service, redact(err.Error()))
		}
		writeErr(w, http.StatusServiceUnavailable, "docker_unavailable", "the Docker daemon is not reachable")
		return
	}
	lim := s.logLimits()
	if !s.logs.acquire(lim.MaxStreams) {
		writeErr(w, http.StatusTooManyRequests, "busy", "too many log streams are open")
		return
	}
	defer s.logs.release()

	ctx, cancel := context.WithTimeout(r.Context(), lim.MaxDuration)
	defer cancel()
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Now().Add(lim.MaxDuration + time.Minute))
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	out := &logWriter{w: w, rc: rc, max: lim.MaxBytes}
	if out.send(LogEvent{Type: "start", Service: service, Replica: rep.Name}) != nil {
		return
	}
	// Keep-alive while the container is quiet: it also notices a client that went away without closing. The handler waits for
	// it before returning (nothing may write to the response afterwards).
	var pinger sync.WaitGroup
	defer func() { cancel(); pinger.Wait() }()
	pinger.Add(1)
	go func() {
		defer pinger.Done()
		t := time.NewTicker(lim.Ping)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if out.send(LogEvent{Type: "ping"}) != nil {
					cancel()
					return
				}
			}
		}
	}()

	bucket := newTokenBucket(lim.Rate, lim.Burst, time.Now)
	dropped := 0
	err = fol.FollowLogs(ctx, rep.ID, tail, func(stream, line string) error {
		if !bucket.take() {
			dropped++
			return nil
		}
		if dropped > 0 {
			if err := out.send(LogEvent{Type: "dropped", N: dropped}); err != nil {
				return err
			}
			dropped = 0
		}
		if len(line) > lim.MaxLine {
			line = line[:lim.MaxLine] + " …"
		}
		return out.send(LogEvent{Type: "line", Stream: stream, Line: redact(line)})
	})
	reason := "exited" // the container stopped (its log ended)
	switch {
	case errors.Is(err, errLogBytes) || out.isFull():
		reason = "max_bytes"
	case r.Context().Err() != nil:
		return // the client went away: nobody to tell
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		reason = "max_duration"
	case err != nil && !errors.Is(err, errLogWrite):
		reason = "error"
		if s.Log != nil {
			s.Log.Printf("[updater] logs: %s stream failed: %v", service, redact(err.Error()))
		}
	case err != nil:
		return
	}
	if dropped > 0 {
		_ = out.send(LogEvent{Type: "dropped", N: dropped})
	}
	out.final(LogEvent{Type: "end", Reason: reason})
}

var (
	errLogBytes = errors.New("log stream size limit reached")
	errLogWrite = errors.New("the log client went away")
)

// logWriter serializes the stream's records (the keep-alive writes from another goroutine) and enforces the size limit.
type logWriter struct {
	mu      sync.Mutex
	w       io.Writer
	rc      *http.ResponseController
	max     int64
	written int64
	closed  bool
	full    bool // the size limit was reached (by a line or a keep-alive)
}

func (l *logWriter) isFull() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.full
}

func (l *logWriter) send(ev LogEvent) error {
	b, _ := json.Marshal(ev)
	b = append(b, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return errLogWrite
	}
	if l.written+int64(len(b)) > l.max {
		l.full = true
		return errLogBytes
	}
	if _, err := l.w.Write(b); err != nil {
		l.closed = true
		return errLogWrite
	}
	l.written += int64(len(b))
	if err := l.rc.Flush(); err != nil {
		l.closed = true
		return errLogWrite
	}
	return nil
}

// final writes the closing record even when the size limit is reached (it is tiny) and stops further writes.
func (l *logWriter) final(ev LogEvent) {
	b, _ := json.Marshal(ev)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	if _, err := l.w.Write(append(b, '\n')); err == nil {
		_ = l.rc.Flush()
	}
}

// tokenBucket limits the line rate of a stream.
type tokenBucket struct {
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
	now    func() time.Time
}

func newTokenBucket(rate float64, burst int, now func() time.Time) *tokenBucket {
	return &tokenBucket{rate: rate, burst: float64(burst), tokens: float64(burst), last: now(), now: now}
}

func (b *tokenBucket) take() bool {
	t := b.now()
	b.tokens = min(b.burst, b.tokens+t.Sub(b.last).Seconds()*b.rate)
	b.last = t
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// ---- docker CLI ----

// FollowLogs implements LogFollower with `docker logs --follow`: the CLI writes the container's stdout to its stdout and
// the container's stderr to its stderr, so the two streams arrive already separated.
func (c *CLI) FollowLogs(ctx context.Context, id string, tail int, emit func(stream, line string) error) error {
	if err := checkID(id); err != nil {
		return err
	}
	if tail < 0 || tail > maxLogTail {
		tail = defaultLogTail
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.bin(), "logs", "--follow", "--tail", strconv.Itoa(tail), id)
	cmd.Env = childEnv(os.Environ(), nil)
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	type logLine struct{ stream, text string }
	lines := make(chan logLine, 256)
	var wg sync.WaitGroup
	read := func(stream string, r io.Reader) {
		defer wg.Done()
		scanLines(r, 64<<10, func(l string) bool {
			select {
			case lines <- logLine{stream, l}:
				return true
			case <-ctx.Done():
				return false
			}
		})
		_, _ = io.Copy(io.Discard, r) // let the process finish writing after a cancelled consumer
	}
	wg.Add(2)
	go read("stdout", stdout)
	go read("stderr", stderr)
	go func() { wg.Wait(); close(lines) }()

	var emitErr error
	for l := range lines {
		if emitErr != nil {
			continue
		}
		if err := emit(l.stream, l.text); err != nil {
			emitErr = err
			cancel()
		}
	}
	werr := cmd.Wait()
	switch {
	case emitErr != nil:
		return emitErr
	case ctx.Err() != nil:
		return nil
	case werr != nil:
		var ee *exec.ExitError
		if errors.As(werr, &ee) {
			return fmt.Errorf("docker logs: exit %d", ee.ExitCode())
		}
		return werr
	}
	return nil
}

// scanLines calls fn for every line of r; a line longer than max is cut (the rest up to the newline is skipped).
func scanLines(r io.Reader, max int, fn func(string) bool) {
	br := bufio.NewReaderSize(r, 16<<10)
	var buf []byte
	cut := false
	for {
		chunk, err := br.ReadSlice('\n')
		if err == nil {
			chunk = chunk[:len(chunk)-1]
		}
		if room := max - len(buf); room > 0 {
			if len(chunk) > room {
				chunk, cut = chunk[:room], true
			}
			buf = append(buf, chunk...)
		} else if len(chunk) > 0 {
			cut = true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err == nil || len(buf) > 0 {
			line := strings.TrimRight(string(buf), "\r")
			if cut {
				line += " …"
			}
			if !fn(line) {
				return
			}
		}
		buf, cut = buf[:0], false
		if err != nil {
			return
		}
	}
}
