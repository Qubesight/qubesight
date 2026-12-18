// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/vectorup"
)

// sim is the infrastructure of one single-server installation on top of the fake daemon: a Vector that reports its version and buffer, a Redpanda that
// answers rpk (with or without SASL, a fresh data directory has no users), a worker group, and the assistant's state file. It records the order of
// the operations that matter so the tests can assert the sequence.
type sim struct {
	*fakeDocker
	dir   string
	eng   *Engine
	smu   sync.Mutex
	ops   []string
	clock time.Time

	// vector
	vecVer      string
	vecBuf      float64
	vecBroken   bool   // the 0.64 container starts but never answers
	vecLedger   []byte // the 24 bytes of the disk buffer ledger in the Vector volume (nil: the fake daemon's placeholder, which is not a ledger)
	vecBootLog  string // what the NEW Vector (0.64) logged at start
	validateErr error

	// redpanda
	sasl         bool
	enforced     bool // SASL is enforced by the running broker (a fresh data directory has no users: false)
	rpHealthy    bool
	failBoot     bool
	failFlow     bool
	liveLag      int64  // live traffic after the swap: the worker group always has this many events behind (a sawtooth's average), never exactly 0
	lagStuck     bool   // ... and the worker does not commit any more
	fbMoving     bool   // an external Filebeat is still writing: the log end of filebeat-db-logs grows on every look while the Kafka port is open
	fbLoopback   bool   // ... also while it is closed (a sender on the server itself reaches a loopback publication)
	doorClosed   bool   // the broker's outside Kafka port is published on loopback only (the last recreate carried QS_KAFKA_PLAIN_BIND=127.0.0.1)
	failAt       string // the named operation fails once: stop-vector, close-door, stop-worker, stop-broker, data-init, start-new, start-worker, open-door, start-vector, open-old
	failFired    bool
	failMax      int // 0: the named operation fails once; N: it fails N times (the unattended continuation repeats its step)
	failCount    int
	rpEnvs       []map[string]string // the environment of every recreate of the broker, in order
	describes    int64
	topics       map[string]int
	lastBootIn   string
	rollbackFail bool

	// assistant
	wrapper int
	stuck   bool
}

func (s *sim) op(format string, a ...any) {
	s.smu.Lock()
	s.ops = append(s.ops, fmt.Sprintf(format, a...))
	s.smu.Unlock()
}

func (s *sim) opLog() []string {
	s.smu.Lock()
	defer s.smu.Unlock()
	return append([]string(nil), s.ops...)
}

func (s *sim) index(prefix string, from int) int {
	ops := s.opLog()
	for i := from; i < len(ops); i++ {
		if strings.HasPrefix(ops[i], prefix) {
			return i
		}
	}
	return -1
}

func (s *sim) has(prefix string) bool { return s.index(prefix, 0) >= 0 }

func (s *sim) serviceOf(id string) string {
	s.fakeDocker.mu.Lock()
	defer s.fakeDocker.mu.Unlock()
	if c := s.fakeDocker.find(id); c != nil {
		return c.service
	}
	return ""
}

const simCompose = `services:
  data-init:
    image: alpine:3.25.0
    restart: "no"
  redpanda:
    image: docker.redpanda.com/redpandadata/redpanda:v23.2.29
    restart: unless-stopped
  vector:
    restart: unless-stopped
    image: timberio/vector:0.38.0-alpine
    command: ["--config", "/etc/vector/vector.yaml", "--watch-config"]
    environment:
      - QS_KAFKA_SASL_ENABLED=${KAFKA_SASL_ENABLED:-false}
      - QS_KAFKA_SASL_USERNAME=${KAFKA_SASL_ENABLED:+qs-ingest}
      - QS_VECTOR_BUFFER_BYTES=${VECTOR_BUFFER_BYTES:-2147483648}
    volumes:
      - ./pipeline/vector:/etc/vector:ro
  assistant:
    profiles: ["assistant"]
    image: ${CONTROL_PLANE_IMAGE:-qubesight/control-plane:latest}
    command:
      - |
        old start script: llama-server -m $$m
    environment:
      - ASSISTANT_THREADS=${ASSISTANT_THREADS:-4}
  worker:
    image: qubesight/worker:2
`

