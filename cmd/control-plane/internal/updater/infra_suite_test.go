// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// stubDriver is a service whose behaviour the test scripts.
type stubDriver struct {
	sid    infraupg.ServiceID
	behind bool
	fail   *svcFail
	block  string
	mu     *sync.Mutex
	ran    *[]infraupg.ServiceID
	e      *Engine
}

func (d *stubDriver) id() infraupg.ServiceID { return d.sid }
func (d *stubDriver) steps() []InfraStep {
	return []InfraStep{{Key: "do", TR: "yap", EN: "do", State: "pending"}}
}
func (d *stubDriver) probe(ctx context.Context, req InfraRequest) (infraupg.State, any) {
	st := infraupg.State{ID: d.sid, Present: true, Known: true, Running: "old", Behind: d.behind}
	if d.block != "" {
		st.Blocks = []infraupg.BlockView{{Code: d.block, TR: "engel", EN: "blocked"}}
	}
	return st, nil
}
func (d *stubDriver) run(ctx context.Context, sub *InfraRun, data any, req InfraRequest) (infraOutcome, error) {
	d.mu.Lock()
	*d.ran = append(*d.ran, d.sid)
	d.mu.Unlock()
	d.e.infraStep(sub, "do", "running", "") // the last event of a real step is progress text: the record must not call it failed when the service succeeded
	if d.fail != nil {
		return infraOutcome{Outage: 3 * time.Second}, d.fail
	}
	d.mu.Lock()
	d.behind = false // what a real service does: it is current afterwards
	d.mu.Unlock()
	return infraOutcome{Outage: 2 * time.Second}, nil
}

func allConfirm() InfraRequest {
	r := chReq()
	r.Services = nil
	r.Confirm = []string{"vector:gap", "redpanda:downtime", "clickhouse:single_node", "clickhouse:no_rollback"}
	return r
}

func stubSuite(t *testing.T, ids ...infraupg.ServiceID) (*Engine, *[]infraupg.ServiceID, map[infraupg.ServiceID]*stubDriver) {
	t.Helper()
	_, eng := newSim(t)
	var mu sync.Mutex
	var ran []infraupg.ServiceID
	drv := map[infraupg.ServiceID]*stubDriver{}
	var list []infraDriver
	for _, id := range ids {
		d := &stubDriver{sid: id, behind: true, mu: &mu, ran: &ran, e: eng}
		drv[id] = d
		list = append(list, d)
	}
	eng.drivers = list
	return eng, &ran, drv
}

func TestInfraSuite_RunsEveryServiceInTheSafeOrderAndAddsTheOutages(t *testing.T) {
	// the drivers are listed in the "wrong" order on purpose: the order comes from the catalogue, not from the list
	eng, ran, _ := stubSuite(t, infraupg.SvcAssistant, infraupg.SvcClickHouse, infraupg.SvcRedpanda, infraupg.SvcVector)
	req := allConfirm()
	run := startSuite(t, eng, req)
	want := []infraupg.ServiceID{infraupg.SvcVector, infraupg.SvcRedpanda, infraupg.SvcClickHouse, infraupg.SvcAssistant}
	if len(*ran) != 4 {
		t.Fatalf("ran %v", *ran)
	}
	for i, id := range want {
		if (*ran)[i] != id || run.Services[i].ID != string(id) || run.Services[i].State != "succeeded" {
			t.Fatalf("position %d: want %s, ran %v, record %+v", i+1, id, *ran, run.Services)
		}
	}
	if run.State != "succeeded" || run.OutageSec != 8 {
		t.Fatalf("state=%s outage=%d", run.State, run.OutageSec)
	}
	for _, sv := range run.Services {
		for _, st := range sv.Steps {
			if st.State != "done" {
				t.Fatalf("service %s succeeded but its step %s is %q (a succeeded service has no failed or running step)", sv.ID, st.Key, st.State)
			}
		}
	}
}

func TestInfraSuite_StopsAtTheFirstFailureAndSkipsTheRest(t *testing.T) {
	eng, ran, drv := stubSuite(t, infraupg.SvcVector, infraupg.SvcRedpanda, infraupg.SvcClickHouse)
	drv[infraupg.SvcRedpanda].fail = &svcFail{RolledBack: true, Err: errors.New("x"), TR: "geri alındı", EN: "rolled back"}
	req := allConfirm()
	run := startSuite(t, eng, req)
	if len(*ran) != 2 || run.State != "rolled_back" || run.Error != "geri alındı" {
		t.Fatalf("ran=%v state=%s err=%s", *ran, run.State, run.Error)
	}
	if svcState(run, "vector") != "succeeded" || svcState(run, "redpanda") != "rolled_back" || svcState(run, "clickhouse") != "skipped" {
		t.Fatalf("records: %+v", run.Services)
	}
	// started again: the finished service is no longer behind and is not run twice
	drv[infraupg.SvcVector].behind = false
	drv[infraupg.SvcRedpanda].fail = nil
	*ran = nil
	run2 := startSuite(t, eng, req)
	if run2.State != "succeeded" || len(*ran) != 2 || (*ran)[0] != infraupg.SvcRedpanda {
		t.Fatalf("resume: state=%s ran=%v", run2.State, *ran)
	}
}

