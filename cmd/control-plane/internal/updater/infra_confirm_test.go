// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"errors"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/infraupg"
)

// 2.0.141 AWS test, defect 6: a Redpanda left broken by a failed "Update infrastructure" run refused the patch that fixes it, with no way forward. The refusal stays for the
// ordinary case; for a service with a failed or unfinished infrastructure run the start asks for the administrator's confirmation by name.

func brokenRedpanda(h *harness) {
	h.eng.Cfg.ExternalInfra = moveInfraOutsideCompose(h)
	h.d.infraDown["qsext_redpanda"] = true
}

func TestPatchStart_UnhealthyInfraWithAFailedInfraRunAsksForConfirmation(t *testing.T) {
	h := newHarness(t)
	brokenRedpanda(h)
	// the last Update infrastructure run of Redpanda failed after the point of no return: the runner's saved state stays
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(h.eng.setUnfinished(infraupg.SvcRedpanda, &infraMark{RunID: "i-1", Step: "verify-flow"}))
	rec := h.stage(h.buildPatch(patchOpts{}))

	_, err := h.eng.StartWith(h.ctx, rec.ID, "alice", StartOptions{})
	var cf *InfraConfirmError
	if !errors.As(err, &cf) || len(cf.Services) != 1 || cf.Services[0] != "redpanda" {
		t.Fatalf("an unhealthy service with a failed infrastructure run must ask for confirmation: %v", err)
	}
	if runs, _ := h.eng.Store.ListRuns(); len(runs) != 0 {
		t.Fatalf("asking must not start or record a run: %d", len(runs))
	}
	body := infraConfirmBody(cf)
	if body.Code != "confirm_required" || len(body.Blocks) != 1 || body.Blocks[0].Detail != "infra_unhealthy:redpanda" ||
		!strings.Contains(body.Blocks[0].ReasonEN, "knowingly") || !strings.Contains(body.Blocks[0].ReasonEN, "rolls itself back") || body.Blocks[0].Reason == "" {
		t.Fatalf("the confirmation must name the service and the risk in both languages: %+v", body)
	}
	// a confirmation for ANOTHER service does not count
	if _, err := h.eng.StartWith(h.ctx, rec.ID, "alice", StartOptions{AcceptUnhealthy: []string{"clickhouse"}}); !errors.As(err, &cf) {
		t.Fatalf("only the named service is accepted: %v", err)
	}
	run, err := h.eng.StartWith(h.ctx, rec.ID, "alice", StartOptions{AcceptUnhealthy: []string{"redpanda"}})
	if err != nil {
		t.Fatalf("the accepted start must go on: %v", err)
	}
	if len(run.AcceptedInfra) != 1 || run.AcceptedInfra[0] != "redpanda" {
		t.Fatalf("the run must record what was accepted: %+v", run.AcceptedInfra)
	}
	done := h.waitRun(run.ID)
	if done.ErrorStep == "preflight" {
		t.Fatalf("the preflight must continue for the accepted service: state=%s err=%s", done.State, done.Error)
	}
	var seen bool
	for _, ev := range h.events(run.ID) {
		seen = seen || ev.Key == "patch.ev.preflight.infra_accepted"
	}
	if !seen {
		t.Fatal("the accepted service must be named in the run's events")
	}
}

func TestPatchStart_UnhealthyInfraWithoutAFailedInfraRunStaysRefused(t *testing.T) {
	h := newHarness(t)
	brokenRedpanda(h)
	rec := h.stage(h.buildPatch(patchOpts{}))
	// no record of a failed run: the confirmation does not open a door for an ordinary broken service
	run, err := h.eng.StartWith(h.ctx, rec.ID, "alice", StartOptions{AcceptUnhealthy: []string{"redpanda"}})
	if err != nil {
		t.Fatal(err)
	}
	done := h.waitRun(run.ID)
	if done.State != RunRolledBack || done.ErrorStep != "preflight" || !strings.Contains(done.Error, "redpanda is not healthy") || len(done.AcceptedInfra) != 0 {
		t.Fatalf("the ordinary refusal must stay: state=%s step=%s err=%s accepted=%v", done.State, done.ErrorStep, done.Error, done.AcceptedInfra)
	}
}

// A cluster keeps the record of its infrastructure run in the control plane's database; the control plane names the service in the request.
func TestPatchStart_TheCallerCanNameTheUnfinishedInfraRun(t *testing.T) {
	h := newHarness(t)
	brokenRedpanda(h)
	rec := h.stage(h.buildPatch(patchOpts{}))
	var cf *InfraConfirmError
	if _, err := h.eng.StartWith(h.ctx, rec.ID, "alice", StartOptions{UnfinishedInfra: []string{"redpanda"}}); !errors.As(err, &cf) {
		t.Fatalf("a record the caller names must ask for the confirmation: %v", err)
	}
	if _, err := h.eng.StartWith(h.ctx, rec.ID, "alice", StartOptions{UnfinishedInfra: []string{"redpanda"}, AcceptUnhealthy: []string{"redpanda"}}); err != nil {
		t.Fatalf("accepted: %v", err)
	}
}

func TestPatchStart_AHealthyInfraNeverAsks(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	if err := h.eng.setUnfinished(infraupg.SvcClickHouse, &infraMark{RunID: "i-1"}); err != nil {
		t.Fatal(err)
	}
	run, err := h.eng.StartWith(h.ctx, rec.ID, "alice", StartOptions{})
	if err != nil {
		t.Fatalf("a healthy service needs no confirmation even when an old record exists: %v", err)
	}
	if done := h.waitRun(run.ID); done.State != RunSucceeded || len(done.AcceptedInfra) != 0 {
		t.Fatalf("state=%s err=%s", done.State, done.Error)
	}
}
