// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// The local MinIO step of a single server. The "daemon" is the fake one with a MinIO service: its data directory is a real directory, so the copy of
// .minio.sys, the files and the journal can be compared byte for byte; a power cut is a panic at a chosen point of the host work (the process is gone, the
// journal and the files stay as they are), followed by a new Engine on the same state directory, whose start runs the recovery.

const mnOldRef = "qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1"

type mnCrash struct{ at string }

type mnSim struct {
	*fakeDocker
	stack, data string
	smu         sync.Mutex
	counts      map[string]int
	crashAt     string
	crashNth    int
	failStop    bool
	failConfig  int // fail the Nth ConfigCheck (1 = the check of the prepare step, 2 = the one after the definition is written)
	seen        []string
	ops         []string
	newID       string
	oldID       string
}

func (s *mnSim) op(f string, a ...any) {
	s.smu.Lock()
	s.ops = append(s.ops, fmt.Sprintf(f, a...))
	s.smu.Unlock()
}

func (s *mnSim) opsList() []string {
	s.smu.Lock()
	defer s.smu.Unlock()
	return append([]string(nil), s.ops...)
}

// hit counts a named point of the host work and "cuts the power" there when the test asked for it.
func (s *mnSim) hit(name string) int {
	s.smu.Lock()
	s.counts[name]++
	n, at, nth := s.counts[name], s.crashAt, s.crashNth
	s.smu.Unlock()
	if at == name && (nth == 0 || nth == n) {
		panic(mnCrash{name})
	}
	return n
}

func (s *mnSim) isMinio(id string) bool {
	s.fakeDocker.mu.Lock()
	defer s.fakeDocker.mu.Unlock()
	c := s.fakeDocker.find(id)
	return c != nil && c.service == "minio"
}

func (s *mnSim) InspectContainer(ctx context.Context, id string) (ContainerInfo, error) {
	info, err := s.fakeDocker.InspectContainer(ctx, id)
	if err == nil && s.isMinio(id) {
		info.Mounts = []MountInfo{{Source: s.data, Destination: "/data", Type: "bind"}}
	}
	return info, err
}

func (s *mnSim) Stop(ctx context.Context, id string, grace time.Duration) error {
	s.hit("stop:before")
	if s.isMinio(id) {
		if s.failStop {
			return errors.New("docker stop: timeout")
		}
		s.op("stop minio")
	}
	err := s.fakeDocker.Stop(ctx, id, grace)
	s.hit("stop:after")
	return err
}

func (s *mnSim) ConfigCheck(ctx context.Context, env map[string]string) error {
	n := s.hit("configcheck")
	if s.failConfig == n {
		return errors.New("compose config: invalid")
	}
	return s.fakeDocker.ConfigCheck(ctx, env)
}

func (s *mnSim) Replicas(ctx context.Context, service string) ([]Replica, error) {
	if service == "minio" {
		s.hit("poll")
	}
	return s.fakeDocker.Replicas(ctx, service)
}

func (s *mnSim) Recreate(ctx context.Context, service string, env map[string]string) error {
	if service != "minio" {
		return s.fakeDocker.Recreate(ctx, service, env)
	}
	s.hit("recreate:before")
	ref := env["MINIO_IMAGE"]
	compose, _ := os.ReadFile(filepath.Join(s.stack, infraComposeFile))
	s.fakeDocker.mu.Lock()
	id, err := s.fakeDocker.resolve(ref)
	if err != nil {
		s.fakeDocker.mu.Unlock()
		return err
	}
	var keep []*fc
	for _, c := range s.fakeDocker.cs {
		if c.service != "minio" {
			keep = append(keep, c)
		}
	}
	s.fakeDocker.cs = keep
	s.fakeDocker.add("minio", ref, id, "", "starting")
	s.fakeDocker.mu.Unlock()
	s.smu.Lock()
	s.seen = append(s.seen, string(compose))
	s.smu.Unlock()
	s.op("recreate minio %s", ref)
	if id == s.newID { // the new process opens the data directory and migrates .minio.sys
		_ = os.WriteFile(filepath.Join(s.data, ".minio.sys", "format.json"), []byte("new-format"), 0o644)
		_ = os.WriteFile(filepath.Join(s.data, ".minio.sys", "new-only.json"), []byte("{}"), 0o644)
	}
	s.hit("recreate:after")
	return nil
}

type mnHarness struct {
	t       *testing.T
	sim     *mnSim
	eng     *Engine
	st      *Store
	cancel  context.CancelFunc
	release string
	oldComp string
	oldEnv  string
	state   string
}

func mnRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func copyTreeGo(src, dst string) error {
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		t := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(t, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(t, b, fi.Mode().Perm())
	})
}

