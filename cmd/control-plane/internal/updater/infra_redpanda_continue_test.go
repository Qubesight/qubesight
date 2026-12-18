// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/rpupgrade"
)

// The unattended continuation of an interrupted Redpanda job (infra_redpanda_continue.go). The crash is made the way the existing door test makes it: the runner is
// stopped at a step with the executor of the real driver, so the state that is left behind (saved job state, door record, the stopped Vector and worker) is what a
// killed update service leaves; the run record says "running" like the record of a killed process.

func fastAuto(t *testing.T) {
	t.Helper()
	oldLP, oldLT, oldPP, oldPT := rpAutoLockPoll, rpAutoLockTries, rpAutoPingPoll, rpAutoPingTries
	rpAutoLockPoll, rpAutoLockTries, rpAutoPingPoll, rpAutoPingTries = 5*time.Millisecond, 400, 5*time.Millisecond, 50
	t.Cleanup(func() { rpAutoLockPoll, rpAutoLockTries, rpAutoPingPoll, rpAutoPingTries = oldLP, oldLT, oldPP, oldPT })
}

// crashAt runs the job up to step `at` and kills it there. record: the continuation record an operator-started job has written.
func crashAt(t *testing.T, s *sim, eng *Engine, at string, record bool) {
	t.Helper()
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
	if record {
		eng.rpContinueSave(rpContinueRecord{RunID: "i-crashed", Operator: "alice", StartedAt: time.Now().UTC().Format(time.RFC3339), Confirm: []string{"redpanda:downtime"}, Script: simAuthScript})
	}
	runner := &rpupgrade.Runner{Exec: &crashExec{Executor: x, at: at}, Store: rpStore{eng.rpStatePath()}, Poll: 11 * time.Second, DrainTimeout: eng.rpDrainTimeout, Now: eng.rpNow, Sleep: eng.rpSleep}
	if err := runner.Run(ctx, infraupg.RedpandaTargetRef, rd.plan); err == nil {
		t.Fatalf("the process dies at %s", at)
	}
	eng.saveInfraRun(&InfraRun{ID: "i-crashed", Service: "suite", Operator: "alice", State: "running", StartedAt: time.Now().UTC().Format(time.RFC3339),
		Services: []InfraSvcRun{{ID: "redpanda", State: "running", Steps: (&redpandaDriver{eng}).steps()}}})
}

// restart is the update service starting again over the same state directory, the host and the install (what a reboot, an OOM kill or an engine restart does).
func restart(t *testing.T, s *sim, old *Engine, hooks ...func(*Engine)) *Engine {
	t.Helper()
	fastAuto(t)
	all := append([]func(*Engine){func(e *Engine) {
		e.drivers = []infraDriver{&redpandaDriver{e}}
		e.vectorRunner, e.rpNow, e.rpSleep, e.rpDrainTimeout = old.vectorRunner, old.rpNow, old.rpSleep, old.rpDrainTimeout
		e.rpCommitRetry = rpupgrade.CommitRetry{Max: 3, Backoff: func(int) time.Duration { return time.Second }} // virtual seconds
	}}, hooks...)
	e := newEngine(context.Background(), old.Cfg, old.Store, s, old.GW, old.Trust, all...)
	s.eng = e
	return e
}

