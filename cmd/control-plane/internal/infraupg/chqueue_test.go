// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The exception as system.replication_queue shows it (getExceptionMessage with the stack trace, cut at 600 characters by CHQueueStuckSQL).
const noActiveReplica = "Code: 234. DB::Exception: No active replica has part 202612_118_118_0 or covering part (cannot execute queue-0000001234: GET_PART with virtual parts [202612_118_118_0]). (NO_REPLICA_HAS_PART) (version 26.8.1.2041)"

func entry(typ, src, exc string) CHQueueEntry {
	return CHQueueEntry{Table: "global_db.host_metrics", Part: "202612_118_118_0", Type: typ, Source: src, Tries: 1347, Exception: exc}
}

func TestExcuseWaitingOnlyForAPartOnlyAStoppedReplicaHolds(t *testing.T) {
	cases := []struct {
		name        string
		e           CHQueueEntry
		stopped     []string
		stuck, wait int
	}{
		{"from a replica this job stopped (intermediate gate)", entry("GET_PART", "node-1", noActiveReplica), []string{"node-1"}, 0, 1},
		{"the same entry in the final gate (nothing stopped)", entry("GET_PART", "node-1", noActiveReplica), nil, 1, 0},
		{"from a replica this job did NOT stop", entry("GET_PART", "node-3", noActiveReplica), []string{"node-1"}, 1, 0},
		{"another exception from a stopped replica", entry("GET_PART", "node-1", "Code: 241. DB::Exception: Memory limit (for user) exceeded (MEMORY_LIMIT_EXCEEDED)"), []string{"node-1"}, 1, 0},
		{"only the error name, not the fetch text", entry("GET_PART", "node-1", "Code: 234. DB::Exception: Not found active replica on shard 01 to clone part x (NO_REPLICA_HAS_PART)"), []string{"node-1"}, 1, 0},
		{"another entry type with the same text", entry("MERGE_PARTS", "node-1", noActiveReplica), []string{"node-1"}, 1, 0},
		{"no source replica", entry("GET_PART", "", noActiveReplica), []string{"node-1"}, 1, 0},
		{"a name that only looks like the stopped node", entry("GET_PART", "node-10", noActiveReplica), []string{"node-1"}, 1, 0},
	}
	for _, c := range cases {
		stuck, waiting := ExcuseWaiting(1, []CHQueueEntry{c.e}, c.stopped)
		if stuck != c.stuck || len(waiting) != c.wait {
			t.Errorf("%s: stuck %d waiting %d, want %d / %d", c.name, stuck, len(waiting), c.stuck, c.wait)
		}
	}
}

func TestExcuseWaitingNeverHidesAnEntryTheListDoesNotShow(t *testing.T) {
	// The probe counted 3 stuck entries; the list shows two, one of them excused: two still count.
	stuck, waiting := ExcuseWaiting(3, []CHQueueEntry{entry("GET_PART", "node-1", noActiveReplica), entry("MERGE_PARTS", "node-1", "boom")}, []string{"node-1"})
	if stuck != 2 || len(waiting) != 1 {
		t.Fatalf("stuck %d waiting %d", stuck, len(waiting))
	}
	if s, _ := ExcuseWaiting(1, nil, []string{"node-1"}); s != 1 {
		t.Fatalf("an empty list excuses nothing: %d", s)
	}
}

func TestWaitingTextNamesTheNodeAndTheCount(t *testing.T) {
	w := WaitingText([]CHQueueEntry{entry("GET_PART", "node-1", noActiveReplica), entry("GET_PART", "node-1", noActiveReplica), entry("GET_PART", "node-3", noActiveReplica)})
	if w.EN != "waiting for node-1 to come back: 2 parts; waiting for node-3 to come back: 1 part" {
		t.Fatalf("%q", w.EN)
	}
	if !strings.Contains(w.TR, "node-1 geri gelmesi bekleniyor: 2 parça") {
		t.Fatalf("%q", w.TR)
	}
}

func TestParseCHQueueStuck(t *testing.T) {
	out := "global_db.host_metrics\t202612_118_118_0\tGET_PART\tnode-1\t1347\t" + noActiveReplica + "\nbroken row\nglobal_db.x\tp\tGET_PART\tnode-1\tNaN\te\n"
	es := ParseCHQueueStuck(out)
	if len(es) != 1 || es[0].Table != "global_db.host_metrics" || es[0].Part != "202612_118_118_0" || es[0].Source != "node-1" || es[0].Tries != 1347 || !NoActiveReplicaHasPart(es[0]) {
		t.Fatalf("%+v", es)
	}
}