func newMinioHarness(t *testing.T) *mnHarness {
	t.Helper()
	oldPoll, oldHealth, oldGrace, oldHand, oldLease, oldMPoll := infraPoll, infraMinioHealthWait, infraMinioStopGrace, minioHandoffWait, minioVerdictLease, minioPoll
	infraPoll, infraMinioHealthWait, infraMinioStopGrace, minioHandoffWait, minioVerdictLease, minioPoll = time.Millisecond, 3*time.Second, time.Second, 5*time.Second, time.Minute, 2*time.Millisecond
	t.Cleanup(func() {
		infraPoll, infraMinioHealthWait, infraMinioStopGrace, minioHandoffWait, minioVerdictLease, minioPoll = oldPoll, oldHealth, oldGrace, oldHand, oldLease, oldMPoll
	})
	root := t.TempDir()
	stack := filepath.Join(root, "stack")
	data := filepath.Join(root, "srv", "minio_data")
	for _, d := range []string{stack, filepath.Join(data, ".minio.sys", "config"), filepath.Join(data, "qubesight-logs", "2026-12-01")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	must := func(p, c string) {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(filepath.Join(data, ".minio.sys", "format.json"), "old-format")
	must(filepath.Join(data, ".minio.sys", "config", "config.json"), "{\"cfg\":1}")
	must(filepath.Join(data, "qubesight-logs", "2026-12-01", "xl.meta"), "object-data-must-never-change")
	oldComp := mnRead(t, "../infraupg/testdata/docker-compose.v2.0.140.yml")
	release := mnRead(t, "../../../../docker-compose.yml")
	oldEnv := "MINIO_ROOT_PASSWORD=secret\nMINIO_S3_PORT=9000\n"
	must(filepath.Join(stack, infraComposeFile), oldComp)
	must(filepath.Join(stack, ".env"), oldEnv)

	fd := newFakeDocker(t)
	s := &mnSim{fakeDocker: fd, stack: stack, data: data, counts: map[string]int{}, oldID: fakeID("minio-qs1"), newID: fakeID("minio-qs4")}
	fd.images[mnOldRef] = s.oldID
	fd.known[s.oldID] = true
	fd.images[infraupg.MinIOTargetRef] = s.newID
	fd.known[s.newID] = true
	fd.add("minio", mnOldRef, s.oldID, "", "healthy")
	h := &mnHarness{t: t, sim: s, release: release, oldComp: oldComp, oldEnv: oldEnv, state: filepath.Join(root, "state")}
	st, err := OpenStore(h.state)
	if err != nil {
		t.Fatal(err)
	}
	h.st = st
	h.start()
	t.Cleanup(func() {
		h.cancel()
		for i := 0; i < 300; i++ { // let the suite goroutine finish its last write before the state directory is removed
			if r := h.eng.loadInfraRun(); r == nil || r.Terminal() {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
	})
	return h
}

// start (re)creates the engine on the same state directory: a process start.
func (h *mnHarness) start() {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	// the hooks are set before the engine's start-up recovery goroutine starts (it reads minioCopy)
	h.eng = newEngine(ctx, Config{StackDir: h.sim.stack}, h.st, h.sim, nil, nil, func(e *Engine) {
		e.drivers = []infraDriver{&minioDriver{e}}
		e.minioCopy = func(ctx context.Context, src, dst string) error {
			h.sim.hit("copy:before")
			if err := copyTreeGo(src, dst); err != nil {
				return err
			}
			h.sim.hit("copy:after")
			return nil
		}
	})
}

func (h *mnHarness) req() InfraRequest {
	return InfraRequest{Services: []string{"minio"}, Operator: "tester", ConfigFiles: map[string]string{infraComposeFile: h.release}}
}

func (h *mnHarness) preview() InfraPreviewView {
	h.t.Helper()
	v, err := h.eng.InfraPreview(context.Background(), h.req())
	if err != nil {
		h.t.Fatal(err)
	}
	return v
}

func (h *mnHarness) begin() {
	h.t.Helper()
	v := h.preview()
	req := h.req()
	req.PlanHash = v.Hash
	if _, err := h.eng.InfraStart(context.Background(), req); err != nil {
		h.t.Fatalf("start: %v", err)
	}
}

func (h *mnHarness) journal() infraupg.MinioJournal {
	j, _ := h.eng.loadMinioJournal()
	return j
}

func (h *mnHarness) waitPhase(want ...infraupg.MinioPhase) infraupg.MinioJournal {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j := h.journal()
		for _, w := range want {
			if j.Phase == w {
				return j
			}
		}
		time.Sleep(3 * time.Millisecond)
	}
	h.t.Fatalf("journal did not reach %v: %+v", want, h.journal())
	return infraupg.MinioJournal{}
}

func (h *mnHarness) file(rel string) string { return mnRead(h.t, filepath.Join(h.sim.stack, rel)) }
func (h *mnHarness) dataFile(rel string) string {
	return mnRead(h.t, filepath.Join(h.sim.data, rel))
}

func (h *mnHarness) running() (Replica, bool) {
	reps, _ := h.sim.fakeDocker.Replicas(context.Background(), "minio")
	if len(reps) == 0 {
		return Replica{}, false
	}
	return reps[0], true
}

// untouched: compose, .env and .minio.sys are as they were and the old image runs.
func (h *mnHarness) assertUntouched(why string) {
	h.t.Helper()
	if h.file(infraComposeFile) != h.oldComp || h.file(".env") != h.oldEnv {
		h.t.Fatalf("%s: compose/.env are not byte-identical to the old ones", why)
	}
	if h.dataFile(".minio.sys/format.json") != "old-format" {
		h.t.Fatalf("%s: .minio.sys was changed", why)
	}
	if _, err := os.Stat(filepath.Join(h.sim.data, ".minio.sys", "new-only.json")); err == nil {
		h.t.Fatalf("%s: a file of the new process is in .minio.sys", why)
	}
	if h.dataFile("qubesight-logs/2026-12-01/xl.meta") != "object-data-must-never-change" {
		h.t.Fatalf("%s: object data changed", why)
	}
	r, ok := h.running()
	if !ok || !r.Running() || r.ImageID != h.sim.oldID {
		h.t.Fatalf("%s: the old image must run, got %+v", why, r)
	}
}

func (h *mnHarness) snapshots() []string {
	m, _ := filepath.Glob(h.sim.data + ".minio-sys-before-*")
	return m
}

// ---- the probe ----

func TestMinioProbe_LegacyInstallIsBehindAndRunnable(t *testing.T) {
	h := newMinioHarness(t)
	v := h.preview()
	row := rowOf(t, v.Overview, infraupg.SvcMinIO)
	if !row.Behind || row.Running != "RELEASE.2025-10-15 qs1" || row.Target != infraupg.MinIOTargetLabel || !row.Runnable || row.Image != "present" || len(row.Confirm) != 0 || !v.OK || len(row.Notes) == 0 {
		t.Fatalf("row: %+v ok=%v", row, v.OK)
	}
	if !v.Notice.Active {
		t.Fatal("the standing notice must count the local MinIO")
	}
}

func TestMinioProbe_WithoutTheLocalProfileThereIsNoStep(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.fakeDocker.mu.Lock()
	h.sim.fakeDocker.cs = nil
	h.sim.fakeDocker.mu.Unlock()
	ov, _ := h.eng.probeAll(context.Background(), h.req())
	for _, r := range ov.Rows {
		if r.ID == infraupg.SvcMinIO {
			t.Fatalf("a server without the minio profile must show no MinIO row: %+v", r)
		}
	}
}

func TestMinioProbe_CurrentIsNotBehindButAConsoleStillOnIs(t *testing.T) {
	h := newMinioHarness(t)
	rel := h.release
	if err := os.WriteFile(filepath.Join(h.sim.stack, infraComposeFile), []byte(rel), 0o644); err != nil {
		t.Fatal(err)
	}
	h.sim.fakeDocker.mu.Lock()
	h.sim.fakeDocker.cs = nil
	h.sim.fakeDocker.add("minio", infraupg.MinIOTargetRef, h.sim.newID, "", "healthy")
	h.sim.fakeDocker.mu.Unlock()
	if row := rowOf(t, h.preview().Overview, infraupg.SvcMinIO); row.Behind {
		t.Fatalf("a store on the target build with the release definition is current: %+v", row)
	}
	// the image was moved by hand but the definition still starts the Console
	if err := os.WriteFile(filepath.Join(h.sim.stack, infraComposeFile), []byte(h.oldComp), 0o644); err != nil {
		t.Fatal(err)
	}
	if row := rowOf(t, h.preview().Overview, infraupg.SvcMinIO); !row.Behind {
		t.Fatal("the Console still on in the definition is behind, even when the image is the target")
	}
}

func TestMinioProbe_Refusals(t *testing.T) {
	cases := []struct {
		name string
		code string
		mod  func(h *mnHarness)
	}{
		{"customised compose", "minio_customised", func(h *mnHarness) {
			c := strings.Replace(h.oldComp, "command: server /data --console-address \":9001\"", "command: server /data --console-address \":9001\" --address \":9005\"", 1)
			if c == h.oldComp {
				h.t.Fatal("the edit did not apply")
			}
			_ = os.WriteFile(filepath.Join(h.sim.stack, infraComposeFile), []byte(c), 0o644)
		}},
		{"image in .env is not ours", "minio_env_image", func(h *mnHarness) {
			_ = os.WriteFile(filepath.Join(h.sim.stack, ".env"), []byte(h.oldEnv+"MINIO_IMAGE=quay.io/minio/minio:RELEASE.2024-01-01\n"), 0o644)
		}},
		{"data directory not visible", "minio_data_path", func(h *mnHarness) { _ = os.RemoveAll(filepath.Join(h.sim.data, ".minio.sys")) }},
		{"no image anywhere", "minio_no_image", func(h *mnHarness) {
			h.sim.fakeDocker.mu.Lock()
			delete(h.sim.fakeDocker.images, infraupg.MinIOTargetRef)
			h.sim.fakeDocker.mu.Unlock()
		}},
		{"container not running", "minio_not_running", func(h *mnHarness) {
			r, _ := h.running()
			_ = h.sim.fakeDocker.Stop(context.Background(), r.ID, time.Second)
		}},
		{"journal open", "minio_journal_open", func(h *mnHarness) {
			j := infraupg.MinioJournal{RunID: "old", Phase: infraupg.MinioStarting}
			_ = h.eng.saveMinioJournal(&j)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newMinioHarness(t)
			c.mod(h)
			row := rowOf(t, h.preview().Overview, infraupg.SvcMinIO)
			if row.Runnable {
				t.Fatalf("must not be runnable: %+v", row)
			}
			found := false
			for _, b := range row.Blocks {
				found = found || b.Code == c.code
				if b.TR == "" || b.EN == "" {
					t.Fatalf("block %s has no text in both languages", b.Code)
				}
			}
			if !found {
				t.Fatalf("want block %s, got %+v", c.code, row.Blocks)
			}
		})
	}
}

func TestMinioProbe_FactsRefuse(t *testing.T) {
	h := newMinioHarness(t)
	for name, facts := range map[string]InfraFacts{
		"minio_busy":       {RunningJobs: []string{"backup-offsite"}},
		"minio_restore":    {RestoreRunning: true},
		"minio_cold_other": {MinioStore: "other"},
	} {
		req := h.req()
		req.Facts = facts
		v, _ := h.eng.InfraPreview(context.Background(), req)
		row := rowOf(t, v.Overview, infraupg.SvcMinIO)
		ok := false
		for _, b := range row.Blocks {
			ok = ok || b.Code == name
		}
		if row.Runnable || !ok {
			t.Fatalf("%s: %+v", name, row)
		}
	}
	// a cold-tier round is not a refusal: the control plane's hold waits for it
	req := h.req()
	req.Facts = InfraFacts{RunningJobs: []string{"cold-tier"}, MinioStore: "local"}
	v, _ := h.eng.InfraPreview(context.Background(), req)
	if row := rowOf(t, v.Overview, infraupg.SvcMinIO); !row.Runnable {
		t.Fatalf("a running cold-tier round must not refuse the step: %+v", row)
	}
}

// ---- the image ----

func mnWriteArchive(t *testing.T, dir string, sumOK bool) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "minio.tar")
	f, _ := os.Create(p)
	tw := tar.NewWriter(f)
	m, _ := json.Marshal([]map[string]any{{"Config": "x", "RepoTags": []string{infraupg.MinIOTargetRef}}})
	_ = tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(m))})
	_, _ = tw.Write(m)
	_ = tw.Close()
	_ = f.Close()
	b, _ := os.ReadFile(p)
	sum := sha256.Sum256(b)
	h := hex.EncodeToString(sum[:])
	if !sumOK {
		h = strings.Repeat("0", 64)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(h+"  minio.tar\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMinioImage_ArchiveWithMatchingChecksumIsLoaded(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.fakeDocker.mu.Lock()
	delete(h.sim.fakeDocker.images, infraupg.MinIOTargetRef)
	h.sim.fakeDocker.loadMap["minio.tar"] = loadSpec{refs: map[string]string{infraupg.MinIOTargetRef: h.sim.newID}}
	h.sim.fakeDocker.mu.Unlock()
	mnWriteArchive(t, filepath.Join(h.sim.stack, infraImagesDir), true)
	if row := rowOf(t, h.preview().Overview, infraupg.SvcMinIO); row.Image != "tar" || !row.Runnable {
		t.Fatalf("row: %+v", row)
	}
	h.begin()
	h.waitPhase(infraupg.MinioWaiting)
	h.sim.fakeDocker.mu.Lock()
	_, loaded := h.sim.fakeDocker.images[infraupg.MinIOTargetRef]
	h.sim.fakeDocker.mu.Unlock()
	if !loaded {
		t.Fatal("the archive must have been loaded")
	}
}

func TestMinioImage_ArchiveWithWrongChecksumIsRefusedAndNothingChanges(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.fakeDocker.mu.Lock()
	delete(h.sim.fakeDocker.images, infraupg.MinIOTargetRef)
	h.sim.fakeDocker.loadMap["minio.tar"] = loadSpec{refs: map[string]string{infraupg.MinIOTargetRef: h.sim.newID}}
	h.sim.fakeDocker.mu.Unlock()
	mnWriteArchive(t, filepath.Join(h.sim.stack, infraImagesDir), false)
	h.begin()
	run := waitInfra(t, h.eng)
	if run.State != "failed" || !strings.Contains(strings.ToLower(run.ErrorEN), "sha-256") {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	h.assertUntouched("wrong checksum")
	if _, ok := h.eng.loadMinioJournal(); ok {
		t.Fatal("no journal may exist: nothing was started")
	}
}

// ---- the swap ----

// controlPlane plays the control plane's part: waits for the prepared step, calls swap, waits for the new store.
func (h *mnHarness) swapAndWait() infraupg.MinioJournal {
	h.t.Helper()
	j := h.waitPhase(infraupg.MinioWaiting)
	if v := h.eng.MinioRun(); !v.Active || !v.Waiting || v.Journal == nil || v.Journal.RunID != j.RunID {
		h.t.Fatalf("run view: %+v", v)
	}
	if err := h.eng.MinioSwap(j.RunID); err != nil {
		h.t.Fatal(err)
	}
	return h.waitPhase(infraupg.MinioSwapped, infraupg.MinioRolledBack, infraupg.MinioAborted)
}

func stripBlocks(t *testing.T, compose string) string {
	t.Helper()
	for _, n := range []string{"minio", "minio-init"} {
		b, err := infraupg.ServiceBlockText(compose, n)
		if err != nil {
			t.Fatal(err)
		}
		compose = strings.Replace(compose, b, "", 1)
	}
	return compose
}

func TestMinioSwap_CommitWritesTheFreshRenderingAndKeepsTheCopy(t *testing.T) {
	h := newMinioHarness(t)
	h.begin()
	j := h.swapAndWait()
	if j.Phase != infraupg.MinioSwapped {
		t.Fatalf("journal: %+v", j)
	}
	// the definition equals what a fresh 2.0.141 install renders, and nothing else of the file moved
	after := h.file(infraComposeFile)
	for _, n := range []string{"minio", "minio-init"} {
		got, _ := infraupg.ServiceBlockText(after, n)
		want, _ := infraupg.ServiceBlockText(h.release, n)
		if got != want {
			t.Fatalf("block %s differs from the release's:\n%s", n, got)
		}
	}
	if stripBlocks(t, after) != stripBlocks(t, h.oldComp) {
		t.Fatal("outside the two MinIO blocks the compose file must be byte-identical")
	}
	if strings.Contains(after, "--console-address") || strings.Contains(after, ":9001") || !strings.Contains(after, `MINIO_BROWSER: "off"`) {
		t.Fatal("the Console must be off in the new definition")
	}
	// .env has no MINIO_IMAGE (a fresh install has none), and no other line moved
	if h.file(".env") != h.oldEnv {
		t.Fatalf(".env: %q", h.file(".env"))
	}
	// the new store was started from the target image, the copy of .minio.sys is the old one, the objects were not touched
	if r, ok := h.running(); !ok || r.ImageID != h.sim.newID || r.Image != infraupg.MinIOTargetRef {
		t.Fatalf("running: %+v", r)
	}
	snaps := h.snapshots()
	if len(snaps) != 1 || snaps[0] != j.Snapshot {
		t.Fatalf("snapshots: %v journal %q", snaps, j.Snapshot)
	}
	if mnRead(t, filepath.Join(j.Snapshot, "format.json")) != "old-format" || mnRead(t, filepath.Join(j.Snapshot, "config", "config.json")) != "{\"cfg\":1}" {
		t.Fatal("the copy must be the old .minio.sys")
	}
	if h.dataFile("qubesight-logs/2026-12-01/xl.meta") != "object-data-must-never-change" {
		t.Fatal("object data changed")
	}
	// the stop is graceful and comes before the copy and the start
	ops := h.sim.opsList()
	if len(ops) != 2 || ops[0] != "stop minio" || ops[1] != "recreate minio "+infraupg.MinIOTargetRef {
		t.Fatalf("ops: %v", ops)
	}
	if err := h.eng.MinioFinish(j.RunID, "committed", "tamam", "ok"); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "succeeded" || svcState(run, "minio") != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if h.journal().Phase != infraupg.MinioDone || h.journal().Outcome != "committed" {
		t.Fatalf("journal: %+v", h.journal())
	}
	if h.snapshots() == nil {
		t.Fatal("the copy of the old .minio.sys is never deleted")
	}
	if st := h.eng.InfraState(context.Background()); st.Overview != nil && st.Overview.Notice.Active {
		t.Fatalf("nothing is behind after the run: %+v", st.Overview.Notice)
	}
}

func TestMinioSwap_GateFailureRollsBackExactly(t *testing.T) {
	h := newMinioHarness(t)
	h.begin()
	j := h.swapAndWait()
	if h.dataFile(".minio.sys/format.json") != "new-format" {
		t.Fatal("the fake new process must have migrated .minio.sys")
	}
	if err := h.eng.MinioRollback(j.RunID); err != nil {
		t.Fatal(err)
	}
	rb := h.waitPhase(infraupg.MinioRolledBack)
	h.assertUntouched("gate failure")
	// the directory the new version wrote is kept (never deleted) and so is the saved copy
	aside := h.sim.data + ".minio-sys-after-" + sanitizeRunID(j.RunID)
	if mnRead(t, filepath.Join(aside, "format.json")) != "new-format" || mnRead(t, filepath.Join(j.Snapshot, "format.json")) != "old-format" {
		t.Fatal("both copies must be kept")
	}
	if rb.Outcome != "rolled_back" {
		t.Fatalf("journal: %+v", rb)
	}
	if err := h.eng.MinioFinish(j.RunID, "rolled_back", "geri alındı", "rolled back"); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
}

func TestMinioSwap_NewImageThatNeverBecomesHealthyRollsBackByItself(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.fakeDocker.badImages[h.sim.newID] = true
	h.begin()
	h.waitPhase(infraupg.MinioWaiting)
	j := h.journal()
	if err := h.eng.MinioSwap(j.RunID); err != nil {
		t.Fatal(err)
	}
	h.waitPhase(infraupg.MinioRolledBack)
	h.assertUntouched("unhealthy new image")
	run := waitInfra(t, h.eng)
	if run.State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
}

func TestMinioSwap_StopFailureStartsTheOldStoreAndChangesNothing(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.failStop = true
	h.begin()
	j := h.waitPhase(infraupg.MinioWaiting)
	if err := h.eng.MinioSwap(j.RunID); err != nil {
		t.Fatal(err)
	}
	h.waitPhase(infraupg.MinioAborted)
	h.assertUntouched("stop failure")
	if run := waitInfra(t, h.eng); run.State != "failed" {
		t.Fatalf("state=%s", run.State)
	}
	if len(h.snapshots()) != 0 {
		t.Fatal("no copy exists before the stop")
	}
}

func TestMinioSwap_CopyFailureDropsTheCopyAndStartsTheOldStore(t *testing.T) {
	h := newMinioHarness(t)
	h.eng.minioCopy = func(ctx context.Context, src, dst string) error {
		_ = os.MkdirAll(dst, 0o755) // a partial copy
		return errors.New("no space left on device")
	}
	h.begin()
	j := h.waitPhase(infraupg.MinioWaiting)
	_ = h.eng.MinioSwap(j.RunID)
	h.waitPhase(infraupg.MinioAborted)
	h.assertUntouched("copy failure")
	if len(h.snapshots()) != 0 {
		t.Fatal("the partial copy must be removed")
	}
}

func TestMinioSwap_DefinitionFailureRestoresTheOldFiles(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.failConfig = 2 // the check after the new definition is written (the first is the one of the prepare step)
	h.begin()
	j := h.waitPhase(infraupg.MinioWaiting)
	_ = h.eng.MinioSwap(j.RunID)
	h.waitPhase(infraupg.MinioAborted)
	h.assertUntouched("definition failure")
	if run := waitInfra(t, h.eng); run.State != "failed" {
		t.Fatalf("state=%s", run.State)
	}
}

func TestMinioPrepare_BadNewDefinitionChangesNothingAndOpensNoJournal(t *testing.T) {
	h := newMinioHarness(t)
	h.sim.failConfig = 1
	h.begin()
	run := waitInfra(t, h.eng)
	if run.State != "failed" {
		t.Fatalf("state=%s", run.State)
	}
	h.assertUntouched("prepare failure")
	if _, ok := h.eng.loadMinioJournal(); ok {
		t.Fatal("no journal before the hand-off")
	}
	if len(h.sim.opsList()) != 0 {
		t.Fatalf("the host must not be touched: %v", h.sim.opsList())
	}
}

func TestMinioHandoff_ControlPlaneThatNeverComesLeavesEverythingAsItWas(t *testing.T) {
	h := newMinioHarness(t)
	minioHandoffWait = 80 * time.Millisecond
	h.begin()
	run := waitInfra(t, h.eng)
	if run.State != "failed" {
		t.Fatalf("state=%s", run.State)
	}
	h.assertUntouched("no control plane")
	if j := h.journal(); j.Phase != infraupg.MinioAborted || j.Outcome != "nothing_changed" {
		t.Fatalf("journal: %+v", j)
	}
	if len(h.sim.opsList()) != 0 {
		t.Fatalf("the store must not have been touched: %v", h.sim.opsList())
	}
}

func TestMinioVerdict_NoWordFromTheControlPlaneEndsTheStepButKeepsTheRecordOpen(t *testing.T) {
	h := newMinioHarness(t)
	minioVerdictLease = 80 * time.Millisecond
	h.begin()
	j := h.swapAndWait()
	if j.Phase != infraupg.MinioSwapped {
		t.Fatalf("journal: %+v", j)
	}
	run := waitInfra(t, h.eng)
	if run.State != "failed" || !strings.Contains(run.ErrorEN, "gate could not be proven") {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if h.journal().Phase != infraupg.MinioSwapped {
		t.Fatal("the record stays open: the control plane resumes the gate")
	}
}

func TestMinioCalls_WrongRunOrWrongPhaseIsRefused(t *testing.T) {
	h := newMinioHarness(t)
	if err := h.eng.MinioSwap("nope"); !errors.Is(err, ErrMinioState) {
		t.Fatalf("swap without a run: %v", err)
	}
	h.begin()
	j := h.waitPhase(infraupg.MinioWaiting)
	if err := h.eng.MinioSwap("other"); !errors.Is(err, ErrMinioState) {
		t.Fatalf("swap of another run: %v", err)
	}
	if err := h.eng.MinioRollback(j.RunID); !errors.Is(err, ErrMinioState) {
		t.Fatalf("a rollback before the swap: %v", err)
	}
	if err := h.eng.MinioFinish(j.RunID, "committed", "", ""); !errors.Is(err, ErrMinioState) {
		t.Fatalf("a commit before the swap: %v", err)
	}
	if err := h.eng.MinioProgress(j.RunID, "nonsense", "running", "", ""); !errors.Is(err, ErrMinioState) {
		t.Fatalf("an unknown step: %v", err)
	}
	if err := h.eng.MinioProgress(j.RunID, "hold", "running", "tutuluyor", "holding"); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.MinioSwap(j.RunID); err != nil {
		t.Fatal(err)
	}
	h.waitPhase(infraupg.MinioSwapped)
	if err := h.eng.MinioSwap(j.RunID); !errors.Is(err, ErrMinioState) {
		t.Fatalf("a second swap: %v", err)
	}
	_ = h.eng.MinioFinish(j.RunID, "committed", "", "")
	waitInfra(t, h.eng)
}

// ---- power loss ----

// crashDuringSwap runs the host half of the swap on the prepared step and cuts the power at the named point: the goroutine dies where it stands, the process
// (the engine) is dropped, and a new engine starts on the same state directory.
func (h *mnHarness) crashDuringSwap(at string, nth int) infraupg.MinioJournal {
	h.t.Helper()
	h.begin()
	j := h.waitPhase(infraupg.MinioWaiting)
	h.eng.minio.mu.Lock()
	prep := h.eng.minio.prep
	h.eng.minio.mu.Unlock()
	h.sim.smu.Lock()
	h.sim.crashAt, h.sim.crashNth = at, nth
	h.sim.counts = map[string]int{} // the nth point counts from here
	h.sim.smu.Unlock()
	crashed := make(chan any, 1)
	go func() {
		defer func() { crashed <- recover() }()
		h.eng.minioSwapWork(context.Background(), &j, prep)
	}()
	if c, _ := (<-crashed).(mnCrash); c.at != at {
		h.t.Fatalf("expected the cut at %s, got %q", at, c.at)
	}
	return h.journal()
}

// restart: the old process is gone (its run record is closed by the new start), the new one recovers.
func (h *mnHarness) restart() {
	h.t.Helper()
	h.sim.smu.Lock()
	h.sim.crashAt = ""
	h.sim.smu.Unlock()
	h.cancel()
	waitInfra(h.t, h.eng) // the old suite goroutine ends on its cancelled context
	h.start()
}

func TestMinioPowerLoss_Table(t *testing.T) {
	type want struct {
		phaseBefore infraupg.MinioPhase
		phaseAfter  infraupg.MinioPhase
		old         bool // the old image runs afterwards, files and .minio.sys as they were
	}
	cases := []struct {
		name string
		at   string
		nth  int
		want want
	}{
		{"before the stop", "stop:before", 0, want{infraupg.MinioStopping, infraupg.MinioAborted, true}},
		{"after the stop, store down", "stop:after", 0, want{infraupg.MinioStopping, infraupg.MinioAborted, true}},
		{"in the middle of the copy", "copy:before", 1, want{infraupg.MinioSnapshotting, infraupg.MinioAborted, true}},
		{"after the copy, before the definition", "copy:after", 1, want{infraupg.MinioSnapshotting, infraupg.MinioAborted, true}},
		{"new definition written, store down", "configcheck", 1, want{infraupg.MinioDefined, infraupg.MinioAborted, true}},
		{"before the new store is created", "recreate:before", 1, want{infraupg.MinioStarting, infraupg.MinioSwapped, false}},
		{"new store created, not yet healthy", "recreate:after", 1, want{infraupg.MinioStarting, infraupg.MinioSwapped, false}},
		{"while waiting for the new store", "poll", 2, want{infraupg.MinioStarting, infraupg.MinioSwapped, false}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newMinioHarness(t)
			got := h.crashDuringSwap(c.at, c.nth)
			if got.Phase != c.want.phaseBefore {
				t.Fatalf("the journal must say %s at the cut, got %s", c.want.phaseBefore, got.Phase)
			}
			h.restart()
			after := h.waitPhase(c.want.phaseAfter)
			if after.Phase != c.want.phaseAfter {
				t.Fatalf("after recovery: %+v", after)
			}
			r, ok := h.running()
			if !ok || !r.Ready() {
				t.Fatalf("the store must be up after the recovery: %+v", r)
			}
			if c.want.old {
				h.assertUntouched("recovery")
				if after.Outcome != "nothing_changed" {
					t.Fatalf("outcome: %+v", after)
				}
				if c.at == "copy:before" || c.at == "copy:after" {
					if len(h.snapshots()) != 0 {
						t.Fatal("the unfinished copy must be dropped")
					}
				}
			} else {
				if r.ImageID != h.sim.newID {
					t.Fatalf("the swap had passed the point of no return: the new image must run, got %+v", r)
				}
				if !strings.Contains(h.file(infraComposeFile), `MINIO_BROWSER: "off"`) {
					t.Fatal("the new definition must be in place")
				}
				if len(h.snapshots()) != 1 {
					t.Fatal("the saved copy must still be there")
				}
			}
		})
	}
}

func TestMinioPowerLoss_CutInTheMiddleOfARollbackIsRepeatedToTheSameResult(t *testing.T) {
	h := newMinioHarness(t)
	h.begin()
	j := h.swapAndWait()
	// cut the power while the saved .minio.sys is being put back (the second copy: the first was the snapshot)
	h.sim.smu.Lock()
	h.sim.crashAt, h.sim.crashNth = "copy:before", 1
	h.sim.counts = map[string]int{}
	h.sim.smu.Unlock()
	crashed := make(chan any, 1)
	go func() {
		defer func() { crashed <- recover() }()
		_ = h.eng.minioRollback(context.Background(), &j)
	}()
	if c, _ := (<-crashed).(mnCrash); c.at != "copy:before" {
		t.Fatal("expected the cut during the rollback")
	}
	if h.journal().Phase != infraupg.MinioRollingBack {
		t.Fatalf("journal: %+v", h.journal())
	}
	h.restart()
	h.waitPhase(infraupg.MinioRolledBack)
	h.assertUntouched("repeated rollback")
	aside := h.sim.data + ".minio-sys-after-" + sanitizeRunID(j.RunID)
	if mnRead(t, filepath.Join(aside, "format.json")) != "new-format" {
		t.Fatal("the directory the new version wrote must be kept")
	}
}

func TestMinioPowerLoss_SwappedStoreThatIsDownIsStartedAndTheRecordStaysForTheControlPlane(t *testing.T) {
	h := newMinioHarness(t)
	h.begin()
	h.swapAndWait()
	r, _ := h.running()
	_ = h.sim.fakeDocker.Stop(context.Background(), r.ID, time.Second) // the host lost power: the container is down
	h.restart()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, ok := h.running(); ok && r.Ready() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	r, ok := h.running()
	if !ok || !r.Ready() || r.ImageID != h.sim.newID {
		t.Fatalf("the new store must be started again: %+v", r)
	}
	if h.journal().Phase != infraupg.MinioSwapped {
		t.Fatalf("journal: %+v", h.journal())
	}
}

func TestMinioJournal_OpenRecordRefusesEveryRunUntilItIsClosedOrStale(t *testing.T) {
	h := newMinioHarness(t)
	j := infraupg.MinioJournal{RunID: "x", Phase: infraupg.MinioSwapped}
	_ = h.eng.saveMinioJournal(&j)
	v := h.preview()
	if v.OK {
		t.Fatal("an open journal must refuse the run")
	}
	req := h.req()
	req.PlanHash = v.Hash
	var ref *InfraRefusal
	if _, err := h.eng.InfraStart(context.Background(), req); !errors.As(err, &ref) {
		t.Fatalf("start must be refused: %v", err)
	}
	// a "swapped" record that nobody has touched for longer than the stale period no longer blocks
	j.UpdatedAt = time.Now().Add(-minioStaleAfter - time.Hour)
	b, _ := json.Marshal(j)
	_ = os.WriteFile(h.eng.minioJournalPath(), b, 0o600)
	if blk := h.eng.minioJournalBlock(); blk != nil {
		t.Fatalf("a stale record must not block: %+v", blk)
	}
}

func TestMinioRecovery_SavedCopyMissingMeansNoClaimOfSuccess(t *testing.T) {
	h := newMinioHarness(t)
	h.begin()
	j := h.swapAndWait()
	if err := os.RemoveAll(j.Snapshot); err != nil {
		t.Fatal(err)
	}
	if err := h.eng.minioRollback(context.Background(), &j); err == nil {
		t.Fatal("a rollback without the saved copy must not claim success")
	}
	if h.journal().Phase != infraupg.MinioRollingBack {
		t.Fatalf("the record must stay open: %+v", h.journal())
	}
	_, _ = io.Discard.Write(nil)
}

func TestMinioFinish_FailedWhileWaitingEndsTheStepWithNothingChanged(t *testing.T) {
	h := newMinioHarness(t)
	h.begin()
	j := h.waitPhase(infraupg.MinioWaiting)
	if err := h.eng.MinioFinish(j.RunID, "failed", "bekletme alınamadı", "the hold could not be taken"); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "failed" || !strings.Contains(run.ErrorEN, "hold could not be taken") {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	h.assertUntouched("the control plane could not hold")
	if jj := h.journal(); jj.Phase != infraupg.MinioAborted || jj.Outcome != "nothing_changed" {
		t.Fatalf("journal: %+v", jj)
	}
	if len(h.sim.opsList()) != 0 {
		t.Fatalf("the store must not be touched: %v", h.sim.opsList())
	}
}

// An install whose .env names the product's own -qs1 build (install.sh 2.0.138-2.0.140 wrote them): the swap moves both keys to the target and changes no
// other line; a rollback puts the .env back byte for byte.
func TestMinioSwap_EnvImageKeysMoveAndComeBack(t *testing.T) {
	h := newMinioHarness(t)
	h.oldEnv = "# comment\nMINIO_ROOT_PASSWORD=secret\nMINIO_IMAGE=" + mnOldRef + "\nMINIO_S3_PORT=9000\nMINIO_MC_IMAGE=" + mnOldRef + "\n"
	if err := os.WriteFile(filepath.Join(h.sim.stack, ".env"), []byte(h.oldEnv), 0o644); err != nil {
		t.Fatal(err)
	}
	h.begin()
	j := h.swapAndWait()
	want := "# comment\nMINIO_ROOT_PASSWORD=secret\nMINIO_IMAGE=" + infraupg.MinIOTargetRef + "\nMINIO_S3_PORT=9000\nMINIO_MC_IMAGE=" + infraupg.MinIOTargetRef + "\n"
	if h.file(".env") != want {
		t.Fatalf(".env after the swap:\n%s", h.file(".env"))
	}
	if err := h.eng.MinioRollback(j.RunID); err != nil {
		t.Fatal(err)
	}
	h.waitPhase(infraupg.MinioRolledBack)
	h.assertUntouched("env round trip")
}
