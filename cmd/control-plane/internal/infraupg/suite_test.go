// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTargetRefsAreLocked(t *testing.T) {
	for _, id := range []ServiceID{SvcClickHouse, SvcVector, SvcRedpanda, SvcKeeper, SvcEtcd} {
		ref := TargetRef(id)
		if id == SvcClickHouse {
			ref = ClickHouseBaseRef // the target is the derived image (signed record); the lock row is its base
		}
		if _, ok := LockedImageFor(ref); !ok {
			t.Errorf("%s: %s is not a row of deploy/images.lock (run node scripts/release/image-lock.mjs update, then gen-go)", id, ref)
		}
		if TargetLabel(id) == "" {
			t.Errorf("%s: no target label", id)
		}
	}
}

// The catalogue lists services in an order that already satisfies every After; Order must not need to move anything when everything is behind.
func TestCatalogOrderIsTopological(t *testing.T) {
	var all []ServiceID
	pos := map[ServiceID]int{}
	for i, d := range Catalog {
		all = append(all, d.ID)
		pos[d.ID] = i
	}
	for _, d := range Catalog {
		for _, a := range d.After {
			if pos[a] >= pos[d.ID] {
				t.Errorf("%s is listed before %s which it must follow", d.ID, a)
			}
		}
	}
	if got := Order(all); !reflect.DeepEqual(got, all) {
		t.Errorf("Order(all) = %v, want the catalogue order %v", got, all)
	}
}

func TestOrderTheSafeSequence(t *testing.T) {
	// the sequence the plan document justifies
	want := []ServiceID{SvcKeepalived, SvcKeeper, SvcVector, SvcRedpanda, SvcClickHouse, SvcAssistant}
	if got := Order([]ServiceID{SvcAssistant, SvcClickHouse, SvcRedpanda, SvcVector, SvcKeeper, SvcKeepalived}); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// a subset keeps the relative order, whatever order it is given in
	if got := Order([]ServiceID{SvcClickHouse, SvcVector}); !reflect.DeepEqual(got, []ServiceID{SvcVector, SvcClickHouse}) {
		t.Fatalf("subset: %v", got)
	}
	// each step can run alone
	for _, id := range want {
		if got := Order([]ServiceID{id}); len(got) != 1 || got[0] != id {
			t.Fatalf("alone %s: %v", id, got)
		}
	}
	// Vector before Redpanda (the buffer protects events during the broker replacement), Redpanda before ClickHouse (one long window must not contain the edge outage)
	idx := func(l []ServiceID, id ServiceID) int {
		for i, x := range l {
			if x == id {
				return i
			}
		}
		return -1
	}
	if !(idx(want, SvcVector) < idx(want, SvcRedpanda) && idx(want, SvcRedpanda) < idx(want, SvcClickHouse) && idx(want, SvcKeeper) < idx(want, SvcClickHouse)) {
		t.Fatal("dependencies")
	}
}

func st(id ServiceID, behind bool, blocks ...BlockView) State {
	return State{ID: id, Present: true, Known: true, Running: "old", Target: "new", Behind: behind, Blocks: blocks}
}

