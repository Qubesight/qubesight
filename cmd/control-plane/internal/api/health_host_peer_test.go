// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/hostres"
)

// R10-1 (lab round 10): one engine round serves the whole cluster, but a control plane could read only its own ClickHouse, so ch_mem_limit|node-1
// opened only when node 1 evaluated. Every worker now publishes its ClickHouse facts in its heartbeat and the evaluating node reads them for all nodes.

type peerNodeSpec struct {
	name      string
	capBytes  uint64 // 0: this worker publishes no facts
	hostTotal uint64
	factsAge  time.Duration
	beatAge   time.Duration
}

// evaluatorView builds the host view the way hostResources does, as seen by the control plane on node "self": its direct read covers its own
// ClickHouse only (no cluster definition), everything else comes from the heartbeats.
func evaluatorView(self string, specs []peerNodeSpec, now time.Time) hostResourcesView {
	beats := map[string]workerBeat{}
	direct := map[string]chMemInfo{}
	for _, s := range specs {
		snap := hostSnap(now.Add(-s.beatAge), 40, 10, 50)
		if s.hostTotal > 0 {
			snap.Memory = &hostres.Memory{Total: s.hostTotal, Available: s.hostTotal / 2, UsedPercent: 50, Source: hostres.SourceHost}
		}
		b := workerBeat{Node: s.name, At: now.Add(-s.beatAge), HostResources: snap}
		if s.capBytes > 0 {
			b.CHFacts = &workerCHFacts{MemCap: s.capBytes, HostTotal: s.hostTotal, At: now.Add(-s.factsAge)}
			if s.name == self {
				direct[s.name] = chMemInfo{Cap: s.capBytes, HostTotal: s.hostTotal}
			}
		}
		beats[s.name] = b
	}
	v := hostResourcesView{Cluster: true}
	for _, s := range specs {
		b := beats[s.name]
		v.Nodes = append(v.Nodes, buildHostNode(s.name, hostRoleFull, &b, nil, now))
	}
	fillCHMemory(v.Nodes, mergeBeatCHMemory(direct, beats, now), false, self)
	return v
}

var labPair = []peerNodeSpec{
	{name: "node-1", capBytes: 3435973836, hostTotal: 33647652864},  // 4G container on a 31 GiB host
	{name: "node-2", capBytes: 19756849561, hostTotal: 24696061952}, // no container limit
}

func matchFPs(ms []Match) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Fingerprint)
	}
	return out
}

func TestChMemLimitSameFromEitherEvaluator(t *testing.T) {
	now := time.Now().UTC()
	for _, self := range []string{"node-1", "node-2"} {
		ms, keep := chMemLimitEval(evaluatorView(self, labPair, now), 60)
		if fp := matchFPs(ms); len(fp) != 1 || fp[0] != "ch_mem_limit|node-1" || len(keep) != 0 {
			t.Errorf("evaluated on %s: matches %v keep %v, want exactly ch_mem_limit|node-1", self, fp, keep)
		}
	}
}

// Without the published facts (an older worker) the evaluator on node 2 cannot see node 1: not a finding, and not a verdict either.
func TestChMemLimitUnknownPeerIsKeptNotJudged(t *testing.T) {
	now := time.Now().UTC()
	old := []peerNodeSpec{{name: "node-1"}, labPair[1]}
	ms, keep := chMemLimitEval(evaluatorView("node-2", old, now), 60)
	if len(ms) != 0 || len(keep) != 1 || keep[0] != "ch_mem_limit|node-1" {
		t.Fatalf("matches %v keep %v", matchFPs(ms), keep)
	}
	// facts older than workerBeatStale count as unknown
	stale := []peerNodeSpec{{name: "node-1", capBytes: 3435973836, hostTotal: 33647652864, factsAge: workerBeatStale + time.Minute}, labPair[1]}
	if ms, keep := chMemLimitEval(evaluatorView("node-2", stale, now), 60); len(ms) != 0 || len(keep) != 1 {
		t.Fatalf("stale facts: matches %v keep %v", matchFPs(ms), keep)
	}
	// a node whose heartbeat itself is old: its facts are not trusted either
	deadBeat := []peerNodeSpec{{name: "node-1", capBytes: 3435973836, hostTotal: 33647652864, beatAge: 10 * time.Minute}, labPair[1]}
	if ms, keep := chMemLimitEval(evaluatorView("node-2", deadBeat, now), 60); len(ms) != 0 || len(keep) != 1 {
		t.Fatalf("old heartbeat: matches %v keep %v", matchFPs(ms), keep)
	}
}

