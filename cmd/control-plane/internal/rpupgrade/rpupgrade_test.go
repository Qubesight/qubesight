// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package rpupgrade

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	oldImg = "docker.redpanda.com/redpandadata/redpanda:v23.2.29"
	newImg = "docker.redpanda.com/redpandadata/redpanda:v26.2.8"
)

func TestVersionsAndHops(t *testing.T) {
	v, err := ParseVersion("v23.2.29")
	if err != nil || v != (Version{23, 2, 29}) || v.Line() != "23.2" || v.String() != "v23.2.29" {
		t.Fatalf("%v %v", v, err)
	}
	for _, bad := range []string{"", "v23", "a.b.c", "23.2.29.1", "v-1.2.3"} {
		if _, err := ParseVersion(bad); err == nil {
			t.Errorf("%q must not parse", bad)
		}
	}
	if iv, err := ImageVersion(newImg); err != nil || iv.Line() != "26.2" {
		t.Fatalf("%v %v", iv, err)
	}
	if _, err := ImageVersion("redpanda"); err == nil {
		t.Error("untagged image has no version")
	}
	if _, err := ImageVersion("host:5000/redpanda@sha256:" + strings.Repeat("a", 64)); err == nil {
		t.Error("digest-only image has no version")
	}
	a, _ := ParseVersion("v23.2.29")
	b, _ := ParseVersion("v26.2.8")
	hops, err := Hops(a, b)
	want := []string{"23.3", "24.1", "24.2", "24.3", "25.1", "25.2", "25.3", "26.1", "26.2"}
	if err != nil || !reflect.DeepEqual(hops, want) {
		t.Fatalf("hops %v %v", hops, err)
	}
	if h, _ := Hops(b, a); len(h) != 0 {
		t.Errorf("downgrade has no hops: %v", h)
	}
	if _, err := Hops(Version{22, 1, 0}, b); err == nil {
		t.Error("unknown release must fail")
	}
	if m, _ := ChooseMode(a, b); m != ModeReplace {
		t.Errorf("23.2 -> 26.2 = %s", m)
	}
	c, _ := ParseVersion("v26.2.9")
	if m, _ := ChooseMode(b, c); m != ModeRolling {
		t.Errorf("patch = %s", m)
	}
	d, _ := ParseVersion("v26.3.2")
	if m, _ := ChooseMode(b, d); m != ModeRolling {
		t.Errorf("one hop = %s", m)
	}
}

const groupOut23 = `GROUP        qubesight-enrichment-group-v2
COORDINATOR  1
STATE        Stable
BALANCER     roundrobin
MEMBERS      1
TOTAL-LAG    0

TOPIC         PARTITION  CURRENT-OFFSET  LOG-END-OFFSET  LAG  MEMBER-ID   CLIENT-ID  HOST
raw-db-logs   0          120             120             0    kgo-1       kafka-go   192.0.2.5
raw-db-logs   1          80              80              0    kgo-1       kafka-go   192.0.2.5
`

const groupOut26 = `GROUP                  qubesight-enrichment-group-v2
COORDINATOR-NODE       0
COORDINATOR-PARTITION  __consumer_offsets/3
STATE                  Stable
BALANCER               roundrobin
MEMBERS                1
TOTAL-LAG              7

TOPIC         PARTITION  CURRENT-OFFSET  LOG-START-OFFSET  LOG-END-OFFSET  LAG  MEMBER-ID   CLIENT-ID  HOST
raw-db-logs   0          120             0                 125             5    kgo-1       kafka-go   192.0.2.5
raw-db-logs   1          -               0                 2               -    kgo-1       kafka-go   192.0.2.5
`