// simRelease is the compose file of the release: the same file with the 2.0.141 assistant start script.
const simRelease = `services:
  assistant:
    profiles: ["assistant"]
    image: ${CONTROL_PLANE_IMAGE:-qubesight/control-plane:latest}
    command:
      - |
        new start script: llama-server -m $$m .model-generation wrapper=4
    environment:
      - ASSISTANT_THREADS=${ASSISTANT_THREADS:-4}
`

const simAuthScript = "#!/usr/bin/env bash\n# kafka-auth.sh QS_KAFKA_TOPIC_SHAPE\nset -e\n"

func newSim(t *testing.T) (*sim, *Engine) {
	t.Helper()
	oldPoll, oldSettle, oldWait, oldAsst := infraPoll, infraSettle, infraAnswerWait, infraAssistantWait
	infraPoll, infraSettle, infraAnswerWait, infraAssistantWait = time.Millisecond, 0, 2*time.Second, 300*time.Millisecond
	t.Cleanup(func() {
		infraPoll, infraSettle, infraAnswerWait, infraAssistantWait = oldPoll, oldSettle, oldWait, oldAsst
	})

	dir := t.TempDir()
	pw := strings.Repeat("a", 24)
	files := map[string]string{
		infraComposeFile:                  "",
		"pipeline/vector/vector.yaml":     "sources: {}\n",
		"pipeline/redpanda/kafka-auth.sh": simAuthScript,
		".env":                            "KAFKA_SASL_ENABLED=true\nKAFKA_ADMIN_PASSWORD=" + pw + "\nKAFKA_WORKER_PASSWORD=" + pw + "b\nKAFKA_INGEST_PASSWORD=" + pw + "c\nKAFKA_FILEBEAT_PASSWORD=" + pw + "d\n",
		"redpanda_data/segment.log":       "old data",
	}
	for f, c := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, infraComposeFile), []byte(simCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	fd := newFakeDocker(t)
	fd.services = append(fd.services, "vector", "assistant", "data-init")
	fd.add("vector", "timberio/vector:0.38.0-alpine", fakeID("vec38"), "", "")
	fd.add("redpanda", "docker.redpanda.com/redpandadata/redpanda:v23.2.29", fakeID("rp23"), "", "healthy")
	fd.add("worker", "qubesight/worker:2", fakeID("worker"), "", "healthy")
	fd.add("metadata-db", "postgres", fakeID("pg"), "", "healthy")
	fd.add("assistant", "qubesight/control-plane:latest", fakeID("cp"), "", "")
	for _, ref := range []string{infraupg.VectorTargetRef, infraupg.RedpandaTargetRef} {
		lk, _ := infraupg.LockedImageFor(ref)
		id, _ := lk.ID(fd.arch)
		fd.images[ref] = id
		fd.known[id] = true
	}
	s := &sim{fakeDocker: fd, dir: dir, vecVer: "0.38.0", sasl: true, enforced: true, rpHealthy: true, wrapper: 1,
		topics: map[string]int{"raw-db-logs": 6, "filebeat-db-logs": 1}, clock: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)}
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(context.Background(), Config{StackDir: dir}, st, s, nil, nil)
	eng.vectorRunner = vectorup.Runner{Sleep: func(context.Context, time.Duration) error { return nil }}
	eng.rpNow = func() time.Time { return s.clock }
	eng.rpSleep = func(_ context.Context, d time.Duration) error { s.clock = s.clock.Add(d); return nil }
	eng.rpDrainTimeout = time.Hour
	s.eng = eng
	return s, eng
}

func (s *sim) file(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ---- the daemon ----

func (s *sim) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	switch s.serviceOf(id) {
	case "vector":
		if argv[0] == "sh" {
			if s.vecBroken && s.vecVer != "0.38.0" {
				return "", errors.New("wget: can't connect to remote host")
			}
			return fmt.Sprintf("vector_build_info{version=%q,arch=\"x86_64\"} 1\nvector_buffer_events{component_id=\"redpanda_out\",stage=\"0\"} %g\n\nQSPORT\nopen\n", s.vecVer, s.vecBuf), nil
		}
	case "redpanda":
		return s.rpk(argv)
	case "assistant":
		if argv[0] == "cat" {
			if s.wrapper >= 2 {
				return fmt.Sprintf("state=running mem_kb=1 cpus=1 wrapper=%d\n", s.wrapper), nil
			}
			return "state=running mem_kb=1 cpus=1\n", nil
		}
	}
	return s.fakeDocker.Exec(ctx, id, argv...)
}

