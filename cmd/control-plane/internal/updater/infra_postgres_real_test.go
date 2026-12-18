// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

// The PostgreSQL step against a REAL Docker daemon and a REAL PostgreSQL (docs/testing/2.0.141/aws-cve/). Not part of the normal suite: it needs docker, docker compose, the
// derived image under infraupg.MetadataDBTargetRef on the host and the vendor image of the old install. Enable with QS_REAL_DOCKER_PG=1 (never on the Mac).
//
//	QS_REAL_DOCKER_PG=1 QS_REAL_OLD_IMAGE=postgres:16.16-alpine3.24 go test ./internal/updater -run TestRealPostgres -v -count=1
//
// A writer goroutine inserts numbered rows through the published port the whole time and counts what the server acknowledged; after the run every acknowledged row must be there,
// and the gaps in the writer's service (the time the database did not answer) are logged in seconds.

import (
	"archive/tar"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
	"github.com/qubesight/control-plane/internal/patch"
)

const realPGProject = "qs141pg"

func realDocker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// archiveID is the configuration digest of the image as `docker save` writes it (what make-own-images.sh records).
func archiveID(t *testing.T, ref string) (string, []string) {
	t.Helper()
	cmd := exec.Command("docker", "save", ref)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var man []struct{ Config string }
	tr := tar.NewReader(out)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Name == "manifest.json" {
			b, _ := io.ReadAll(tr)
			if json.Unmarshal(b, &man) != nil {
				t.Fatal("manifest.json of the archive")
			}
		}
	}
	_, _ = io.Copy(io.Discard, out)
	_ = cmd.Wait()
	if len(man) != 1 {
		t.Fatalf("the archive of %s holds %d images", ref, len(man))
	}
	id := "sha256:" + strings.TrimSuffix(path.Base(man[0].Config), ".json")
	var layers []string
	if err := json.Unmarshal([]byte(realDocker(t, "image", "inspect", "-f", "{{json .RootFS.Layers}}", ref)), &layers); err != nil {
		t.Fatal(err)
	}
	return id, layers
}

type realWriter struct {
	mu      sync.Mutex
	acked   atomic.Int64
	gaps    []time.Duration
	stop    chan struct{}
	done    chan struct{}
	maxGap  time.Duration
	lastErr string
}