func TestParseGroupDescribeBothFormats(t *testing.T) {
	g, err := ParseGroupDescribe(groupOut23)
	if err != nil || g.State != "Stable" || g.Members != 1 || g.TotalLag != 0 || len(g.Rows) != 2 {
		t.Fatalf("%+v %v", g, err)
	}
	if g.Rows[1] != (GroupPartition{"raw-db-logs", 1, 80, 80, 0}) {
		t.Fatalf("%+v", g.Rows[1])
	}
	g, err = ParseGroupDescribe(groupOut26)
	if err != nil || g.TotalLag != 7 || len(g.Rows) != 2 {
		t.Fatalf("%+v %v", g, err)
	}
	if g.Rows[0] != (GroupPartition{"raw-db-logs", 0, 120, 125, 5}) || g.Rows[1].CurrentOffset != -1 || g.Rows[1].LogEnd != 2 {
		t.Fatalf("%+v", g.Rows)
	}
	for _, bad := range []string{"", "GROUP x\nSTATE Stable\nMEMBERS 1\n", "STATE Stable\nMEMBERS x\nTOTAL-LAG 0\n"} {
		if _, err := ParseGroupDescribe(bad); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
}

func TestParseTopicListAndShape(t *testing.T) {
	out := "NAME              PARTITIONS  REPLICAS\nraw-db-logs       6           3\nfilebeat-db-logs  1           3\n_schemas          1           3\n"
	ti, err := ParseTopicList(out)
	if err != nil || len(ti) != 3 {
		t.Fatalf("%v %v", ti, err)
	}
	shape, err := TopicShape(ti, []string{"raw-db-logs", "filebeat-db-logs"})
	if err != nil || shape != "raw-db-logs=6:3 filebeat-db-logs=1:3" {
		t.Fatalf("%q %v", shape, err)
	}
	if _, err := TopicShape(ti, []string{"nope"}); err == nil {
		t.Error("a missing topic must fail")
	}
	back, err := ParseShapeNote(shape)
	if err != nil || !reflect.DeepEqual(back, ti[:2]) {
		t.Fatalf("%v %v", back, err)
	}
	if _, err := ParseTopicList("garbage"); err == nil {
		t.Error("no header must fail")
	}
	for _, bad := range []string{"", "x", "x=0:3", "x=a:b"} {
		if _, err := ParseShapeNote(bad); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
}

func TestParseUsersAndHealth(t *testing.T) {
	if u := ParseUserList("Username\nqs-worker\nqs-admin\n"); !reflect.DeepEqual(u, []string{"qs-admin", "qs-worker"}) {
		t.Fatal(u)
	}
	if u := ParseUserList(""); len(u) != 0 {
		t.Fatal(u)
	}
	if h, f := ParseClusterHealthy("CLUSTER HEALTH OVERVIEW\nHealthy:                          true\nControllerID:  1\n"); !h || !f {
		t.Fatal(h, f)
	}
	if h, f := ParseClusterHealthy("Healthy: false\n"); h || !f {
		t.Fatal(h, f)
	}
	if _, f := ParseClusterHealthy("nothing"); f {
		t.Fatal("no line")
	}
}

// ---- drain proof ----

var t0 = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func grp(state string, rows ...GroupPartition) Group {
	return Group{State: state, Members: 1, Rows: rows}
}

func samplesAt(gs ...Group) []Sample {
	var s []Sample
	for i, g := range gs {
		s = append(s, Sample{At: t0.Add(time.Duration(i) * 10 * time.Second), Group: g})
	}
	return s
}

var expect = []TopicInfo{{Name: "raw-db-logs", Partitions: 2, Replicas: 3}}

func caught(end0, end1 int64) Group {
	return grp("Stable", GroupPartition{"raw-db-logs", 0, end0, end0, 0}, GroupPartition{"raw-db-logs", 1, end1, end1, 0})
}

func TestDrained(t *testing.T) {
	rule := DefaultDrainRule(expect)
	if ok, why := Drained(samplesAt(caught(10, 5), caught(10, 5), caught(10, 5)), rule); !ok {
		t.Fatalf("settled: %s", why)
	}
	cases := map[string][]Sample{
		"too few":     samplesAt(caught(10, 5), caught(10, 5)),
		"too short":   {{At: t0, Group: caught(10, 5)}, {At: t0.Add(time.Second), Group: caught(10, 5)}, {At: t0.Add(2 * time.Second), Group: caught(10, 5)}},
		"moving":      samplesAt(caught(10, 5), caught(10, 5), caught(11, 5)),
		"behind":      samplesAt(caught(10, 5), caught(10, 5), grp("Stable", GroupPartition{"raw-db-logs", 0, 9, 10, 1}, GroupPartition{"raw-db-logs", 1, 5, 5, 0})),
		"missing row": samplesAt(caught(10, 5), caught(10, 5), grp("Stable", GroupPartition{"raw-db-logs", 0, 10, 10, 0})),
		"no commit":   samplesAt(caught(10, 5), caught(10, 5), grp("Stable", GroupPartition{"raw-db-logs", 0, 10, 10, 0}, GroupPartition{"raw-db-logs", 1, -1, 5, -1})),
		"rebalancing": samplesAt(caught(10, 5), caught(10, 5), grp("PreparingRebalance", GroupPartition{"raw-db-logs", 0, 10, 10, 0}, GroupPartition{"raw-db-logs", 1, 5, 5, 0})),
	}
	for name, s := range cases {
		if ok, why := Drained(s, rule); ok || why == "" {
			t.Errorf("%s must not count as drained (%q)", name, why)
		}
	}
	// only the last window counts: old samples that moved do not matter
	if ok, why := Drained(samplesAt(caught(1, 1), caught(10, 5), caught(10, 5), caught(10, 5)), rule); !ok {
		t.Fatalf("window: %s", why)
	}
	// a topic nothing was ever written to: rpk prints "0 0 0 -" (no commit, lag "-"); that is drained, but the same row with data in the log is not
	empty := func(end int64) Group {
		g := caught(10, 5)
		g.Rows = append(g.Rows, GroupPartition{"filebeat-db-logs", 0, 0, end, -1})
		return g
	}
	r3 := DrainRule{Expect: append([]TopicInfo{{Name: "filebeat-db-logs", Partitions: 1}}, expect...), Samples: 3, Span: 20 * time.Second}
	if ok, why := Drained(samplesAt(empty(0), empty(0), empty(0)), r3); !ok {
		t.Fatalf("never-written topic: %s", why)
	}
	if ok, _ := Drained(samplesAt(empty(0), empty(0), empty(7)), r3); ok {
		t.Fatal("a topic that got its first event meanwhile is moving")
	}
	if ok, _ := Drained(samplesAt(empty(3), empty(3), empty(3)), r3); ok {
		t.Fatal("data in the topic and no commit is not drained")
	}
	// an ignored (never written, verified elsewhere) topic needs no row
	r2 := DrainRule{Expect: append([]TopicInfo{{Name: "filebeat-db-logs", Partitions: 1}}, expect...), Ignore: map[string]bool{"filebeat-db-logs": true}, Samples: 3, Span: 20 * time.Second}
	if ok, why := Drained(samplesAt(caught(10, 5), caught(10, 5), caught(10, 5)), r2); !ok {
		t.Fatalf("ignore: %s", why)
	}
	if ok, _ := Drained(samplesAt(caught(10, 5), caught(10, 5), caught(10, 5)), DrainRule{Expect: expect, Ignore: map[string]bool{"raw-db-logs": true}, Samples: 3}); ok {
		t.Fatal("nothing left to prove must not count as drained")
	}
}

// ---- plan ----

func node(name string, id int, witness bool, img string, gen int, has bool) Node {
	return Node{Name: name, BrokerID: id, Witness: witness, Reachable: true, Running: true, Image: img, Gen: gen, HasTargetImage: has}
}

func facts(nodes ...Node) Facts {
	return Facts{Nodes: nodes, Target: newImg, TargetGen: 2, ClusterHealthy: true, GroupKnown: true, ConfirmDowntime: true}
}

func kinds(p Plan) []string {
	var k []string
	for _, s := range p.Steps {
		k = append(k, s.ID)
	}
	return k
}

func TestPlanSingleNode(t *testing.T) {
	p := PlanUpgrade(facts(node("a", 0, false, oldImg, 1, false)))
	// the target image is on no node at all: nothing to deliver it from
	if p.OK || p.Blocks[0].Code != BlockNoImage {
		t.Fatalf("%+v", p)
	}
	p = PlanUpgrade(facts(node("a", 0, false, oldImg, 1, true)))
	if !p.OK || p.Mode != ModeReplace || p.Root != "a" || len(p.Hops) != 9 {
		t.Fatalf("%+v", p)
	}
	want := []string{"capture-shape", "quiesce-input", "drain", "stop-worker", "stop-broker:a", "retire-volume:a", "set-gen:a", "start-broker:a",
		"wait-cluster", "bootstrap", "verify-auth", "start-worker", "resume-input", "verify-flow"}
	if !reflect.DeepEqual(kinds(p), want) {
		t.Fatalf("%v", kinds(p))
	}
	if !p.Steps[7].Root {
		t.Fatal("the only broker founds the cluster")
	}
}

func TestPlanClusterWithWitnessOrderAndRoot(t *testing.T) {
	// listed out of order: the lowest broker id is the root, whatever the list order is; the witness is a broker like the others
	p := PlanUpgrade(facts(node("w", 2, true, oldImg, 0, false), node("b", 1, false, oldImg, 0, false), node("a", 0, false, oldImg, 0, true)))
	if !p.OK || p.Root != "a" || !reflect.DeepEqual(p.Order, []string{"a", "b", "w"}) {
		t.Fatalf("%+v", p)
	}
	k := kinds(p)
	// images are delivered first, before anything is stopped
	if !reflect.DeepEqual(k[:2], []string{"deliver-image:b", "deliver-image:w"}) || p.Steps[0].Donor != "a" {
		t.Fatalf("%v", k)
	}
	idx := func(id string) int {
		for i, x := range k {
			if x == id {
				return i
			}
		}
		t.Fatalf("%s not planned: %v", id, k)
		return -1
	}
	// order invariants of the no-loss argument
	for _, pair := range [][2]string{{"deliver-image:w", "quiesce-input"}, {"quiesce-input", "drain"}, {"drain", "stop-worker"}, {"stop-worker", "stop-broker:a"},
		{"stop-broker:w", "retire-volume:a"}, {"retire-volume:w", "set-gen:a"}, {"set-gen:w", "start-broker:a"}, {"start-broker:a", "start-broker:b"},
		{"start-broker:w", "wait-cluster"}, {"wait-cluster", "bootstrap"}, {"bootstrap", "verify-auth"}, {"verify-auth", "start-worker"},
		{"start-worker", "resume-input"}, {"resume-input", "verify-flow"}} {
		if idx(pair[0]) >= idx(pair[1]) {
			t.Errorf("%s must come before %s", pair[0], pair[1])
		}
	}
	for _, s := range p.Steps {
		if s.Kind == KindStartBroker && s.Root != (s.Node == "a") {
			t.Errorf("only a founds the cluster: %+v", s)
		}
	}
}

func TestPlanBlocksAndDone(t *testing.T) {
	cases := map[string]func(f *Facts){
		BlockNoNodes:     func(f *Facts) { f.Nodes = nil },
		BlockBadTarget:   func(f *Facts) { f.Target = "redpanda" },
		BlockUnreachable: func(f *Facts) { f.Nodes[1].Reachable = false },
		BlockNotRunning:  func(f *Facts) { f.Nodes[1].Running = false },
		BlockUnhealthy:   func(f *Facts) { f.ClusterHealthy = false },
		BlockNoGroup:     func(f *Facts) { f.GroupKnown = false },
		BlockConfirm:     func(f *Facts) { f.ConfirmDowntime = false },
		BlockMixed:       func(f *Facts) { f.Nodes[1].Gen = 2 },
		BlockBadVersion:  func(f *Facts) { f.Nodes[1].Image = "redpanda" },
	}
	for code, mut := range cases {
		f := facts(node("a", 0, false, oldImg, 1, true), node("b", 1, false, oldImg, 1, true))
		mut(&f)
		p := PlanUpgrade(f)
		found := false
		for _, b := range p.Blocks {
			found = found || b.Code == code
		}
		if p.OK || !found || len(p.Steps) != 0 {
			t.Errorf("%s: %+v", code, p)
		}
	}
	p := PlanUpgrade(facts(node("a", 0, false, newImg, 2, true), node("b", 1, false, newImg, 2, true)))
	if !p.OK || !p.Done || len(p.Steps) != 0 {
		t.Fatalf("all current: %+v", p)
	}
	p = PlanUpgrade(facts(node("a", 0, false, "x:v26.2.8", 1, true)))
	if p.OK || p.Blocks[0].Code != BlockTargetNotNewer {
		t.Fatalf("same version, legacy generation: %+v", p)
	}
	if !strings.Contains(PlanUpgrade(facts()).Describe(), "no_nodes") {
		t.Fatal("describe")
	}
}

func TestPlanRollingForPatch(t *testing.T) {
	f := facts(node("a", 0, false, "x:v26.2.2", 1, true), node("b", 1, false, "x:v26.2.2", 1, true))
	p := PlanUpgrade(f)
	if !p.OK || p.Mode != ModeRolling {
		t.Fatalf("%+v", p)
	}
	want := []string{"stop-broker:a", "set-gen:a", "start-broker:a", "wait-cluster", "stop-broker:b", "set-gen:b", "start-broker:b", "wait-cluster", "wait-finalize"}
	if !reflect.DeepEqual(kinds(p), want) {
		t.Fatalf("%v", kinds(p))
	}
	f.ConfirmDowntime = false // rolling has no downtime: no confirmation needed
	if p := PlanUpgrade(f); !p.OK {
		t.Fatalf("%+v", p)
	}
}

// ---- runner with a fake executor ----

type memStore struct {
	st  State
	has bool
}

func (m *memStore) Load() (State, bool, error) { return m.st, m.has, nil }
func (m *memStore) Save(s State) error         { m.st, m.has = s, true; return nil }

type fakeExec struct {
	log     []string
	failOn  map[string]error // step id -> error (consumed once)
	groups  []Group          // successive SampleGroup answers (the last repeats)
	sampled int
}

func (f *fakeExec) Run(_ context.Context, s Step) (string, error) {
	f.log = append(f.log, s.ID)
	if err, ok := f.failOn[s.ID]; ok {
		delete(f.failOn, s.ID)
		return "", err
	}
	if s.Kind == KindCaptureShape {
		return "raw-db-logs=2:3", nil
	}
	if s.Kind == KindBootstrap && s.Shape != "raw-db-logs=2:3" {
		return "", fmt.Errorf("bootstrap got shape %q", s.Shape)
	}
	return "", nil
}

func (f *fakeExec) SampleGroup(context.Context) (Group, error) {
	i := f.sampled
	if i >= len(f.groups) {
		i = len(f.groups) - 1
	}
	f.sampled++
	return f.groups[i], nil
}

func newRunner(e *fakeExec, st Store, clock *time.Time) *Runner {
	return &Runner{Exec: e, Store: st, Now: func() time.Time { return *clock },
		Sleep: func(_ context.Context, d time.Duration) error { *clock = clock.Add(d); return nil }, Poll: 10 * time.Second, DrainTimeout: 10 * time.Minute}
}

func clusterPlan() Plan {
	return PlanUpgrade(facts(node("a", 0, false, oldImg, 1, true), node("b", 1, true, oldImg, 1, true)))
}

func TestRunnerFullRunWaitsForTheDrain(t *testing.T) {
	clock := t0
	e := &fakeExec{groups: []Group{caught(3, 1), caught(8, 4), caught(10, 5), caught(10, 5), caught(10, 5), caught(10, 5)}}
	st := &memStore{}
	r := newRunner(e, st, &clock)
	plan := clusterPlan()
	if err := r.Run(context.Background(), newImg, plan); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.log, func() []string {
		var l []string
		for _, s := range plan.Steps {
			if s.Kind != KindDrain {
				l = append(l, s.ID)
			}
		}
		return l
	}()) {
		t.Fatalf("%v", e.log)
	}
	// the executor was asked for samples until three agreed: 3 settled samples after the two that moved
	if e.sampled < 5 {
		t.Fatalf("drain returned after only %d samples", e.sampled)
	}
	if len(st.st.Done) != len(plan.Steps) || st.st.Failed != "" {
		t.Fatalf("%+v", st.st)
	}
	// a second run of a finished plan does nothing
	e.log = nil
	if err := r.Run(context.Background(), newImg, plan); err != nil || len(e.log) != 0 {
		t.Fatalf("%v %v", err, e.log)
	}
}

func TestRunnerStopsOnFailureAndResumes(t *testing.T) {
	clock := t0
	e := &fakeExec{groups: []Group{caught(10, 5)}, failOn: map[string]error{"start-broker:b": errors.New("container did not start")}}
	st := &memStore{}
	plan := clusterPlan()
	if err := newRunner(e, st, &clock).Run(context.Background(), newImg, plan); err == nil || !strings.Contains(err.Error(), "start-broker:b") {
		t.Fatalf("%v", err)
	}
	if st.st.Failed != "start-broker:b" || st.st.Error == "" {
		t.Fatalf("%+v", st.st)
	}
	before := len(e.log)
	// a NEW process (new runner, same store) resumes at the failed step: nothing before it runs again, the drain is not repeated, the shape survives
	e.log = nil
	if err := newRunner(e, st, &clock).Run(context.Background(), newImg, plan); err != nil {
		t.Fatal(err)
	}
	if e.log[0] != "start-broker:b" || before == 0 {
		t.Fatalf("resume must restart at the failed step: %v", e.log)
	}
	for _, id := range e.log {
		if id == "stop-broker:a" || id == "retire-volume:a" || id == "capture-shape" {
			t.Fatalf("%s must not run again", id)
		}
	}
	if st.st.Failed != "" || len(st.st.Done) != len(plan.Steps) {
		t.Fatalf("%+v", st.st)
	}
}

func TestRunnerDrainTimeoutKeepsEverythingStopped(t *testing.T) {
	clock := t0
	e := &fakeExec{groups: []Group{grp("Stable", GroupPartition{"raw-db-logs", 0, 5, 9, 4}, GroupPartition{"raw-db-logs", 1, 5, 5, 0})}}
	st := &memStore{}
	err := newRunner(e, st, &clock).Run(context.Background(), newImg, clusterPlan())
	if err == nil || !strings.Contains(err.Error(), "not drained") || st.st.Failed != "drain" {
		t.Fatalf("%v %+v", err, st.st)
	}
	for _, id := range e.log {
		if strings.HasPrefix(id, "stop-") || strings.HasPrefix(id, "retire-") {
			t.Fatalf("%s ran although the pipeline never drained", id)
		}
	}
}

// observingExec is a fakeExec that also hears of the drain proof (StepObserver): Run is never called for it, so without this an executor's step list keeps the
// drain row "pending" in a run that succeeded (found on the AWS single-server proof: every Redpanda row done except "drain").
type observingExec struct {
	fakeExec
	seen []string
}

func (o *observingExec) Observe(s Step, state string) { o.seen = append(o.seen, s.ID+"="+state) }

func TestRunnerTellsTheExecutorAboutTheDrainStep(t *testing.T) {
	clock := t0
	e := &observingExec{fakeExec: fakeExec{groups: []Group{caught(3, 1), caught(10, 5)}}}
	r := &Runner{Exec: e, Store: &memStore{}, Now: func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil }, Poll: 10 * time.Second, DrainTimeout: 10 * time.Minute}
	if err := r.Run(context.Background(), newImg, clusterPlan()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.seen, []string{"drain=running", "drain=done"}) {
		t.Fatalf("a finished drain must be reported running then done: %v", e.seen)
	}
	// a drain that never settles is reported failed, not left running
	e2 := &observingExec{fakeExec: fakeExec{groups: []Group{grp("Stable", GroupPartition{"raw-db-logs", 0, 5, 9, 4}, GroupPartition{"raw-db-logs", 1, 5, 5, 0})}}}
	r2 := &Runner{Exec: e2, Store: &memStore{}, Now: func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil }, Poll: 10 * time.Second, DrainTimeout: 10 * time.Minute}
	if err := r2.Run(context.Background(), newImg, clusterPlan()); err == nil {
		t.Fatal("expected the drain to time out")
	}
	if !reflect.DeepEqual(e2.seen, []string{"drain=running", "drain=failed"}) {
		t.Fatalf("%v", e2.seen)
	}
}

