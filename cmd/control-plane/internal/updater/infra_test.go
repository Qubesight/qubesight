// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
)

// chDocker adds a ClickHouse server's behaviour to the fake daemon: the probe, the canary statements, df, psql, and a version that follows the image.
type chDocker struct {
	*fakeDocker
	cmu        sync.Mutex
	dir        string
	version    string
	canaryRows string
	failApply  bool // Recreate fails and leaves the container "created" (the new version never started)
	sql        []string
	psql       []string
}

func (c *chDocker) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	switch argv[0] {
	case "df":
		return "Filesystem 1024-blocks Used Available Capacity Mounted\n/dev/x 100000000 1000 90000000 1% /var/lib/clickhouse\n", nil
	case "psql":
		c.psql = append(c.psql, argv[len(argv)-1])
		return "", nil
	case "sh":
		stmt := argv[len(argv)-1]
		c.sql = append(c.sql, stmt)
		switch {
		case strings.Contains(stmt, "version()"):
			return c.version + "\t0\t0\t0\n", nil
		case strings.Contains(stmt, "system.mutations"):
			return "0\n", nil
		case strings.HasPrefix(stmt, "SELECT count() FROM qs_infra_canary_"):
			return c.canaryRows + "\n", nil
		case stmt == "SELECT 1 FORMAT TSV":
			return "1\n", nil
		}
		return "", nil
	}
	return c.fakeDocker.Exec(ctx, id, argv...)
}

func (c *chDocker) Recreate(ctx context.Context, service string, env map[string]string) error {
	if service != "clickhouse" {
		return c.fakeDocker.Recreate(ctx, service, env)
	}
	c.fakeDocker.mu.Lock()
	defer c.fakeDocker.mu.Unlock()
	var keep []*fc
	for _, x := range c.fakeDocker.cs {
		if x.service != "clickhouse" {
			keep = append(keep, x)
		}
	}
	c.fakeDocker.cs = keep
	b, _ := os.ReadFile(filepath.Join(c.dir, infraComposeFile))
	img, _ := infraupg.ComposeServiceImage(string(b), "clickhouse")
	ver, _ := infraupg.ParseImageVersion(img)
	c.cmu.Lock()
	defer c.cmu.Unlock()
	if c.failApply && infraupg.IsDerivedClickHouse(img) {
		x := c.fakeDocker.add("clickhouse", img, fakeID("new-"+img), "", "")
		x.state = "created"
		return errors.New("create failed")
	}
	c.version = ver.String()
	c.fakeDocker.add("clickhouse", img, fakeID("img-"+img), "", "healthy")
	return nil
}

type chHarness struct {
	*chDocker
	dir string
	eng *Engine
}

const oldCompose = "services:\n  clickhouse:\n    image: clickhouse/clickhouse-server:24.3.18.7\n    restart: unless-stopped\n  redpanda:\n    image: redpanda:1\n"

func newCHHarness(t *testing.T) (*chHarness, *chDocker) {
	t.Helper()
	oldPoll, oldSettle, oldWait := infraPoll, infraSettle, infraAnswerWait
	infraPoll, infraSettle, infraAnswerWait = time.Millisecond, 0, 5*time.Second
	t.Cleanup(func() { infraPoll, infraSettle, infraAnswerWait = oldPoll, oldSettle, oldWait })

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pipeline", "clickhouse"), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, c := range map[string]string{infraComposeFile: oldCompose, "pipeline/clickhouse/users.xml": "<clickhouse>old users</clickhouse>", "pipeline/clickhouse/memory.xml": "<clickhouse>old memory</clickhouse>"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fd := newFakeDocker(t)
	fd.add("clickhouse", "clickhouse/clickhouse-server:24.3.18.7", fakeID("img-clickhouse/clickhouse-server:24.3.18.7"), "", "healthy")
	fd.add("metadata-db", "postgres", fakeID("pg"), "", "healthy")
	// the derived server image is identified by the signed record of the release (it is no row of the lock)
	id := fakeID("log-db-new")
	fd.images[infraupg.ClickHouseTargetRef] = id
	fd.known[id] = true
	d := &chDocker{fakeDocker: fd, version: "24.3.18.7", canaryRows: "2"}
	d.dir = dir
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(context.Background(), Config{StackDir: dir}, st, d, nil, nil)
	eng.drivers = []infraDriver{&chDriver{eng}} // the other services have their own tests
	signRecord(t, eng, filepath.Join(dir, ownimages.ReleaseDir), ownimagesImage(infraupg.ClickHouseTargetRef, id))
	return &chHarness{chDocker: d, dir: dir, eng: eng}, d
}

