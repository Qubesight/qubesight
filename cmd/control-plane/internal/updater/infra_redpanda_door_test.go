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
	"github.com/qubesight/control-plane/internal/rpupgrade"
)

func (s *sim) rpDoorFile() bool {
	_, err := os.Stat(filepath.Join(s.eng.Store.Dir, "redpanda-door.json"))
	return err == nil
}

const oldRPRef = "docker.redpanda.com/redpandadata/redpanda:v23.2.29"

// the door state of every broker recreate, in order: "old-closed", "new-closed", "new-open", ...
func doorOps(s *sim) []string {
	var out []string
	for _, o := range s.opLog() {
		if strings.HasPrefix(o, "recreate redpanda ") {
			out = append(out, o)
		}
	}
	return out
}

// Exposure 1 (an idle sender starts writing between the drain proof and the broker stop): the old broker is closed BEFORE the drain, so no sender reaches it between
// the proof and the stop. Exposure 2 (in-flight drops while the new broker is set up, SASL-less / user-before-ACL window): the new broker starts closed and opens
// only after bootstrap, the worker and the final check of the users. Exposure 3 (rollback after bootstrap, before resume-input): nothing was accepted from outside
// by the new broker, so putting the old data back loses nothing.
func TestInfraRedpandaDoor_IsClosedBeforeTheDrainAndOpensOnlyWhenTheNewBrokerIsReady(t *testing.T) {
	s, eng := rpEngine(t)
	_ = os.WriteFile(filepath.Join(s.dir, ".env"), append([]byte("QS_KAFKA_PLAIN_BIND=192.0.2.3\nKAFKA_PORT=19092\n"), []byte(s.file(t, ".env"))...), 0o600)
	envBefore := s.file(t, ".env")
	run := startSuite(t, eng, rpReq())
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	ops := s.opLog()
	idx := func(prefix string, from int) int {
		for i := from; i < len(ops); i++ {
			if strings.HasPrefix(ops[i], prefix) {
				return i
			}
		}
		t.Fatalf("%q missing after %d in %v", prefix, from, ops)
		return -1
	}
	closeOld := idx("recreate redpanda "+oldRPRef+" closed", 0)
	if idx("stop vector", 0) > closeOld {
		t.Fatalf("Vector stops first: %v", ops)
	}
	stopWorker := idx("stop worker", 0)
	stopBroker := idx("stop redpanda", 0)
	if !(closeOld < stopWorker && closeOld < stopBroker) {
		t.Fatalf("the old broker must be closed before the drain proof and its stop: %v", ops)
	}
	startNew := idx("recreate redpanda "+infraupg.RedpandaTargetRef+" closed", 0)
	boot := idx("bootstrap", 0)
	startWorker := idx("start worker", 0)
	open := idx("recreate redpanda "+infraupg.RedpandaTargetRef+" open", 0)
	vec := idx("start vector", open)
	if !(stopBroker < startNew && startNew < boot && boot < startWorker && startWorker < open && open < vec) {
		t.Fatalf("the new broker starts closed, is bootstrapped, and opens only then (before Vector): %v", ops)
	}
	// nothing opened it in between
	for _, o := range doorOps(s) {
		if strings.HasSuffix(o, " open") && !strings.Contains(o, infraupg.RedpandaTargetRef) {
			t.Fatalf("an open recreate before the end: %s", o)
		}
	}
	if n := strings.Count(strings.Join(doorOps(s), "\n"), " open"); n != 1 {
		t.Fatalf("exactly one open recreate (resume-input): %v", doorOps(s))
	}
	// the original bind is never edited and the open recreate carries no override at all: .env applies exactly (BIND_PUBLIC / QS_KAFKA_PLAIN_BIND / KAFKA_PORT)
	if s.file(t, ".env") != envBefore {
		t.Fatal(".env must not be touched by the door")
	}
	dops := doorOps(s)
	s.smu.Lock()
	defer s.smu.Unlock()
	for i, env := range s.rpEnvs {
		closedCall := strings.HasSuffix(dops[i], " closed")
		if closedCall && (len(env) != 1 || env["QS_KAFKA_PLAIN_BIND"] != "127.0.0.1") {
			t.Fatalf("the closing recreate sets exactly QS_KAFKA_PLAIN_BIND=127.0.0.1: %v", env)
		}
		if !closedCall && len(env) != 0 {
			t.Fatalf("the opening recreate sets nothing, so .env applies as it is: %v", env)
		}
	}
	if s.doorClosed || s.rpDoorFile() {
		t.Fatalf("a finished job leaves the door open and no record: closed=%v record=%v", s.doorClosed, s.rpDoorFile())
	}
}