func TestRunnerRefusesForeignStateAndBlockedPlans(t *testing.T) {
	clock := t0
	e := &fakeExec{groups: []Group{caught(10, 5)}}
	st := &memStore{st: State{Fingerprint: "other|x"}, has: true}
	if err := newRunner(e, st, &clock).Run(context.Background(), newImg, clusterPlan()); !errors.Is(err, ErrStateMismatch) {
		t.Fatalf("%v", err)
	}
	if err := newRunner(e, &memStore{}, &clock).Run(context.Background(), newImg, Plan{}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("%v", err)
	}
	if err := newRunner(e, &memStore{}, &clock).Run(context.Background(), newImg, Plan{OK: true, Done: true}); err != nil {
		t.Fatal(err)
	}
}

func TestRollbackBeforeAndAfterInputResumed(t *testing.T) {
	clock := t0
	plan := clusterPlan()
	e := &fakeExec{groups: []Group{caught(10, 5)}, failOn: map[string]error{"wait-cluster": errors.New("broker b never joined")}}
	st := &memStore{}
	r := newRunner(e, st, &clock)
	if err := r.Run(context.Background(), newImg, plan); err == nil {
		t.Fatal("must fail at wait-cluster")
	}
	e.log = nil
	if err := r.Rollback(context.Background(), newImg, plan); err != nil {
		t.Fatal(err)
	}
	want := []string{"stop-broker:a", "stop-broker:b", "unretire-volume:a", "unretire-volume:b", "rollback-set-gen:a", "rollback-set-gen:b", "start-broker:a",
		"start-broker:b", "wait-cluster", "restore-input", "start-worker"}
	if !reflect.DeepEqual(e.log, want) {
		t.Fatalf("%v", e.log)
	}
	if !st.st.RolledBack {
		t.Fatal("state must say rolled back")
	}
	if err := r.Run(context.Background(), newImg, plan); err == nil {
		t.Fatal("a rolled-back upgrade is not resumed")
	}
	// after input was resumed on the new cluster there is no way back
	done := map[string]bool{"resume-input": true}
	if _, can := RollbackSteps(plan, done); can {
		t.Fatal("rollback after resume-input would lose the events written to the new cluster")
	}
	if _, can := RollbackSteps(PlanUpgrade(facts(node("a", 0, false, "x:v26.2.2", 1, true))), map[string]bool{}); can {
		t.Fatal("rolling mode has no rollback of this kind")
	}
}

