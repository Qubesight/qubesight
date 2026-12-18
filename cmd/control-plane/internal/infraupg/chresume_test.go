// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The 2.0.141 defect "an all-stop run that stopped half-way cannot be run again": the first node runs the new ClickHouse without a recorded generation, the other node was
// stopped on the old one. Running "Update infrastructure" again was refused ("bring it up first") and following the text started the old version next to the new one.

// newNode: a node that runs the new version (the derived image, the generation not recorded: the run stopped before Commit).
func newNode(name string, holder bool) CHNode {
	n := healthy(name, holder)
	n.Version, n.ImageCurrent = v("26.8.65.19"), true
	return n
}

// stoppedNode: a node the earlier run stopped on the old definition.
func stoppedNode(name string) CHNode {
	n := healthy(name, false)
	n.Server, n.Version = false, Version{}
	n.Stopped, n.StoppedVersion = true, v("24.3.18.7")
	n.DiskFreeBytes, n.DiskTotalBytes = 0, 0
	return n
}

func TestPlanResumesAnAllStopRunThatStoppedHalfWay(t *testing.T) {
	p := PlanClickHouse([]CHNode{newNode("n1", true), stoppedNode("n2")}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || len(p.Blocks) != 0 {
		t.Fatalf("the interrupted state must not be refused: %+v", p.Blocks)
	}
	pl := p.Plan
	if !pl.Resume || pl.Mode != ModeAllStop || !reflect.DeepEqual(pl.Order, []string{"n2"}) || !reflect.DeepEqual(pl.Stopped, []string{"n2"}) ||
		!reflect.DeepEqual(pl.Verify, []string{"n1"}) || !reflect.DeepEqual(pl.Done, []string{"n1"}) {
		t.Fatalf("the resume plan: %+v", pl)
	}
	if len(p.Adopt) != 0 {
		t.Fatalf("the node on the new version gets its gate from the run, not the silent record of an adoption: %v", p.Adopt)
	}
	if !reflect.DeepEqual(p.ResumeUp, []string{"n1"}) || p.From.Line() != "24.3" || p.MixedOK {
		t.Fatalf("%+v", p)
	}
	if !contains(p.Notes, "resume") || contains(p.Notes, "all_stop") {
		t.Fatalf("the resume has its own note: %v", p.Notes)
	}
	// the confirmations stay as they are
	if q := PlanClickHouse([]CHNode{newNode("n1", true), stoppedNode("n2")}, CHOptions{}); q.OK || !contains(q.Confirm, "downtime") {
		t.Fatalf("%+v", q)
	}
}

func TestPlanResumeWhenTheNewNodeHasItsGenerationRecorded(t *testing.T) {
	a := newNode("n1", true)
	a.Gen, a.ImageCurrent = CHGenCurrent, false // recorded (committed, or adopted by the periodic round)
	p := PlanClickHouse([]CHNode{a, stoppedNode("n2"), stoppedNode("n3")}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || !p.Plan.Resume || len(p.Plan.Verify) != 0 || !reflect.DeepEqual(p.Plan.Order, []string{"n2", "n3"}) || !reflect.DeepEqual(p.Plan.Stopped, []string{"n2", "n3"}) {
		t.Fatalf("%+v", p)
	}
}

func TestPlanResumeKeepsAStuckEntryOfTheRunningNodeExcused(t *testing.T) {
	// the entry the running node cannot fetch because the stopped peer holds the part is exactly the state of this run: it is not a finding
	a := newNode("n1", true)
	a.QueueStuck, a.StuckEntries = 1, []CHQueueEntry{{Table: "db.t", Part: "p1", Type: "GET_PART", Source: "n2"}}
	p := PlanClickHouse([]CHNode{a, stoppedNode("n2")}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || p.Unfinished || hasBlock(p, CHBlockFinalQueue) || !p.Plan.Resume {
		t.Fatalf("%+v", p)
	}
}

func TestNodeDownForAnyOtherReasonStillBlocks(t *testing.T) {
	missing := stoppedNode("n2") // no container, or one created from the new image, or one that crashed while running: none is a stopped OLD node
	missing.Stopped, missing.StoppedVersion = false, Version{}
	cases := map[string][]CHNode{
		"container missing / crashed on the new version beside a node on the new version": {newNode("n1", true), missing},
		"a stopped old node but nobody runs the new version (stopped by hand)":            {healthy("n1", true), stoppedNode("n2")},
		"two nodes down, one of them not a stopped old node":                              {newNode("n1", true), stoppedNode("n2"), missing},
	}
	for name, nodes := range cases {
		nodes[len(nodes)-1].Name = "n9"
		p := PlanClickHouse(nodes, CHOptions{Confirmed: allConfirmed})
		if p.OK || !hasBlock(p, CHBlockServerDown) {
			t.Errorf("%s: must stay refused: %+v", name, p)
		}
	}
	// not reachable is still not reachable
	u := stoppedNode("n2")
	u.Reachable = false
	if p := PlanClickHouse([]CHNode{newNode("n1", true), u}, CHOptions{Confirmed: allConfirmed}); p.OK || !hasBlock(p, CHBlockUnreachable) {
		t.Fatalf("%+v", p)
	}
	// the text of a cluster node that is down never tells a person to start the old server, the single-server text keeps its meaning
	b := BlockText(Block{Node: "n2", Code: CHBlockServerDown, Detail: CHDetailNewElsewhere}, false)
	for _, s := range []string{b.EN, b.TR} {
		if strings.Contains(s, "bring it up") || strings.Contains(s, "çalışır duruma") {
			t.Errorf("a cluster node must not be told to start the old server: %q", s)
		}
	}
	if !strings.Contains(b.EN, "Do not start an old ClickHouse") || !strings.Contains(b.TR, "başlatmayın") {
		t.Errorf("both languages must warn against mixing versions: %+v", b)
	}
	if s := BlockText(Block{Code: CHBlockServerDown}, true); !strings.Contains(s.EN, "bring it up first") {
		t.Errorf("a single server keeps its text: %+v", s)
	}
}

func TestPlanResumeWithAnOldNodeThatWasStartedByHand(t *testing.T) {
	// the state the old text produced: the old server was started next to the new one. The node that runs is moved through the normal all-stop steps, the stopped one is not asked to stop again.
	old := healthy("n3", false)
	p := PlanClickHouse([]CHNode{newNode("n1", true), stoppedNode("n2"), old}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || !p.Plan.Resume || !reflect.DeepEqual(p.Plan.Order, []string{"n2", "n3"}) || !reflect.DeepEqual(p.Plan.Stopped, []string{"n2"}) {
		t.Fatalf("%+v", p)
	}
}

func TestFirstAllStopRunAndRollingAreNotAResume(t *testing.T) {
	p := PlanClickHouse([]CHNode{healthy("n1", true), healthy("n2", false)}, CHOptions{Confirmed: allConfirmed})
	if p.Plan.Resume || len(p.Plan.Stopped) != 0 || len(p.Plan.Verify) != 0 || len(p.ResumeUp) != 0 || !contains(p.Notes, "all_stop") || contains(p.Notes, "resume") {
		t.Fatalf("%+v", p)
	}
	a, b := healthy("n1", true), healthy("n2", false)
	a.Version, b.Version = v("26.3.1.1"), v("26.3.1.1")
	if r := PlanClickHouse([]CHNode{a, b}, CHOptions{Confirmed: allConfirmed}); r.Plan.Resume || r.Plan.Mode != ModeRolling {
		t.Fatalf("%+v", r)
	}
	// a lone server never resumes
	if s := PlanClickHouse([]CHNode{stoppedNode("only")}, CHOptions{Confirmed: allConfirmed}); s.OK || !hasBlock(s, CHBlockServerDown) || s.Plan.Resume {
		t.Fatalf("%+v", s)
	}
}

// Point 5: every node is on the target, but the final queue check of the update did not pass. A rerun must not show the step as simply done.
func TestEveryNodeCurrentButAStuckEntryIsAFindingNotDone(t *testing.T) {
	a, b := newNode("n1", true), newNode("n2", false)
	a.Gen, a.ImageCurrent, b.Gen, b.ImageCurrent = CHGenCurrent, false, CHGenCurrent, false
	b.QueueStuck = 1
	b.StuckEntries = []CHQueueEntry{{Table: "global_db.host_metrics", Part: "202612_118_118_0", Type: "GET_PART", Source: "n1", Tries: 900}}
	p := PlanClickHouse([]CHNode{a, b}, CHOptions{Confirmed: allConfirmed})
	if p.OK || !p.Unfinished || !hasBlock(p, CHBlockFinalQueue) || len(p.Plan.Order) != 0 {
		t.Fatalf("a stuck entry after the update is a finding: %+v", p)
	}
	tx := BlockText(p.Blocks[0], false)
	for _, w := range []string{"n2", "global_db.host_metrics", "202612_118_118_0", "n1"} {
		if !strings.Contains(tx.EN, w) || !strings.Contains(tx.TR, w) {
			t.Errorf("both languages must name %q: %+v", w, tx)
		}
	}
	// the node recorded by adoption (current image, generation not recorded) is the same
	c := newNode("n3", false)
	c.QueueStuck = 2
	if q := PlanClickHouse([]CHNode{a, c}, CHOptions{}); q.OK || !q.Unfinished || len(q.Adopt) != 1 {
		t.Fatalf("%+v", q)
	}
	// without entries listed the finding still says how many
	c.StuckEntries = nil
	if q := PlanClickHouse([]CHNode{a, c}, CHOptions{}); !strings.Contains(BlockText(q.Blocks[0], false).EN, "2 queue entries") {
		t.Fatalf("%+v", q.Blocks)
	}
	// a clean cluster is simply done; a lone server is not asked
	b.QueueStuck, b.StuckEntries = 0, nil
	if q := PlanClickHouse([]CHNode{a, b}, CHOptions{}); !q.OK || q.Unfinished || len(q.Blocks) != 0 {
		t.Fatalf("%+v", q)
	}
	one := newNode("solo", false)
	one.Gen, one.ImageCurrent, one.QueueStuck = CHGenCurrent, false, 3
	if q := PlanClickHouse([]CHNode{one}, CHOptions{}); !q.OK || q.Unfinished {
		t.Fatalf("%+v", q)
	}
}

func TestStoppedOnOldDefinitionAndTheInspectAnswer(t *testing.T) {
	for _, c := range []struct {
		state, image string
		ok           bool
	}{
		{"exited", "clickhouse/clickhouse-server:24.3", true},
		{"exited", "docker.io/clickhouse/clickhouse-server:24.3.18.7", true},
		{"exited", ClickHouseTargetRef, false},                          // created from the new (derived) image
		{"exited", "clickhouse/clickhouse-server:26.8.65.19", false},    // the new line on the vendor image
		{"exited", "clickhouse/clickhouse-server:latest", false},        // no version to judge by
		{"exited", "clickhouse/clickhouse-server@sha256:abcdef", false}, // a digest only
		{"running", "clickhouse/clickhouse-server:24.3", false},         // a running container is not a stopped one
		{"created", "clickhouse/clickhouse-server:24.3", false},
		{"", "", false},
	} {
		if _, ok := StoppedOnOldDefinition(c.state, c.image, CHOptions{}); ok != c.ok {
			t.Errorf("%s %s: got %v want %v", c.state, c.image, ok, c.ok)
		}
	}
	if s, i := ParseCHContainerState("exited|clickhouse/clickhouse-server:24.3\n"); s != "exited" || i != "clickhouse/clickhouse-server:24.3" {
		t.Fatalf("%q %q", s, i)
	}
	if s, i := ParseCHContainerState(""); s != "" || i != "" {
		t.Fatalf("%q %q", s, i)
	}
}

func TestResumeTextsExistInBothLanguages(t *testing.T) {
	p := PlanClickHouse([]CHNode{newNode("n1", true), stoppedNode("n2")}, CHOptions{Confirmed: allConfirmed})
	tx := NoteText("resume", p)
	for _, s := range []string{tx.TR, tx.EN} {
		if !strings.Contains(s, "n1") || !strings.Contains(s, "n2") || strings.Contains(s, "%!") {
			t.Errorf("the note names the node that is on the new version and the one that is brought up: %q", s)
		}
	}
	if tx.TR == tx.EN || !strings.Contains(tx.EN, "old version is not started") || !strings.Contains(tx.TR, "başlatılmaz") {
		t.Errorf("%+v", tx)
	}
}

// ---- the engine ----

func resumePlan(order, verify []string) Plan {
	return Plan{Service: "clickhouse", Mode: ModeAllStop, TargetGen: 3, Order: order, Stopped: order, Verify: verify, Resume: true}
}

func TestResumeRunNeitherStopsNorStartsAnOldVersion(t *testing.T) {
	d := &drainFake{fake: newFake()}
	res, err := runDrain(t, resumePlan([]string{"n2", "n3"}, []string{"n1"}), d)
	if err != nil {
		t.Fatal(err)
	}
	want := "prepare gate:n1 commit:n1 apply:n2 gate:n2 commit:n2 apply:n3 gate:n3 commit:n3 finish:true"
	if calls(d.fake) != want {
		t.Fatalf("order\n got %s\nwant %s", calls(d.fake), want)
	}
	for _, bad := range []string{"quiesce", "stop:", "drain", "rollback"} {
		if strings.Contains(calls(d.fake), bad) {
			t.Fatalf("a resume must not %s: %s", bad, calls(d.fake))
		}
	}
	if len(res.Nodes) != 3 || res.Nodes[0].Node != "n1" || res.Nodes[1].Down != 0 || res.Outage != 0 || len(res.LeftStopped) != 0 {
		t.Fatalf("the nodes an earlier run stopped have no stop time here: %+v", res)
	}
}

func TestResumeRunWithTheNewNodeAlreadyRecorded(t *testing.T) {
	f := newFake()
	if _, err := run(t, resumePlan([]string{"n2"}, nil), f); err != nil {
		t.Fatal(err)
	}
	if got, want := calls(f), "prepare apply:n2 gate:n2 commit:n2 finish:true"; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestResumeFailureOfTheNodeOnTheNewVersionLeavesTheOthersStopped(t *testing.T) {
	f := newFake()
	f.failAt["gate:n1"] = errors.New("queue entry fails")
	res, err := run(t, resumePlan([]string{"n2", "n3"}, []string{"n1"}), f)
	if !errors.Is(err, ErrPointOfNoReturn) || res.StoppedAt != "n1" || !reflect.DeepEqual(res.LeftStopped, []string{"n2", "n3"}) {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	if got, want := calls(f), "prepare gate:n1 finish:false"; got != want {
		t.Fatalf("got %s want %s: nothing is applied, nothing is rolled back, the hold is released", got, want)
	}
}

func TestResumeFailureInTheMiddleCanBeResumedAgain(t *testing.T) {
	f := newFake()
	f.failAt["gate:n2"] = errors.New("did not answer")
	res, err := run(t, resumePlan([]string{"n2", "n3"}, []string{"n1"}), f)
	if !errors.Is(err, ErrPointOfNoReturn) || res.StoppedAt != "n2" || !reflect.DeepEqual(res.LeftStopped, []string{"n3"}) {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	if strings.Contains(calls(f), "apply:n3") || strings.Contains(calls(f), "rollback") {
		t.Fatalf("%s", calls(f))
	}
	// the facts after that run: n1 recorded, n2 runs the new version unrecorded, n3 is still stopped on the old one: PlanClickHouse sees exactly that
	a := newNode("n1", true)
	a.Gen, a.ImageCurrent = CHGenCurrent, false
	p := PlanClickHouse([]CHNode{a, newNode("n2", false), stoppedNode("n3")}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || !p.Plan.Resume || !reflect.DeepEqual(p.Plan.Order, []string{"n3"}) || !reflect.DeepEqual(p.Plan.Verify, []string{"n2"}) {
		t.Fatalf("a second resume must work: %+v", p)
	}
	g := newFake()
	if _, err := run(t, p.Plan, g); err != nil {
		t.Fatal(err)
	}
	if got, want := calls(g), "prepare gate:n2 commit:n2 apply:n3 gate:n3 commit:n3 finish:true"; got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestResumeApplyThatFailsBeforeOpeningPutsTheOldDefinitionBackWithoutStarting(t *testing.T) {
	f := newFake()
	f.failAt["apply:n2"] = errors.New("compose up: no such image")
	f.opened["n2"] = NotOpened
	res, err := run(t, resumePlan([]string{"n2", "n3"}, []string{"n1"}), f)
	if !errors.Is(err, ErrRolledBack) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.rollbks, []string{"n2:only", "n3:only"}) || !reflect.DeepEqual(res.LeftStopped, []string{"n2", "n3"}) {
		t.Fatalf("rollbacks %v left %v: the old version must never be started beside the new one", f.rollbks, res.LeftStopped)
	}
}

func TestResumeWithARunningOldNodeStopsOnlyThatOne(t *testing.T) {
	f := newFake()
	p := Plan{Service: "clickhouse", Mode: ModeAllStop, TargetGen: 3, Order: []string{"n2", "n3"}, Stopped: []string{"n2"}, Verify: []string{"n1"}, Resume: true}
	if _, err := run(t, p, f); err != nil {
		t.Fatal(err)
	}
	if got, want := calls(f), "prepare quiesce:n3 stop:n3 gate:n1 commit:n1 apply:n2 gate:n2 commit:n2 apply:n3 gate:n3 commit:n3 finish:true"; got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	// a stop that fails there does not start the old version
	g := newFake()
	g.failAt["stop:n3"] = errors.New("busy")
	res, err := run(t, p, g)
	if err == nil || !reflect.DeepEqual(g.rollbks, []string{"n3:only"}) || !reflect.DeepEqual(res.LeftStopped, []string{"n2"}) {
		t.Fatalf("err=%v rollbacks=%v res=%+v", err, g.rollbks, res)
	}
}

func TestFirstAllStopFailureNamesTheNodesLeftStopped(t *testing.T) {
	// the incident that started this: the gate of the first node fails, the second is stopped on the old version
	f := newFake()
	f.failAt["gate:n1"] = errors.New("timed out")
	res, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"n1", "n2"}}, f)
	if !errors.Is(err, ErrPointOfNoReturn) || !reflect.DeepEqual(res.LeftStopped, []string{"n2"}) {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	// failing on the last node, or in a rolling run, leaves nothing stopped
	g := newFake()
	g.failAt["gate:n2"] = errors.New("x")
	if res, _ := run(t, Plan{Mode: ModeAllStop, Order: []string{"n1", "n2"}}, g); len(res.LeftStopped) != 0 {
		t.Fatalf("%+v", res)
	}
	h := newFake()
	h.failAt["gate:n1"] = errors.New("x")
	if res, _ := run(t, Plan{Mode: ModeRolling, Order: []string{"n1", "n2"}}, h); len(res.LeftStopped) != 0 {
		t.Fatalf("%+v", res)
	}
	// a first run whose first node fails before the new version opened the data starts every node on the old version again: nothing is left stopped
	k := newFake()
	k.failAt["apply:n1"] = errors.New("no such image")
	k.opened["n1"] = NotOpened
	if res, _ := run(t, Plan{Mode: ModeAllStop, Order: []string{"n1", "n2"}}, k); len(res.LeftStopped) != 0 || !reflect.DeepEqual(k.rollbks, []string{"n1:start", "n2:start"}) {
		t.Fatalf("%+v %v", res, k.rollbks)
	}
}

var _ = context.Background

// 2.0.141 (F-CP1): the warning about a version running next to another is said only when another node really runs the new version.
func TestServerDownTextMentionsTheNewNodeOnlyWhenThereIsOne(t *testing.T) {
	blockOf := func(nodes []CHNode, name string) Block {
		t.Helper()
		p := PlanClickHouse(nodes, CHOptions{Confirmed: allConfirmed})
		for _, b := range p.Blocks {
			if b.Node == name && b.Code == CHBlockServerDown {
				return b
			}
		}
		t.Fatalf("no server_down block for %s: %+v", name, p.Blocks)
		return Block{}
	}
	// a node stopped by hand, nobody runs the new version
	none := blockOf([]CHNode{healthy("n1", true), stoppedNode("n2")}, "n2")
	if none.Detail != "" {
		t.Fatalf("no node runs the new version, the block must not say so: %+v", none)
	}
	txt := BlockText(none, false)
	for _, s := range []string{txt.EN, txt.TR} {
		if strings.Contains(s, "Do not start an old") || strings.Contains(s, "başlatmayın") || strings.Contains(s, "yan yana") {
			t.Errorf("a warning about a node that does not exist: %q", s)
		}
		if strings.Contains(s, "bring it up") || strings.Contains(s, "çalışır duruma") {
			t.Errorf("a cluster node must not be told to start the old server: %q", s)
		}
	}
	if !strings.Contains(txt.EN, "docker compose logs clickhouse") || !strings.Contains(txt.TR, "docker compose logs clickhouse") {
		t.Fatalf("the text still tells what to look at: %+v", txt)
	}
	// the same node down while another one already runs the new version
	missing := stoppedNode("n2")
	missing.Stopped, missing.StoppedVersion = false, Version{}
	some := blockOf([]CHNode{newNode("n1", true), missing}, "n2")
	if some.Detail != CHDetailNewElsewhere {
		t.Fatalf("another node runs the new version: %+v", some)
	}
	txt = BlockText(some, false)
	if !strings.Contains(txt.EN, "Do not start an old ClickHouse") || !strings.Contains(txt.TR, "başlatmayın") {
		t.Fatalf("both languages warn: %+v", txt)
	}
}

// The state of the 2.0.141 AWS test after the control plane of node 1 died: node 1's ClickHouse stopped on the old definition, node 2 on the new version. The mirror of the first
// case above (the stopped node is the FIRST node, the one that runs the new version is the second): recognised from the nodes' facts alone, resumed with node 1.
func TestPlanResumeWhenTheStoppedNodeIsTheFirstOne(t *testing.T) {
	p := PlanClickHouse([]CHNode{stoppedNode("n1"), newNode("n2", true)}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || !p.Plan.Resume || !reflect.DeepEqual(p.Plan.Order, []string{"n1"}) || !reflect.DeepEqual(p.Plan.Stopped, []string{"n1"}) || !reflect.DeepEqual(p.ResumeUp, []string{"n2"}) {
		t.Fatalf("%+v", p)
	}
	if p.Plan.Mode != ModeAllStop || len(p.Blocks) != 0 {
		t.Fatalf("the resume is an all-stop run without a refusal: %+v", p)
	}
}