// A sender on another machine is shut out by the closed port: the quiet gate passes (it is the proof), the job runs. With the old code the gate failed here and the
// customer had to stop Filebeat by hand on every source server.
func TestInfraRedpandaDoor_ASenderOnAnotherMachineNoLongerStopsTheJob(t *testing.T) {
	s, eng := rpEngine(t)
	s.fbMoving = true
	run := startSuite(t, eng, rpReq())
	if run.State != "succeeded" {
		t.Fatalf("a sender that cannot connect must not stop the job: state=%s err=%s", run.State, run.ErrorEN)
	}
}

// The last guard: the port could not be closed for a sender (a sender on the server itself). Text says why; the way back opens the broker and starts Vector.
func TestInfraRedpandaDoor_ALoopbackSenderStopsTheJobWithTheReason(t *testing.T) {
	s, eng := rpEngine(t)
	s.fbMoving, s.fbLoopback = true, true
	run := startSuite(t, eng, rpReq())
	if run.State != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	for _, want := range []string{"Filebeat senders are still writing", "127.0.0.1", "sender on this server"} {
		if !strings.Contains(run.ErrorEN, want) {
			t.Fatalf("the text must say %q: %s", want, run.ErrorEN)
		}
	}
}

// Rollback from every step: the way back ends with the old broker on its ORIGINAL bind (no override, no record) and Vector, worker running.
func TestInfraRedpandaDoor_RollbackFromEveryStepLeavesTheDoorOpen(t *testing.T) {
	cases := []struct{ at, name string }{
		{"stop-vector", "Vector cannot be stopped"},
		{"close-door", "the broker cannot be recreated closed"},
		{"stop-worker", "the worker cannot be stopped"},
		{"stop-broker", "the broker cannot be stopped"},
		{"data-init", "the new directory cannot be prepared"},
		{"start-new", "the new broker cannot be started"},
		{"bootstrap", "kafka-auth.sh fails"},
		{"start-worker", "the worker cannot be started"},
	}
	for _, c := range cases {
		t.Run(c.at, func(t *testing.T) {
			s, eng := rpEngine(t)
			if c.at == "bootstrap" {
				s.failBoot = true
			} else {
				s.failAt = c.at
			}
			run := startSuite(t, eng, rpReq())
			if run.State != "rolled_back" {
				t.Fatalf("%s: state=%s err=%s", c.name, run.State, run.ErrorEN)
			}
			if s.closed() || s.rpDoorFile() {
				t.Fatalf("%s: the broker must be back on its configured bind: closed=%v record=%v ops=%v", c.name, s.closed(), s.rpDoorFile(), s.opLog())
			}
			if got := s.composeImage("redpanda"); got != oldRPRef {
				t.Fatalf("%s: the old definition must be back: %s", c.name, got)
			}
			if rp := s.fakeDocker.running("redpanda"); len(rp) != 1 {
				t.Fatalf("%s: the old broker must run", c.name)
			}
			if len(s.fakeDocker.running("worker")) != 1 || len(s.fakeDocker.running("vector")) != 1 {
				t.Fatalf("%s: worker and Vector must run: %v", c.name, s.opLog())
			}
			if len(retired(s)) != 0 {
				t.Fatalf("%s: the old data directory must be back", c.name)
			}
			// a closed door was never followed by an open one on the NEW broker (nothing could have reached it)
			for _, o := range doorOps(s) {
				if strings.Contains(o, infraupg.RedpandaTargetRef+" open") {
					t.Fatalf("%s: the new broker must not have been opened: %v", c.name, doorOps(s))
				}
			}
			dops := doorOps(s)
			s.smu.Lock()
			for i, env := range s.rpEnvs {
				if strings.HasSuffix(dops[i], " open") && len(env) != 0 {
					t.Errorf("%s: the way back recreates without an override: %v", c.name, env)
				}
			}
			s.smu.Unlock()
		})
	}
}