func TestRollbackBeforeAnythingChanged(t *testing.T) {
	plan := clusterPlan()
	s, can := RollbackSteps(plan, map[string]bool{"capture-shape": true, "quiesce-input": true})
	if !can {
		t.Fatal("must be possible")
	}
	var k []string
	for _, x := range s {
		k = append(k, x.ID)
	}
	// nothing was stopped: only the input is given back
	if !reflect.DeepEqual(k, []string{"wait-cluster", "restore-input", "start-worker"}) {
		t.Fatalf("%v", k)
	}
}

// The default sampling interval must be wide enough for the default rule: three samples that agree over at least 20 s need an interval above 10 s. With a
// shorter default (5 s) the window of the last three samples spans 10 s and the proof can never hold.
func TestRunnerDefaultPollLetsTheDefaultDrainRuleHold(t *testing.T) {
	clock := t0
	e := &fakeExec{groups: []Group{caught(10, 5)}}
	r := newRunner(e, &memStore{}, &clock)
	r.Poll = 0 // the default
	r.DrainTimeout = 3 * time.Minute
	if err := r.Run(context.Background(), newImg, clusterPlan()); err != nil {
		t.Fatalf("the default poll never produced a proof: %v", err)
	}
}

func TestParseClusterNodes(t *testing.T) {
	out := "CLUSTER HEALTH OVERVIEW\n=======================\nHealthy:                          true\nUnhealthy reasons:                []\nController ID:                    0\nAll nodes:                        [0 1 2]\nNodes down:                       []\nLeaderless partitions (0):        []\n"
	all, down, ok := ParseClusterNodes(out)
	if !ok || len(all) != 3 || all[2] != 2 || len(down) != 0 {
		t.Fatalf("%v %v %v", all, down, ok)
	}
	all, down, ok = ParseClusterNodes("All nodes: [2 0]\nNodes down: [1]\n")
	if !ok || len(all) != 2 || all[0] != 0 || len(down) != 1 || down[0] != 1 {
		t.Fatalf("%v %v %v", all, down, ok)
	}
	if _, _, ok := ParseClusterNodes("Healthy: true\n"); ok {
		t.Fatal("no nodes line must not be found")
	}
}