func TestInfraSuite_RefusesWithoutTheConfirmationsAndNamesThem(t *testing.T) {
	eng, ran, _ := stubSuite(t, infraupg.SvcVector, infraupg.SvcRedpanda)
	req := InfraRequest{Operator: "tester", Confirm: []string{"vector:gap"}}
	v, _ := eng.InfraPreview(context.Background(), req)
	if v.OK || len(v.Missing) != 1 || v.Missing[0] != "redpanda:downtime" {
		t.Fatalf("missing: %v", v.Missing)
	}
	req.PlanHash = v.Hash
	_, err := eng.InfraStart(context.Background(), req)
	var ref *InfraRefusal
	if !errors.As(err, &ref) || len(ref.Blocks) != 1 || ref.Blocks[0].Code != "confirm" || ref.Blocks[0].Detail != "redpanda:downtime" || ref.Blocks[0].Reason == "" {
		t.Fatalf("want a refusal naming the confirmation, got %v", err)
	}
	if len(*ran) != 0 {
		t.Fatal("nothing may run without every confirmation")
	}
	// the run lock is free again
	if lk, err := eng.Store.LockRun(); err != nil {
		t.Fatal(err)
	} else {
		lk.Unlock()
	}
}

func TestInfraSuite_ASelectionRunsOnlyWhatWasChosenAndRefusesWhatCannotRun(t *testing.T) {
	eng, ran, drv := stubSuite(t, infraupg.SvcVector, infraupg.SvcRedpanda, infraupg.SvcAssistant)
	drv[infraupg.SvcAssistant].behind = false
	req := InfraRequest{Operator: "tester", Services: []string{"redpanda"}, Confirm: []string{"redpanda:downtime"}}
	run := startSuite(t, eng, req)
	if run.State != "succeeded" || len(*ran) != 1 || (*ran)[0] != infraupg.SvcRedpanda || len(run.Services) != 1 {
		t.Fatalf("a service runs alone: ran=%v state=%s", *ran, run.State)
	}
	// a service that is current, and one that does not exist, are refused with their names
	v, _ := eng.InfraPreview(context.Background(), InfraRequest{Services: []string{"assistant", "nope"}})
	if v.OK || len(v.Selected) != 0 {
		t.Fatalf("selected %v", v.Selected)
	}
	codes := map[string]bool{}
	for _, r := range v.Rows {
		for _, b := range r.Blocks {
			codes[b.Code] = true
		}
	}
	if !codes["not_behind"] {
		t.Fatalf("a current service must be refused as not behind: %+v", v.Rows)
	}
}

func TestInfraSuite_ABlockedServiceIsNotPartOfTheRunButTheRestIs(t *testing.T) {
	eng, ran, drv := stubSuite(t, infraupg.SvcVector, infraupg.SvcAssistant)
	drv[infraupg.SvcVector].block = "config_invalid"
	run := startSuite(t, eng, InfraRequest{Operator: "tester"})
	if run.State != "succeeded" || len(*ran) != 1 || (*ran)[0] != infraupg.SvcAssistant {
		t.Fatalf("ran=%v state=%s", *ran, run.State)
	}
	st := eng.InfraState(context.Background())
	if !st.Overview.Notice.Active || len(st.Overview.Notice.Names) != 1 || st.Overview.Notice.Names[0] != infraupg.SvcVector {
		t.Fatalf("what is still behind must stay in the notice: %+v", st.Overview.Notice)
	}
}

func TestInfraSuite_StaleHashIsRefusedAndAnInterruptedRunIsClosed(t *testing.T) {
	eng, _, drv := stubSuite(t, infraupg.SvcVector)
	req := InfraRequest{Operator: "tester", Confirm: []string{"vector:gap"}, PlanHash: "stale"}
	if _, err := eng.InfraStart(context.Background(), req); !errors.Is(err, ErrInfraChanged) {
		t.Fatalf("want ErrInfraChanged, got %v", err)
	}
	drv[infraupg.SvcVector].behind = true
	eng.saveInfraRun(&InfraRun{ID: "i-2", State: "running", Services: []InfraSvcRun{
		{ID: "vector", State: "succeeded"}, {ID: "redpanda", State: "running", Steps: []InfraStep{{Key: "drain", State: "running"}}}, {ID: "clickhouse", State: "pending"}}})
	eng.infra.cur = nil
	eng.recoverInfra()
	r := eng.loadInfraRun()
	if r.State != "interrupted" || svcState(r, "vector") != "succeeded" || svcState(r, "redpanda") != "failed" || svcState(r, "clickhouse") != "skipped" || r.Services[1].Steps[0].State != "failed" {
		t.Fatalf("%+v", r)
	}
}