// waitAutoEnd waits until the unattended continuation is over and returns the record of its run.
func waitAutoEnd(t *testing.T, e *Engine) *InfraRun {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if !e.rpAutoActive() {
			if r := e.loadInfraRun(); r != nil && r.Terminal() {
				return r
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the unattended continuation did not end")
	return nil
}

func portOpenAndIntakeUp(t *testing.T, s *sim, why string) {
	t.Helper()
	if s.closed() || s.rpDoorFile() {
		t.Fatalf("%s: the Kafka port must be open and the record gone: closed=%v record=%v ops=%v", why, s.closed(), s.rpDoorFile(), s.opLog())
	}
	if len(s.fakeDocker.running("vector")) != 1 || len(s.fakeDocker.running("worker")) != 1 || len(s.fakeDocker.running("redpanda")) != 1 {
		t.Fatalf("%s: broker, worker and Vector must run: %v", why, s.opLog())
	}
}

// Runs 4a and 4b of the AWS test: the service dies while the OLD broker is loopback-only / while the NEW broker is. Nobody starts the job: the port opens by itself.
func TestInfraRedpandaAuto_ACrashWithTheOldBrokerClosedIsContinuedWithoutAnOperator(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "stop-worker", true) // the drain proof is done, the old broker is closed, Vector and the worker are stopped
	if !s.closed() || !s.rpDoorFile() || len(s.fakeDocker.running("vector")) != 0 {
		t.Fatalf("set-up: the door is closed and Vector is stopped: closed=%v record=%v", s.closed(), s.rpDoorFile())
	}
	e2 := restart(t, s, eng)
	run := waitAutoEnd(t, e2)
	if run.State != "succeeded" || svcState(run, "redpanda") != "succeeded" || run.Operator != "automatic" {
		t.Fatalf("the continuation must finish the job: state=%s op=%s err=%s", run.State, run.Operator, run.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "old broker closed")
	if got := s.composeImage("redpanda"); got != infraupg.RedpandaTargetRef {
		t.Fatalf("the job went forward to the new broker, not back: %s", got)
	}
	if len(retired(s)) != 1 {
		t.Fatalf("the old directory is kept, renamed: %v", retired(s))
	}
	for _, f := range []string{e2.rpStatePath(), e2.rpContinuePath()} {
		if _, err := os.Stat(f); err == nil {
			t.Fatalf("a finished job leaves no %s", f)
		}
	}
	// nothing that was done before the crash was done again
	if n := strings.Count(strings.Join(s.opLog(), "\n"), "stop redpanda"); n != 1 {
		t.Fatalf("the broker is stopped once: %v", s.opLog())
	}
}

func TestInfraRedpandaAuto_ACrashWithTheNewBrokerClosedIsContinuedWithoutAnOperator(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "bootstrap", true) // the new broker runs on an empty directory, still loopback-only, no users yet
	if !s.closed() || !s.rpDoorFile() || !strings.Contains(s.composeImage("redpanda"), "v26") {
		t.Fatalf("set-up: the new broker is closed: closed=%v record=%v", s.closed(), s.rpDoorFile())
	}
	e2 := restart(t, s, eng)
	run := waitAutoEnd(t, e2)
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "new broker closed")
	if !s.has("bootstrap") || s.topics["raw-db-logs"] != 6 {
		t.Fatalf("the continuation bootstraps the new broker with the captured shape: %v %v", s.opLog(), s.topics)
	}
}

// A record that an older build never wrote does not stop the continuation: the saved state proves that the operator confirmed this job.
func TestInfraRedpandaAuto_WithoutAContinuationRecordTheSavedStateIsEnough(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "stop-broker", false)
	run := waitAutoEnd(t, restart(t, s, eng))
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "no record")
}

// The crash left Vector stopped but the port open (the service died between the stop of Vector and the closing of the door, or after the door was reopened): intake
// is still down, so the job is continued.
func TestInfraRedpandaAuto_AStoppedVectorWithTheDoorOpenIsContinuedToo(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "quiesce-input", true) // the step never ran: nothing is stopped and the door is open
	if s.closed() {
		t.Fatal("set-up")
	}
	x := &rpExec{d: &redpandaDriver{eng}, sub: &InfraRun{}}
	if err := x.stopVector(context.Background()); err != nil { // the service died right after stopping Vector
		t.Fatal(err)
	}
	run := waitAutoEnd(t, restart(t, s, eng))
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "vector stopped")
}

// A saved job whose intake is not down (the port is open and Vector runs: an operator's job that stopped at a check) waits for its operator.
func TestInfraRedpandaAuto_AJobWithIntakeUpIsLeftToItsOperator(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "capture-shape", true)
	e2 := restart(t, s, eng)
	deadline := time.Now().Add(5 * time.Second)
	for e2.rpAutoActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if e2.rpAutoActive() || s.has("stop ") || s.has("recreate redpanda") {
		t.Fatalf("nothing is started or touched when intake runs: %v", s.opLog())
	}
	if _, err := os.Stat(e2.rpStatePath()); err != nil {
		t.Fatal("the saved state stays for the operator")
	}
}

