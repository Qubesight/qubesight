// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fake records every call; failAt makes one call fail ("apply:n2", "gate:n1", ...).
type fake struct {
	calls   []string
	failAt  map[string]error
	opened  map[string]Opened // what Apply reports when it fails
	clock   *time.Time
	step    time.Duration
	finish  []bool
	rollbks []string
}

func (f *fake) rec(s string) {
	f.calls = append(f.calls, s)
	if f.clock != nil {
		*f.clock = f.clock.Add(f.step)
	}
}
func (f *fake) err(k string) error { return f.failAt[k] }

func (f *fake) Prepare(ctx context.Context, p Plan) error { f.rec("prepare"); return f.err("prepare") }
func (f *fake) Quiesce(ctx context.Context, n string) error {
	f.rec("quiesce:" + n)
	return f.err("quiesce:" + n)
}
func (f *fake) Stop(ctx context.Context, n string) error {
	f.rec("stop:" + n)
	return f.err("stop:" + n)
}
func (f *fake) Apply(ctx context.Context, n string) (Opened, error) {
	f.rec("apply:" + n)
	if e := f.err("apply:" + n); e != nil {
		return f.opened[n], e
	}
	return MaybeOpened, nil
}
func (f *fake) Gate(ctx context.Context, n string) error {
	f.rec("gate:" + n)
	return f.err("gate:" + n)
}
func (f *fake) Commit(ctx context.Context, n string) error {
	f.rec("commit:" + n)
	return f.err("commit:" + n)
}
func (f *fake) Rollback(ctx context.Context, n string, k RollbackKind) error {
	kk := "start"
	if k == RestoreOnly {
		kk = "only"
	}
	f.rec("rollback:" + n + ":" + kk)
	f.rollbks = append(f.rollbks, n+":"+kk)
	return f.err("rollback:" + n)
}
func (f *fake) Finish(ctx context.Context, ok bool) error {
	f.rec(fmt.Sprintf("finish:%v", ok))
	f.finish = append(f.finish, ok)
	return nil
}

func newFake() *fake {
	t := time.Unix(1000, 0)
	return &fake{failAt: map[string]error{}, opened: map[string]Opened{}, clock: &t, step: time.Second}
}
func (f *fake) now() time.Time { return *f.clock }

func run(t *testing.T, p Plan, f *fake) (Result, error) {
	t.Helper()
	var ev []Event
	res, err := Run(context.Background(), p, f, func(e Event) { ev = append(ev, e) }, f.now)
	if len(ev) == 0 {
		t.Fatal("the run wrote no journal events")
	}
	return res, err
}

func calls(f *fake) string { return strings.Join(f.calls, " ") }

func TestRollingOrderAndGateBetweenNodes(t *testing.T) {
	f := newFake()
	res, err := run(t, Plan{Service: "clickhouse", Mode: ModeRolling, TargetGen: 2, Order: []string{"n2", "n1"}}, f)
	if err != nil {
		t.Fatal(err)
	}
	want := "prepare quiesce:n2 stop:n2 apply:n2 gate:n2 commit:n2 quiesce:n1 stop:n1 apply:n1 gate:n1 commit:n1 finish:true"
	if calls(f) != want {
		t.Fatalf("order\n got %s\nwant %s", calls(f), want)
	}
	if len(res.Nodes) != 2 || !res.Nodes[0].Done || res.Outage != 0 {
		t.Fatalf("result %+v: a rolling run with two nodes has no service outage by design", res)
	}
	if res.Nodes[0].Down <= 0 {
		t.Fatal("the per-node downtime must be measured")
	}
}

func TestRollingGateFailureStopsBeforeNextNode(t *testing.T) {
	f := newFake()
	f.failAt["gate:n2"] = errors.New("replica is readonly")
	res, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n2", "n1"}}, f)
	var re *RunError
	if !errors.As(err, &re) || re.Node != "n2" || re.Step != "apply" || !errors.Is(err, ErrPointOfNoReturn) {
		t.Fatalf("a failed gate after the start is the point of no return: %v", err)
	}
	if strings.Contains(calls(f), "n1") || strings.Contains(calls(f), "rollback") {
		t.Fatalf("the next node must not be touched and no rollback attempted: %s", calls(f))
	}
	if f.finish[0] {
		t.Fatal("Finish(ok=false) expected")
	}
	if res.StoppedAt != "n2" || res.Opened != MaybeOpened {
		t.Fatalf("%+v", res)
	}
}

