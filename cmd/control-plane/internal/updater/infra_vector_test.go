// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/vectorup"
)

func vecReq() InfraRequest {
	return InfraRequest{Services: []string{"vector"}, Confirm: []string{"vector:gap"}, Operator: "tester"}
}

func vecEngine(t *testing.T) (*sim, *Engine) {
	s, eng := newSim(t)
	eng.drivers = []infraDriver{&vectorDriver{eng}}
	return s, eng
}

func TestInfraVectorPreview_ListsTheRowAndAsksForTheGapOnALoneServer(t *testing.T) {
	_, eng := vecEngine(t)
	req := vecReq()
	req.Confirm = nil
	v, err := eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v.Overview, infraupg.SvcVector)
	if !row.Behind || row.Running != "0.38.0" || row.Target != "0.64.0" || row.Image != "present" || !row.Runnable || row.Position != 1 {
		t.Fatalf("row: %+v", row)
	}
	if len(v.Missing) != 1 || v.Missing[0] != "vector:gap" || v.OK {
		t.Fatalf("the lone-node gap must need its confirmation: %+v", v.Missing)
	}
	if !v.Notice.Active || len(v.Notice.Names) != 1 {
		t.Fatalf("a service that is behind must raise the notice: %+v", v.Notice)
	}
}

func TestInfraVectorSuite_HappyPathValidatesBeforeTheSwap(t *testing.T) {
	s, eng := vecEngine(t)
	run := startSuite(t, eng, vecReq())
	if run.State != "succeeded" || svcState(run, "vector") != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	compose := s.file(t, infraComposeFile)
	if !strings.Contains(compose, vectorup.TargetImage) || !strings.Contains(compose, vectorup.SwitchVar+"=true") {
		t.Fatalf("the vector block must carry the target image and the interpolation switch:\n%s", compose)
	}
	if !strings.Contains(compose, "docker.redpanda.com/redpandadata/redpanda:v23.2.29") || !strings.Contains(compose, "old start script") {
		t.Fatalf("no other service may change:\n%s", compose)
	}
	v, r := s.index("validate "+vectorup.TargetImage, 0), s.index("recreate vector", 0)
	if v < 0 || r < 0 || v > r {
		t.Fatalf("the new image must validate the configuration before the swap: %v", s.opLog())
	}
	if prev := s.file(t, infraComposeFile+".qs-prev"); !strings.Contains(prev, "vector:0.38.0-alpine") {
		t.Fatalf("the old definition must stay as .qs-prev:\n%s", prev)
	}
	if st := eng.InfraState(context.Background()); st.Overview.Notice.Active || st.Available {
		t.Fatalf("nothing is behind after the run: %+v", st.Overview.Notice)
	}
}

func TestInfraVectorSuite_RejectedConfigurationChangesNothing(t *testing.T) {
	s, eng := vecEngine(t)
	s.validateErr = errors.New("exit status 78: unknown field `foo`")
	// preview already knows the configuration is rejected (the image is present): the row is blocked
	v, _ := eng.InfraPreview(context.Background(), vecReq())
	row := rowOf(t, v.Overview, infraupg.SvcVector)
	if row.Runnable || row.State != "blocked" || len(row.Blocks) == 0 || row.Blocks[0].Code != "config_invalid" {
		t.Fatalf("a rejected configuration must block the row: %+v", row)
	}
	if s.has("recreate vector") || s.file(t, infraComposeFile) != simCompose {
		t.Fatal("nothing may be touched")
	}
}

func TestInfraVectorSuite_NewVectorThatDoesNotAnswerRollsBack(t *testing.T) {
	s, eng := vecEngine(t)
	s.vecBroken = true
	run := startSuite(t, eng, vecReq())
	if run.State != "rolled_back" || svcState(run, "vector") != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if s.file(t, infraComposeFile) != simCompose {
		t.Fatal("the old definition must be back, byte for byte")
	}
	ops := s.opLog()
	n := 0
	for _, o := range ops {
		if strings.HasPrefix(o, "recreate vector") {
			n++
		}
	}
	if n != 2 || !strings.HasSuffix(ops[len(ops)-1], "vector:0.38.0-alpine") {
		t.Fatalf("the swap and the way back are two recreates, the last on the old image: %v", ops)
	}
}

