// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"strings"
	"testing"
	"time"
)

// The assistant runs the control-plane image. A patch that replaces the control-plane must move a running assistant onto the
// new image (2.0.103 lab: the source node's assistant stayed on control-plane:2.0.80).
func TestPatchMovesRunningAssistantToNewControlPlaneImage(t *testing.T) {
	h := newHarness(t)
	h.d.add("assistant", "qubesight/control-plane:"+oldVersion, h.old["control-plane"], oldVersion, "healthy")
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"control-plane", "worker", "ui"}}))
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s err=%s step=%s", run.State, run.Error, run.ErrorStep)
	}
	if h.d.indexOf("recreate assistant", 0) < 0 {
		t.Fatalf("assistant was not recreated: %v", h.d.callLog())
	}
	var cpID string
	for _, ps := range run.Services {
		if ps.Name == "control-plane" {
			cpID = ps.Target.ID
		}
	}
	reps, _ := h.d.Replicas(h.ctx, "assistant")
	if len(reps) != 1 || reps[0].ImageID != cpID || !strings.Contains(reps[0].Image, newVersion) {
		t.Fatalf("assistant replicas after patch = %+v (want image id %s)", reps, cpID)
	}
	found := false
	for _, ev := range h.events(run.ID) {
		found = found || ev.Key == "patch.ev.companion.recreated"
	}
	if !found {
		t.Fatal("no companion.recreated event")
	}
	if d := h.eng.imageDrift(h.ctx); len(d) != 0 {
		t.Fatalf("drift after a successful patch: %+v", d)
	}
}

// A disabled (not running) assistant stays as it is; a patch without the control-plane does not touch it either.
func TestPatchLeavesStoppedAssistantAndUnrelatedPatchesAlone(t *testing.T) {
	h := newHarness(t)
	c := h.d.add("assistant", "qubesight/control-plane:"+oldVersion, h.old["control-plane"], oldVersion, "")
	c.state = "exited"
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"control-plane"}}))
	if run := h.waitRun(h.start(rec).ID); run.State != RunSucceeded {
		t.Fatalf("state=%s err=%s", run.State, run.Error)
	}
	if h.d.indexOf("recreate assistant", 0) >= 0 {
		t.Fatalf("a stopped assistant must stay stopped: %v", h.d.callLog())
	}

	h2 := newHarness(t)
	h2.d.add("assistant", "qubesight/control-plane:"+oldVersion, h2.old["control-plane"], oldVersion, "healthy")
	rec2 := h2.stage(h2.buildPatch(patchOpts{services: []string{"worker"}}))
	if run := h2.waitRun(h2.start(rec2).ID); run.State != RunSucceeded {
		t.Fatalf("state=%s err=%s", run.State, run.Error)
	}
	if h2.d.indexOf("recreate assistant", 0) >= 0 {
		t.Fatalf("a worker-only patch must not recreate the assistant: %v", h2.d.callLog())
	}
}

// The updater state reports a running container whose image is not the one .env configures for its service.
func TestStateReportsImageDrift(t *testing.T) {
	h := newHarness(t)
	if _, err := UpdateEnvFile(h.eng.Cfg.EnvFile, map[string]string{"CONTROL_PLANE_IMAGE": "qubesight/control-plane:" + oldVersion}); err != nil {
		t.Fatal(err)
	}
	if d := h.eng.State(h.ctx).ImageDrift; len(d) != 0 {
		t.Fatalf("no drift expected yet: %+v", d)
	}
	h.d.add("assistant", "docker.io/qubesight/control-plane:2.0.80", fakeID("cp-2.0.80"), "2.0.80", "healthy")
	h.eng.stateMu.Lock()
	h.eng.stateCache = nil
	h.eng.stateMu.Unlock()
	d := h.eng.State(h.ctx).ImageDrift
	if len(d) != 1 || d[0].Service != "assistant" || d[0].Configured != "qubesight/control-plane:"+oldVersion {
		t.Fatalf("drift = %+v", d)
	}
	// Registry prefixes are not drift.
	if normRef("docker.io/qubesight/x:1") != normRef("qubesight/x:1") || normRef("localhost/library/y") != "y" {
		t.Fatal("normRef")
	}
}

// The watch fixes an install that already drifted (the assistant on an old image), once per hour at most, never a stopped one.
func TestCompanionWatchRecreatesDriftedAssistant(t *testing.T) {
	h := newHarness(t)
	h.d.images["qubesight/control-plane:"+oldVersion] = h.old["control-plane"]
	if _, err := UpdateEnvFile(h.eng.Cfg.EnvFile, map[string]string{"CONTROL_PLANE_IMAGE": "qubesight/control-plane:" + oldVersion}); err != nil {
		t.Fatal(err)
	}
	h.d.add("assistant", "docker.io/qubesight/control-plane:2.0.80", fakeID("cp-2.0.80"), "2.0.80", "healthy")
	last := map[string]time.Time{}
	now := time.Date(2026, 11, 18, 16, 0, 0, 0, time.UTC)
	if got := h.eng.reconcileCompanions(h.ctx, last, now); len(got) != 1 || got[0] != "assistant" {
		t.Fatalf("recreated = %v, calls %v", got, h.d.callLog())
	}
	reps, _ := h.d.Replicas(h.ctx, "assistant")
	if len(reps) != 1 || reps[0].ImageID != h.old["control-plane"] {
		t.Fatalf("assistant after watch = %+v", reps)
	}
	if d := h.eng.imageDrift(h.ctx); len(d) != 0 {
		t.Fatalf("drift left: %+v", d)
	}
	// Drift again within the hour: not retried.
	h.d.add("assistant", "docker.io/qubesight/control-plane:2.0.80", fakeID("cp-2.0.80"), "2.0.80", "healthy")
	if got := h.eng.reconcileCompanions(h.ctx, last, now.Add(10*time.Minute)); len(got) != 0 {
		t.Fatalf("retried within the hour: %v", got)
	}

	// A stopped assistant is never started.
	h2 := newHarness(t)
	if _, err := UpdateEnvFile(h2.eng.Cfg.EnvFile, map[string]string{"CONTROL_PLANE_IMAGE": "qubesight/control-plane:" + oldVersion}); err != nil {
		t.Fatal(err)
	}
	c := h2.d.add("assistant", "docker.io/qubesight/control-plane:2.0.80", fakeID("cp-2.0.80"), "2.0.80", "")
	c.state = "exited"
	if got := h2.eng.reconcileCompanions(h2.ctx, map[string]time.Time{}, now); len(got) != 0 {
		t.Fatalf("stopped assistant recreated: %v", got)
	}
}