func TestApplyFailureBeforeOpenRollsBackToOld(t *testing.T) {
	f := newFake()
	f.failAt["apply:n2"] = errors.New("compose up: no such image")
	f.opened["n2"] = NotOpened
	res, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n2", "n1"}}, f)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatalf("%v", err)
	}
	if !reflect.DeepEqual(f.rollbks, []string{"n2:start"}) {
		t.Fatalf("rollback %v", f.rollbks)
	}
	if strings.Contains(calls(f), "gate") || strings.Contains(calls(f), "n1") {
		t.Fatalf("%s", calls(f))
	}
	if len(res.RolledBack) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestApplyFailureAfterOpenIsNotRolledBack(t *testing.T) {
	f := newFake()
	f.failAt["apply:n2"] = errors.New("container exited")
	f.opened["n2"] = MaybeOpened
	_, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n2"}}, f)
	if !errors.Is(err, ErrPointOfNoReturn) || len(f.rollbks) != 0 {
		t.Fatalf("%v / %v", err, f.rollbks)
	}
}

// A node that only changes the image of the SAME version (Plan.Refresh) is put back on the old image when its gate fails: the same binary read the data directory,
// so the point of no return of a version change does not apply. A node that changes the version stays a point of no return (TestRollingGateFailureStopsBeforeNextNode).
func TestRefreshGateFailureRollsBackToTheOldImage(t *testing.T) {
	f := newFake()
	f.failAt["gate:n2"] = errors.New("the new image does not answer")
	res, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n2", "n1"}, Refresh: []string{"n2", "n1"}}, f)
	if !errors.Is(err, ErrRolledBack) || errors.Is(err, ErrPointOfNoReturn) {
		t.Fatalf("a failed gate of an image refresh is rolled back: %v", err)
	}
	if !reflect.DeepEqual(f.rollbks, []string{"n2:start"}) || strings.Contains(calls(f), "n1") {
		t.Fatalf("rollback %v calls %s", f.rollbks, calls(f))
	}
	if res.Opened != NotOpened || len(res.RolledBack) != 1 || f.finish[0] {
		t.Fatalf("%+v", res)
	}
	// the same failure on a node that changes the version is not rolled back
	g := newFake()
	g.failAt["gate:n2"] = errors.New("the new image does not answer")
	if _, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n2"}, Refresh: []string{"n1"}}, g); !errors.Is(err, ErrPointOfNoReturn) || len(g.rollbks) != 0 {
		t.Fatalf("%v / %v", err, g.rollbks)
	}
}

func TestQuiesceFailureChangesNothing(t *testing.T) {
	f := newFake()
	f.failAt["quiesce:n2"] = errors.New("queue not empty")
	_, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n2", "n1"}}, f)
	var re *RunError
	if !errors.As(err, &re) || re.Step != "quiesce" || re.Class != nil {
		t.Fatalf("%v", err)
	}
	if strings.Contains(calls(f), "stop:") {
		t.Fatalf("%s", calls(f))
	}
	if len(f.rollbks) != 0 {
		t.Fatalf("nothing was stopped, so nothing is put back: %v", f.rollbks)
	}
}

func TestPrepareFailureTouchesNoNode(t *testing.T) {
	f := newFake()
	f.failAt["prepare"] = errors.New("image missing")
	_, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n1"}}, f)
	if err == nil || calls(f) != "prepare finish:false" {
		t.Fatalf("%v %s", err, calls(f))
	}
}

func TestAllStopStopsEveryoneBeforeTheFirstStart(t *testing.T) {
	f := newFake()
	res, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"a", "b"}}, f)
	if err != nil {
		t.Fatal(err)
	}
	want := "prepare quiesce:a quiesce:b stop:a stop:b apply:a gate:a commit:a apply:b gate:b commit:b finish:true"
	if calls(f) != want {
		t.Fatalf("\n got %s\nwant %s", calls(f), want)
	}
	if res.Outage <= 0 {
		t.Fatal("an all-stop run must measure the service outage")
	}
	if res.Nodes[1].Down <= res.Nodes[0].Down {
		t.Fatal("the node started last was down longer")
	}
}

func TestAllStopFirstNodeFailsBeforeOpenRestartsEveryone(t *testing.T) {
	f := newFake()
	f.failAt["apply:a"] = errors.New("config error")
	f.opened["a"] = NotOpened
	_, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"a", "b"}}, f)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.rollbks, []string{"a:start", "b:start"}) {
		t.Fatalf("both nodes are put back on the old version: %v", f.rollbks)
	}
}

func TestAllStopSecondNodeFailsBeforeOpenLeavesItStopped(t *testing.T) {
	f := newFake()
	f.failAt["apply:b"] = errors.New("config error")
	f.opened["b"] = NotOpened
	_, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"a", "b"}}, f)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.rollbks, []string{"b:only"}) {
		t.Fatalf("the old version must not start next to the new one: %v", f.rollbks)
	}
}