func (s *sim) rpk(argv []string) (string, error) {
	noCreds := false
	if argv[0] == "env" {
		noCreds = true
		for i, a := range argv {
			if a == "rpk" {
				argv = argv[i:]
				break
			}
		}
	}
	if argv[0] != "rpk" {
		return "", fmt.Errorf("unexpected exec %v", argv)
	}
	args := argv[1:]
	if !s.rpHealthy {
		return "", errors.New("unable to connect to the broker")
	}
	if s.sasl {
		// the container has RPK_USER from secrets/kafka_rpk.env: a broker without users rejects it, a broker with SASL rejects an anonymous client
		if noCreds && s.enforced {
			return "", errors.New("SASL authentication required")
		}
		if !noCreds && !s.enforced {
			return "", errors.New("SASL authentication failed: user does not exist")
		}
	}
	join := strings.Join(args, " ")
	switch {
	case join == "cluster health":
		return "CLUSTER HEALTH OVERVIEW\nHealthy:                      true\nControllerID:                 0\n", nil
	case strings.HasPrefix(join, "cluster info"):
		return "CLUSTER\n=======\nredpanda\n", nil
	case join == "topic list":
		out := "NAME PARTITIONS REPLICAS\n"
		for _, n := range []string{"filebeat-db-logs", "raw-db-logs"} {
			if p, ok := s.topics[n]; ok {
				out += fmt.Sprintf("%s %d 1\n", n, p)
			}
		}
		return out, nil
	case strings.HasPrefix(join, "topic create "):
		s.op("topic-create %s", args[2])
		s.topics[args[2]] = 1
		return "", nil
	case strings.HasPrefix(join, "group describe"):
		s.fakeDocker.mu.Lock()
		members := len(s.fakeDocker.running("worker"))
		s.fakeDocker.mu.Unlock()
		state := "Stable"
		if s.failFlow && strings.Contains(s.composeImage("redpanda"), "v26") {
			state = "PreparingRebalance" // the group of the new broker never settles
		}
		lag, cur := int64(0), int64(100)
		if s.liveLag > 0 && strings.Contains(s.composeImage("redpanda"), "v26") {
			s.smu.Lock()
			s.describes++
			n := s.describes
			s.smu.Unlock()
			lag, cur = s.liveLag, 100+n*50 // the worker commits 50 events per look and the producers write as many
			if s.lagStuck {
				cur = 100
			}
		}
		out := fmt.Sprintf("GROUP g\nCOORDINATOR 0\nSTATE %s\nBALANCER x\nMEMBERS %d\nTOTAL-LAG %d\n\nTOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG\n", state, members, lag)
		for _, n := range []string{"filebeat-db-logs", "raw-db-logs"} {
			for p := 0; p < s.topics[n]; p++ {
				row := fmt.Sprintf("%s %d %d %d %d\n", n, p, cur, cur+lag, lag)
				if n != "raw-db-logs" || p != 0 {
					row = fmt.Sprintf("%s %d 100 100 0\n", n, p)
				}
				if n == "filebeat-db-logs" && s.fbMoving && (!s.closed() || s.fbLoopback) {
					s.smu.Lock()
					s.describes++
					end := 100 + s.describes*40
					s.smu.Unlock()
					row = fmt.Sprintf("%s %d %d %d 0\n", n, p, end, end)
				}
				out += row
			}
		}
		return out, nil
	case strings.HasPrefix(join, "security user list"), strings.HasPrefix(join, "acl user list"):
		if !s.enforced {
			return "Username\n", nil
		}
		return "Username\nqs-admin\nqs-filebeat\nqs-ingest\nqs-worker\n", nil
	case strings.HasPrefix(join, "security acl list"):
		return "PRINCIPAL RESOURCE-NAME OPERATION\nUser:qs-filebeat filebeat-db-logs WRITE\nUser:qs-ingest raw-db-logs WRITE\n", nil
	case strings.HasPrefix(join, "security acl delete"):
		s.op("acl-delete")
		return "", nil
	case strings.HasPrefix(join, "security acl create"):
		s.op("acl-create")
		return "", nil
	}
	return "", fmt.Errorf("unexpected rpk %v", args)
}