// After resume-input began the new broker may hold events from outside senders: a failure there is NOT rolled back (the old directory would replace it); the job
// is run again and continues at that step.
func TestInfraRedpandaDoor_AFailureWhenOpeningIsNotRolledBackAndTheRerunContinues(t *testing.T) {
	for _, at := range []string{"open-door", "start-vector"} {
		t.Run(at, func(t *testing.T) {
			s, eng := rpEngine(t)
			s.failAt = at
			run := startSuite(t, eng, rpReq())
			if run.State != "failed" {
				t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
			}
			if len(retired(s)) != 1 {
				t.Fatalf("the old directory stays retired, not put back over a broker that may hold events: %v", retired(s))
			}
			if _, err := os.Stat(eng.rpStatePath()); err != nil {
				t.Fatal("the saved state must stay")
			}
			run2 := startSuite(t, eng, rpReq())
			if run2.State != "succeeded" {
				t.Fatalf("the rerun must continue: state=%s err=%s", run2.State, run2.ErrorEN)
			}
			if s.closed() || s.rpDoorFile() || len(s.fakeDocker.running("vector")) != 1 {
				t.Fatalf("after the rerun the door is open and Vector runs: closed=%v record=%v", s.closed(), s.rpDoorFile())
			}
		})
	}
}

// the update service dies with the door closed (job state saved): the next start leaves it to the job, the preview says so, and the rerun continues and opens it.
func TestInfraRedpandaDoor_ACrashInTheMiddleIsContinuedAndOpensTheDoor(t *testing.T) {
	s, eng := rpEngine(t)
	ctx := context.Background()
	d := &redpandaDriver{eng}
	_, data := d.probe(ctx, rpReq())
	rd := data.(rpData)
	x := &rpExec{d: d, sub: &InfraRun{}, data: rd, script: rd.script}
	var steps []rpupgrade.Step
	for _, st := range rd.plan.Steps {
		if st.Kind != rpupgrade.KindDeliverImage {
			steps = append(steps, st)
		}
	}
	rd.plan.Steps = steps
	crash := &crashExec{Executor: x, at: "stop-broker"}
	runner := &rpupgrade.Runner{Exec: crash, Store: rpStore{eng.rpStatePath()}, Poll: 11 * time.Second, DrainTimeout: eng.rpDrainTimeout, Now: eng.rpNow, Sleep: eng.rpSleep}
	if err := runner.Run(ctx, infraupg.RedpandaTargetRef, rd.plan); err == nil {
		t.Fatal("the process dies at stop-broker")
	}
	if !s.closed() || !s.rpDoorFile() {
		t.Fatalf("the door is closed and recorded when the service dies: closed=%v record=%v", s.closed(), s.rpDoorFile())
	}
	// the service starts again. Since the update service continues such a job by itself (infra_redpanda_continue_test.go) this test covers the rest: the update
	// service that has given up (or ran out of automatic starts) leaves the unfinished job and its door to the operator, whose rerun continues it
	eng.rpContinueSave(rpContinueRecord{GaveUp: true})
	eng2 := newEngine(ctx, eng.Cfg, eng.Store, s, eng.GW, eng.Trust, func(e *Engine) { e.drivers = []infraDriver{&redpandaDriver{e}} })
	eng2.recoverRedpandaDoor(ctx)
	if !s.closed() || !s.rpDoorFile() {
		t.Fatal("an unfinished job keeps its door until it is continued or rolled back")
	}
	v, _ := eng2.InfraPreview(ctx, rpReq())
	row := rowOf(t, v.Overview, infraupg.SvcRedpanda)
	notes := ""
	for _, n := range row.Notes {
		notes += n.EN + "\n"
	}
	if !strings.Contains(notes, "published on the local address only") {
		t.Fatalf("the preview must say the port is closed: %q", notes)
	}
	run := startSuite(t, eng2, rpReq())
	if run.State != "succeeded" {
		t.Fatalf("the rerun continues from the saved step: state=%s err=%s", run.State, run.ErrorEN)
	}
	if s.closed() || s.rpDoorFile() || len(s.fakeDocker.running("vector")) != 1 {
		t.Fatalf("closed=%v record=%v", s.closed(), s.rpDoorFile())
	}
}