// runOn replaces the running ClickHouse container by one that runs image at the given server version (the state of an installation before the step).
func (h *chHarness) runOn(image, version string) {
	h.fakeDocker.mu.Lock()
	defer h.fakeDocker.mu.Unlock()
	var keep []*fc
	for _, x := range h.fakeDocker.cs {
		if x.service != "clickhouse" {
			keep = append(keep, x)
		}
	}
	h.fakeDocker.cs = keep
	h.fakeDocker.add("clickhouse", image, fakeID("img-"+image), "", "healthy")
	h.cmu.Lock()
	h.version = version
	h.cmu.Unlock()
}

func (h *chHarness) setCompose(image string) {
	b := strings.Replace(oldCompose, "clickhouse/clickhouse-server:24.3.18.7", image, 1)
	if err := os.WriteFile(filepath.Join(h.dir, infraComposeFile), []byte(b), 0o644); err != nil {
		panic(err)
	}
}

func chReq() InfraRequest {
	return InfraRequest{Services: []string{"clickhouse"}, Confirm: []string{"clickhouse:no_rollback", "clickhouse:single_node"}, Operator: "tester",
		ConfigFiles: map[string]string{
			"users.xml":  "<clickhouse><profiles><default><compatibility>24.3</compatibility></default></profiles></clickhouse>",
			"memory.xml": "<clickhouse><async_load_databases>false</async_load_databases></clickhouse>",
		}}
}

func waitInfra(t *testing.T, e *Engine) *InfraRun {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if r := e.loadInfraRun(); r != nil && r.Terminal() {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the infrastructure run did not finish")
	return nil
}

func TestInfraPreview_NeedsConfirmationsAndReportsAllStop(t *testing.T) {
	h, _ := newCHHarness(t)
	req := chReq()
	req.Confirm = nil
	v, err := h.eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v.Overview, infraupg.SvcClickHouse)
	if v.OK || !row.Behind || row.Running != "24.3.18.7" || row.Image != "present" || row.Position != 1 {
		t.Fatalf("unexpected preview: %+v / %+v", v, row)
	}
	if len(v.Missing) != 2 || len(row.Confirm) != 2 || v.Backup.TR == "" || row.DownEN == "" {
		t.Fatalf("the preview must ask for the confirmations and carry the backup and downtime texts: %+v", v)
	}
	req = chReq()
	v2, _ := h.eng.InfraPreview(context.Background(), req)
	if !v2.OK || v2.Hash == "" || len(v2.Missing) != 0 {
		t.Fatalf("confirmed preview must be OK: %+v", v2)
	}
}

func rowOf(t *testing.T, ov infraupg.Overview, id infraupg.ServiceID) infraupg.Row {
	t.Helper()
	for _, r := range ov.Rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no row for %s in %+v", id, ov.Rows)
	return infraupg.Row{}
}

func TestInfraStart_RefusesChangedPlanAndRunsOnce(t *testing.T) {
	h, _ := newCHHarness(t)
	req := chReq()
	req.PlanHash = "stale"
	if _, err := h.eng.InfraStart(context.Background(), req); !errors.Is(err, ErrInfraChanged) {
		t.Fatalf("want ErrInfraChanged, got %v", err)
	}
	// the lock is released after a refusal
	if lk, err := h.eng.Store.LockRun(); err != nil {
		t.Fatalf("the run lock must be free after a refusal: %v", err)
	} else {
		lk.Unlock()
	}
	req.ConfigFiles["users.xml"] = "<clickhouse>no compat</clickhouse>"
	if _, err := h.eng.InfraStart(context.Background(), req); !errors.Is(err, ErrInfraNoConfig) {
		t.Fatalf("want ErrInfraNoConfig, got %v", err)
	}
}