// The continuation fails BEFORE the commit point: it is rolled back, the old broker is on its original bind and Vector runs.
func TestInfraRedpandaAuto_AContinuationThatFailsBeforeTheCommitPointRollsBack(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "bootstrap", true)
	s.failBoot = true // the cause of the crash was real: kafka-auth.sh cannot run
	e2 := restart(t, s, eng)
	run := waitAutoEnd(t, e2)
	if run.State != "rolled_back" || svcState(run, "redpanda") != "rolled_back" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "rolled back")
	if got := s.composeImage("redpanda"); got != oldRPRef {
		t.Fatalf("the old definition must be back: %s", got)
	}
	if len(retired(s)) != 0 {
		t.Fatalf("the old data directory must be back: %v", retired(s))
	}
	if _, err := os.Stat(e2.rpContinuePath()); err == nil {
		t.Fatal("a rolled back job leaves no continuation record")
	}
	if strings.Contains(run.ErrorEN, "CLOSED") {
		t.Fatalf("the port is open again: the text must not say it is closed: %s", run.ErrorEN)
	}
}

// The continuation fails AFTER the commit point: the step is repeated a bounded number of times, then the job stops with a text that says the port is closed, that
// intake is stopped, and what to do. Nothing is rolled back; an operator continues it later.
func TestInfraRedpandaAuto_AFailureAfterTheCommitPointIsRepeatedAndThenStopsWithTheText(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "start-worker", true) // resume-input is next
	s.failAt, s.failMax = "open-door", 1000
	e2 := restart(t, s, eng)
	run := waitAutoEnd(t, e2)
	if run.State != "failed" || svcState(run, "redpanda") != "failed" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	opens := 0
	for _, o := range s.opLog() {
		if strings.HasPrefix(o, "recreate redpanda "+infraupg.RedpandaTargetRef+" open failed") {
			opens++
		}
	}
	if opens != 4 { // the first try and the three repeats of the policy of restart()
		t.Fatalf("resume-input must be tried 4 times (1 + 3 repeats), was %d: %v", opens, s.opLog())
	}
	for lang, want := range map[string][]string{
		run.ErrorEN: {"THE KAFKA PORT IS CLOSED TO SENDERS", "LOG INTAKE IS STOPPED", "start the Redpanda job again", "no way back", "4 tries"},
		run.Error:   {"KAFKA PORTU GÖNDERENLERE KAPALI", "LOG GİRİŞİ DURDU", "yeniden başlatın", "4 denemede"},
	} {
		for _, w := range want {
			if !strings.Contains(lang, w) {
				t.Fatalf("the text must say %q: %s", w, lang)
			}
		}
	}
	if !s.closed() || len(retired(s)) != 1 || s.composeImage("redpanda") != infraupg.RedpandaTargetRef {
		t.Fatalf("nothing is rolled back past the commit point: closed=%v retired=%v", s.closed(), retired(s))
	}
	if st, ok, _ := (rpStore{e2.rpStatePath()}).Load(); !ok || !st.Committed {
		t.Fatalf("the saved state stays and says committed: %+v", st)
	}
	if rec, ok := e2.rpContinueLoad(); !ok || !rec.GaveUp {
		t.Fatalf("the record says the update service gave up: %+v", rec)
	}
	// the screen: the standing notice says it first, in both languages
	v, _ := e2.InfraPreview(context.Background(), rpReq())
	if !v.Notice.Active || !strings.HasPrefix(v.Notice.EN, "THE KAFKA PORT IS CLOSED TO SENDERS") || !strings.HasPrefix(v.Notice.TR, "KAFKA PORTU GÖNDERENLERE KAPALI") {
		t.Fatalf("the standing notice: %+v", v.Notice)
	}
	// it is not tried again by the next start (a service that cannot do it must not loop)...
	s.smu.Lock()
	n := len(s.ops)
	s.smu.Unlock()
	e3 := restart(t, s, e2)
	time.Sleep(100 * time.Millisecond)
	if e3.rpAutoActive() {
		t.Fatal("a job that the update service gave up is not continued by it again")
	}
	s.smu.Lock()
	grew := len(s.ops) > n
	s.smu.Unlock()
	if grew {
		t.Fatalf("nothing is touched at that start: %v", s.opLog()[n:])
	}
	// ...but the operator's start continues it (the cause is fixed) and a manual start opens the port
	s.failAt, s.failFired, s.failMax = "", false, 0
	run2 := startSuite(t, e3, rpReq())
	if run2.State != "succeeded" {
		t.Fatalf("the manual rerun must finish: state=%s err=%s", run2.State, run2.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "manual rerun")
}