// a record with no job behind it (the service died between the record and the saved state, or after a rolled-back job) is opened at start, and Vector is started
func TestInfraRedpandaDoor_AnOrphanRecordIsOpenedAtStart(t *testing.T) {
	s, eng := rpEngine(t)
	ctx := context.Background()
	x := &rpExec{d: &redpandaDriver{eng}, sub: &InfraRun{}}
	if err := x.closeDoor(ctx); err != nil {
		t.Fatal(err)
	}
	if err := x.stopVector(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.closed() || len(s.fakeDocker.running("vector")) != 0 {
		t.Fatal("set-up: closed with Vector stopped")
	}
	eng.recoverRedpandaDoor(ctx)
	if s.closed() || s.rpDoorFile() || len(s.fakeDocker.running("vector")) != 1 {
		t.Fatalf("closed=%v record=%v", s.closed(), s.rpDoorFile())
	}
}

// crashExec stops the run at a step like a killed process: the step before it finished, this one never ran, nothing after it (no rollback is attempted).
type crashExec struct {
	rpupgrade.Executor
	at string
}

func (c *crashExec) Run(ctx context.Context, s rpupgrade.Step) (string, error) {
	if string(s.Kind) == c.at {
		return "", context.Canceled
	}
	return c.Executor.Run(ctx, s)
}

// Found on AWS (2.0.141 single-door test, run 3): the new broker was stopped after the door was closed and the step waited the full 15 minutes ("wait-cluster:
// timed out after 15m0s: the broker is not running") before it rolled back, with the outside Kafka port closed the whole time. A container that has exited does
// not come back by waiting: the wait must give up after a few looks.
func TestInfraRedpandaWaitGivesUpEarlyWhenTheBrokerContainerHasExited(t *testing.T) {
	s, eng := rpEngine(t)
	ctx := context.Background()
	old := infraAnswerWait
	infraAnswerWait = 30 * time.Second // the test's polls are 1 ms: only the early give-up can finish this quickly
	defer func() { infraAnswerWait = old }()
	r, ok := eng.brokerReplica(ctx)
	if !ok {
		t.Fatal("no broker container in the fake")
	}
	if err := s.fakeDocker.Stop(ctx, r.ID, time.Second); err != nil {
		t.Fatal(err)
	}
	x := &rpExec{d: &redpandaDriver{eng}, sub: &InfraRun{}}
	start := time.Now()
	err := x.waitBrokerHealthy(ctx)
	if err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("an exited broker must fail the wait with its state, got: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the wait went on for %s instead of giving up", time.Since(start))
	}
}

// a broker that is only slow to become healthy (running, health not yet true) is still waited for
func TestInfraRedpandaWaitStillWaitsForASlowButRunningBroker(t *testing.T) {
	s, eng := rpEngine(t)
	ctx := context.Background()
	s.rpHealthy = false
	go func() { time.Sleep(200 * time.Millisecond); s.smu.Lock(); s.rpHealthy = true; s.smu.Unlock() }()
	x := &rpExec{d: &redpandaDriver{eng}, sub: &InfraRun{}}
	if err := x.waitBrokerHealthy(ctx); err != nil {
		t.Fatalf("a running broker that becomes healthy must pass: %v", err)
	}
}

// a broker that the engine keeps restarting (it cannot start) is "running" at most polls: the restart count ends the wait
func TestInfraRedpandaWaitGivesUpWhenTheBrokerContainerKeepsRestarting(t *testing.T) {
	s, eng := rpEngine(t)
	ctx := context.Background()
	old := infraAnswerWait
	infraAnswerWait = 30 * time.Second
	defer func() { infraAnswerWait = old }()
	s.rpHealthy = false
	eng.Docker = &restartingDocker{DockerAPI: eng.Docker}
	x := &rpExec{d: &redpandaDriver{eng}, sub: &InfraRun{}}
	start := time.Now()
	err := x.waitBrokerHealthy(ctx)
	if err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Fatalf("a broker in a restart loop must fail the wait, got: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the wait went on for %s", time.Since(start))
	}
}

// restartingDocker reports one more restart of the broker at every look, as an engine does for a container that dies at start.
type restartingDocker struct {
	DockerAPI
	n int
}

func (r *restartingDocker) Replicas(ctx context.Context, service string) ([]Replica, error) {
	reps, err := r.DockerAPI.Replicas(ctx, service)
	if service == "redpanda" {
		r.n++
		for i := range reps {
			reps[i].Restarts = r.n
			reps[i].Health = "starting"
		}
	}
	return reps, err
}