func TestInfraStart_HappyPath(t *testing.T) {
	h, d := newCHHarness(t)
	req := chReq()
	v, _ := h.eng.InfraPreview(context.Background(), req)
	req.PlanHash = v.Hash
	if _, err := h.eng.InfraStart(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s steps=%+v", run.State, run.ErrorEN, run.Steps)
	}
	b, _ := os.ReadFile(filepath.Join(h.dir, infraComposeFile))
	if !strings.Contains(string(b), infraupg.ClickHouseTargetRef) || !strings.Contains(string(b), "redpanda:1") {
		t.Fatalf("only the ClickHouse image line may change:\n%s", b)
	}
	if u, _ := os.ReadFile(filepath.Join(h.dir, "pipeline/clickhouse/users.xml")); !strings.Contains(string(u), "<compatibility>24.3</compatibility>") {
		t.Fatalf("users.xml was not written: %s", u)
	}
	if p, _ := os.ReadFile(filepath.Join(h.dir, infraComposeFile+".qs-prev")); string(p) != oldCompose {
		t.Fatalf("the old compose file must stay as .qs-prev: %s", p)
	}
	// hold set then cleared, canary dropped
	if len(d.psql) < 2 || !strings.Contains(d.psql[0], "INSERT INTO system_settings") || !strings.Contains(d.psql[len(d.psql)-1], "DELETE FROM system_settings") {
		t.Fatalf("the ingest hold must be written first and cleared last: %v", d.psql)
	}
	if !strings.HasPrefix(d.sql[len(d.sql)-1], "DROP TABLE IF EXISTS qs_infra_canary_") {
		t.Fatalf("the canary table must be dropped last: %v", d.sql[len(d.sql)-3:])
	}
	if len(run.Services) != 1 || run.Services[0].State != "succeeded" {
		t.Fatalf("the service record must say succeeded: %+v", run.Services)
	}
	if st := h.eng.InfraState(context.Background()); st.Run == nil || st.Run.State != "succeeded" || st.Available || st.Overview.Notice.Active {
		t.Fatalf("state after the run: %+v", st)
	}
}

