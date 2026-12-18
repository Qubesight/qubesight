// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/ownimages"
)

// The helper-image step (infra_helpers.go): data-init (alpine) and the Guardium-restore database, both named by the host's docker-compose.yml.

type helperSim struct {
	*pgSim
	restoreActive bool
	unhealthy     bool
}

func (h *helperSim) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	if h.serviceOf(id) == "restore-mysql" && argv[0] == "sh" {
		if h.restoreActive {
			return "1\n", nil
		}
		return "0\n", nil
	}
	return h.pgSim.Exec(ctx, id, argv...)
}

func (h *helperSim) Recreate(ctx context.Context, service string, env map[string]string) error {
	if service == "restore-mysql" {
		img := h.composeImage("restore-mysql")
		h.op("recreate restore-mysql %s", img)
		health := "healthy"
		if h.unhealthy && img == infraupg.RestoreDBTargetRef {
			health = "unhealthy"
		}
		h.replace("restore-mysql", img, health)
		return nil
	}
	return h.pgSim.Recreate(ctx, service, env)
}

const helpersOldCompose = `services:
  data-init:
    image: alpine:3.20
    restart: "no"
  metadata-db:
    image: qubesight/metadata-db:16.16-qs1
  restore-mysql:
    profiles: ["restore"]
    image: mysql:8.4
    command: --mysql-native-password=ON
`

func helpersEngine(t *testing.T, withRecord bool) (*helperSim, *Engine) {
	t.Helper()
	p, eng := pgEngine(t, withRecord, true)
	oldW := infraHelpersWait
	infraHelpersWait = 300 * time.Millisecond
	t.Cleanup(func() { infraHelpersWait = oldW })
	if err := os.WriteFile(filepath.Join(p.dir, infraComposeFile), []byte(helpersOldCompose), 0o644); err != nil {
		t.Fatal(err)
	}
	p.replace("restore-mysql", "mysql:8.4", "healthy")
	p.fakeDocker.mu.Lock()
	for _, ref := range []string{infraupg.InitHelperRef, infraupg.RestoreDBTargetRef} {
		id := fakeID("img-" + ref)
		if lk, ok := infraupg.LockedImageFor(ref); ok {
			id, _ = lk.ID(p.fakeDocker.arch)
		}
		p.fakeDocker.images[ref], p.fakeDocker.known[id] = id, true
	}
	p.fakeDocker.mu.Unlock()
	if withRecord { // the record lists the id the fake daemon reports for the restore image
		id, _, _ := p.fakeDocker.InspectImage(context.Background(), infraupg.RestoreDBTargetRef)
		signRecord(t, eng, filepath.Join(p.dir, "release"), ownimagesImage(infraupg.RestoreDBTargetRef, id))
	}
	h := &helperSim{pgSim: p}
	eng.Docker = h
	eng.drivers = []infraDriver{&helpersDriver{eng}}
	return h, eng
}

func helpersReq() InfraRequest {
	return InfraRequest{Services: []string{"helpers"}, Operator: "tester"}
}

func TestInfraHelpers_HappyPathChangesOnlyTheTwoImageLinesAndRecreatesTheRestoreDatabase(t *testing.T) {
	h, eng := helpersEngine(t, true)
	v, _ := eng.InfraPreview(context.Background(), helpersReq())
	if row := rowOf(t, v.Overview, infraupg.SvcHelpers); !row.Behind || !row.Runnable || len(row.Confirm) != 0 {
		t.Fatalf("row: %+v", row)
	}
	run := startSuite(t, eng, helpersReq())
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	want := strings.Replace(strings.Replace(helpersOldCompose, "alpine:3.20", infraupg.InitHelperRef, 1), "mysql:8.4", infraupg.RestoreDBTargetRef, 1)
	if got := h.file(t, infraComposeFile); got != want {
		t.Fatalf("only the two image lines may change:\n%s", got)
	}
	if h.file(t, infraComposeFile+".qs-prev") != helpersOldCompose {
		t.Fatal("the previous file must stay as .qs-prev")
	}
	for _, o := range h.opLog() {
		if strings.HasPrefix(o, "recreate ") && !strings.HasPrefix(o, "recreate restore-mysql") {
			t.Fatalf("no other service may be recreated: %s", o)
		}
	}
	if st := eng.InfraState(context.Background()); st.Overview.Notice.Active {
		t.Fatalf("nothing is behind after the run: %+v", st.Overview.Notice)
	}
}