// A rollback that stopped halfway leaves the nodes in a state the forward steps no longer describe (the retired volumes have their name back): the run
// is not continued forward; the rollback is run again (its steps are idempotent) until it finishes.
func TestAnInterruptedRollbackIsFinishedNotContinuedForward(t *testing.T) {
	clock := t0
	plan := clusterPlan()
	e := &fakeExec{groups: []Group{caught(10, 5)}, failOn: map[string]error{"wait-cluster": errors.New("broker b never joined")}}
	st := &memStore{}
	r := newRunner(e, st, &clock)
	if err := r.Run(context.Background(), newImg, plan); err == nil {
		t.Fatal("must fail at wait-cluster")
	}
	// the rollback itself fails when it starts the old broker b
	e.failOn = map[string]error{"start-broker:b": errors.New("old broker b does not start")}
	if err := r.Rollback(context.Background(), newImg, plan); err == nil {
		t.Fatal("the rollback must fail")
	}
	if !st.st.RollbackStarted || st.st.RolledBack {
		t.Fatalf("state: %+v", st.st)
	}
	e.log = nil
	if err := r.Run(context.Background(), newImg, plan); !errors.Is(err, ErrRollbackPending) {
		t.Fatalf("a forward run must refuse, got %v", err)
	}
	if len(e.log) != 0 {
		t.Fatalf("nothing may run: %v", e.log)
	}
	e.failOn = nil
	if err := r.Rollback(context.Background(), newImg, plan); err != nil {
		t.Fatal(err)
	}
	if !st.st.RolledBack {
		t.Fatal("the finished rollback must say so")
	}
}