// fakeNode answers the statements of the gate: the probe and the stuck list.
type fakeNode struct {
	queue   int
	stuck   []CHQueueEntry
	listErr error
	calls   int
}

func (n *fakeNode) query(_ context.Context, stmt string) (string, error) {
	n.calls++
	switch stmt {
	case CHProbeSQL:
		return "26.8.1.2041\t0\t" + itoa(n.queue) + "\t" + itoa(len(n.stuck)) + "\n", nil
	case CHQueueStuckSQL:
		if n.listErr != nil {
			return "", n.listErr
		}
		var b strings.Builder
		for _, e := range n.stuck {
			b.WriteString(e.Table + "\t" + e.Part + "\t" + e.Type + "\t" + e.Source + "\t" + itoa(e.Tries) + "\t" + e.Exception + "\n")
		}
		return b.String(), nil
	}
	return "", errors.New("unexpected statement " + stmt)
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestGateVerdictWithAPartOnlyTheStoppedReplicaHolds(t *testing.T) {
	n := &fakeNode{queue: 1, stuck: []CHQueueEntry{entry("GET_PART", "node-1", noActiveReplica)}}
	gate := func(stopped []string) (bool, string, GateProbe) {
		gp, err := ProbeForGate(context.Background(), n.query, stopped)
		if err != nil {
			t.Fatal(err)
		}
		ok, why := CHGateVerdict(CHGate{Answers: true, Version: gp.Probe.Version, QueueSize: gp.Probe.QueueSize, QueueStuck: gp.Stuck, CanaryOK: true}, CHOptions{})
		return ok, why, gp
	}
	// intermediate gate: node-1 is stopped by this job -> passes, reported as waiting
	ok, why, gp := gate([]string{"node-1"})
	if !ok || len(gp.Waiting) != 1 || WaitingText(gp.Waiting).EN != "waiting for node-1 to come back: 1 part" {
		t.Fatalf("intermediate gate: ok=%v why=%q waiting=%v", ok, why, gp.Waiting)
	}
	// final gate: nothing stopped -> the same entry is stuck
	if ok, why, _ := gate(nil); ok || !strings.Contains(why, "1 replication queue entries fail repeatedly") {
		t.Fatalf("final gate: ok=%v why=%q", ok, why)
	}
	// the same text from a replica the job did not stop -> stuck
	if ok, _, _ := gate([]string{"node-2"}); ok {
		t.Fatal("an entry whose source this job did not stop must fail the gate")
	}
	// another exception -> stuck
	n.stuck = []CHQueueEntry{entry("GET_PART", "node-1", "Code: 999. DB::Exception: Coordination error (KEEPER_EXCEPTION)")}
	if ok, _, _ := gate([]string{"node-1"}); ok {
		t.Fatal("another exception must fail the gate")
	}
	// the list cannot be read -> the probe's count stands
	n.stuck = []CHQueueEntry{entry("GET_PART", "node-1", noActiveReplica)}
	n.listErr = errors.New("connection reset")
	if ok, _, _ := gate([]string{"node-1"}); ok {
		t.Fatal("without the list nothing is excused")
	}
}

func TestQueuesClearNamesTableAndPartAndReplica(t *testing.T) {
	nodes := map[string]*fakeNode{
		"node-1": {queue: 0},
		"node-2": {queue: 1, stuck: []CHQueueEntry{entry("GET_PART", "node-1", noActiveReplica)}},
	}
	q := func(n string) QueryFn { return nodes[n].query }
	ok, why := QueuesClear(context.Background(), []string{"node-1", "node-2"}, q, CHOptions{})
	if ok {
		t.Fatal("an excused entry that never drained must fail the final check")
	}
	for _, want := range []string{"node-2", "global_db.host_metrics", "202612_118_118_0", "node-1"} {
		if !strings.Contains(why.EN, want) || !strings.Contains(why.TR, want) {
			t.Fatalf("the text must name %q:\nEN %s\nTR %s", want, why.EN, why.TR)
		}
	}
	nodes["node-2"].stuck, nodes["node-2"].queue = nil, 0
	if ok, why := QueuesClear(context.Background(), []string{"node-1", "node-2"}, q, CHOptions{}); !ok {
		t.Fatalf("empty queues: %v", why)
	}
	nodes["node-1"].queue = 500
	if ok, _ := QueuesClear(context.Background(), []string{"node-1", "node-2"}, q, CHOptions{}); ok {
		t.Fatal("a queue above the limit must fail the final check")
	}
}

// ---- drain ----

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }
func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	return nil
}

