// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

// The ClickHouse step against a REAL Docker daemon and a REAL ClickHouse (docs/testing/2.0.141/aws-cve3/). Not part of the normal suite: it needs docker, docker compose, the derived
// image under infraupg.ClickHouseTargetRef on the host and the vendor image of the old install. Enable with QS_REAL_DOCKER_CH=1 (never on the Mac).
//
//	QS_REAL_DOCKER_CH=1 go test ./internal/updater -run TestRealClickHouse -v -count=1
//
// The stack is the real ClickHouse service block of docker-compose.yml (start wrapper, users.xml, memory.xml, storage and system-log configuration of pipeline/clickhouse/) plus the
// metadata database the step uses for the ingest hold. A writer goroutine inserts numbered rows through the published HTTP port the whole time and counts what the server acknowledged;
// afterwards every acknowledged row must be there.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

const realCHProject = "qs141ch"
const realCHOld = "clickhouse/clickhouse-server:26.8.65.19" // the vendor image of the old install (same server version as the target)

type realCHWriter struct {
	mu      sync.Mutex
	acked   atomic.Int64
	gaps    []time.Duration
	stop    chan struct{}
	done    chan struct{}
	maxGap  time.Duration
	lastErr string
}

func chHTTP(query, body string) (string, error) {
	req, _ := http.NewRequest("POST", "http://127.0.0.1:58123/?query="+url.QueryEscape(query), strings.NewReader(body))
	req.Header.Set("X-ClickHouse-User", "default")
	req.Header.Set("X-ClickHouse-Key", "chpw")
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("http %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return strings.TrimSpace(string(b)), nil
}

func startRealCHWriter() *realCHWriter {
	w := &realCHWriter{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		var gapStart time.Time
		n := int64(0)
		for {
			select {
			case <-w.stop:
				return
			default:
			}
			n++
			if _, err := chHTTP("INSERT INTO qs_events(n) FORMAT TSV", fmt.Sprintf("%d\n", n)); err != nil {
				w.mu.Lock()
				w.lastErr = err.Error()
				w.mu.Unlock()
				n-- // not acknowledged: the same number is retried
				if gapStart.IsZero() {
					gapStart = time.Now()
				}
				time.Sleep(100 * time.Millisecond)
				continue
			}
			w.acked.Store(n)
			if !gapStart.IsZero() {
				g := time.Since(gapStart)
				w.mu.Lock()
				w.gaps = append(w.gaps, g)
				if g > w.maxGap {
					w.maxGap = g
				}
				w.mu.Unlock()
				gapStart = time.Time{}
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return w
}

func (w *realCHWriter) finish() { close(w.stop); <-w.done }

func realCHSetup(t *testing.T) (*Engine, string) {
	t.Helper()
	if os.Getenv("QS_REAL_DOCKER_CH") != "1" {
		t.Skip("QS_REAL_DOCKER_CH=1 is not set (real docker, never on the Mac)")
	}
	dir := t.TempDir()
	repo, _ := filepath.Abs("../../../..")
	if err := os.MkdirAll(filepath.Join(dir, "pipeline", "clickhouse"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"users.xml", "memory.xml", "qs-start.sh", "storage.local.xml", "s3-auth.none.xml", "system-logs.xml", "init.sql"} {
		b, err := os.ReadFile(filepath.Join(repo, "pipeline", "clickhouse", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pipeline", "clickhouse", f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	compose := `services:
  metadata-db:
    restart: unless-stopped
    image: postgres:16.16-alpine3.24
    container_name: ${COMPOSE_PROJECT_NAME:-qubesight}_metadata_db
    environment:
      POSTGRES_USER: qubesight_admin
      POSTGRES_PASSWORD: adminpw
      POSTGRES_DB: qubesight_metadata
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U qubesight_admin -d qubesight_metadata"]
      interval: 3s
      timeout: 3s
      retries: 20
  clickhouse:
    restart: unless-stopped
    image: ` + realCHOld + `
    container_name: ${COMPOSE_PROJECT_NAME:-qubesight}_clickhouse
    entrypoint: ["/bin/bash", "/usr/local/bin/qs-clickhouse-start.sh"]
    ports:
      - "127.0.0.1:58123:8123"
    environment:
      CLICKHOUSE_USER: "default"
      CLICKHOUSE_PASSWORD: "chpw"
      QS_CLICKHOUSE_MEMORY_LIMIT: "3G"
      MINIO_ACCESS_KEY: "x"
      MINIO_SECRET_KEY: "x"
    ulimits:
      nofile: {soft: 262144, hard: 262144}
    volumes:
      - chdata:/var/lib/clickhouse
      - ./pipeline/clickhouse/storage.local.xml:/etc/clickhouse-server/config.d/storage.xml:ro
      - ./pipeline/clickhouse/memory.xml:/etc/clickhouse-server/config.d/memory.xml:ro
      - ./pipeline/clickhouse/qs-start.sh:/usr/local/bin/qs-clickhouse-start.sh:ro
      - ./pipeline/clickhouse/s3-auth.none.xml:/etc/clickhouse-server/config.d/s3-auth.xml:ro
      - ./pipeline/clickhouse/system-logs.xml:/etc/clickhouse-server/config.d/system-logs.xml:ro
      - ./pipeline/clickhouse/users.xml:/etc/clickhouse-server/users.d/tuning.xml:ro
    healthcheck:
      test: ["CMD-SHELL", "clickhouse-client --password \"$$CLICKHOUSE_PASSWORD\" --query \"SELECT 1\""]
      interval: 5s
      timeout: 3s
      retries: 24
      start_period: 15s
volumes:
  chdata:
`
	if err := os.WriteFile(filepath.Join(dir, infraComposeFile), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("COMPOSE_PROJECT_NAME="+realCHProject+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cli := &CLI{R: ExecRunner{}, Project: realCHProject, StackDir: dir}
	down := func() {
		_ = exec.Command("docker", "compose", "--project-name", realCHProject, "--project-directory", dir, "--env-file", filepath.Join(dir, ".env"), "down", "-v").Run()
	}
	down()
	t.Cleanup(down)
	realDocker(t, "compose", "--project-name", realCHProject, "--project-directory", dir, "--env-file", filepath.Join(dir, ".env"), "up", "-d", "--wait")
	psql := func(sqlText string) {
		realDocker(t, "exec", realCHProject+"_metadata_db", "psql", "-U", "qubesight_admin", "-d", "qubesight_metadata", "-v", "ON_ERROR_STOP=1", "-At", "-c", sqlText)
	}
	psql("CREATE TABLE system_settings(key text PRIMARY KEY, value jsonb, updated_at timestamptz)")
	if _, err := chHTTP("CREATE TABLE qs_events(n UInt64, at DateTime64(3) DEFAULT now64(3)) ENGINE = MergeTree ORDER BY n", ""); err != nil {
		t.Fatal(err)
	}
	// some bulk so the data directory is not empty (rows with n >= 2^40 are the bulk, the writer's rows are below)
	if _, err := chHTTP("INSERT INTO qs_events(n) SELECT 1099511627776 + number FROM numbers(2000000)", ""); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(context.Background(), Config{StackDir: dir, Project: realCHProject, PGUser: "qubesight_admin", PGDatabase: "qubesight_metadata"}, st, cli, nil, nil)
	eng.drivers = []infraDriver{&chDriver{eng}}
	return eng, dir
}

func realCHRecord(t *testing.T, eng *Engine) {
	t.Helper()
	id, layers := archiveID(t, infraupg.ClickHouseTargetRef)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	eng.Trust = patch.NewTrustStore(patch.TrustedKey{Name: "test", Key: pub})
	rec := ownimages.Record{Schema: ownimages.Schema, Release: "2.0.141", Arch: "amd64", Images: []ownimages.Image{{Ref: infraupg.ClickHouseTargetRef, ID: id, Layers: layers}}}
	raw, err := rec.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := ownimages.Sign(priv, raw)
	if err := ownimages.Save(filepath.Join(eng.Cfg.StackDir, ownimages.ReleaseDir), raw, sig); err != nil {
		t.Fatal(err)
	}
}

func realCHReq(t *testing.T, dir string) InfraRequest {
	t.Helper()
	cf := map[string]string{}
	for _, n := range []string{"users.xml", "memory.xml"} {
		b, err := os.ReadFile(filepath.Join(dir, "pipeline", "clickhouse", n))
		if err != nil {
			t.Fatal(err)
		}
		cf[n] = string(b)
	}
	return InfraRequest{Services: []string{"clickhouse"}, Confirm: []string{"clickhouse:single_node"}, Operator: "real-test", ConfigFiles: cf}
}

func realCHStart(t *testing.T, eng *Engine, req InfraRequest) (*InfraRun, time.Duration) {
	t.Helper()
	t0 := time.Now()
	v, err := eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Missing) > 0 {
		t.Fatalf("the preview asks for more confirmations: %v", v.Missing)
	}
	req.PlanHash = v.Hash
	if _, err := eng.InfraStart(context.Background(), req); err != nil {
		t.Fatalf("start: %v", err)
	}
	for end := time.Now().Add(6 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if r := eng.loadInfraRun(); r != nil && r.Terminal() {
			return r, time.Since(t0)
		}
	}
	t.Fatal("the infrastructure run did not finish in 6 minutes")
	return nil, 0
}

func realCHFacts(t *testing.T) (version, bulk, writer string) {
	t.Helper()
	var err error
	if version, err = chHTTP("SELECT version()", ""); err != nil {
		t.Fatal(err)
	}
	if bulk, err = chHTTP("SELECT count() FROM qs_events WHERE n >= 1099511627776", ""); err != nil {
		t.Fatal(err)
	}
	if writer, err = chHTTP("SELECT concat(toString(count()), '|', toString(max(n))) FROM qs_events WHERE n < 1099511627776", ""); err != nil {
		t.Fatal(err)
	}
	return
}

func TestRealClickHouseRefreshToTheDerivedImageUnderLoadThenNothingToDo(t *testing.T) {
	eng, dir := realCHSetup(t)
	realCHRecord(t, eng)
	v0, bulk0, _ := realCHFacts(t)
	id0 := realDocker(t, "inspect", "-f", "{{.Id}}", realCHProject+"_clickhouse")
	w := startRealCHWriter()
	time.Sleep(3 * time.Second)
	// the preview of a same-version refresh must not ask for the "no way back" confirmation
	pv, err := eng.InfraPreview(context.Background(), InfraRequest{Services: []string{"clickhouse"}, Operator: "real-test", ConfigFiles: realCHReq(t, dir).ConfigFiles})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("preview of the refresh: missing=%v", pv.Missing)
	for _, m := range pv.Missing {
		if strings.Contains(m, "no_rollback") {
			t.Fatalf("a refresh must not ask for the no-way-back confirmation: %v", pv.Missing)
		}
	}
	run, took := realCHStart(t, eng, realCHReq(t, dir))
	time.Sleep(3 * time.Second)
	w.finish()
	t.Logf("run state=%s total=%s outage=%ds", run.State, took, run.OutageSec)
	for _, s := range run.Steps {
		t.Logf("  step %-10s %-8s at %s %s", s.Key, s.State, s.At, s.Detail)
	}
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	v1, bulk1, got := realCHFacts(t)
	img := realDocker(t, "inspect", "-f", "{{.Config.Image}}", realCHProject+"_clickhouse")
	t.Logf("version %s -> %s; image now %s; bulk rows %s -> %s", v0, v1, img, bulk0, bulk1)
	t.Logf("writer acknowledged=%d, rows in the table (count|max)=%s, gaps=%v (longest %s), last error: %s", w.acked.Load(), got, w.gaps, w.maxGap, w.lastErr)
	if v0 != v1 || bulk0 != bulk1 || img != infraupg.ClickHouseTargetRef {
		t.Fatalf("version, bulk data or image are not as expected")
	}
	if got != fmt.Sprintf("%d|%d", w.acked.Load(), w.acked.Load()) {
		t.Fatalf("acknowledged writes and rows differ: acked=%d table=%s", w.acked.Load(), got)
	}
	b, _ := os.ReadFile(filepath.Join(dir, infraComposeFile))
	if !strings.Contains(string(b), "image: "+infraupg.ClickHouseTargetRef) {
		t.Fatalf("compose file does not name the new image:\n%s", b)
	}
	// (e) the same step a second time: nothing to do, no confirmation, the container is not touched
	id1 := realDocker(t, "inspect", "-f", "{{.Id}}", realCHProject+"_clickhouse")
	req := realCHReq(t, dir)
	req.Confirm = nil
	v2, err := eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v2.Overview, infraupg.SvcClickHouse)
	t.Logf("second run preview: ok=%v behind=%v missing=%v running=%q image=%q", v2.OK, row.Behind, v2.Missing, row.Running, row.Image)
	if row.Behind || len(v2.Missing) != 0 {
		t.Fatalf("the second run must find nothing to do and ask for nothing: %+v", v2)
	}
	if _, err := eng.InfraStart(context.Background(), InfraRequest{Services: []string{"clickhouse"}, Operator: "real-test", PlanHash: v2.Hash, ConfigFiles: req.ConfigFiles}); err == nil {
		t.Logf("start of the second run was accepted; checking that nothing changed")
		time.Sleep(5 * time.Second)
	} else {
		t.Logf("start of the second run refused: %v", err)
	}
	if id2 := realDocker(t, "inspect", "-f", "{{.Id}}", realCHProject+"_clickhouse"); id2 != id1 || id1 == id0 {
		t.Fatalf("container ids: before the first run %s, after it %s, after the second run %s (the second run must not touch the container)", id0, id1, id2)
	}
}

func TestRealClickHouseGateFailureRollsBackToTheOldImage(t *testing.T) {
	eng, dir := realCHSetup(t)
	// the "new" image of this run does not come up: the derived image whose own entrypoint script exits (the compose service starts it through the start wrapper). The good one is put back under its name afterwards.
	realDocker(t, "tag", infraupg.ClickHouseTargetRef, infraupg.ClickHouseTargetRef+"-good")
	t.Cleanup(func() {
		_ = exec.Command("docker", "tag", infraupg.ClickHouseTargetRef+"-good", infraupg.ClickHouseTargetRef).Run()
	})
	bd := t.TempDir()
	if err := os.WriteFile(filepath.Join(bd, "Containerfile"), []byte("FROM "+infraupg.ClickHouseTargetRef+"-good\nRUN printf '#!/bin/sh\\nexit 3\\n' > /entrypoint.sh && chmod +x /entrypoint.sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	realDocker(t, "build", "-q", "-t", infraupg.ClickHouseTargetRef, "-f", filepath.Join(bd, "Containerfile"), bd)
	realCHRecord(t, eng)
	v0, bulk0, _ := realCHFacts(t)
	w := startRealCHWriter()
	time.Sleep(3 * time.Second)
	infraAnswerWait = 20 * time.Second // the new container exits at once: do not wait the full time for the proof
	run, took := realCHStart(t, eng, realCHReq(t, dir))
	time.Sleep(3 * time.Second)
	w.finish()
	t.Logf("run state=%s total=%s err=%s", run.State, took, run.ErrorEN)
	if run.State != "rolled_back" {
		t.Fatalf("expected rolled_back, got %s (%s)", run.State, run.ErrorEN)
	}
	v1, bulk1, got := realCHFacts(t)
	img := realDocker(t, "inspect", "-f", "{{.Config.Image}}", realCHProject+"_clickhouse")
	t.Logf("image now: %s; version %s -> %s; bulk rows %s -> %s; writer acked=%d table=%s gaps=%v (longest %s)", img, v0, v1, bulk0, bulk1, w.acked.Load(), got, w.gaps, w.maxGap)
	if img != realCHOld || v0 != v1 || bulk0 != bulk1 {
		t.Fatalf("the old image must run again on the same data")
	}
	b, _ := os.ReadFile(filepath.Join(dir, infraComposeFile))
	if !strings.Contains(string(b), "image: "+realCHOld) {
		t.Fatalf("the old compose line must be back:\n%s", b)
	}
	if got != fmt.Sprintf("%d|%d", w.acked.Load(), w.acked.Load()) {
		t.Fatalf("acknowledged writes and rows differ: acked=%d table=%s", w.acked.Load(), got)
	}
}