// Past the commit point with the PORT OPEN and only Vector failing to start: the text says what is true (Vector is stopped), not that the port is closed.
func TestInfraRedpandaAuto_TheGiveUpTextSaysWhatIsActuallyClosed(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "start-worker", true)
	s.failAt, s.failMax = "start-vector", 1000
	run := waitAutoEnd(t, restart(t, s, eng))
	if run.State != "failed" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if s.closed() {
		t.Fatal("the door opened before Vector was started")
	}
	if !strings.Contains(run.ErrorEN, "LOG INTAKE THROUGH VECTOR IS STOPPED") || strings.Contains(run.ErrorEN, "CLOSED TO SENDERS") {
		t.Fatalf("the text must say that Vector is stopped and not that the port is closed: %s", run.ErrorEN)
	}
}

// One continuation at a time: while the update service continues the job a start from the screen is refused, with a text of its own.
func TestInfraRedpandaAuto_ADoubleStartIsRefusedWithAClearText(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "stop-worker", true)
	held, err := eng.Store.LockRun() // a patch run that is finishing keeps the continuation waiting for the run lock
	if err != nil {
		t.Fatal(err)
	}
	e2 := restart(t, s, eng)
	if !e2.rpAutoActive() {
		t.Fatal("the continuation is pending from the first moment of the start")
	}
	req := rpReq()
	if _, err := e2.InfraStart(context.Background(), req); err == nil || err != ErrInfraAutoContinue {
		t.Fatalf("a manual start while the automatic one is pending must be refused, got %v", err)
	}
	// the text the screen gets
	rec := httptest.NewRecorder()
	(&Server{Eng: e2}).infraError(rec, ErrInfraAutoContinue)
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, `"error":"auto_continue"`) || !strings.Contains(body, "continuing the interrupted Redpanda job by itself") || !strings.Contains(body, "kendiliğinden sürdürüyor") {
		t.Fatalf("the refusal must name the cause in both languages: %d %s", rec.Code, body)
	}
	held.Unlock()
	run := waitAutoEnd(t, e2)
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	// finished: a start is accepted again (and says there is nothing to do, not that a continuation runs)
	if _, err := e2.InfraStart(context.Background(), req); err == ErrInfraAutoContinue {
		t.Fatal("the refusal must end with the continuation")
	}
}

// The number of automatic starts of one job is bounded: a service that dies at the same step every time does not loop. The job waits for its operator and says so.
func TestInfraRedpandaAuto_TooManyStartsLeaveTheJobToTheOperatorWithTheTextOnTheScreen(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "stop-worker", true)
	rec, _ := eng.rpContinueLoad()
	rec.AutoStarts = rpAutoMaxStarts
	eng.rpContinueSave(rec)
	e2 := restart(t, s, eng)
	if e2.rpAutoActive() {
		t.Fatal("no automatic start is left")
	}
	time.Sleep(50 * time.Millisecond)
	if !s.closed() || !s.rpDoorFile() {
		t.Fatal("nothing is touched")
	}
	// observation O2: the run that was cut off says that the port is closed, and what to do
	r := e2.loadInfraRun()
	if r == nil || r.State != "interrupted" {
		t.Fatalf("the cut-off run is interrupted: %+v", r)
	}
	for _, w := range []string{"THE KAFKA PORT IS CLOSED TO SENDERS", "start the Redpanda job again"} {
		if !strings.Contains(r.ErrorEN, w) {
			t.Fatalf("the interrupted run must say %q: %s", w, r.ErrorEN)
		}
	}
	for _, w := range []string{"KAFKA PORTU GÖNDERENLERE KAPALI", "yeniden başlatın"} {
		if !strings.Contains(r.Error, w) {
			t.Fatalf("the Turkish text must say %q: %s", w, r.Error)
		}
	}
	// the operator's start (the old behaviour) continues it
	run := startSuite(t, e2, rpReq())
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "operator")
}

// While the update service is about to continue, the cut-off run says so (and still says the port is closed).
func TestInfraRedpandaAuto_TheInterruptedRunSaysTheServiceContinuesByItself(t *testing.T) {
	s, eng := rpEngine(t)
	crashAt(t, s, eng, "stop-worker", true)
	held, _ := eng.Store.LockRun()
	e2 := restart(t, s, eng)
	r := e2.loadInfraRun()
	if r == nil || r.State != "interrupted" || !strings.Contains(r.ErrorEN, "THE KAFKA PORT IS CLOSED TO SENDERS") || !strings.Contains(r.ErrorEN, "continuing the interrupted Redpanda job by itself") ||
		!strings.Contains(r.Error, "kendiliğinden sürdürüyor") {
		t.Fatalf("interrupted run: %+v", r)
	}
	held.Unlock()
	waitAutoEnd(t, e2)
}