func TestInfraStart_CanaryMismatchFailsWithoutRollback(t *testing.T) {
	h, d := newCHHarness(t)
	d.canaryRows = "1" // the server ignores insert_deduplicate=0
	req := chReq()
	v, _ := h.eng.InfraPreview(context.Background(), req)
	req.PlanHash = v.Hash
	if _, err := h.eng.InfraStart(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "failed" || !strings.Contains(run.ErrorEN, "going back") || run.Services[0].State != "failed" {
		t.Fatalf("a failed gate after the new version started must stop without rollback: %s / %s", run.State, run.ErrorEN)
	}
	if d.psql[len(d.psql)-1] == "" || !strings.Contains(d.psql[len(d.psql)-1], "DELETE FROM system_settings") {
		t.Fatalf("the hold must be released even when the run fails: %v", d.psql)
	}
}

func TestInfraStart_FailureBeforeOpenRollsBack(t *testing.T) {
	h, d := newCHHarness(t)
	d.failApply = true
	req := chReq()
	v, _ := h.eng.InfraPreview(context.Background(), req)
	req.PlanHash = v.Hash
	if _, err := h.eng.InfraStart(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "rolled_back" || run.Services[0].State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	b, _ := os.ReadFile(filepath.Join(h.dir, infraComposeFile))
	if string(b) != oldCompose {
		t.Fatalf("the old compose file must be back:\n%s", b)
	}
	if d.version != "24.3.18.7" {
		t.Fatalf("the old version must run again, got %s", d.version)
	}
}

func TestRecoverInfra_ClosesRunningRunAsInterrupted(t *testing.T) {
	h, _ := newCHHarness(t)
	h.eng.saveInfraRun(&InfraRun{ID: "i-1", State: "running", Steps: []InfraStep{{Key: "stop", State: "running"}}})
	h.eng.infra.cur = nil
	h.eng.recoverInfra()
	r := h.eng.loadInfraRun()
	if r == nil || r.State != "interrupted" || r.Steps[0].State != "failed" || r.ErrorEN == "" {
		t.Fatalf("%+v", r)
	}
}

// the registry question goes to the daemon over its socket (the updater itself has no route to the internet): a daemon that resolves the reference says yes,
// one that cannot reach the registry (an error answer) or a missing socket says no
func TestDaemonRegistryProbe(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "qsdock")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skip("no unix sockets here:", err)
	}
	var asked []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if strings.Contains(r.URL.Path, "offline") {
			http.Error(w, `{"message":"no such host"}`, http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"Descriptor":{}}`))
	})}
	go srv.Serve(l)
	defer srv.Close()
	t.Setenv("DOCKER_HOST", "unix://"+sock)
	if daemonRegistryProbe(context.Background(), "docker.io/library/alpine@sha256:"+strings.Repeat("a", 64)) != registryYes {
		t.Fatal("a daemon that resolves the reference means reachable")
	}
	if daemonRegistryProbe(context.Background(), "offline.example/x:1") != registryNo {
		t.Fatal("a daemon error means unreachable")
	}
	if daemonRegistryProbe(context.Background(), "../../containers/json") != registryNo || daemonRegistryProbe(context.Background(), "") != registryNo {
		t.Fatal("a reference that could leave the path is refused")
	}
	// (a refusal also asks /version: is this Podman, which has no such endpoint?)
	if len(asked) != 3 || !strings.HasPrefix(asked[0], "/distribution/docker.io/library/alpine@sha256:") || asked[2] != "/version" {
		t.Fatalf("asked: %v", asked)
	}
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(dir, "none.sock"))
	if daemonRegistryProbe(context.Background(), "docker.io/library/alpine:3") != registryNo {
		t.Fatal("no socket: unreachable")
	}
}

// refreshReq: the confirmations of a same-version image refresh on a single server (no "no way back": the version does not change).
func refreshReq() InfraRequest {
	r := chReq()
	r.Confirm = []string{"clickhouse:single_node", "clickhouse:downtime"}
	return r
}

const vendorCH = "clickhouse/clickhouse-server:26.8.65.19"

// An installation a 2.0.141 build already moved to the vendor 26.8.65.19 is behind by the image: preview asks only for the downtime confirmations, the step moves it to the derived
// image, the next preview has nothing to do (same-version refresh, no confirmation).
func TestInfraRefresh_VendorImageMovesToDerivedAndIsIdempotent(t *testing.T) {
	h, _ := newCHHarness(t)
	h.runOn(vendorCH, "26.8.65.19")
	h.setCompose(vendorCH)
	req := refreshReq()
	v, err := h.eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v.Overview, infraupg.SvcClickHouse)
	if !row.Behind || !strings.Contains(row.Running, "vendor image") || row.Target != infraupg.ClickHouseTargetLabel || len(row.Blocks) != 0 {
		t.Fatalf("the vendor image of the same version is behind by the image: %+v", row)
	}
	if !v.OK || len(row.Confirm) != 1 || row.Confirm[0] != "clickhouse:single_node" {
		t.Fatalf("a refresh needs the single-node tick but no no_rollback confirmation: ok=%v confirm=%v missing=%v blocks=%+v", v.OK, row.Confirm, v.Missing, row.Blocks)
	}
	if v0, _ := h.eng.InfraPreview(context.Background(), chReq()); !v0.OK {
		t.Fatal("a stale no_rollback tick is simply not needed and must not refuse")
	}
	req.PlanHash = v.Hash
	if _, err := h.eng.InfraStart(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	b, _ := os.ReadFile(filepath.Join(h.dir, infraComposeFile))
	if !strings.Contains(string(b), infraupg.ClickHouseTargetRef) {
		t.Fatalf("the compose line must name the derived image:\n%s", b)
	}
	// second run: nothing to do, no confirmation asked, not behind
	v2, _ := h.eng.InfraPreview(context.Background(), InfraRequest{Services: []string{"clickhouse"}, Operator: "tester", ConfigFiles: req.ConfigFiles})
	if row := rowOf(t, v2.Overview, infraupg.SvcClickHouse); row.Behind || len(row.Confirm) != 0 || len(row.Blocks) > 1 || (len(row.Blocks) == 1 && row.Blocks[0].Code != "not_behind") {
		t.Fatalf("after the refresh the server is current and asks for nothing: %+v", row)
	}
}

// The refresh keeps the version: when the new image fails its health gate the old image is put back (the version never changed), the run says rolled back.
func TestInfraRefresh_GateFailurePutsTheOldImageBack(t *testing.T) {
	h, d := newCHHarness(t)
	h.runOn(vendorCH, "26.8.65.19")
	h.setCompose(vendorCH)
	d.canaryRows = "1" // the canary fails on the new image (and is not asked after the rollback)
	req := refreshReq()
	v, _ := h.eng.InfraPreview(context.Background(), req)
	req.PlanHash = v.Hash
	if _, err := h.eng.InfraStart(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "rolled_back" || !strings.Contains(run.ErrorEN, "old image was put back") {
		t.Fatalf("an image refresh that fails its gate is rolled back: %s / %s", run.State, run.ErrorEN)
	}
	b, _ := os.ReadFile(filepath.Join(h.dir, infraComposeFile))
	if !strings.Contains(string(b), vendorCH) || strings.Contains(string(b), infraupg.ClickHouseTargetRef) {
		t.Fatalf("the vendor line must be back:\n%s", b)
	}
	if d.psql[len(d.psql)-1] == "" || !strings.Contains(d.psql[len(d.psql)-1], "DELETE FROM system_settings") {
		t.Fatalf("the hold must be released: %v", d.psql)
	}
}

// No signed record: the step refuses with the record text, in both languages, and touches nothing. An installation built from source (the container already runs the derived name,
// built locally) is current and is neither refused nor behind.
func TestInfraStep_NoRecordRefusesAndSourceBuildIsCurrent(t *testing.T) {
	h, _ := newCHHarness(t)
	if err := os.RemoveAll(filepath.Join(h.dir, ownimages.ReleaseDir)); err != nil {
		t.Fatal(err)
	}
	v, _ := h.eng.InfraPreview(context.Background(), chReq())
	row := rowOf(t, v.Overview, infraupg.SvcClickHouse)
	if v.OK || len(row.Blocks) != 1 || row.Blocks[0].Code != "no_record" || row.Blocks[0].TR == "" || row.Blocks[0].EN == "" {
		t.Fatalf("no record must refuse once, with both texts: %+v", row.Blocks)
	}
	h.runOn(infraupg.ClickHouseTargetRef, "26.8.65.19") // built locally from the recipe: the name is the target, the ID is not the signed one
	h.setCompose(infraupg.ClickHouseTargetRef)
	v, _ = h.eng.InfraPreview(context.Background(), InfraRequest{Services: []string{"clickhouse"}, Operator: "tester", ConfigFiles: chReq().ConfigFiles})
	row = rowOf(t, v.Overview, infraupg.SvcClickHouse)
	if row.Behind || len(row.Blocks) > 1 || (len(row.Blocks) == 1 && row.Blocks[0].Code != "not_behind") || v.Overview.Notice.Active {
		t.Fatalf("a source build under the target name is current: behind=%v running=%q blocks=%+v notice=%v", row.Behind, row.Running, row.Blocks, v.Overview.Notice.Active)
	}
}

// 2.0.141 AWS test, defect 1: the new ClickHouse runs, its health gate failed. Version and image are current, so the step was "not behind" and a new start was refused
// ("cannot run"). The row must be unfinished and runnable; a new start runs only the gate and the cleanup, touches no container and no definition, and closes the record.
func TestInfraStart_AFailedGateLeavesTheStepUnfinishedAndANewStartRunsOnlyTheCheck(t *testing.T) {
	h, d := newCHHarness(t)
	d.canaryRows = "1"
	req := chReq()
	v, _ := h.eng.InfraPreview(context.Background(), req)
	req.PlanHash = v.Hash
	if _, err := h.eng.InfraStart(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if run := waitInfra(t, h.eng); run.State != "failed" {
		t.Fatalf("setup: the gate must fail: %s", run.State)
	}
	if !h.eng.hasUnfinished(infraupg.SvcClickHouse) {
		t.Fatal("a run that stopped after the point of no return must leave its record")
	}
	// the cause is fixed
	d.canaryRows = "2"
	compose, _ := os.ReadFile(filepath.Join(h.dir, infraComposeFile))
	ops := len(d.sql)
	v, _ = h.eng.InfraPreview(context.Background(), chReq())
	var row infraupg.Row
	for _, r := range v.Rows {
		if r.ID == infraupg.SvcClickHouse {
			row = r
		}
	}
	if row.Behind || !row.Unfinished || row.State != "unfinished" || !row.Runnable || len(row.Confirm) != 0 {
		t.Fatalf("the row must be unfinished, runnable and ask for no irreversible confirmation: %+v", row)
	}
	if !v.Notice.Active || !strings.Contains(v.Notice.EN, "final check did not pass") {
		t.Fatalf("the notice must say it: %+v", v.Notice)
	}
	if !v.OK {
		t.Fatalf("the preview must be startable: %+v", v)
	}
	req2 := InfraRequest{Services: []string{"clickhouse"}, Operator: "tester", PlanHash: v.Hash}
	if _, err := h.eng.InfraStart(context.Background(), req2); err != nil {
		t.Fatalf("a new start must be accepted: %v", err)
	}
	run := waitInfra(t, h.eng)
	if run.State != "succeeded" || run.Services[0].State != "succeeded" {
		t.Fatalf("the check must pass and close the run: state=%s err=%s", run.State, run.ErrorEN)
	}
	if h.eng.hasUnfinished(infraupg.SvcClickHouse) {
		t.Fatal("the record must be removed when the check passed")
	}
	after, _ := os.ReadFile(filepath.Join(h.dir, infraComposeFile))
	if string(after) != string(compose) {
		t.Fatal("the check must not change the definition")
	}
	for _, q := range d.sql[ops:] {
		if strings.Contains(q, "SYSTEM STOP") || strings.Contains(strings.ToUpper(q), "ALTER") {
			t.Fatalf("the check must not touch the server: %s", q)
		}
	}
	if st := h.eng.InfraState(context.Background()); st.Overview.Notice.Active || st.Available {
		t.Fatalf("after the check the step is quiet: %+v", st.Overview.Notice)
	}
}