func TestInfraVectorSuite_BufferThatDoesNotDrainRefusesBeforeAnyChange(t *testing.T) {
	s, eng := vecEngine(t)
	s.vecBuf = 500 // never goes down
	run := startSuite(t, eng, vecReq())
	if run.State != "failed" || !strings.Contains(run.ErrorEN, "Nothing was changed") {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if s.file(t, infraComposeFile) != simCompose || s.has("recreate vector") {
		t.Fatal("a refused drain must leave the node untouched")
	}
}

func TestInfraVectorExpandsTheNodeEnvironmentForTheThrowawayCheck(t *testing.T) {
	s, eng := vecEngine(t)
	d := &vectorDriver{eng}
	ok, _ := d.validate(context.Background(), simCompose, vectorup.TargetImage)
	if !ok || !s.has("validate "+vectorup.TargetImage+" validate --no-environment /etc/vector/vector.yaml env=4") {
		t.Fatalf("the check must run the new image with the switch and the three compose variables: %v", s.opLog())
	}
}

// the ledger of the Vector volume with 1,500 events not yet acknowledged (real bytes of a Vector 0.38.0 buffer, see internal/vectorup/ledger_test.go)
var simLedger1500 = []byte{0x63, 0xe4, 2, 0, 0, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0, 0, 0x86, 0xde, 2, 0, 0, 0, 0, 0}

const simBootLog1500 = `2026-12-15T18:29:40.620849Z  INFO sink{component_kind="sink" component_id=redpanda_out component_type=kafka}: vector_buffers::variants::disk_v2: buffer_id="redpanda_out" buffer_dir="/var/lib/vector/buffer/v2/redpanda_out" buffered_events=1500 buffered_bytes=291000`

func TestInfraVectorSuite_StopsTheOldVectorFirstAndShowsTheCarriedBuffer(t *testing.T) {
	s, eng := vecEngine(t)
	s.vecLedger, s.vecBootLog = simLedger1500, simBootLog1500
	run := startSuite(t, eng, vecReq())
	if run.State != "succeeded" || svcState(run, "vector") != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	ops := strings.Join(s.opLog(), "\n")
	stop, ledger, recreate := strings.Index(ops, "stop vector"), strings.Index(ops, "copy ledger"), strings.Index(ops, "recreate vector")
	if stop < 0 || ledger < stop || recreate < ledger {
		t.Fatalf("the old Vector must be stopped, its ledger read, and only then the new one created:\n%s", ops)
	}
	var carry *InfraStep
	for i := range run.Services {
		if run.Services[i].ID == "vector" {
			for j := range run.Services[i].Steps {
				if run.Services[i].Steps[j].Key == "carry" {
					carry = &run.Services[i].Steps[j]
				}
			}
		}
	}
	if carry == nil || carry.State != "done" || !strings.Contains(carry.DetailEN, "left 1500 events") || !strings.Contains(carry.DetailEN, "found 1500") {
		t.Fatalf("the step must say what was carried over: %+v", carry)
	}
}

func TestInfraVectorSuite_NewVectorThatFindsFewerEventsRollsBack(t *testing.T) {
	s, eng := vecEngine(t)
	s.vecLedger = simLedger1500
	s.vecBootLog = strings.Replace(simBootLog1500, "buffered_events=1500", "buffered_events=12", 1)
	run := startSuite(t, eng, vecReq())
	if run.State != "rolled_back" || svcState(run, "vector") != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if !strings.Contains(run.ErrorEN, "1500") || !strings.Contains(run.ErrorEN, "found only 12") {
		t.Fatalf("the refusal must name both numbers: %s", run.ErrorEN)
	}
	if s.file(t, infraComposeFile) != simCompose {
		t.Fatal("the old definition must be back, byte for byte")
	}
}

func TestInfraVectorSuite_UnreadableLedgerIsReportedNotChecked(t *testing.T) {
	_, eng := vecEngine(t) // the fake daemon's placeholder file is not a ledger
	run := startSuite(t, eng, vecReq())
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	for _, sv := range run.Services {
		for _, st := range sv.Steps {
			if st.Key == "carry" && !strings.Contains(st.DetailEN, "was not checked") {
				t.Fatalf("an unreadable ledger must be said: %+v", st)
			}
		}
	}
}

// 2.0.141 lab cluster run (defect 1): the compose file already names the target while the container runs the old Vector. The way back of a swap that fails is the image that
// RAN: a plain copy of the file would make the rollback start the new Vector again.
func TestInfraVectorSuite_AFileThatNamesTheTargetOverAnOldContainerRollsBackToTheRunningImage(t *testing.T) {
	s, eng := vecEngine(t)
	patched, _, err := vectorup.PatchCompose(simCompose, vectorup.TargetImage)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, infraComposeFile), []byte(patched), 0o644); err != nil {
		t.Fatal(err)
	}
	v, _ := eng.InfraPreview(context.Background(), vecReq())
	if row := rowOf(t, v.Overview, infraupg.SvcVector); !row.Behind || !row.Runnable {
		t.Fatalf("the container runs 0.38: behind whatever the file says: %+v", row)
	}
	s.vecBroken = true
	run := startSuite(t, eng, vecReq())
	if run.State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if got := s.file(t, infraComposeFile); !strings.Contains(got, "vector:0.38.0-alpine") || strings.Contains(got, vectorup.TargetImage) {
		t.Fatalf("the old Vector image must be back in the file:\n%s", got)
	}
	if s.vecVer != "0.38.0" {
		t.Fatalf("the old Vector must run again, it runs %q", s.vecVer)
	}
}