var shapeRe = regexp.MustCompile(`QS_KAFKA_TOPIC_SHAPE="([^"]*)"`)

func (s *sim) ExecInput(ctx context.Context, id, stdin string, argv ...string) (string, error) {
	if s.serviceOf(id) == "redpanda" && len(argv) >= 2 && argv[0] == "bash" {
		s.smu.Lock()
		s.lastBootIn = stdin
		s.smu.Unlock()
		s.op("bootstrap")
		if s.failBoot {
			return "[kafka-auth] ERROR: boom", errors.New("exit status 1")
		}
		if m := shapeRe.FindStringSubmatch(stdin); m != nil {
			for _, f := range strings.Fields(m[1]) {
				name, shape, _ := strings.Cut(f, "=")
				var p, r int
				fmt.Sscanf(shape, "%d:%d", &p, &r)
				s.topics[name] = p
			}
		}
		s.enforced = s.sasl
		return "", nil
	}
	return s.fakeDocker.ExecInput(ctx, id, stdin, argv...)
}

func (s *sim) RunImage(ctx context.Context, image string, o RunImageOptions) (string, error) {
	s.op("validate %s %s env=%d", image, strings.Join(o.Argv, " "), len(o.Env))
	if o.Env[vectorup.SwitchVar] != "true" || len(o.Mounts) != 1 || !strings.HasSuffix(o.Mounts[0], "/pipeline/vector:/etc/vector:ro") {
		return "", errors.New("the throwaway container was not given the switch or the read-only configuration mount")
	}
	return "", s.validateErr
}

func (s *sim) RunOnce(ctx context.Context, service, name string, env map[string]string, argv ...string) (string, error) {
	if service == "data-init" {
		s.op("data-init")
		if err := s.failHere("data-init"); err != nil {
			return "", err
		}
		return "", os.MkdirAll(filepath.Join(s.dir, "redpanda_data"), 0o755)
	}
	return s.fakeDocker.RunOnce(ctx, service, name, env, argv...)
}

func (s *sim) Restart(ctx context.Context, id string, grace time.Duration) error {
	s.fakeDocker.mu.Lock()
	c := s.fakeDocker.find(id)
	svc := ""
	if c != nil {
		svc = c.service
	}
	s.fakeDocker.mu.Unlock()
	if svc != "" {
		s.op("start %s", svc)
		if err := s.failHere("start-" + svc); err != nil {
			return err // a container that could not be started is not running
		}
		s.fakeDocker.mu.Lock()
		if c := s.fakeDocker.find(id); c != nil {
			c.state = "running"
		}
		s.fakeDocker.mu.Unlock()
	}
	return nil
}

func (s *sim) CopyFrom(ctx context.Context, id, containerPath, hostPath string) error {
	if s.serviceOf(id) == "vector" && containerPath == vectorup.LedgerFile && s.vecLedger != nil {
		s.op("copy ledger")
		return os.WriteFile(hostPath, s.vecLedger, 0o600)
	}
	return s.fakeDocker.CopyFrom(ctx, id, containerPath, hostPath)
}

func (s *sim) Logs(ctx context.Context, id string, tail int) (string, error) {
	if s.serviceOf(id) == "vector" && s.vecBootLog != "" && s.vecVer != "0.38.0" {
		return s.vecBootLog, nil
	}
	return s.fakeDocker.Logs(ctx, id, tail)
}

// failHere fails the operation named by failAt, once (the way back repeats some of them and must work).
func (s *sim) failHere(name string) error {
	s.smu.Lock()
	defer s.smu.Unlock()
	if s.failAt == name && !s.failFired {
		s.failCount++
		if s.failMax == 0 || s.failCount >= s.failMax {
			s.failFired = true
		}
		return fmt.Errorf("injected failure at %s", name)
	}
	return nil
}