// Alternating evaluators every round, with unknown rounds in between: one alert opens, none closes. The round loop mirrors runRule: the alerts left
// open are the current matches plus evalResult.Keep (failingFingerprints).
func TestChMemLimitAlternatingEvaluatorsDoNotFlap(t *testing.T) {
	now := time.Now().UTC()
	open := map[string]bool{}
	opened, closed := 0, 0
	round := func(v hostResourcesView) {
		ms, keep := chMemLimitEval(v, 60)
		failing := failingFingerprints(statefulKeep(ms, keep))
		for _, m := range ms {
			if !open[m.Fingerprint] {
				open[m.Fingerprint] = true
				opened++
			}
		}
		for fp := range open {
			if !failing[fp] {
				delete(open, fp)
				closed++
			}
		}
	}
	unknownPeer := []peerNodeSpec{{name: "node-1"}, labPair[1]}
	for i := 0; i < 10; i++ {
		self := "node-1"
		if i%2 == 1 {
			self = "node-2"
		}
		round(evaluatorView(self, labPair, now))
		if i == 4 || i == 5 { // two rounds in which node 1's facts are missing
			round(evaluatorView("node-2", unknownPeer, now))
		}
	}
	if opened != 1 || closed != 0 || len(open) != 1 {
		t.Fatalf("opened %d closed %d open %v", opened, closed, open)
	}
	// the limit really is corrected: facts now show 7G, every evaluator closes it
	fixed := []peerNodeSpec{{name: "node-1", capBytes: 6012954214, hostTotal: 33647652864}, labPair[1]}
	round(evaluatorView("node-2", fixed, now))
	if closed != 1 || len(open) != 0 {
		t.Fatalf("after the fix: closed %d open %v", closed, open)
	}
}

// Sibling of R10-1: disks that only ClickHouse can measure (worker without mounts) were read for the evaluating node only.
func TestPeerClickHouseDisksComeFromHeartbeat(t *testing.T) {
	now := time.Now().UTC()
	disk := hostres.CHDisk([]string{"default"}, 100<<30, 5<<30)
	ch := map[string][]hostres.Disk{"node-2": {disk}}
	latest := map[string]workerBeat{
		"node-1": {Node: "node-1", At: now, CHFacts: &workerCHFacts{MemCap: 1, Disks: []hostres.Disk{disk}, At: now}},
		"node-2": {Node: "node-2", At: now, CHFacts: &workerCHFacts{MemCap: 1, Disks: nil, At: now}},
	}
	mergeBeatCHDisks(ch, latest, now)
	if len(ch["node-1"]) != 1 || len(ch["node-2"]) != 1 {
		t.Fatalf("%v", ch)
	}
	stale := map[string]workerBeat{"node-3": {Node: "node-3", At: now, CHFacts: &workerCHFacts{Disks: []hostres.Disk{disk}, At: now.Add(-time.Hour)}}}
	mergeBeatCHDisks(ch, stale, now)
	if len(ch["node-3"]) != 0 {
		t.Fatal("stale disk facts must not be used")
	}
}

// The worker side against a real ClickHouse: the facts carry the ceiling and the server's memory and are not re-read within the sample interval.
func TestWorkerPublishesCHFacts(t *testing.T) {
	_, conn := testGM(t)
	h := newHostSampler(conn, "node-1", "", "")
	now := time.Now().UTC()
	f := h.chFacts(context.Background(), now, nil)
	if f == nil || f.MemCap == 0 || f.HostTotal == 0 || !f.At.Equal(now) {
		t.Fatalf("%+v", f)
	}
	if g := h.chFacts(context.Background(), now.Add(10*time.Second), nil); g != f {
		t.Fatal("facts re-read inside the sample interval")
	}
	if g := h.chFacts(context.Background(), now.Add(2*hostSampleEvery), nil); g == f || !g.At.After(f.At) {
		t.Fatal("facts not refreshed after the interval")
	}
	if (&hostSampler{}).chFacts(context.Background(), now, nil) != nil {
		t.Fatal("no connection: no facts")
	}
}