func TestFlowReadingSumsTheOffsets(t *testing.T) {
	g, err := ParseGroupDescribe("GROUP g\nSTATE Stable\nMEMBERS 2\nTOTAL-LAG 30\n\nTOPIC PARTITION CURRENT-OFFSET LOG-END-OFFSET LAG\nraw-db-logs 0 80 100 20\nraw-db-logs 1 70 80 10\nfilebeat-db-logs 0 - 0 -\n")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(100, 0)
	if r := FlowReading(at, g); r.Backlog != 30 || r.In != 180 || r.Out != 150 || !r.At.Equal(at) {
		t.Errorf("reading: %+v", r)
	}
	// a group without rows: the counters are unknown, not zero (the rule must not read "nothing arrived")
	if r := FlowReading(at, Group{TotalLag: 5}); r.In >= 0 || r.Out >= 0 || r.Backlog != 5 {
		t.Errorf("no rows: %+v", r)
	}
}

func TestParseControllerID(t *testing.T) {
	if id, ok := ParseControllerID("CLUSTER HEALTH OVERVIEW\nHealthy:   true\nController ID:                    2\nAll nodes:  [0 1 2]\n"); !ok || id != 2 {
		t.Errorf("got %d %v", id, ok)
	}
	if id, ok := ParseControllerID("CLUSTER HEALTH OVERVIEW\nControllerID:  1\n"); !ok || id != 1 {
		t.Errorf("no space form: got %d %v", id, ok)
	}
	if _, ok := ParseControllerID("Controller ID: -\nAll nodes: [0]\n"); ok {
		t.Error("a missing controller is not an id")
	}
}

// A step that fails AFTER the new brokers were opened to senders must not be rolled back: the old data directory would replace a broker that already holds the
// events the senders sent in the meantime. The executor says so with ErrCommitted; the way on is to run the job again, which repeats that step.
func TestRollbackIsRefusedOnceAStepSaysTheNewBrokersMayHaveAcceptedEvents(t *testing.T) {
	clock := t0
	plan := clusterPlan()
	e := &fakeExec{groups: []Group{caught(10, 5)}, failOn: map[string]error{"resume-input": fmt.Errorf("vector: %w", ErrCommitted)}}
	st := &memStore{}
	r := newRunner(e, st, &clock)
	if err := r.Run(context.Background(), newImg, plan); err == nil || !errors.Is(err, ErrCommitted) {
		t.Fatalf("the run must fail at resume-input: %v", err)
	}
	if !st.st.Committed {
		t.Fatalf("the failure must be recorded as committed: %+v", st.st)
	}
	e.log = nil
	if err := newRunner(e, st, &clock).Rollback(context.Background(), newImg, plan); err == nil || !strings.Contains(err.Error(), "no longer possible") {
		t.Fatalf("rollback must be refused: %v", err)
	}
	if len(e.log) != 0 {
		t.Fatalf("a refused rollback runs nothing: %v", e.log)
	}
	// the job run again repeats resume-input and finishes
	delete(e.failOn, "resume-input")
	e.log = nil
	if err := newRunner(e, st, &clock).Run(context.Background(), newImg, plan); err != nil {
		t.Fatal(err)
	}
	if e.log[0] != "resume-input" {
		t.Fatalf("resume must restart at resume-input: %v", e.log)
	}
	// a step that fails for another reason is not committed (the door was never opened on the new brokers)
	e2 := &fakeExec{groups: []Group{caught(10, 5)}, failOn: map[string]error{"bootstrap": errors.New("boom")}}
	st2 := &memStore{}
	if err := newRunner(e2, st2, &clock).Run(context.Background(), newImg, plan); err == nil || st2.st.Committed {
		t.Fatalf("an ordinary failure is not committed: %v %+v", err, st2.st)
	}
}

// alwaysFailExec fails one step every time it is asked to run it (failOn is consumed once).
type alwaysFailExec struct {
	*fakeExec
	step  string
	times int // 0: every time
	n     int
}

func (a *alwaysFailExec) Run(ctx context.Context, s Step) (string, error) {
	if s.ID == a.step {
		a.n++
		if a.times == 0 || a.n <= a.times {
			a.fakeExec.log = append(a.fakeExec.log, s.ID)
			return "", fmt.Errorf("vector: %w", ErrCommitted)
		}
	}
	return a.fakeExec.Run(ctx, s)
}

