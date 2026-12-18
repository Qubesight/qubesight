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
)

func rpReq() InfraRequest {
	return InfraRequest{Services: []string{"redpanda"}, Confirm: []string{"redpanda:downtime"}, Operator: "tester",
		ConfigFiles: map[string]string{"kafka-auth.sh": simAuthScript}}
}

func rpEngine(t *testing.T) (*sim, *Engine) {
	s, eng := newSim(t)
	eng.drivers = []infraDriver{&redpandaDriver{eng}}
	return s, eng
}

func retired(s *sim) []string {
	m, _ := filepath.Glob(filepath.Join(s.dir, "redpanda_data.pre-141-*"))
	return m
}

func TestInfraRedpanda_PreviewNamesTheCostAndNeedsTheDowntimeConfirmation(t *testing.T) {
	_, eng := rpEngine(t)
	req := rpReq()
	req.Confirm = nil
	v, err := eng.InfraPreview(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	row := rowOf(t, v.Overview, infraupg.SvcRedpanda)
	if !row.Behind || row.Running != "23.2.29" || !row.Runnable || row.Reversible != infraupg.ReversalUntilOpen {
		t.Fatalf("row: %+v", row)
	}
	if len(v.Missing) != 1 || v.Missing[0] != "redpanda:downtime" || v.OK {
		t.Fatalf("missing: %v ok=%v", v.Missing, v.OK)
	}
}

func TestInfraRedpanda_HappyPathInTheSafeSequence(t *testing.T) {
	s, eng := rpEngine(t)
	run := startSuite(t, eng, rpReq())
	if run.State != "succeeded" || svcState(run, "redpanda") != "succeeded" {
		t.Fatalf("state=%s err=%s steps=%+v", run.State, run.ErrorEN, run.Services)
	}
	// the order that keeps every event: Vector stopped (no ACL change: Filebeat drops what an authorisation answer refuses), then the worker, then the broker, then the data directory, only then the new broker
	if s.has("acl-delete") || s.has("acl-create") {
		t.Fatalf("the external producer ACL must never be changed: %v", s.opLog())
	}
	oldRef := "docker.redpanda.com/redpandadata/redpanda:v23.2.29"
	seq := []string{"stop vector", "recreate redpanda " + oldRef + " closed", "stop worker", "stop redpanda", "data-init", "recreate redpanda " + infraupg.RedpandaTargetRef + " closed", "bootstrap", "start worker",
		"recreate redpanda " + infraupg.RedpandaTargetRef + " open", "start vector"}
	at := -1
	for _, want := range seq {
		i := s.index(want, at+1)
		if i < 0 {
			t.Fatalf("step %q is missing or out of order in %v", want, s.opLog())
		}
		at = i
	}
	if old := retired(s); len(old) != 1 {
		t.Fatalf("the old data directory must be kept, renamed: %v", old)
	} else if b, _ := os.ReadFile(filepath.Join(old[0], "segment.log")); string(b) != "old data" {
		t.Fatal("the retired directory must hold the old data untouched")
	}
	if got := s.composeImage("redpanda"); got != infraupg.RedpandaTargetRef {
		t.Fatalf("compose image: %s", got)
	}
	// the passwords reached the script by standard input, the captured shape travelled along (replicas clamped to the one broker), nothing leaked into the log
	s.smu.Lock()
	in := s.lastBootIn
	s.smu.Unlock()
	if !strings.Contains(in, "QS_KAFKA_TOPIC_SHAPE=\"raw-db-logs=6:1 filebeat-db-logs=1:1\"") || !strings.Contains(in, "export RPK_PASS=") || !strings.Contains(in, "kafka-auth.sh") {
		t.Fatalf("bootstrap input: %q", in)
	}
	for _, e := range []string{run.Error, run.ErrorEN} {
		if strings.Contains(e, strings.Repeat("a", 24)) {
			t.Fatal("a password leaked into the run record")
		}
	}
	if s.topics["raw-db-logs"] != 6 {
		t.Fatalf("the topic shape of the old broker must be restored: %v", s.topics)
	}
	if _, err := os.Stat(eng.rpStatePath()); err == nil {
		t.Fatal("a finished job must not leave its saved state behind")
	}
	if st := eng.InfraState(context.Background()); st.Overview.Notice.Active {
		t.Fatalf("nothing is behind after the run: %+v", st.Overview.Notice)
	}
}

func TestInfraRedpanda_FailureBeforeIntakeReopensRollsBack(t *testing.T) {
	s, eng := rpEngine(t)
	s.failBoot = true
	run := startSuite(t, eng, rpReq())
	if run.State != "rolled_back" || svcState(run, "redpanda") != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if len(retired(s)) != 0 {
		t.Fatalf("the old directory must be back under its name: %v", retired(s))
	}
	if b, _ := os.ReadFile(filepath.Join(s.dir, "redpanda_data", "segment.log")); string(b) != "old data" {
		t.Fatal("the old data must be back in place")
	}
	if failed, _ := filepath.Glob(filepath.Join(s.dir, "redpanda_data.failed-141-*")); len(failed) != 1 {
		t.Fatalf("the directory the new broker created is set aside, not deleted: %v", failed)
	}
	if s.file(t, infraComposeFile) != simCompose {
		t.Fatal("the old definition must be back, byte for byte")
	}
	if s.has("acl-delete") || s.has("acl-create") || s.index("start vector", 0) < 0 {
		t.Fatalf("the way back only starts Vector again; the producer ACL was never changed: %v", s.opLog())
	}
	if len(s.fakeDocker.running("worker")) != 1 || len(s.fakeDocker.running("vector")) != 1 {
		t.Fatal("worker and Vector must run again")
	}
}

func TestInfraRedpanda_FailureAfterIntakeReopenedStopsAndResumes(t *testing.T) {
	s, eng := rpEngine(t)
	s.failFlow = true
	// the last step cannot prove the flow: the new broker's worker group stays in a rebalance
	run := startSuite(t, eng, rpReq())
	if run.State != "failed" || svcState(run, "redpanda") != "failed" {
		t.Fatalf("after intake reopened there is no automatic way back: state=%s err=%s", run.State, run.ErrorEN)
	}
	if !strings.Contains(run.ErrorEN, "kept") {
		t.Fatalf("the text must say the old directory is kept: %s", run.ErrorEN)
	}
	if _, err := os.Stat(eng.rpStatePath()); err != nil {
		t.Fatal("the saved state must stay so the job can be continued")
	}
	// the cause is fixed; the same job is started again and continues from its saved step (the broker is already new: the row is "unfinished", not behind, and says so)
	s.failFlow = false
	v, _ := eng.InfraPreview(context.Background(), rpReq())
	row := rowOf(t, v.Overview, infraupg.SvcRedpanda)
	if row.Behind || !row.Unfinished || row.State != "unfinished" || !row.Runnable {
		t.Fatalf("an interrupted job must be continuable and named unfinished: %+v", row)
	}
	if !v.Notice.Active || !strings.Contains(v.Notice.EN, "final check did not pass") {
		t.Fatalf("the notice must say the update is done and the final check did not pass: %+v", v.Notice)
	}
	before := len(s.opLog())
	run2 := startSuite(t, eng, rpReq())
	if run2.State != "succeeded" {
		t.Fatalf("resume: state=%s err=%s", run2.State, run2.ErrorEN)
	}
	for _, o := range s.opLog()[before:] {
		if strings.HasPrefix(o, "stop ") || strings.HasPrefix(o, "recreate ") || o == "bootstrap" {
			t.Fatalf("a resumed job must not repeat finished steps: %s", o)
		}
	}
	if _, err := os.Stat(eng.rpStatePath()); err == nil {
		t.Fatal("the finished job must remove its saved state")
	}
}

// Live traffic never leaves the worker group at exactly zero lag. The single-server step used `TotalLag > 0` (the cluster step had been given a fixed allowance after the
// AWS cluster test); both now use the one rate-relative rule of internal/caughtup.
func TestInfraRedpanda_VerifyFlowAcceptsTheLagOfLiveTraffic(t *testing.T) {
	s, eng := rpEngine(t)
	s.liveLag = 300
	old := rpFlowPolicy
	rpFlowPolicy.MinSpan = 3 * time.Millisecond
	t.Cleanup(func() { rpFlowPolicy = old })
	run := startSuite(t, eng, rpReq())
	if run.State != "succeeded" || svcState(run, "redpanda") != "succeeded" {
		t.Fatalf("a worker that is 300 events behind while it commits is caught up: state=%s err=%s", run.State, run.ErrorEN)
	}
}

func TestInfraRedpanda_VerifyFlowStillRefusesAWorkerThatStoppedCommitting(t *testing.T) {
	s, eng := rpEngine(t)
	s.liveLag, s.lagStuck = 300, true
	oldPol, oldWait := rpFlowPolicy, infraAnswerWait
	rpFlowPolicy.MinSpan = 3 * time.Millisecond
	infraAnswerWait = 300 * time.Millisecond
	t.Cleanup(func() { rpFlowPolicy, infraAnswerWait = oldPol, oldWait })
	run := startSuite(t, eng, rpReq())
	if run.State != "failed" || svcState(run, "redpanda") != "failed" {
		t.Fatalf("a worker that holds events and does not commit must be refused: state=%s err=%s", run.State, run.ErrorEN)
	}
	if _, err := os.Stat(eng.rpStatePath()); err != nil {
		t.Fatal("the saved state must stay so the final check can be run again")
	}
}

func TestInfraRedpanda_RefusesWhatItCannotDoSafely(t *testing.T) {
	cases := map[string]func(s *sim, eng *Engine){
		"no_secrets": func(s *sim, eng *Engine) {
			_ = os.WriteFile(filepath.Join(s.dir, ".env"), []byte("KAFKA_SASL_ENABLED=true\n"), 0o600)
		},
		"data_dir": func(s *sim, eng *Engine) {
			_ = os.WriteFile(filepath.Join(s.dir, ".env"), []byte("QUBESIGHT_DATA_DIR=/srv/elsewhere\nKAFKA_SASL_ENABLED=\n"), 0o600)
		},
		"script_old":        func(s *sim, eng *Engine) {},
		"cluster_unhealthy": func(s *sim, eng *Engine) { s.rpHealthy = false },
	}
	for code, mutate := range cases {
		t.Run(code, func(t *testing.T) {
			s, eng := rpEngine(t)
			mutate(s, eng)
			req := rpReq()
			if code == "script_old" {
				req.ConfigFiles = map[string]string{"kafka-auth.sh": "#!/bin/bash\n"}
			}
			v, _ := eng.InfraPreview(context.Background(), req)
			row := rowOf(t, v.Overview, infraupg.SvcRedpanda)
			found := false
			for _, b := range row.Blocks {
				found = found || b.Code == code
			}
			if row.Runnable || !found {
				t.Fatalf("want a refusal %q, got %+v", code, row.Blocks)
			}
			if s.has("stop ") || len(retired(s)) != 0 {
				t.Fatal("nothing may be touched")
			}
		})
	}
}

func TestInfraRedpanda_WithoutSASLTopicsAreCreatedDirectly(t *testing.T) {
	s, eng := rpEngine(t)
	s.sasl, s.enforced = false, false
	_ = os.WriteFile(filepath.Join(s.dir, ".env"), []byte("KAFKA_SASL_ENABLED=\n"), 0o600)
	run := startSuite(t, eng, InfraRequest{Services: []string{"redpanda"}, Confirm: []string{"redpanda:downtime"}, Operator: "tester"})
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if s.has("bootstrap") || !s.has("topic-create raw-db-logs") || !s.has("topic-create filebeat-db-logs") {
		t.Fatalf("an installation without SASL creates its topics with rpk and runs no script: %v", s.opLog())
	}
	if s.has("acl-delete") {
		t.Fatal("no ACL exists without SASL")
	}
}

// The door (infra_redpanda_door.go) shuts every sender on another machine out, so the quiet gate passes by construction. A sender on the SERVER itself still reaches
// a loopback publication: it stops the job BEFORE the drain, with nothing lost. The old code revoked the write ACL here and the Filebeat dropped what it sent next
// (TOPIC_AUTHORIZATION_FAILED is a permanent error in its Kafka output; measured, docs/testing/2.0.141/lab-cluster/filebeat-quiesce).
func TestInfraRedpanda_RefusesToGoOnWhileFilebeatStillWrites(t *testing.T) {
	s, eng := rpEngine(t)
	s.fbMoving, s.fbLoopback = true, true
	run := startSuite(t, eng, rpReq())
	if run.State != "rolled_back" && run.State != "failed" {
		t.Fatalf("a sender that still writes must stop the job: state=%s", run.State)
	}
	if !strings.Contains(run.ErrorEN, "Filebeat senders are still writing") || !strings.Contains(run.ErrorEN, "no ACL was touched") {
		t.Fatalf("the text must say why and what to do: %s", run.ErrorEN)
	}
	if s.has("acl-delete") || s.has("acl-create") {
		t.Fatalf("no ACL may be touched: %v", s.opLog())
	}
	if s.has("stop worker") || s.has("stop redpanda") || len(retired(s)) != 0 {
		t.Fatalf("nothing may be stopped or renamed past the quiesce: %v", s.opLog())
	}
	if len(s.fakeDocker.running("worker")) != 1 || len(s.fakeDocker.running("vector")) != 1 {
		t.Fatal("worker and Vector must run again")
	}
	if s.closed() || s.rpDoorFile() {
		t.Fatalf("the way back must leave the broker on its configured address: closed=%v record=%v", s.closed(), s.rpDoorFile())
	}
}