func (s *sim) Stop(ctx context.Context, id string, grace time.Duration) error {
	if svc := s.serviceOf(id); svc != "" {
		s.op("stop %s", svc)
		if err := s.failHere("stop-" + map[string]string{"redpanda": "broker"}[svc] + map[string]string{"vector": "vector", "worker": "worker"}[svc]); err != nil {
			return err
		}
	}
	return s.fakeDocker.Stop(ctx, id, grace)
}

func (s *sim) composeImage(service string) string {
	b, _ := os.ReadFile(filepath.Join(s.dir, infraComposeFile))
	img, _ := infraupg.ComposeServiceImage(string(b), service)
	return img
}

func (s *sim) replace(service, ref, health string) {
	s.fakeDocker.mu.Lock()
	defer s.fakeDocker.mu.Unlock()
	var keep []*fc
	for _, c := range s.fakeDocker.cs {
		if c.service != service {
			keep = append(keep, c)
		}
	}
	s.fakeDocker.cs = keep
	s.fakeDocker.add(service, ref, fakeID("img-"+ref), "", health)
}

func (s *sim) Recreate(ctx context.Context, service string, env map[string]string) error {
	switch service {
	case "vector":
		img := s.composeImage("vector")
		s.op("recreate vector %s", img)
		v, _ := vectorup.ImageVersion(img)
		s.vecVer = v.String()
		s.replace("vector", img, "")
		return nil
	case "redpanda":
		img := s.composeImage("redpanda")
		door := "open"
		if env["QS_KAFKA_PLAIN_BIND"] == "127.0.0.1" {
			door = "closed"
		}
		old := !strings.Contains(img, "v26")
		name := "open-old" // the way back starts the old broker on its original bind
		switch {
		case door == "closed" && old:
			name = "close-door"
		case door == "closed":
			name = "start-new"
		case !old:
			name = "open-door"
		}
		if err := s.failHere(name); err != nil {
			s.op("recreate redpanda %s %s failed", img, door)
			return err
		}
		s.op("recreate redpanda %s %s", img, door)
		s.smu.Lock()
		s.doorClosed = door == "closed"
		s.rpEnvs = append(s.rpEnvs, env)
		s.smu.Unlock()
		s.replace("redpanda", img, "healthy")
		if strings.Contains(img, "v26") { // a new broker on an empty directory: no users, no topics
			started := filepath.Join(s.dir, "redpanda_data", "broker.started")
			if _, err := os.Stat(filepath.Join(s.dir, "redpanda_data", "segment.log")); err != nil {
				if _, err := os.Stat(started); err != nil { // the first start on this directory only: later recreates keep what the broker holds
					s.enforced, s.topics = false, map[string]int{}
					_ = os.WriteFile(started, nil, 0o644)
				}
			}
		} else {
			s.enforced, s.topics = s.sasl, map[string]int{"raw-db-logs": 6, "filebeat-db-logs": 1}
		}
		return nil
	case "assistant":
		b, _ := os.ReadFile(filepath.Join(s.dir, infraComposeFile))
		blk, _ := infraupg.ServiceBlockText(string(b), "assistant")
		s.op("recreate assistant")
		s.wrapper = 1
		if strings.Contains(blk, "wrapper=4") && !s.stuck {
			s.wrapper = 4
		}
		s.replace("assistant", "qubesight/control-plane:latest", "")
		return nil
	}
	return s.fakeDocker.Recreate(ctx, service, env)
}

func startSuite(t *testing.T, eng *Engine, req InfraRequest) *InfraRun {
	t.Helper()
	v, err := eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.PlanHash = v.Hash
	if _, err := eng.InfraStart(context.Background(), req); err != nil {
		t.Fatalf("start: %v", err)
	}
	return waitInfra(t, eng)
}

func svcState(r *InfraRun, id string) string {
	for _, s := range r.Services {
		if s.ID == id {
			return s.State
		}
	}
	return "absent"
}

func (s *sim) closed() bool {
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.doorClosed
}