type noteLog struct{ lines []string }

func (n *noteLog) fn(level, tr, en string) { n.lines = append(n.lines, level+": "+en) }
func (n *noteLog) has(s string) bool {
	for _, l := range n.lines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

func TestDrainWaitsUntilEveryQueueIsEmpty(t *testing.T) {
	clk := &fakeClock{t: time.Unix(0, 0)}
	sizes := map[string][]int{"node-1": {3, 1, 0}, "node-2": {0, 2, 0}}
	pass := 0
	probe := func(_ context.Context, n string) (QueueFacts, []CHQueueEntry, error) {
		s := sizes[n]
		v := s[len(s)-1]
		if pass < len(s) {
			v = s[pass]
		}
		if n == "node-2" {
			pass++ // one pass = both nodes read
		}
		return QueueFacts{Size: v}, nil, nil
	}
	var log noteLog
	if err := DrainQueues(context.Background(), []string{"node-1", "node-2"}, probe, 2*time.Minute, 3*time.Second, log.fn, DrainEnv{Now: clk.now, Sleep: clk.sleep}); err != nil {
		t.Fatal(err)
	}
	if pass != 3 || !log.has("empty on every replica") || log.has("warn") {
		t.Fatalf("passes %d notes %v", pass, log.lines)
	}
	if !log.has("waiting for the replication queues to drain (entries): node-1 3, node-2 0") {
		t.Fatalf("progress line missing: %v", log.lines)
	}
}

func TestDrainTimeoutIsANoteNotAnError(t *testing.T) {
	clk := &fakeClock{t: time.Unix(0, 0)}
	probe := func(context.Context, string) (QueueFacts, []CHQueueEntry, error) {
		return QueueFacts{Size: 4}, nil, nil
	}
	var log noteLog
	if err := DrainQueues(context.Background(), []string{"node-1", "node-2"}, probe, 2*time.Minute, 3*time.Second, log.fn, DrainEnv{Now: clk.now, Sleep: clk.sleep}); err != nil {
		t.Fatalf("a drain that does not finish in time must not fail: %v", err)
	}
	if !log.has("warn: the replication queues did not empty within 2m0s (node-1 4, node-2 4)") {
		t.Fatalf("%v", log.lines)
	}
	if clk.t.Sub(time.Unix(0, 0)) < 2*time.Minute {
		t.Fatal("it must wait the bound out before giving up")
	}
}

func TestDrainUnreadableNodeCountsAsNotEmptyAndStillTimesOutQuietly(t *testing.T) {
	clk := &fakeClock{t: time.Unix(0, 0)}
	probe := func(_ context.Context, n string) (QueueFacts, []CHQueueEntry, error) {
		if n == "node-2" {
			return QueueFacts{}, nil, errors.New("ssh: connection reset")
		}
		return QueueFacts{}, nil, nil
	}
	var log noteLog
	if err := DrainQueues(context.Background(), []string{"node-1", "node-2"}, probe, time.Minute, 3*time.Second, log.fn, DrainEnv{Now: clk.now, Sleep: clk.sleep}); err != nil {
		t.Fatal(err)
	}
	if !log.has("warn:") || !log.has("connection reset") {
		t.Fatalf("%v", log.lines)
	}
}

func TestDrainRealQueueErrorRefuses(t *testing.T) {
	clk := &fakeClock{t: time.Unix(0, 0)}
	probe := func(_ context.Context, n string) (QueueFacts, []CHQueueEntry, error) {
		if n == "node-2" {
			return QueueFacts{Size: 1, Stuck: 1}, []CHQueueEntry{entry("GET_PART", "node-1", noActiveReplica)}, nil
		}
		return QueueFacts{}, nil, nil
	}
	err := DrainQueues(context.Background(), []string{"node-1", "node-2"}, probe, 2*time.Minute, 3*time.Second, nil, DrainEnv{Now: clk.now, Sleep: clk.sleep})
	var qe *QueueError
	if !errors.As(err, &qe) {
		t.Fatalf("a stuck entry is a real queue error: %v", err)
	}
	for _, want := range []string{"nothing was stopped", "node-2", "global_db.host_metrics", "202612_118_118_0"} {
		if !strings.Contains(qe.Text.EN, want) {
			t.Fatalf("%q missing in %s", want, qe.Text.EN)
		}
	}
	if clk.t != time.Unix(0, 0) {
		t.Fatal("a real error must not wait")
	}
}