func TestInfraHelpers_ARestoreInProgressRefusesAndChangesNothing(t *testing.T) {
	h, eng := helpersEngine(t, true)
	h.restoreActive = true
	run := startSuite(t, eng, helpersReq())
	if run.State != "failed" || !strings.Contains(run.ErrorEN, "active job") {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if h.file(t, infraComposeFile) != helpersOldCompose || h.has("recreate restore-mysql") {
		t.Fatal("nothing may be touched")
	}
}

func TestInfraHelpers_RestoreDatabaseThatDoesNotComeUpHealthyRollsBack(t *testing.T) {
	h, eng := helpersEngine(t, true)
	h.unhealthy = true
	run := startSuite(t, eng, helpersReq())
	if run.State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if h.file(t, infraComposeFile) != helpersOldCompose {
		t.Fatal("the old definition must be back, byte for byte")
	}
	reps, _ := h.Replicas(context.Background(), "restore-mysql")
	if len(reps) != 1 || reps[0].Image != "mysql:8.4" || !reps[0].Ready() {
		t.Fatalf("the old helper must run again: %+v", reps)
	}
}

func TestInfraHelpers_WithoutASignedRecordTheRowIsBlocked(t *testing.T) {
	h, eng := helpersEngine(t, false)
	v, _ := eng.InfraPreview(context.Background(), helpersReq())
	row := rowOf(t, v.Overview, infraupg.SvcHelpers)
	if row.Runnable || len(row.Blocks) == 0 || row.Blocks[0].Code != "no_record" {
		t.Fatalf("row: %+v", row)
	}
	if h.has("recreate") {
		t.Fatal("nothing may be touched")
	}
}

func TestInfraHelpers_InstallWithoutTheRestoreProfileOnlyMovesDataInit(t *testing.T) {
	h, eng := helpersEngine(t, true)
	nc := strings.Replace(helpersOldCompose, "  restore-mysql:\n    profiles: [\"restore\"]\n    image: mysql:8.4\n    command: --mysql-native-password=ON\n", "", 1)
	if err := os.WriteFile(filepath.Join(h.dir, infraComposeFile), []byte(nc), 0o644); err != nil {
		t.Fatal(err)
	}
	run := startSuite(t, eng, helpersReq())
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if got := h.file(t, infraComposeFile); !strings.Contains(got, "image: "+infraupg.InitHelperRef) || h.has("recreate restore-mysql") {
		t.Fatalf("only data-init moves:\n%s", got)
	}
}

func TestInfraHelpers_CurrentLinesAreNotBehind(t *testing.T) {
	h, eng := helpersEngine(t, true)
	cur := strings.Replace(strings.Replace(helpersOldCompose, "alpine:3.20", infraupg.InitHelperRef, 1), "mysql:8.4", infraupg.RestoreDBTargetRef, 1)
	if err := os.WriteFile(filepath.Join(h.dir, infraComposeFile), []byte(cur), 0o644); err != nil {
		t.Fatal(err)
	}
	h.replace("restore-mysql", infraupg.RestoreDBTargetRef, "healthy") // the container was recreated from the current file
	v, _ := eng.InfraPreview(context.Background(), helpersReq())
	if row := rowOf(t, v.Overview, infraupg.SvcHelpers); row.Behind {
		t.Fatalf("current lines are not behind: %+v", row)
	}
}

// 2.0.141 lab cluster run (defect 1): the compose file names the derived helper but the container still runs the vendor MySQL (the release compose was copied over the
// file): the helper is behind, and the step recreates it.
func TestInfraHelpers_AFileThatNamesTheTargetOverAnOldContainerIsBehindAndIsRecreated(t *testing.T) {
	h, eng := helpersEngine(t, true)
	cur := strings.Replace(strings.Replace(helpersOldCompose, "alpine:3.20", infraupg.InitHelperRef, 1), "mysql:8.4", infraupg.RestoreDBTargetRef, 1)
	if err := os.WriteFile(filepath.Join(h.dir, infraComposeFile), []byte(cur), 0o644); err != nil {
		t.Fatal(err)
	}
	// the container keeps running mysql:8.4 (helpersEngine started it from the old file)
	v, _ := eng.InfraPreview(context.Background(), helpersReq())
	row := rowOf(t, v.Overview, infraupg.SvcHelpers)
	if !row.Behind || !row.Runnable {
		t.Fatalf("a container that runs the vendor image is behind whatever the file says: %+v", row)
	}
	run := startSuite(t, eng, helpersReq())
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	reps, _ := h.Replicas(context.Background(), "restore-mysql")
	if len(reps) != 1 || reps[0].Image != infraupg.RestoreDBTargetRef {
		t.Fatalf("the helper must run the derived image now: %+v", reps)
	}
}

func ownimagesImage(ref, id string) ownimages.Image {
	return ownimages.Image{Ref: ref, ID: id, Layers: recLayers}
}