func TestOverviewSingleServer(t *testing.T) {
	ov := BuildOverview("single", []State{st(SvcClickHouse, true), st(SvcVector, true), st(SvcRedpanda, true), st(SvcAssistant, false), st(SvcKeepalived, true), st(SvcMinIO, true)})
	var ids []ServiceID
	for _, r := range ov.Rows {
		ids = append(ids, r.ID)
	}
	// keepalived does not exist on a single server; MinIO is there (the local profile) and stands between Redpanda and ClickHouse
	if !reflect.DeepEqual(ids, []ServiceID{SvcVector, SvcRedpanda, SvcMinIO, SvcClickHouse, SvcAssistant}) {
		t.Fatalf("rows %v", ids)
	}
	if !reflect.DeepEqual(ov.Order, []ServiceID{SvcVector, SvcRedpanda, SvcMinIO, SvcClickHouse}) {
		t.Fatalf("order %v", ov.Order)
	}
	if !reflect.DeepEqual(ov.Behind, []ServiceID{SvcVector, SvcRedpanda, SvcMinIO, SvcClickHouse}) {
		t.Fatalf("behind: %v", ov.Behind)
	}
	want := []string{"vector:gap", "redpanda:downtime", "clickhouse:single_node", "clickhouse:no_rollback"}
	if !reflect.DeepEqual(ov.Confirm, want) {
		t.Fatalf("confirm %v want %v", ov.Confirm, want)
	}
	for _, r := range ov.Rows {
		if r.ID == SvcAssistant && r.State != "current" {
			t.Fatalf("assistant %+v", r)
		}
	}
	if !ov.Notice.Active || !ov.Notice.Actionable || len(ov.Notice.Names) != 4 || !strings.Contains(ov.Notice.EN, "Vector") || !strings.Contains(ov.Notice.TR, "ClickHouse") {
		t.Fatalf("notice %+v", ov.Notice)
	}
}

func TestOverviewClusterAndBlocks(t *testing.T) {
	blk := BlockView{Node: "n1", Code: "unreachable", TR: "x", EN: "x"}
	ov := BuildOverview("cluster", []State{st(SvcKeepalived, true), st(SvcKeeper, true), st(SvcVector, true, blk), st(SvcRedpanda, true), st(SvcClickHouse, true),
		st(SvcAssistant, true), st(SvcPatroni, true), st(SvcEtcd, true)})
	// the assistant script is a single-server item: a cluster node is re-rendered by "Re-render node files"
	for _, r := range ov.Rows {
		if r.ID == SvcAssistant {
			t.Fatal("assistant must not be on the cluster screen")
		}
	}
	if !reflect.DeepEqual(ov.Order, []ServiceID{SvcKeepalived, SvcKeeper, SvcEtcd, SvcPatroni, SvcRedpanda, SvcClickHouse}) {
		t.Fatalf("a blocked service is not in the run: %v", ov.Order)
	}
	states := map[ServiceID]string{}
	for _, r := range ov.Rows {
		states[r.ID] = r.State
	}
	if states[SvcVector] != "blocked" || states[SvcPatroni] != "behind" || states[SvcEtcd] != "behind" || states[SvcRedpanda] != "behind" {
		t.Fatalf("%v", states)
	}
	// every service of the suite that is behind is named by the notice, Patroni and etcd included
	if !strings.Contains(ov.Notice.EN, "Patroni") || !strings.Contains(ov.Notice.EN, "etcd") || strings.Contains(ov.Notice.EN, "not automated") {
		t.Fatalf("%s", ov.Notice.EN)
	}
	if ov.Hash == "" {
		t.Fatal("hash")
	}
	// the hash follows the facts the run decides on
	ov2 := BuildOverview("cluster", []State{st(SvcKeepalived, true), st(SvcKeeper, true), st(SvcVector, true), st(SvcRedpanda, true), st(SvcClickHouse, true), st(SvcPatroni, true), st(SvcEtcd, true)})
	if ov2.Hash == ov.Hash {
		t.Fatal("hash must change when a refusal disappears")
	}
}

func TestNoticeOffWhenEverythingIsCurrent(t *testing.T) {
	ov := BuildOverview("single", []State{st(SvcClickHouse, false), st(SvcVector, false), st(SvcRedpanda, false), st(SvcAssistant, false), st(SvcMinIO, false)})
	if ov.Notice.Active || len(ov.Behind) != 0 || len(ov.Order) != 0 || ov.Notice.Names == nil {
		t.Fatalf("%+v", ov)
	}
}

