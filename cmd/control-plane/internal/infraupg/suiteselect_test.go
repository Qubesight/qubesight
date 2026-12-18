// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"reflect"
	"testing"
)

func clusterOverview() Overview {
	return BuildOverview("cluster", []State{
		{ID: SvcKeepalived, Present: true, Known: true, Behind: true},
		{ID: SvcKeeper, Present: true, Known: true, Behind: true},
		{ID: SvcVector, Present: true, Known: true, Behind: true, Blocks: []BlockView{{Code: "cluster_not_automated"}}},
		{ID: SvcClickHouse, Present: true, Known: true, Behind: true},
		{ID: SvcEtcd, Present: true, Known: true, Behind: true},
	})
}

func TestSelectDefaultsToEveryRunnableServiceInOrder(t *testing.T) {
	ov := clusterOverview()
	order, refused := Select(ov, nil)
	if want := []ServiceID{SvcKeepalived, SvcKeeper, SvcEtcd, SvcClickHouse}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if len(refused) != 0 {
		t.Fatalf("refused = %v", refused)
	}
}

func TestSelectRefusesBlockedManualAndUnknownServices(t *testing.T) {
	order, refused := Select(clusterOverview(), []string{"clickhouse", "vector", "etcd", "nonsense", "keeper"})
	if want := []ServiceID{SvcKeeper, SvcEtcd, SvcClickHouse}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v (dependencies decide, not the request order)", order, want)
	}
	if len(refused) != 2 {
		t.Fatalf("refused = %v, want vector (blocked), nonsense (unknown)", refused)
	}
}

func TestMissingConfirmListsEveryIrreversibleStepOfTheSelection(t *testing.T) {
	order := []ServiceID{SvcKeeper, SvcClickHouse}
	miss := MissingConfirm(order, "cluster", []string{"clickhouse:downtime"})
	if !reflect.DeepEqual(miss, []string{"clickhouse:no_rollback"}) {
		t.Fatalf("missing = %v", miss)
	}
	if got := MissingConfirm(order, "cluster", []string{"clickhouse:downtime", "clickhouse:no_rollback"}); len(got) != 0 {
		t.Fatalf("all confirmed, still missing %v", got)
	}
}

func TestSuiteHashChangesWithOrderAndPlans(t *testing.T) {
	a := SuiteHash([]ServiceID{SvcKeeper, SvcClickHouse}, map[ServiceID]string{SvcClickHouse: "x"})
	if a != SuiteHash([]ServiceID{SvcKeeper, SvcClickHouse}, map[ServiceID]string{SvcClickHouse: "x"}) {
		t.Fatal("hash is not stable")
	}
	if a == SuiteHash([]ServiceID{SvcKeeper, SvcClickHouse}, map[ServiceID]string{SvcClickHouse: "y"}) {
		t.Fatal("a changed plan must change the hash")
	}
	if a == SuiteHash([]ServiceID{SvcClickHouse}, map[ServiceID]string{SvcClickHouse: "x"}) {
		t.Fatal("a changed selection must change the hash")
	}
}