// An unattended continuation repeats the step that reopens intake with backoff, a bounded number of times, and then leaves the committed error for the caller.
func TestRunContinuingRepeatsAStepPastTheCommitPointWithBackoffAndThenGivesUp(t *testing.T) {
	clock := t0
	plan := clusterPlan()
	var waits []time.Duration
	cr := CommitRetry{Max: 3, Backoff: func(i int) time.Duration { d := time.Duration(i+1) * time.Second; waits = append(waits, d); return d }}

	// it works on the third try
	e := &alwaysFailExec{fakeExec: &fakeExec{groups: []Group{caught(10, 5)}}, step: "resume-input", times: 2}
	st := &memStore{}
	r := newRunner(e.fakeExec, st, &clock)
	r.Exec = e
	if err := r.RunContinuing(context.Background(), newImg, plan, cr); err != nil {
		t.Fatalf("the third try must succeed: %v", err)
	}
	if e.n != 3 || len(waits) != 2 {
		t.Fatalf("tries=%d waits=%v", e.n, waits)
	}

	// it never works: Max repeats after the first try, then the committed error is returned and the state still says "committed" (no rollback is possible)
	waits = nil
	e2 := &alwaysFailExec{fakeExec: &fakeExec{groups: []Group{caught(10, 5)}}, step: "resume-input"}
	st2 := &memStore{}
	r2 := newRunner(e2.fakeExec, st2, &clock)
	r2.Exec = e2
	err := r2.RunContinuing(context.Background(), newImg, plan, cr)
	if err == nil || !errors.Is(err, ErrCommitted) {
		t.Fatalf("want the committed error after the last repeat: %v", err)
	}
	if e2.n != 4 || len(waits) != 3 || !st2.st.Committed || st2.st.Failed != "resume-input" {
		t.Fatalf("tries=%d waits=%v state=%+v", e2.n, waits, st2.st)
	}

	// a failure before the commit point is not repeated: the caller rolls back
	e3 := &fakeExec{groups: []Group{caught(10, 5)}, failOn: map[string]error{"bootstrap": errors.New("boom")}}
	st3 := &memStore{}
	if err := newRunner(e3, st3, &clock).RunContinuing(context.Background(), newImg, plan, cr); err == nil || errors.Is(err, ErrCommitted) {
		t.Fatalf("an ordinary failure goes straight back to the caller: %v", err)
	}
	count := 0
	for _, id := range e3.log {
		if id == "bootstrap" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("bootstrap must not be repeated before the commit point: %v", e3.log)
	}
}