// No service of the catalogue is manual any more (Patroni and etcd were the last); the machinery stays for a service a later release may add, so the test
// adds one for its duration.
func TestNoticeOnlyManualIsNotActionable(t *testing.T) {
	saved := Catalog
	t.Cleanup(func() { Catalog = saved })
	Catalog = append(slices.Clone(Catalog), Def{ID: "zz_manual", Cluster: true, Auto: AutoManual, Title: Text{TR: "ZZ", EN: "ZZ"}})
	ov := BuildOverview("cluster", []State{st("zz_manual", true)})
	if !ov.Notice.Active || ov.Notice.Actionable || len(ov.Order) != 0 {
		t.Fatalf("%+v", ov.Notice)
	}
}

func TestNoServiceIsManualOrPendingInTheCatalogue(t *testing.T) {
	for _, d := range Catalog {
		// the front door is the one row the screen only shows: it is a product image and moves with the signed patch (gateway.go)
		if d.Auto != AutoYes && d.ID != SvcGateway {
			t.Errorf("%s is %s: every service of the suite is automated in this build", d.ID, d.Auto)
		}
	}
}

func TestEveryCatalogEntryIsBilingual(t *testing.T) {
	for _, d := range Catalog {
		for name, tx := range map[string]Text{"title": d.Title, "summary": d.Summary} {
			if tx.TR == "" || tx.EN == "" {
				t.Errorf("%s %s lacks a language", d.ID, name)
			}
		}
		if d.Auto == AutoYes {
			for name, tx := range map[string]Text{"why": d.Why, "down": d.Cost.Down, "duration": d.Cost.Duration, "reverse": d.Cost.Reverse} {
				if tx.TR == "" || tx.EN == "" {
					t.Errorf("%s %s lacks a language", d.ID, name)
				}
			}
			if d.Cost.Reversible == "" {
				t.Errorf("%s: reversibility is not stated", d.ID)
			}
		} else if d.Manual.TR == "" || d.Manual.EN == "" {
			t.Errorf("%s: the reason it is not automated is missing", d.ID)
		}
	}
}

// The local MinIO of a single server is a row of the screen only when the probe says it is present; an install without the "minio" compose profile has no such step.
func TestSingleServerWithoutTheLocalMinioHasNoMinioStep(t *testing.T) {
	absent := State{ID: SvcMinIO, Present: false, Behind: true}
	ov := BuildOverview("single", []State{st(SvcVector, true), st(SvcRedpanda, false), absent, st(SvcClickHouse, true)})
	for _, r := range ov.Rows {
		if r.ID == SvcMinIO {
			t.Fatalf("the MinIO row is shown without the local profile: %+v", r)
		}
	}
	for _, id := range ov.Order {
		if id == SvcMinIO {
			t.Fatalf("MinIO in the order: %v", ov.Order)
		}
	}
	for _, id := range ov.Behind {
		if id == SvcMinIO {
			t.Fatal("MinIO counts as behind without the local profile")
		}
	}
	if ov.Notice.Active && strings.Contains(ov.Notice.EN, "MinIO") {
		t.Fatalf("the standing notice names MinIO: %s", ov.Notice.EN)
	}
}

// The standing notice counts the single server's MinIO like any other service that is behind.
func TestStandingNoticeCountsTheLocalMinio(t *testing.T) {
	ov := BuildOverview("single", []State{st(SvcVector, false), st(SvcRedpanda, false), st(SvcMinIO, true), st(SvcClickHouse, false), st(SvcAssistant, false)})
	if !ov.Notice.Active || !ov.Notice.Actionable || len(ov.Notice.Names) != 1 || ov.Notice.Names[0] != SvcMinIO || !strings.Contains(ov.Notice.EN, "MinIO") || !strings.Contains(ov.Notice.TR, "MinIO") {
		t.Fatalf("%+v", ov.Notice)
	}
	if len(ov.Confirm) != 0 {
		t.Fatalf("the MinIO step needs no confirmation (the gate is automatic): %v", ov.Confirm)
	}
}

