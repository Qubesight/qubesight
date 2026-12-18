// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"reflect"
	"strings"
	"testing"
)

func v(s string) Version {
	x, ok := ParseVersion(s)
	if !ok {
		panic(s)
	}
	return x
}

func TestParseVersionAndImage(t *testing.T) {
	for in, want := range map[string]string{"24.3.18.7": "24.3.18.7", "24.3": "24.3.0.0", "v26.8.65.19-lts": "26.8.65.19", "26.8.65.19-alpine": "26.8.65.19"} {
		if got, ok := ParseVersion(in); !ok || got.String() != want {
			t.Errorf("%s -> %v %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "latest", "24", "a.b", "24.3.1.2.3", "-1.2"} {
		if _, ok := ParseVersion(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
	for ref, want := range map[string]string{
		"clickhouse/clickhouse-server:24.3": "24.3.0.0", "docker.io/clickhouse/clickhouse-server:26.8.65.19": "26.8.65.19",
		"registry:5000/clickhouse/clickhouse-server:24.3.18.7": "24.3.18.7", "clickhouse/clickhouse-server:26.8@sha256:abc": "26.8.0.0",
	} {
		if got, ok := ParseImageVersion(ref); !ok || got.String() != want {
			t.Errorf("%s -> %v %v", ref, got, ok)
		}
	}
	for _, ref := range []string{"clickhouse/clickhouse-server", "clickhouse/clickhouse-server:latest", "registry:5000/clickhouse/clickhouse-server", "clickhouse/clickhouse-server@sha256:abc"} {
		if _, ok := ParseImageVersion(ref); ok {
			t.Errorf("%s must have no version", ref)
		}
	}
	if !v("24.3.18.7").Less(v("26.8.65.19")) || v("26.8.65.19").Less(v("26.8.65.19")) {
		t.Fatal("ordering")
	}
	if got := ClickHouseTargetVersion(); got.Line() != "26.8" {
		t.Fatalf("the target is the 26.8 line: %v", got)
	}
}

// The vendor window: https://clickhouse.com/docs/operations/update ("Multiple ClickHouse server versions in a cluster").
func TestMixedVersionWindow(t *testing.T) {
	for _, c := range []struct {
		from, to string
		ok       bool
	}{
		{"24.3", "26.8", false}, // 29 months, four LTS in between: the whole point of this mechanism
		{"24.3", "24.8", true},  // 5 months
		{"24.3", "25.3", true},  // just under one year, one LTS (24.8) in between
		{"24.3", "25.8", false}, // 17 months
		{"25.8", "26.8", true},  // 12 months less a day? 2025-08-28 -> 2026-08-27: under 365 days, one LTS between (26.3)
		{"26.3", "26.8", true},  // the next hop after this release
		{"24.8", "26.3", false}, // 19 months
		{"26.8", "26.8", true},  // same line (a patch)
		{"26.8", "24.3", false}, // order does not matter
		{"24.3", "99.1", false}, // unknown line: conservative
	} {
		if got := MixedVersionsSupported(v(c.from), v(c.to)); got != c.ok {
			t.Errorf("%s vs %s: got %v want %v", c.from, c.to, got, c.ok)
		}
	}
	if ClickHouseMode(v("24.3.18.7"), ClickHouseTargetVersion()) != ModeAllStop {
		t.Fatal("24.3 -> 26.8 is an all-stop upgrade (outside the vendor window)")
	}
	if ClickHouseMode(v("26.3"), ClickHouseTargetVersion()) != ModeRolling {
		t.Fatal("26.3 -> 26.8 is a rolling upgrade")
	}
	if DowngradeSupported(v("24.3"), ClickHouseTargetVersion()) {
		t.Fatal("no downgrade across 29 months")
	}
	if g := ReleaseGapMonths(v("24.3"), ClickHouseTargetVersion()); g != 29 {
		t.Fatalf("gap %d months", g)
	}
}

func healthy(name string, holder bool) CHNode {
	return CHNode{Name: name, Gen: 1, Reachable: true, Server: true, Version: v("24.3.18.7"), Holder: holder, KeeperChecked: true, KeeperOK: true,
		ImagePresent: true, DiskFreeBytes: 100 << 30, DiskTotalBytes: 200 << 30, AVX2: true, AVX2Known: true}
}

var allConfirmed = map[string]bool{"downtime": true, "no_rollback": true, "single_node": true}

func TestPlanCluster24To26IsAllStopHolderFirst(t *testing.T) {
	p := PlanClickHouse([]CHNode{healthy("n1", true), healthy("n2", false)}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || p.Plan.Mode != ModeAllStop || !reflect.DeepEqual(p.Plan.Order, []string{"n1", "n2"}) || p.MixedOK {
		t.Fatalf("%+v", p)
	}
	if p.GapMonths != 29 || p.From.Line() != "24.3" {
		t.Fatalf("%+v", p)
	}
	if !contains(p.Notes, "all_stop") || !contains(p.Notes, "no_downgrade") {
		t.Fatalf("%v", p.Notes)
	}
}

func TestPlanClusterWithinWindowIsRollingHolderLast(t *testing.T) {
	a, b := healthy("n1", true), healthy("n2", false)
	a.Version, b.Version = v("26.3.1.1"), v("26.3.1.1")
	p := PlanClickHouse([]CHNode{a, b}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || p.Plan.Mode != ModeRolling || !reflect.DeepEqual(p.Plan.Order, []string{"n2", "n1"}) || !p.MixedOK {
		t.Fatalf("%+v", p)
	}
}

func TestPlanNeedsConfirmations(t *testing.T) {
	p := PlanClickHouse([]CHNode{healthy("n1", true), healthy("n2", false)}, CHOptions{})
	if p.OK || !reflect.DeepEqual(p.Confirm, []string{"downtime", "no_rollback"}) {
		t.Fatalf("%+v", p)
	}
	one := PlanClickHouse([]CHNode{healthy("only", false)}, CHOptions{Confirmed: map[string]bool{"downtime": true, "no_rollback": true}})
	if one.OK || !reflect.DeepEqual(one.Confirm, []string{"single_node"}) {
		t.Fatalf("a lone node needs its own confirmation: %+v", one)
	}
}

func TestPlanBlocks(t *testing.T) {
	bad := healthy("n2", false)
	bad.ReadonlyTables, bad.QueueSize, bad.ImagePresent = 2, 500, false
	bad.RunningJobs, bad.RestoreRunning, bad.AVX2 = []string{"backup"}, true, false
	bad.DiskFreeBytes = 1 << 30
	bad.KeeperOK = false
	bad.OtherDiff = []string{"worker"}
	p := PlanClickHouse([]CHNode{healthy("n1", true), bad}, CHOptions{Confirmed: allConfirmed})
	got := map[string]bool{}
	for _, b := range p.Blocks {
		if b.Node != "n2" {
			t.Fatalf("only n2 is refused: %+v", b)
		}
		got[b.Code] = true
	}
	for _, c := range []string{CHBlockReadonly, CHBlockQueueBig, CHBlockNoImage, CHBlockJobRunning, CHBlockRestore, CHBlockNoAVX2, CHBlockLowDisk, CHBlockKeeper, CHBlockOtherDiff} {
		if !got[c] {
			t.Errorf("missing block %s in %+v", c, p.Blocks)
		}
	}
	if p.OK {
		t.Fatal("must not be OK")
	}
	stuck := healthy("n1", true)
	stuck.QueueStuck = 1
	stuck.QueueSize = 9999
	if q := PlanClickHouse([]CHNode{stuck}, CHOptions{Confirmed: allConfirmed}); !hasBlock(q, CHBlockQueueStuck) || hasBlock(q, CHBlockQueueBig) {
		t.Fatalf("a stuck entry is reported instead of the size: %+v", q.Blocks)
	}
	down := healthy("n1", true)
	down.Reachable = false
	if q := PlanClickHouse([]CHNode{down}, CHOptions{Confirmed: allConfirmed}); !hasBlock(q, CHBlockUnreachable) {
		t.Fatalf("%+v", q.Blocks)
	}
}

func TestPlanResumeSkipsDoneNodes(t *testing.T) {
	a, b := healthy("n1", true), healthy("n2", false)
	a.Gen = CHGenCurrent
	a.Version = v("26.8.65.19")
	p := PlanClickHouse([]CHNode{a, b}, CHOptions{Confirmed: allConfirmed})
	if !p.OK || !reflect.DeepEqual(p.Plan.Done, []string{"n1"}) || !reflect.DeepEqual(p.Plan.Order, []string{"n2"}) {
		t.Fatalf("%+v", p)
	}
	all := healthy("n1", true)
	all.Gen = CHGenCurrent
	if q := PlanClickHouse([]CHNode{all}, CHOptions{}); !q.OK || len(q.Plan.Order) != 0 || len(q.Confirm) != 0 {
		t.Fatalf("nothing to do needs no confirmation: %+v", q)
	}
}

func TestPlanRefusesNewerNode(t *testing.T) {
	n := healthy("n1", true)
	n.Version = v("26.11.1.1")
	if q := PlanClickHouse([]CHNode{n}, CHOptions{Confirmed: allConfirmed}); !hasBlock(q, CHBlockVersionAhead) {
		t.Fatalf("%+v", q.Blocks)
	}
	odd := healthy("n1", true)
	odd.Version = v("23.8.1.1")
	if q := PlanClickHouse([]CHNode{odd}, CHOptions{Confirmed: allConfirmed}); !hasBlock(q, CHBlockUnsupportedUp) {
		t.Fatalf("a line without a known release date is refused: %+v", q.Blocks)
	}
}

func TestGateVerdict(t *testing.T) {
	good := CHGate{Answers: true, Version: v("26.8.65.19"), CanaryOK: true}
	if ok, why := CHGateVerdict(good, CHOptions{}); !ok {
		t.Fatal(why)
	}
	for name, mut := range map[string]func(*CHGate){
		"down":     func(g *CHGate) { g.Answers = false },
		"version":  func(g *CHGate) { g.Version = v("24.3.18.7") },
		"unknown":  func(g *CHGate) { g.Version = Version{} },
		"readonly": func(g *CHGate) { g.ReadonlyTables = 1 },
		"stuck":    func(g *CHGate) { g.QueueStuck = 1 },
		"queue":    func(g *CHGate) { g.QueueSize = 101 },
		"canary":   func(g *CHGate) { g.CanaryOK, g.CanaryErr = false, "boom" },
	} {
		g := good
		mut(&g)
		if ok, why := CHGateVerdict(g, CHOptions{}); ok || why == "" {
			t.Errorf("%s must fail", name)
		}
	}
}

func TestProbeAndCanaryParsing(t *testing.T) {
	p, err := ParseCHProbe("Warning: something\n26.8.65.19\t0\t12\t0\n")
	if err != nil || p.Version.Line() != "26.8" || p.QueueSize != 12 {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{"", "Code: 210. DB::NetException", "26.8\tx\t1\t2"} {
		if _, err := ParseCHProbe(bad); err == nil {
			t.Errorf("%q must not parse", bad)
		}
	}
	c, err := NewCHCanary("0a1b2c3d4e5f")
	if err != nil || !strings.HasPrefix(c.Statements()[0], "CREATE TABLE qs_infra_canary_0a1b2c3d4e5f") || !strings.Contains(c.Cleanup(), "DROP TABLE IF EXISTS qs_infra_canary_0a1b2c3d4e5f") {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := NewCHCanary("x; DROP TABLE y"); err == nil {
		t.Fatal("the id is part of an identifier: only lowercase hex")
	}
	st := c.Statements()
	if len(st) != 4 || st[1] != st[2] || !strings.Contains(st[1], "insert_deduplicate = 0") || !strings.HasPrefix(st[3], "SELECT count()") {
		t.Fatalf("the canary inserts the same row twice with the product's insert setting: %v", st)
	}
	if !ParseCanary("warning\n2\n") || ParseCanary("1\n") || ParseCanary("0\n") || ParseCanary("") || ParseCanary("Code: 60") {
		t.Fatal("canary parsing")
	}
	if !strings.Contains(CHProbeSQL, "version()") {
		t.Fatal("probe")
	}
}

func contains(s []string, x string) bool {
	for _, e := range s {
		if e == x {
			return true
		}
	}
	return false
}
func hasBlock(p CHPlan, code string) bool {
	for _, b := range p.Blocks {
		if b.Code == code {
			return true
		}
	}
	return false
}

func TestNodeAlreadyOnTargetLineIsAdoptedNotRestarted(t *testing.T) {
	n := CHNode{Name: "a", Gen: 1, Reachable: true, Server: true, Version: v("26.8.65.19"), ImagePresent: true, KeeperChecked: true, KeeperOK: true, ImageCurrent: true}
	q := PlanClickHouse([]CHNode{n}, CHOptions{})
	if len(q.Plan.Order) != 0 || len(q.Adopt) != 1 || q.Adopt[0] != "a" || !q.OK {
		t.Fatalf("%+v", q)
	}
}

// A node on the target VERSION that still runs the vendor image (an install a 2.0.141 build already moved to 26.8.65.19, or a cluster node of generation 2) is behind: the step
// moves it to the derived image as an image-only refresh: rolling, downtime confirmation on a single node, but no "no way back" confirmation (same version), and the engine puts the
// old image back if the new one fails.
func TestSameVersionImageRefresh(t *testing.T) {
	n := CHNode{Name: "a", Gen: CHGenLine, Reachable: true, Server: true, Version: v("26.8.65.19"), ImagePresent: true, KeeperChecked: true, KeeperOK: true}
	q := PlanClickHouse([]CHNode{n}, CHOptions{Confirmed: map[string]bool{"downtime": true, "single_node": true}})
	if !q.OK || len(q.Plan.Order) != 1 || len(q.Adopt) != 0 || !reflect.DeepEqual(q.Refresh, []string{"a"}) || !reflect.DeepEqual(q.Plan.Refresh, []string{"a"}) {
		t.Fatalf("%+v", q)
	}
	if contains(q.Confirm, "no_rollback") || hasBlock(q, CHBlockNeedConfirm) {
		t.Fatalf("a same-version refresh must not ask for the no-way-back confirmation: %+v", q)
	}
	if !contains(q.Notes, "image_refresh") || contains(q.Notes, "no_downgrade") {
		t.Fatalf("notes %v", q.Notes)
	}
	// without the downtime confirmations a lone node is still refused
	if r := PlanClickHouse([]CHNode{n}, CHOptions{}); r.OK || !contains(r.Confirm, "downtime") || !contains(r.Confirm, "single_node") || contains(r.Confirm, "no_rollback") {
		t.Fatalf("%+v", r)
	}
	// another build of the same line is a version change: the no-way-back confirmation is back
	m := n
	m.Version = v("26.8.60.5")
	if r := PlanClickHouse([]CHNode{m}, CHOptions{}); !contains(r.Confirm, "no_rollback") || len(r.Refresh) != 0 {
		t.Fatalf("%+v", r)
	}
	// a cluster of one refresh node and one older node: the refresh node is listed, the version change asks for the acknowledgement
	o := healthy("n2", false)
	if r := PlanClickHouse([]CHNode{n, o}, CHOptions{}); !contains(r.Confirm, "no_rollback") || !reflect.DeepEqual(r.Refresh, []string{"a"}) {
		t.Fatalf("%+v", r)
	}
}

func TestEveryBlockCodeHasBothLanguages(t *testing.T) {
	codes := []string{CHBlockUnreachable, CHBlockServerDown, CHBlockReadonly, CHBlockQueueBig, CHBlockQueueStuck, CHBlockJobRunning, CHBlockRestore, CHBlockNoImage,
		CHBlockLowDisk, CHBlockNoAVX2, CHBlockKeeper, CHBlockOtherDiff, CHBlockMixedUnknown, CHBlockVersionAhead, CHBlockUnsupportedUp, CHBlockNeedConfirm, CHBlockNoRecord, CHBlockFinalQueue}
	for _, single := range []bool{false, true} {
		for _, c := range codes {
			for _, d := range []string{"x", "downtime", "single_node", "no_rollback"} {
				tx := BlockText(Block{Node: "n1", Code: c, Detail: d}, single)
				if tx.TR == "" || tx.EN == "" || tx.TR == tx.EN && c != CHBlockUnreachable {
					t.Errorf("%s/%s: %+v", c, d, tx)
				}
				if strings.Contains(tx.TR+tx.EN, "%!") {
					t.Errorf("%s/%s: bad format verb: %+v", c, d, tx)
				}
			}
		}
	}
	for _, n := range []string{"all_stop", "no_downgrade", "resume"} {
		if tx := NoteText(n, CHPlan{From: Version{24, 3, 18, 7}, To: Version{26, 8, 65, 19}, GapMonths: 29}); tx.TR == "" || tx.EN == "" || strings.Contains(tx.TR+tx.EN, "%!") {
			t.Errorf("%s: %+v", n, tx)
		}
	}
}