func TestIntakeMayBeDownFollowsTheSavedState(t *testing.T) {
	cases := []struct {
		name string
		st   State
		want bool
	}{
		{"nothing done", State{}, false},
		{"shape captured: the next step closes intake", State{Done: []string{"capture-shape"}}, true},
		{"closed and bootstrapped", State{Done: []string{"capture-shape", "quiesce-input", "drain", "bootstrap"}}, true},
		{"intake reopened, the final check failed", State{Done: []string{"capture-shape", "quiesce-input", "resume-input"}}, false},
		{"reopening failed: committed", State{Done: []string{"capture-shape", "quiesce-input"}, Committed: true}, true},
		{"a rollback that stopped halfway", State{Done: []string{"capture-shape"}, RollbackStarted: true}, true},
		{"rolled back", State{Done: []string{"capture-shape"}, RollbackStarted: true, RolledBack: true}, false},
	}
	for _, c := range cases {
		if got := c.st.IntakeMayBeDown(); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

// The Podman compose wrapper prints a banner with terminal control sequences before the answer; the last reset sequence is glued to the first line
// of the rpk output. Seen on Rocky 9 + Podman 5.8 with Docker Compose as the external provider (AWS cluster test, Dec 2026).
func TestParsersIgnoreComposeProviderBanner(t *testing.T) {
	banner := "\x1b[4m>>>> Executing external compose provider \"/usr/local/lib/docker/cli-plugins/docker-compose\". Please see podman-compose(1) for how to disable this message. <<<<\n\n\x1b[0m"
	infos, err := ParseTopicList(banner + "NAME              PARTITIONS  REPLICAS\nfilebeat-db-logs  1           3\nraw-db-logs       1           3\n")
	if err != nil || len(infos) != 2 || infos[1].Name != "raw-db-logs" || infos[1].Replicas != 3 {
		t.Fatalf("topic list behind a banner: %v %v", infos, err)
	}
	if u := ParseUserList(banner + "USERNAME  MECHANISM\nqs  SCRAM-SHA-256\n"); len(u) != 1 || u[0] != "qs" {
		t.Errorf("user list behind a banner: %v", u)
	}
	if h, ok := ParseClusterHealthy(banner + "Healthy:  true\n"); !ok || !h {
		t.Errorf("cluster health behind a banner: %v %v", h, ok)
	}
	if id, ok := ParseControllerID(banner + "Controller ID:  2\n"); !ok || id != 2 {
		t.Errorf("controller id behind a banner: %v %v", id, ok)
	}
}

// A sender that still writes after the doors were closed makes the lag unreachable: the drain ends with ErrStillWriting after GrowthRuns readings in a row, long before its
// timeout, nothing is stopped, and the failure is not a commit-point one (the job rolls back).
func TestRunnerDrainStopsEarlyWhenTheLogEndKeepsGrowing(t *testing.T) {
	clock := t0
	var gs []Group
	for i := int64(0); i < 40; i++ { // grows at every reading; the worker keeps up with half of it
		gs = append(gs, grp("Stable", GroupPartition{"raw-db-logs", 0, 10 + i*10, 10 + i*10 + 5, 5}, GroupPartition{"raw-db-logs", 1, 5, 5, 0}))
	}
	e := &fakeExec{groups: gs}
	st := &memStore{}
	err := newRunner(e, st, &clock).Run(context.Background(), newImg, clusterPlan())
	if err == nil || !errors.Is(err, ErrStillWriting) || errors.Is(err, ErrCommitted) {
		t.Fatalf("want ErrStillWriting, got %v", err)
	}
	var sw *StillWritingError
	if !errors.As(err, &sw) || sw.Runs != DefaultDrainRule(nil).GrowthRuns || sw.Where != "raw-db-logs/0" || sw.To <= sw.From {
		t.Fatalf("%+v", sw)
	}
	if e.sampled > DefaultDrainRule(nil).GrowthRuns+2 {
		t.Errorf("it must stop after %d readings, not wait out the timeout (read %d times)", DefaultDrainRule(nil).GrowthRuns+1, e.sampled)
	}
	if clock.Sub(t0) >= 10*time.Minute {
		t.Errorf("it waited the whole drain timeout (%v)", clock.Sub(t0))
	}
	if st.st.Failed != "drain" {
		t.Errorf("the saved state must name the drain step: %+v", st.st)
	}
	for _, id := range e.log {
		if strings.HasPrefix(id, "stop-") || strings.HasPrefix(id, "retire-") {
			t.Fatalf("%s ran although senders are still writing", id)
		}
	}
}

func TestStillWritingNeedsGrowthInEveryReadingOfTheWindow(t *testing.T) {
	rule := DrainRule{Expect: expect, Samples: 3, Span: 20 * time.Second, GrowthRuns: 3}
	grow := func(ends ...int64) []Sample {
		var gs []Group
		for _, e := range ends {
			gs = append(gs, caught(e, 5))
		}
		return samplesAt(gs...)
	}
	if err := stillWriting(grow(10, 20, 30, 40), rule); !errors.Is(err, ErrStillWriting) {
		t.Fatalf("grows in 3 intervals: %v", err)
	}
	for name, s := range map[string][]Sample{
		"settled in between": grow(10, 20, 20, 40),
		"only two":           grow(10, 20, 30),
		"flat":               grow(10, 10, 10, 10),
		"shrinks":            grow(40, 30, 20, 10),
	} {
		if err := stillWriting(s, rule); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	rule.GrowthRuns = 0
	if err := stillWriting(grow(10, 20, 30, 40), rule); err != nil {
		t.Errorf("the check is off at 0: %v", err)
	}
}

func TestParseUnderReplicated(t *testing.T) {
	base := "CLUSTER HEALTH OVERVIEW\n=======================\nHealthy:                     true\nUnhealthy reasons:           []\nController ID:               1\nAll nodes:                   [1 2 3]\nNodes down:                  []\nLeaderless partitions:       []\n"
	for _, c := range []struct {
		out   string
		n     int
		found bool
	}{
		{base + "Under-replicated partitions: []\n", 0, true},
		{base + "Under-replicated partitions: [kafka/filebeat-db-logs/0]\n", 1, true},
		{base + "Under-replicated partitions (2): [kafka/a/0 kafka/b/1]\n", 2, true},
		{base + "Under-replicated partitions (3): [kafka/a/0, kafka/b/1]\n", 3, true},
		{"\x1b[0m" + base + "Under-replicated partitions: []\r\n", 0, true},
		{base, 0, false}, // a rpk without the line says nothing
		{"", 0, false},
	} {
		n, found := ParseUnderReplicated(c.out)
		if n != c.n || found != c.found {
			t.Errorf("%q: got %d %v, want %d %v", c.out, n, found, c.n, c.found)
		}
	}
}

func TestParseMaintenanceStatus(t *testing.T) {
	tbl := "NODE-ID  DRAINING  FINISHED  ERRORS  PARTITIONS  ELIGIBLE  TRANSFERRING  FAILED\n0        true      true      false   2           0         0             0\n1        true      false     false   3           2         1             0\n2        false     false     false   -           -         -             -\n3        true      true      true    1           1         0             1\n"
	for _, c := range []struct {
		id    int
		want  Maintenance
		found bool
	}{
		{0, Maintenance{Draining: true, Finished: true}, true},
		{1, Maintenance{Draining: true}, true},
		{2, Maintenance{}, true},
		{3, Maintenance{Draining: true, Finished: true, Errors: true}, true},
		{7, Maintenance{}, false},
	} {
		m, found := ParseMaintenanceStatus(tbl, c.id)
		if m != c.want || found != c.found {
			t.Errorf("id %d: got %+v %v, want %+v %v", c.id, m, found, c.want, c.found)
		}
	}
	// no table, a table without the needed columns, and an id that is a prefix of another id's row
	if _, found := ParseMaintenanceStatus("", 0); found {
		t.Error("empty output")
	}
	if _, found := ParseMaintenanceStatus("NODE-ID  PARTITIONS\n0  1\n", 0); found {
		t.Error("no DRAINING/FINISHED columns must not read as a status")
	}
	if _, found := ParseMaintenanceStatus("NODE-ID  DRAINING  FINISHED  ERRORS\n10  true  true  false\n", 1); found {
		t.Error("broker 10 is not broker 1")
	}
	// v23.2.28 names the column ENABLED (AWS final run: the row was "0 true true false 6 0 1 0" and the old parser never found it)
	v23 := "NODE-ID  ENABLED  FINISHED  ERRORS  PARTITIONS  ELIGIBLE  TRANSFERRING  FAILED\n0        true     true      false   6           0         1             0\n1        false    false     false   -           -         -             -\n"
	if m, found := ParseMaintenanceStatus(v23, 0); !found || !m.Draining || !m.Finished || m.Errors {
		t.Errorf("v23.2 header: got %+v %v", m, found)
	}
	if m, found := ParseMaintenanceStatus(v23, 1); !found || m.Draining || m.Finished {
		t.Errorf("v23.2 header, broker not in maintenance: got %+v %v", m, found)
	}
	if m, found := ParseMaintenanceStatus("\x1b[0mNODE-ID  DRAINING  FINISHED  ERRORS\n0  true  true  false\n", 0); !found || !m.Finished {
		t.Error("terminal control sequences around the header")
	}
}