// O2 for a job that FAILED (not crashed): whatever the cause, the end text says that the port is closed when it is.
func TestInfraRedpandaAuto_AFailedJobSaysThePortIsClosedWhenItIs(t *testing.T) {
	s, eng := rpEngine(t)
	s.failAt = "open-door" // past the commit point: not rolled back, the door stays closed
	run := startSuite(t, eng, rpReq())
	if run.State != "failed" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	for _, w := range []string{"THE KAFKA PORT IS CLOSED TO SENDERS", "LOG INTAKE IS STOPPED", "start the Redpanda job again"} {
		if !strings.Contains(run.ErrorEN, w) {
			t.Fatalf("the failed run must say %q: %s", w, run.ErrorEN)
		}
	}
	if !strings.Contains(run.Error, "KAFKA PORTU GÖNDERENLERE KAPALI") {
		t.Fatalf("Turkish: %s", run.Error)
	}
	// a job that was rolled back opened everything: its text must not say the port is closed
	s2, eng2 := rpEngine(t)
	s2.failBoot = true
	run2 := startSuite(t, eng2, rpReq())
	if run2.State != "rolled_back" || strings.Contains(run2.ErrorEN, "CLOSED TO SENDERS") {
		t.Fatalf("rolled back: state=%s err=%s", run2.State, run2.ErrorEN)
	}
}

// A job started from the screen saves what a continuation needs, and removes it when the job ends.
func TestInfraRedpandaAuto_AStartedJobSavesTheConfirmationAndClearsItAtTheEnd(t *testing.T) {
	s, eng := rpEngine(t)
	s.failAt = "start-vector" // stops past the commit point: the record must stay
	startSuite(t, eng, rpReq())
	rec, ok := eng.rpContinueLoad()
	if !ok || rec.Operator != "tester" || len(rec.Confirm) != 1 || rec.Confirm[0] != "redpanda:downtime" || rec.Script != simAuthScript || rec.AutoStarts != 0 {
		t.Fatalf("record: %+v %v", rec, ok)
	}
	if run := startSuite(t, eng, rpReq()); run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	if _, ok := eng.rpContinueLoad(); ok {
		t.Fatal("a finished job removes the record")
	}
}

// The service is being stopped (host shutdown, container stop) in the middle of the job: nothing is rolled back with a cancelled context; the state stays and the
// next start continues.
func TestInfraRedpandaAuto_AStopOfTheServiceIsNotARollbackAndTheNextStartContinues(t *testing.T) {
	s, eng := rpEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	eng.Docker = &cancelOnStop{DockerAPI: s, svc: "worker", cancel: cancel, s: s}
	d := &redpandaDriver{eng}
	req := rpReq()
	ov, data := eng.probeAll(ctx, req)
	_ = ov
	sub := &InfraRun{ID: "i-x", Service: "redpanda", State: "running", Steps: d.steps()}
	_, err := d.run(ctx, sub, data[infraupg.SvcRedpanda], req)
	if err == nil {
		t.Fatal("a cancelled job fails")
	}
	if !strings.Contains(err.Error(), "continues the job by itself") {
		t.Fatalf("the text says what happens next: %v", err)
	}
	if s.has("recreate redpanda " + oldRPRef + " open") {
		t.Fatalf("nothing may be rolled back: %v", s.opLog())
	}
	if st, ok, _ := (rpStore{eng.rpStatePath()}).Load(); !ok || st.RolledBack || st.RollbackStarted {
		t.Fatalf("the state must stay resumable: %+v", st)
	}
	eng.Docker = s
	run := waitAutoEnd(t, restart(t, s, eng))
	if run.State != "succeeded" {
		t.Fatalf("state=%s err=%s", run.State, run.ErrorEN)
	}
	portOpenAndIntakeUp(t, s, "after the stop")
}

// cancelOnStop cancels the context of the job when the named service is stopped: the service is being shut down at that moment.
type cancelOnStop struct {
	DockerAPI
	svc    string
	cancel context.CancelFunc
	s      *sim
}

func (c *cancelOnStop) Stop(ctx context.Context, id string, grace time.Duration) error {
	if c.s.serviceOf(id) == c.svc {
		c.cancel()
		return context.Canceled
	}
	return c.DockerAPI.Stop(ctx, id, grace)
}