func TestAllStopFirstNodeGateFailureKeepsTheUntouchedNodeStopped(t *testing.T) {
	f := newFake()
	f.failAt["gate:a"] = errors.New("canary failed")
	_, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"a", "b"}}, f)
	if !errors.Is(err, ErrPointOfNoReturn) {
		t.Fatal(err)
	}
	if len(f.rollbks) != 0 || strings.Contains(calls(f), "apply:b") {
		t.Fatalf("b stays stopped and untouched (old data = the way back): %s", calls(f))
	}
}

func TestAllStopStopFailureRestartsTheStoppedNodes(t *testing.T) {
	f := newFake()
	f.failAt["stop:b"] = errors.New("docker stop timed out")
	_, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"a", "b"}}, f)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !reflect.DeepEqual(f.rollbks, []string{"a:start", "b:start"}) || strings.Contains(calls(f), "apply") {
		t.Fatalf("%v %s", f.rollbks, calls(f))
	}
}

func TestNothingToDoStillFinishes(t *testing.T) {
	f := newFake()
	res, err := run(t, Plan{Service: "clickhouse", Mode: ModeRolling, TargetGen: 2, Done: []string{"n1", "n2"}}, f)
	if err != nil || len(res.Nodes) != 0 || calls(f) != "finish:true" {
		t.Fatalf("%v %s", err, calls(f))
	}
}

func TestLoneNodeOutageIsItsOwnDowntime(t *testing.T) {
	f := newFake()
	res, err := run(t, Plan{Mode: ModeRolling, Order: []string{"only"}}, f)
	if err != nil || res.Outage <= 0 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestCommitFailureIsPointOfNoReturn(t *testing.T) {
	f := newFake()
	f.failAt["commit:n1"] = errors.New("cluster definition could not be saved")
	_, err := run(t, Plan{Mode: ModeRolling, Order: []string{"n1", "n2"}}, f)
	if !errors.Is(err, ErrPointOfNoReturn) || strings.Contains(calls(f), "n2") {
		t.Fatalf("%v %s", err, calls(f))
	}
}

func TestFinishRunsWithACancelledContext(t *testing.T) {
	f := newFake()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// hooks ignore the context in this fake; the point is that Finish is still called exactly once
	_, _ = Run(ctx, Plan{Mode: ModeRolling, Order: []string{"n1"}}, f, nil, f.now)
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "finish") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("Finish must run exactly once: %s", calls(f))
	}
}

func TestAllStopQuiesceRefusalStopsNothing(t *testing.T) {
	f := newFake()
	f.failAt["quiesce:b"] = errors.New("queue not empty")
	_, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"a", "b"}}, f)
	if err == nil || strings.Contains(calls(f), "stop:") || len(f.rollbks) != 0 {
		t.Fatalf("%v %s", err, calls(f))
	}
}

// A node that is already on the target whose gate had failed: the run does only the gate, the commit and the cleanup. Nothing is stopped, applied or rolled back.
func TestVerifyOnlyRunsTheGateTheCommitAndTheCleanup(t *testing.T) {
	f := newFake()
	res, err := run(t, Plan{Service: "clickhouse", Mode: ModeRolling, TargetGen: 2, Verify: []string{"n1"}}, f)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := calls(f), "gate:n1 commit:n1 finish:true"; got != want {
		t.Fatalf("calls\n got %s\nwant %s", got, want)
	}
	if len(res.Nodes) != 1 || !res.Nodes[0].Done {
		t.Fatalf("result %+v", res)
	}
}

func TestVerifyThatFailsAgainStopsWithThePointOfNoReturnAndStillCleansUp(t *testing.T) {
	f := newFake()
	f.failAt["gate:n1"] = errors.New("read-only table")
	res, err := run(t, Plan{Service: "clickhouse", Mode: ModeRolling, TargetGen: 2, Verify: []string{"n1", "n2"}}, f)
	if !errors.Is(err, ErrPointOfNoReturn) || res.StoppedAt != "n1" || res.Opened != MaybeOpened {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	if got, want := calls(f), "gate:n1 finish:false"; got != want {
		t.Fatalf("calls\n got %s\nwant %s: no rollback, no second node, the hold is released", got, want)
	}
}

func TestNothingToDoStillIsNothingToDo(t *testing.T) {
	f := newFake()
	if _, err := run(t, Plan{Service: "clickhouse", Mode: ModeRolling, TargetGen: 2}, f); err != nil || calls(f) != "finish:true" {
		t.Fatalf("calls %s err %v", calls(f), err)
	}
}