// The complete order of the suite as the screen shows it: keepalived, Keeper, etcd, Patroni, Vector, Redpanda, MinIO, ClickHouse, assistant.
func TestSuiteOrderWithMinioBetweenRedpandaAndClickHouse(t *testing.T) {
	want := []ServiceID{SvcKeepalived, SvcKeeper, SvcEtcd, SvcPatroni, SvcVector, SvcRedpanda, SvcMinIO, SvcClickHouse, SvcAssistant}
	if got := Order([]ServiceID{SvcAssistant, SvcClickHouse, SvcMinIO, SvcRedpanda, SvcVector, SvcPatroni, SvcEtcd, SvcKeeper, SvcKeepalived}); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// A service that is on the target but whose last run did not pass its final check is listed, runnable and in the run order; the notice says what to do.
func TestUnfinishedServiceIsRunnableAndNamedInTheNotice(t *testing.T) {
	ov := BuildOverview("cluster", []State{
		{ID: SvcRedpanda, Present: true, Known: true, Running: "26.2.8", Target: "26.2.8", Behind: false, Unfinished: true},
		{ID: SvcClickHouse, Present: true, Known: true, Running: "24.8", Target: "24.8"},
	})
	var rp Row
	for _, r := range ov.Rows {
		if r.ID == SvcRedpanda {
			rp = r
		}
	}
	if rp.State != "unfinished" || !rp.Runnable || rp.Behind || !rp.Unfinished {
		t.Fatalf("row: %+v", rp)
	}
	if len(ov.Order) != 1 || ov.Order[0] != SvcRedpanda {
		t.Fatalf("order: %v", ov.Order)
	}
	order, refused := Select(ov, []string{"redpanda"})
	if len(order) != 1 || len(refused) != 0 {
		t.Fatalf("select: %v %v", order, refused)
	}
	if !ov.Notice.Active || !ov.Notice.Actionable || !strings.Contains(ov.Notice.EN, "final check did not pass") || !strings.Contains(ov.Notice.TR, "son denetim geçmedi") {
		t.Fatalf("notice: %+v", ov.Notice)
	}
	// a current service with no unfinished run stays current and quiet
	ov = BuildOverview("cluster", []State{{ID: SvcRedpanda, Present: true, Known: true, Running: "26.2.8", Target: "26.2.8"}})
	if ov.Rows[0].State != "current" || ov.Notice.Active || len(ov.Order) != 0 {
		t.Fatalf("current: %+v", ov)
	}
	// an unfinished row that has a refusal is blocked, not runnable
	ov = BuildOverview("cluster", []State{{ID: SvcRedpanda, Present: true, Known: true, Unfinished: true, Blocks: []BlockView{{Code: "busy", TR: "x", EN: "x"}}}})
	if ov.Rows[0].State != "blocked" || ov.Rows[0].Runnable {
		t.Fatalf("blocked: %+v", ov.Rows[0])
	}
}

// The Vector confirmation is what the operator signs. It must name the measured bound of the loss (not a promise of "about 2 seconds" or of a UDP
// listener that does not exist) and must say that the buffer is checked and rolled back on a mismatch.
func TestVectorGapConfirmationStatesTheMeasuredBound(t *testing.T) {
	txt := ConfirmText("vector:gap")
	for lang, s := range map[string]string{"EN": txt.EN, "TR": txt.TR} {
		if strings.Contains(s, "UDP datagram") || strings.Contains(s, "200,000") || strings.Contains(s, "200.000") || strings.Contains(s, "not yet proven") || strings.Contains(s, "kanıtlanmadı") {
			t.Fatalf("%s text still carries a claim that was not measured: %s", lang, s)
		}
		for _, must := range []string{"127.0.0.1", "5140", "20", "350", "88"} {
			if !strings.Contains(s, must) {
				t.Fatalf("%s text must state the measured value %q: %s", lang, must, s)
			}
		}
	}
	if !strings.Contains(txt.EN, "put back") || !strings.Contains(txt.EN, "There is no UDP syslog listener") {
		t.Fatalf("EN: %s", txt.EN)
	}
	if !strings.Contains(txt.TR, "geri konur") || !strings.Contains(txt.TR, "UDP syslog dinleyicisi yoktur") {
		t.Fatalf("TR: %s", txt.TR)
	}
}