func startRealWriter(t *testing.T) *realWriter {
	w := &realWriter{stop: make(chan struct{}), done: make(chan struct{})}
	dsn := "host=127.0.0.1 port=55432 user=qubesight_app password=apppw dbname=qubesight_metadata sslmode=disable connect_timeout=2"
	go func() {
		defer close(w.done)
		var db *sql.DB
		var gapStart time.Time
		n := int64(0)
		for {
			select {
			case <-w.stop:
				if db != nil {
					db.Close()
				}
				return
			default:
			}
			if db == nil {
				d, err := sql.Open("postgres", dsn)
				if err == nil {
					d.SetMaxOpenConns(1)
					if err = d.Ping(); err == nil {
						db = d
					} else {
						d.Close()
					}
				}
				if db == nil {
					if gapStart.IsZero() {
						gapStart = time.Now()
					}
					time.Sleep(100 * time.Millisecond)
					continue
				}
			}
			n++
			if _, err := db.Exec("INSERT INTO events(n) VALUES ($1)", n); err != nil {
				w.mu.Lock()
				w.lastErr = err.Error()
				w.mu.Unlock()
				n-- // not acknowledged: the same number is retried
				db.Close()
				db = nil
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

func (w *realWriter) finish() { close(w.stop); <-w.done }

func realPGSetup(t *testing.T, oldImage string) (*Engine, string) {
	t.Helper()
	if os.Getenv("QS_REAL_DOCKER_PG") != "1" {
		t.Skip("QS_REAL_DOCKER_PG=1 is not set (real docker, never on the Mac)")
	}
	dir := t.TempDir()
	compose := `services:
  metadata-db:
    restart: unless-stopped
    image: ` + oldImage + `
    container_name: ${COMPOSE_PROJECT_NAME:-qubesight}_metadata_db
    environment:
      POSTGRES_USER: qubesight_admin
      POSTGRES_PASSWORD: adminpw
      POSTGRES_DB: qubesight_metadata
    ports:
      - "127.0.0.1:55432:5432"
    volumes:
      - metadata_pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U qubesight_admin -d qubesight_metadata"]
      interval: 3s
      timeout: 3s
      retries: 20
volumes:
  metadata_pgdata:
`
	if err := os.WriteFile(filepath.Join(dir, infraComposeFile), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("COMPOSE_PROJECT_NAME="+realPGProject+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cli := &CLI{R: ExecRunner{}, Project: realPGProject, StackDir: dir}
	t.Cleanup(func() {
		_ = exec.Command("docker", "compose", "--project-name", realPGProject, "--project-directory", dir, "--env-file", filepath.Join(dir, ".env"), "down", "-v").Run()
	})
	realDocker(t, "compose", "--project-name", realPGProject, "--project-directory", dir, "--env-file", filepath.Join(dir, ".env"), "up", "-d", "--wait")
	psql := func(sqlText string) {
		realDocker(t, "exec", realPGProject+"_metadata_db", "psql", "-U", "qubesight_admin", "-d", "qubesight_metadata", "-v", "ON_ERROR_STOP=1", "-At", "-c", sqlText)
	}
	psql("CREATE ROLE qubesight_app LOGIN PASSWORD 'apppw'")
	psql("CREATE TABLE events(n bigint PRIMARY KEY, at timestamptz DEFAULT now())")
	psql("GRANT ALL ON events TO qubesight_app")
	psql("INSERT INTO events(n) SELECT -g FROM generate_series(1, 50000) g") // some bulk so the data directory is not empty
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(context.Background(), Config{StackDir: dir, Project: realPGProject}, st, cli, nil, nil)
	eng.drivers = []infraDriver{&postgresDriver{eng}}
	return eng, dir
}

func realPGRecord(t *testing.T, eng *Engine, ref string) {
	t.Helper()
	id, layers := archiveID(t, ref)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	eng.Trust = patch.NewTrustStore(patch.TrustedKey{Name: "test", Key: pub})
	rec := ownimages.Record{Schema: ownimages.Schema, Release: "2.0.141", Arch: "amd64", Images: []ownimages.Image{{Ref: infraupg.MetadataDBTargetRef, ID: id, Layers: layers}}}
	raw, err := rec.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := ownimages.Sign(priv, raw)
	if err := ownimages.Save(filepath.Join(eng.Cfg.StackDir, ownimages.ReleaseDir), raw, sig); err != nil {
		t.Fatal(err)
	}
}

func realFacts(t *testing.T) (sysid, timeline, count string) {
	t.Helper()
	out := realDocker(t, "exec", realPGProject+"_metadata_db", "psql", "-U", "qubesight_admin", "-d", "qubesight_metadata", "-At", "-F", "|", "-c",
		"SELECT (SELECT system_identifier FROM pg_control_system()), (SELECT timeline_id FROM pg_control_checkpoint()), (SELECT count(*) FROM events WHERE n < 0)")
	f := strings.Split(out, "|")
	return f[0], f[1], f[2]
}

func runReal(t *testing.T, eng *Engine) (*InfraRun, time.Duration) {
	t.Helper()
	t0 := time.Now()
	req := InfraRequest{Services: []string{"postgres"}, Operator: "real-test"}
	v, err := eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	req.PlanHash = v.Hash
	if _, err := eng.InfraStart(context.Background(), req); err != nil {
		t.Fatalf("start: %v", err)
	}
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if r := eng.loadInfraRun(); r != nil && r.Terminal() {
			return r, time.Since(t0)
		}
	}
	t.Fatal("the infrastructure run did not finish in 4 minutes")
	return nil, 0
}

func TestRealPostgresStepMovesTheDatabaseToTheDerivedImageUnderLoad(t *testing.T) {
	old := os.Getenv("QS_REAL_OLD_IMAGE")
	if old == "" {
		old = "postgres:16.16-alpine3.24"
	}
	eng, dir := realPGSetup(t, old)
	realPGRecord(t, eng, infraupg.MetadataDBTargetRef)
	sys0, tl0, bulk0 := realFacts(t)
	w := startRealWriter(t)
	time.Sleep(3 * time.Second)
	run, took := runReal(t, eng)
	time.Sleep(3 * time.Second)
	w.finish()
	t.Logf("run state=%s total=%s", run.State, took)
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	sys1, tl1, bulk1 := realFacts(t)
	img := realDocker(t, "inspect", "-f", "{{.Config.Image}}", realPGProject+"_metadata_db")
	got := realDocker(t, "exec", realPGProject+"_metadata_db", "psql", "-U", "qubesight_admin", "-d", "qubesight_metadata", "-At", "-c", "SELECT count(*), coalesce(max(n),0) FROM events WHERE n > 0")
	t.Logf("image now: %s; system identifier %s -> %s; timeline %s -> %s; bulk rows %s -> %s", img, sys0, sys1, tl0, tl1, bulk0, bulk1)
	t.Logf("writer acknowledged=%d, rows in the table (count|max)=%s, gaps=%v (longest %s), last error: %s", w.acked.Load(), got, w.gaps, w.maxGap, w.lastErr)
	if img != infraupg.MetadataDBTargetRef || sys0 != sys1 || tl0 != tl1 || bulk0 != bulk1 {
		t.Fatalf("image/identity/data changed unexpectedly")
	}
	if got != fmt.Sprintf("%d|%d", w.acked.Load(), w.acked.Load()) {
		t.Fatalf("acknowledged writes and rows differ: acked=%d table=%s", w.acked.Load(), got)
	}
	b, _ := os.ReadFile(filepath.Join(dir, infraComposeFile))
	if !strings.Contains(string(b), "image: "+infraupg.MetadataDBTargetRef) {
		t.Fatalf("compose file does not name the new image:\n%s", b)
	}
	if j, ok := eng.loadPGJournal(); !ok || j.Phase != pgPhaseDone {
		t.Fatalf("journal: %+v", j)
	}
}

func TestRealPostgresGateFailureRollsBackToTheOldImage(t *testing.T) {
	old := os.Getenv("QS_REAL_OLD_IMAGE")
	if old == "" {
		old = "postgres:16.16-alpine3.24"
	}
	eng, dir := realPGSetup(t, old)
	// the "new" image of this run does not come up: the derived image with an entrypoint that exits. The good one is put back under its name afterwards.
	realDocker(t, "tag", infraupg.MetadataDBTargetRef, infraupg.MetadataDBTargetRef+"-good")
	t.Cleanup(func() {
		_ = exec.Command("docker", "tag", infraupg.MetadataDBTargetRef+"-good", infraupg.MetadataDBTargetRef).Run()
	})
	bd := t.TempDir()
	if err := os.WriteFile(filepath.Join(bd, "Containerfile"), []byte("FROM "+infraupg.MetadataDBTargetRef+"-good\nENTRYPOINT [\"sh\",\"-c\",\"exit 3\"]\nCMD []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	realDocker(t, "build", "-q", "-t", infraupg.MetadataDBTargetRef, "-f", filepath.Join(bd, "Containerfile"), bd)
	realPGRecord(t, eng, infraupg.MetadataDBTargetRef)
	sys0, tl0, bulk0 := realFacts(t)
	w := startRealWriter(t)
	time.Sleep(3 * time.Second)
	infraPostgresWait = 10 * time.Second // the new container exits at once: do not wait the full three minutes for the proof
	run, took := runReal(t, eng)
	time.Sleep(3 * time.Second)
	w.finish()
	t.Logf("run state=%s total=%s err=%s", run.State, took, run.ErrorEN)
	if run.State != "rolled_back" {
		t.Fatalf("expected rolled_back, got %s (%s)", run.State, run.ErrorEN)
	}
	sys1, tl1, bulk1 := realFacts(t)
	img := realDocker(t, "inspect", "-f", "{{.Config.Image}}", realPGProject+"_metadata_db")
	got := realDocker(t, "exec", realPGProject+"_metadata_db", "psql", "-U", "qubesight_admin", "-d", "qubesight_metadata", "-At", "-c", "SELECT count(*), coalesce(max(n),0) FROM events WHERE n > 0")
	t.Logf("image now: %s; identity %s|%s -> %s|%s; bulk rows %s -> %s; writer acked=%d table=%s gaps=%v (longest %s)", img, sys0, tl0, sys1, tl1, bulk0, bulk1, w.acked.Load(), got, w.gaps, w.maxGap)
	if img != old || sys0 != sys1 || tl0 != tl1 || bulk0 != bulk1 {
		t.Fatalf("the old image must run again on the same data")
	}
	b, _ := os.ReadFile(filepath.Join(dir, infraComposeFile))
	if !strings.Contains(string(b), "image: "+old) {
		t.Fatalf("the old compose line must be back:\n%s", b)
	}
	if got != fmt.Sprintf("%d|%d", w.acked.Load(), w.acked.Load()) {
		t.Fatalf("acknowledged writes and rows differ: acked=%d table=%s", w.acked.Load(), got)
	}
}
