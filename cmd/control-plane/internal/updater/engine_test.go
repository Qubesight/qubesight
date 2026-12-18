// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/patch"
)

func (h *harness) start(rec *PatchRecord) *Run {
	h.t.Helper()
	run, err := h.eng.Start(h.ctx, rec.ID, "alice")
	if err != nil {
		h.t.Fatalf("start: %v", err)
	}
	return run
}

func TestHappyPath_BlueGreenRolloutOfAllServices(t *testing.T) {
	h := newHarness(t)
	pkg := h.buildPatch(patchOpts{})
	rec := h.stage(pkg)
	if !rec.Compatible || rec.Installed != oldVersion {
		t.Fatalf("patch should be compatible with %s: %+v", oldVersion, rec)
	}
	envBefore := h.envBytes()

	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded || run.Pct != 100 {
		t.Fatalf("run did not succeed: state=%s err=%s pct=%d", run.State, run.Error, run.Pct)
	}
	for _, s := range run.Steps {
		if s.Status != StepDone && s.Status != StepSkipped {
			t.Errorf("step %s ended as %s", s.ID, s.Status)
		}
	}

	// every service now runs exactly one replica, on the image from the patch
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		ids := h.d.imageOf(svc)
		if len(ids) != 1 || ids[0] == h.old[svc] {
			t.Fatalf("%s must run exactly one replica on the new image, got %v", svc, ids)
		}
		if n := h.d.count(svc); n != 1 {
			t.Errorf("%s: old container was not removed (%d containers)", svc, n)
		}
	}

	// ordering: the migration happens before any replica is replaced; worker before API before UI
	calls := h.d.callLog()
	mig, scaleWorker, scaleCP, scaleUI := h.d.indexOf("run-once control-plane ./control-plane -migrate-only", 0), h.d.indexOf("scale worker", 0), h.d.indexOf("scale control-plane", 0), h.d.indexOf("scale ui", 0)
	if mig < 0 || !(mig < scaleWorker && scaleWorker < scaleCP && scaleCP < scaleUI) {
		t.Fatalf("unexpected order (migrate=%d worker=%d cp=%d ui=%d): %v", mig, scaleWorker, scaleCP, scaleUI, calls)
	}
	// blue/green for the API: the new replica is started, traffic is pinned to it (old kept as fallback), only then is the old one stopped
	oldCPName := "qsprobe-control-plane-1"
	pinIdx := -1
	for i, c := range h.gw.callLog() {
		if strings.HasPrefix(c, "pin control-plane") && strings.Contains(c, "fallback=http://"+oldCPName) {
			pinIdx = i
		}
	}
	if pinIdx < 0 {
		t.Fatalf("traffic was never moved with the old replica as fallback: %v", h.gw.callLog())
	}
	stopOld := h.d.indexOf("stop "+oldCPName, 0)
	if stopOld < scaleCP {
		t.Fatalf("the old control plane was stopped before the new one started")
	}
	if last := h.gw.callLog(); last[len(last)-1] != "clear" {
		t.Fatalf("the gateway must end in DNS mode, calls: %v", last)
	}
	if h.gw.mode != "dns" {
		t.Fatalf("gateway mode %q", h.gw.mode)
	}

	// commit: .env pins the new images, the release record knows the previous ones
	if got := h.envValue("CONTROL_PLANE_IMAGE"); got != "qubesight/control-plane:"+newVersion {
		t.Fatalf("CONTROL_PLANE_IMAGE=%q", got)
	}
	if h.envValue("QUBESIGHT_VERSION") != newVersion || h.envValue("UI_IMAGE") != "qubesight/ui:"+newVersion || h.envValue("WORKER_IMAGE") != "qubesight/worker:"+newVersion {
		t.Fatalf(".env was not updated: %s", h.envBytes())
	}
	// services the patch does not touch are pinned to what they run now, so a later `docker compose up -d` cannot move them
	for key, want := range map[string]string{
		"GATEWAY_IMAGE": "qubesight/gateway:" + oldVersion, "UPDATER_IMAGE": "qubesight/updater:" + oldVersion, "SNMP_TRAP_IMAGE": "qubesight/worker:" + oldVersion,
	} {
		if got := h.envValue(key); got != want {
			t.Fatalf("%s must be pinned to the image the service runs (%s), got %q:\n%s", key, want, got, h.envBytes())
		}
	}
	if !strings.Contains(h.envBytes(), "# stack settings") || h.envValue("INTERNAL_API_TOKEN") != "tok-secret" {
		t.Fatal("unrelated .env content must be preserved")
	}
	if fi, _ := os.Stat(filepath.Join(h.stack, ".env")); fi.Mode().Perm() != 0o600 {
		t.Fatalf(".env must stay 0600, got %v", fi.Mode().Perm())
	}
	rel, _ := h.store.LoadRelease()
	if rel == nil || rel.Version != newVersion || rel.Previous == nil || rel.Previous.Version != oldVersion || !rel.Previous.RollbackSafe {
		t.Fatalf("release record: %+v", rel)
	}
	if rel.Previous.Services[1].Previous.ID == "" {
		t.Fatal("the previous image ids must be recorded for rollback")
	}
	hist, _ := h.store.History()
	if len(hist) != 1 || hist[0].State != RunSucceeded || hist[0].PackageSHA256 == "" || hist[0].SignerKeyID == "" || hist[0].Operator != "alice" || hist[0].SchemaAfter != 20 {
		t.Fatalf("history entry: %+v", hist)
	}
	if envBefore == h.envBytes() {
		t.Fatal(".env should have changed")
	}
	if fi, err := os.Stat(filepath.Join(h.store.BackupDir(run.ID), "metadata.dump")); err != nil || fi.Size() == 0 {
		t.Fatalf("pre-patch database backup missing: %v", err)
	}
	if st := h.eng.State(h.ctx); st.InstalledVersion != newVersion || !st.CanRollback || st.RollbackTo != oldVersion {
		t.Fatalf("state after the run: %+v", st)
	}
	rec2, _ := h.store.LoadPatchRecord(rec.ID)
	if !rec2.Applied {
		t.Fatal("the patch record should be marked applied")
	}
	// events are localizable and never carry the secrets from container logs
	evs := h.events(run.ID)
	if len(evs) < 10 || evs[0].Key != "patch.ev.run.started" || evs[len(evs)-1].Key != "patch.ev.run.succeeded" {
		t.Fatalf("journal: %d events, first=%s last=%s", len(evs), evs[0].Key, evs[len(evs)-1].Key)
	}
}

func TestFailure_UnhealthyNewControlPlane_RollsBackWithoutTouchingTraffic(t *testing.T) {
	h := newHarness(t)
	pkg := h.buildPatch(patchOpts{})
	rec := h.stage(pkg)
	// the new control-plane image never becomes healthy
	for ref, id := range h.d.loadMap["control-plane.tar"].refs {
		_ = ref
		h.d.badImages[id] = true
	}
	envBefore := h.envBytes()
	relBefore, _ := h.store.LoadRelease()

	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "control-plane.healthy" || !strings.Contains(run.Error, "unhealthy") {
		t.Fatalf("expected a rollback caused by control-plane.healthy, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if strings.Contains(run.Error, "hunter2") {
		t.Fatal("credentials in container logs must be redacted from the run error")
	}
	if run.Aborted {
		t.Fatal("a failed step is not an operator abort")
	}
	if got := h.d.imageOf("control-plane"); len(got) != 1 || got[0] != h.old["control-plane"] {
		t.Fatalf("the old control plane must still be the only one running: %v", got)
	}
	if h.d.count("control-plane") != 1 {
		t.Fatal("the failed new replica must be removed")
	}
	// the worker had already been replaced: rollback restores the old worker image
	if got := h.d.imageOf("worker"); len(got) != 1 || got[0] != h.old["worker"] {
		t.Fatalf("the worker must be back on the old image: %v", got)
	}
	if h.envBytes() != envBefore {
		t.Fatal(".env must be untouched by a run that never committed")
	}
	if rel, _ := h.store.LoadRelease(); (rel == nil) != (relBefore == nil) {
		t.Fatal("release record must be unchanged")
	}
	// The gateway may be pointed at the OLD replica while the new one starts, but never at the new one: it was never healthy.
	for _, c := range h.gw.callLog() {
		if strings.HasPrefix(c, "pin control-plane") && !strings.Contains(c, "primary=http://qsprobe-control-plane-1:8080") {
			t.Fatalf("traffic must never be pinned to an unhealthy replica: %v", h.gw.callLog())
		}
	}
	if h.gw.mode != "dns" {
		t.Fatalf("the rollback must hand routing back to DNS: %v", h.gw.callLog())
	}
	hist, _ := h.store.History()
	if len(hist) != 1 || hist[0].State != RunRolledBack {
		t.Fatalf("history: %+v", hist)
	}
}

func TestFailure_CrashLoopingNewReplicaFailsFast(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	// the new worker image starts and immediately crashes; its restart policy keeps it in "restarting"
	for _, id := range h.d.loadMap["worker.tar"].refs {
		h.d.crashImages = map[string]bool{id: true}
	}
	started := time.Now()
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "worker.healthy" || !strings.Contains(run.Error, "restarting") {
		t.Fatalf("expected a fast failure at worker.healthy, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("a crash-looping replica must fail fast, not wait for the health timeout (took %s)", time.Since(started))
	}
	if got := h.d.imageOf("worker"); len(got) != 1 || got[0] != h.old["worker"] {
		t.Fatalf("the old worker must be the only one left: %v", got)
	}
	if n := h.d.count("worker"); n != 1 {
		t.Fatalf("the crash-looping replica must be stopped and removed by the rollback, %d worker containers remain", n)
	}
}

func TestFailure_AfterEveryServiceWasReplaced_RestoresOldReplicas(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.failConfig = true // commit validates the compose project with the new .env: it fails after all services were swapped
	envBefore := h.envBytes()

	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "commit" {
		t.Fatalf("expected rollback at commit, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		ids := h.d.imageOf(svc)
		if len(ids) != 1 || ids[0] != h.old[svc] {
			t.Fatalf("%s must be back on the old image after the rollback, got %v", svc, ids)
		}
		if h.d.count(svc) != 1 {
			t.Fatalf("%s should have exactly one container after rollback, got %d", svc, h.d.count(svc))
		}
	}
	if h.envBytes() != envBefore {
		t.Fatalf(".env must be restored exactly:\n%s", h.envBytes())
	}
	if h.gw.mode != "dns" {
		t.Fatal("gateway must end in DNS mode")
	}
	if st := h.eng.State(h.ctx); st.InstalledVersion != oldVersion || st.CanRollback {
		t.Fatalf("after a rolled-back run the old release is installed: %+v", st)
	}
}

// A rollback after the old replicas were retired must bring the old image back AND wait until it serves before the
// new replicas are removed; removing them first would leave the service without a single healthy replica.
func TestRollbackAfterRetire_NeverStopsTheLastHealthyReplica(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.readyPolls = 6 // a restored replica takes a while to report healthy
	h.d.failConfig = true
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "commit" {
		t.Fatalf("expected rollback at commit, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if bad := h.d.unsafeStopLog(); len(bad) != 0 {
		t.Fatalf("a replica was stopped while it was the only healthy one: %v", bad)
	}
	h.requireOldReleaseServing()
}

// The typical post-commit failure: the new replica passed its checks and then crash-loops. The rollback must restore
// the old image, wait for it, and only then get rid of the crash-looping replica.
func TestRollbackAfterCommit_NewReplicaCrashLoops(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	var cpID string
	for _, sp := range rec.Verification.Manifest.Services {
		if sp.Name == "control-plane" {
			cpID = sp.Image.ID
		}
	}
	h.d.onConfigCheck = func() { // the commit's compose validation is the last step before post_verify
		h.d.mu.Lock()
		h.d.crashImages = map[string]bool{cpID: true}
		h.d.mu.Unlock()
	}
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "post_verify" {
		t.Fatalf("expected a rollback caused by post_verify, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if bad := h.d.unsafeStopLog(); len(bad) != 0 {
		t.Fatalf("a replica was stopped while it was the only healthy one: %v", bad)
	}
	h.requireOldReleaseServing()
	if st := h.eng.State(h.ctx); st.InstalledVersion != oldVersion {
		t.Fatalf("the old release must be installed again: %+v", st)
	}
}

// requireOldReleaseServing asserts that every application service runs exactly one healthy replica on its old image.
func (h *harness) requireOldReleaseServing() {
	h.t.Helper()
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		reps, _ := h.d.Replicas(h.ctx, svc)
		if len(reps) != 1 || reps[0].ImageID != h.old[svc] || reps[0].State != "running" || reps[0].Health != "healthy" {
			h.t.Fatalf("%s must be one healthy replica on its old image after the rollback, got %+v", svc, reps)
		}
	}
	if h.gw.mode != "dns" {
		h.t.Fatal("the gateway must be back in DNS mode")
	}
}

func TestFailure_Migration_StopsBeforeAnyReplicaIsTouched(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.failMigrate = true
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "migrate" {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if i := h.d.indexOf("scale", 0); i >= 0 {
		t.Fatalf("no replica may be started when the migration fails: %v", h.d.callLog())
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if got := h.d.imageOf(svc); len(got) != 1 || got[0] != h.old[svc] {
			t.Fatalf("%s must not have changed: %v", svc, got)
		}
	}
}

func TestFailure_VersionMismatchOfNewBuildIsCaughtByCanary(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{badVersion: map[string]string{"ui": "9.9.9"}}))
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "ui.canary" || !strings.Contains(run.Error, "9.9.9") {
		t.Fatalf("a replica reporting a different release must fail the canary: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if got := h.d.imageOf(svc); len(got) != 1 || got[0] != h.old[svc] {
			t.Fatalf("everything must be back on the old release, %s: %v", svc, got)
		}
	}
}

func TestFailure_LoadedImageDoesNotMatchSignedManifest(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{loadedIDs: map[string]string{"ui": fakeID("some-other-image")}}))
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "load_images" || !strings.Contains(run.Error, "digest") {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if i := h.d.indexOf("scale", 0); i >= 0 {
		t.Fatal("nothing may start from an image that does not match the signed id")
	}
}

func TestStartRefusesTamperedStagedPayload(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	target := filepath.Join(h.store.PatchDir(rec.ID), "payload", "images", "ui.tar")
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(target)
	data[3] ^= 0xff
	_ = os.WriteFile(target, data, 0o600)
	if _, err := h.eng.Start(h.ctx, rec.ID, "alice"); !errors.Is(err, patch.ErrDigestMismatch) {
		t.Fatalf("a modified staged payload must be refused before anything runs, got %v", err)
	}
	if len(h.d.callLog()) != 0 {
		t.Fatal("no docker operation may happen")
	}
}

func TestStageRejectsUnsignedOrForeignSignedPackages(t *testing.T) {
	h := newHarness(t)
	pkg := h.buildPatch(patchOpts{})
	other := newHarness(t) // different signing key
	other.eng.Trust = h.trust
	foreign := other.buildPatch(patchOpts{id: "evil-1"})
	if _, err := h.eng.Stage(h.ctx, strings.NewReader(string(foreign)), "x.qspatch", "tester", ""); !errors.Is(err, patch.ErrUntrusted) {
		t.Fatalf("a package signed by an unknown key must be refused, got %v", err)
	}
	if _, err := h.eng.Stage(h.ctx, strings.NewReader(string(pkg)), "x.qspatch", "tester", strings.Repeat("0", 64)); !errors.Is(err, patch.ErrPackageMismatch) {
		t.Fatalf("a wrong pinned SHA-256 must be refused, got %v", err)
	}
	if recs, _ := h.store.ListPatches(); len(recs) != 0 {
		t.Fatal("nothing may be staged after failed verifications")
	}
}

func TestDowngradeAndWrongArchitectureAreRefused(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{id: "1.5.0-1", version: "1.5.0", min: "1.0.0"}))
	if rec.Compatible || !strings.Contains(rec.CompatError, "downgrades") {
		t.Fatalf("an older release must be flagged incompatible: %+v", rec)
	}
	if _, err := h.eng.Start(h.ctx, rec.ID, "alice"); !errors.Is(err, patch.ErrIncompatible) {
		t.Fatalf("Start must refuse an incompatible patch, got %v", err)
	}
	h.d.arch = "amd64"
	h.eng = h.newEngine(h.ctx) // the host architecture is probed once per process
	rec = h.stage(h.buildPatch(patchOpts{}))
	if rec.Compatible || !strings.Contains(rec.CompatError, "arm64") {
		t.Fatalf("wrong architecture must be flagged: %+v", rec)
	}
}

// A package staged before another patch was applied must not keep claiming it is applicable: compatibility is recomputed
// against the current installation, and Start refuses it synchronously (no failed run is created).
func TestStagedPatchCompatibilityFollowsTheInstalledRelease(t *testing.T) {
	h := newHarness(t)
	recA := h.stage(h.buildPatch(patchOpts{id: "2.1.0-a", version: "2.1.0"}))
	recB := h.stage(h.buildPatch(patchOpts{id: "2.2.0-b", version: "2.2.0", min: "2.0.0"}))
	if !recA.Compatible || !recB.Compatible {
		t.Fatalf("both packages apply to %s when staged", oldVersion)
	}
	if r := h.waitRun(h.start(recB).ID); r.State != RunSucceeded {
		t.Fatalf("applying B: %s %s", r.State, r.Error)
	}
	listed, err := h.eng.Patches(h.ctx)
	if err != nil || len(listed) != 2 {
		t.Fatalf("list: %v %d", err, len(listed))
	}
	for _, r := range listed {
		if r.Installed != "2.2.0" {
			t.Fatalf("%s: installed version must be current (2.2.0), got %s", r.ID, r.Installed)
		}
		if r.ID == "2.1.0-a" && (r.Compatible || !strings.Contains(r.CompatError, "downgrades")) {
			t.Fatalf("the older staged package must now be flagged incompatible: %+v", r)
		}
	}
	runsBefore, _ := h.store.ListRuns()
	if _, err := h.eng.Start(h.ctx, "2.1.0-a", "alice"); !errors.Is(err, patch.ErrIncompatible) {
		t.Fatalf("Start must refuse a stale package, got %v", err)
	}
	if runsAfter, _ := h.store.ListRuns(); len(runsAfter) != len(runsBefore) {
		t.Fatal("refusing a stale package must not create a failed run")
	}
}

func TestPreflightRefusesSickInfrastructure(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.infraDown["clickhouse"] = true
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "preflight" || !strings.Contains(run.Error, "clickhouse") {
		t.Fatalf("state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if len(h.d.callLog()) != 0 {
		t.Fatalf("a refused preflight must not change anything: %v", h.d.callLog())
	}
}

func TestOnlyOneRunAtATime(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.holdNewHealthy["worker"] = true // the first run parks at worker.healthy
	first := h.start(rec)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ := h.eng.GetRun(first.ID); r != nil && stepStatus(r, "worker.healthy") == StepRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := h.eng.Start(h.ctx, rec.ID, "bob"); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second run must be refused while one is active, got %v", err)
	}
	// let it finish: abort is the quickest way out
	if err := h.eng.Abort(first.ID); err != nil {
		t.Fatal(err)
	}
	if r := h.waitRun(first.ID); r.State != RunRolledBack {
		t.Fatalf("aborted run should roll back, got %s (%s)", r.State, r.Error)
	}
}

func stepStatus(r *Run, id string) string {
	for _, s := range r.Steps {
		if s.ID == id {
			return s.Status
		}
	}
	return ""
}

func TestAbortRollsEverythingBack(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.holdNewHealthy["control-plane"] = true
	run := h.start(rec)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ := h.eng.GetRun(run.ID); r != nil && stepStatus(r, "control-plane.healthy") == StepRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.eng.Abort(run.ID); err != nil {
		t.Fatal(err)
	}
	r := h.waitRun(run.ID)
	if r.State != RunRolledBack || !strings.Contains(r.Error, "aborted") {
		t.Fatalf("state=%s err=%s", r.State, r.Error)
	}
	if !r.Aborted {
		t.Fatal("an operator abort must be flagged so the UI can word it as such")
	}
	// The worker had been retired before the abort: its rollback has to wait for the restored replica. The abort flag
	// that is still set must not make that wait give up.
	if bad := h.d.unsafeStopLog(); len(bad) != 0 {
		t.Fatalf("a replica was stopped while it was the only healthy one: %v", bad)
	}
	h.requireOldReleaseServing()
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if got := h.d.imageOf(svc); len(got) != 1 || got[0] != h.old[svc] {
			t.Fatalf("%s after abort: %v", svc, got)
		}
	}
}

func TestResumeAfterUpdaterRestart(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))

	// the updater is "killed" right after it started the new control-plane replica
	killed := make(chan struct{})
	var once sync.Once
	h.d.onScale = func(service string) {
		if service == "control-plane" {
			once.Do(func() { h.stop(); close(killed) })
		}
	}
	run := h.start(rec)
	<-killed
	time.Sleep(100 * time.Millisecond)
	cur, _ := h.store.LoadRun(run.ID)
	if cur.Terminal() {
		t.Fatalf("an interrupted run must stay resumable, got %s", cur.State)
	}

	// a fresh updater process picks the run up from the journal
	h.d.onScale = nil
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	h.ctx = ctx2
	h.eng = h.newEngine(ctx2)
	h.eng.Recover()
	r := h.waitRun(run.ID)
	if r.State != RunSucceeded {
		t.Fatalf("resumed run should succeed, got %s (%s) at %s", r.State, r.Error, r.ErrorStep)
	}
	if r.Resumes != 1 {
		t.Fatalf("resume counter: %d", r.Resumes)
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if ids := h.d.imageOf(svc); len(ids) != 1 || ids[0] == h.old[svc] {
			t.Fatalf("%s after resume: %v", svc, ids)
		}
		if h.d.count(svc) != 1 {
			t.Fatalf("%s must not end with duplicate replicas after a resume (%d)", svc, h.d.count(svc))
		}
	}
	// the interrupted start step must be idempotent: one scale call per service
	scales := 0
	for _, c := range h.d.callLog() {
		if strings.HasPrefix(c, "scale control-plane") {
			scales++
		}
	}
	if scales != 1 {
		t.Fatalf("control-plane was scaled %d times", scales)
	}
}

func TestManualRollbackAfterSuccess(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	if r := h.waitRun(h.start(rec).ID); r.State != RunSucceeded {
		t.Fatalf("setup run: %s %s", r.State, r.Error)
	}
	// the old images are still on the host (the fake keeps them registered by id)
	rb, err := h.eng.Rollback(h.ctx, "alice")
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	run := h.waitRun(rb.ID)
	if run.State != RunSucceeded || run.Kind != KindRollback {
		t.Fatalf("rollback run: state=%s err=%s step=%s", run.State, run.Error, run.ErrorStep)
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if ids := h.d.imageOf(svc); len(ids) != 1 || ids[0] != h.old[svc] {
			t.Fatalf("%s must run the previous image again: %v", svc, ids)
		}
	}
	if h.envValue("QUBESIGHT_VERSION") != oldVersion {
		t.Fatalf("QUBESIGHT_VERSION=%q", h.envValue("QUBESIGHT_VERSION"))
	}
	if st := h.eng.State(h.ctx); st.InstalledVersion != oldVersion || st.CanRollback {
		t.Fatalf("state after rollback: %+v", st)
	}
	if _, err := h.eng.Rollback(h.ctx, "alice"); err == nil {
		t.Fatal("a second rollback has nothing to return to")
	}
}

// Releases are labelled per patch, builds per image: after a partial patch the untouched services report their own older
// build version. Rolling a later patch back must not fail on that difference (the recorded image ids are what matters).
func TestRollbackAfterPartialPatchesIgnoresPerImageVersions(t *testing.T) {
	h := newHarness(t)
	// release 2.1.0 replaces only the UI; the control plane keeps reporting 2.0.0
	a := h.stage(h.buildPatch(patchOpts{id: "2.1.0-ui", version: "2.1.0", services: []string{"ui"}, schema: 0}))
	if r := h.waitRun(h.start(a).ID); r.State != RunSucceeded {
		t.Fatalf("patch A: %s %s", r.State, r.Error)
	}
	// release 2.2.0 replaces the control plane
	b := h.stage(h.buildPatch(patchOpts{id: "2.2.0-cp", version: "2.2.0", min: "2.1.0", services: []string{"control-plane"}, schema: 0}))
	if r := h.waitRun(h.start(b).ID); r.State != RunSucceeded {
		t.Fatalf("patch B: %s %s", r.State, r.Error)
	}
	rb, err := h.eng.Rollback(h.ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	run := h.waitRun(rb.ID)
	if run.State != RunSucceeded {
		t.Fatalf("the rollback to release 2.1.0 must not trip over the control plane's own 2.0.0 build version: state=%s err=%s step=%s", run.State, run.Error, run.ErrorStep)
	}
	if ids := h.d.imageOf("control-plane"); len(ids) != 1 || ids[0] != h.old["control-plane"] {
		t.Fatalf("the control plane must be back on its previous image: %v", ids)
	}
}

func TestRollbackRefusedWhenPatchIsNotRollbackSafe(t *testing.T) {
	h := newHarness(t)
	no := false
	rec := h.stage(h.buildPatch(patchOpts{rollbackOK: &no}))
	if r := h.waitRun(h.start(rec).ID); r.State != RunSucceeded {
		t.Fatalf("setup run: %s %s", r.State, r.Error)
	}
	if _, err := h.eng.Rollback(h.ctx, "alice"); !errors.Is(err, patch.ErrIncompatible) {
		t.Fatalf("rollback must be refused, got %v", err)
	}
	if st := h.eng.State(h.ctx); st.CanRollback {
		t.Fatal("UI must not offer a rollback that is declared unsafe")
	}
}

func TestWorkerRollsAllReplicas(t *testing.T) {
	h := newHarness(t)
	h.d.add("worker", "qubesight/worker:"+oldVersion, h.old["worker"], oldVersion, "healthy") // a second worker
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"worker"}, schema: 0}))
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s err=%s", run.State, run.Error)
	}
	ids := h.d.imageOf("worker")
	if len(ids) != 2 || ids[0] == h.old["worker"] || ids[1] == h.old["worker"] {
		t.Fatalf("both workers must be replaced: %v", ids)
	}
	if h.d.indexOf("run-once", 0) >= 0 {
		t.Fatal("a patch without schema changes must not run the migrator")
	}
}

func TestUnchangedServiceIsSkipped(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{sameAsOld: []string{"ui"}}))
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s err=%s", run.State, run.Error)
	}
	if got := stepStatus(run, "ui.start"); got != StepSkipped {
		t.Fatalf("ui.start should be skipped, was %s", got)
	}
	if h.d.indexOf("scale ui", 0) >= 0 {
		t.Fatal("an unchanged service must not be restarted")
	}
}

func TestEdgeServiceIsRecreatedAndGatewayReplacedAfterCommit(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"worker", "snmp-trap", "gateway"}, schema: 0}))
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("state=%s err=%s step=%s", run.State, run.Error, run.ErrorStep)
	}
	rc, commit, gw := h.d.indexOf("recreate snmp-trap", 0), h.d.indexOf("recreate gateway", 0), -1
	gw = commit
	if rc < 0 || gw < 0 {
		t.Fatalf("snmp-trap and gateway should be recreated: %v", h.d.callLog())
	}
	if h.envValue("GATEWAY_IMAGE") == "" || h.envValue("SNMP_TRAP_IMAGE") == "" {
		t.Fatalf("edge image pins missing from .env: %s", h.envBytes())
	}
}

// A gateway that does not come up healthy goes back to the previous image and nothing else is rolled back: the application, the UI and the worker are
// on the new release, the run succeeds, the gateway step is closed as skipped with the reason, and .env keeps naming the previous gateway image so that
// the next compose run cannot bring the failed image back (2.0.141: the gateway is a patch image again).
func TestGatewayThatIsNotHealthyGoesBackAlone(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"control-plane", "worker", "ui", "gateway"}}))
	for _, id := range h.d.loadMap["gateway.tar"].refs {
		h.d.badImages[id] = true
	}
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("a gateway that stays on the old image must not roll the release back: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if got := stepStatus(run, "gateway.self"); got != StepSkipped {
		t.Fatalf("gateway.self = %s, want skipped (the old gateway runs again)", got)
	}
	if got := h.envValue("GATEWAY_IMAGE"); got != "qubesight/gateway:"+oldVersion {
		t.Fatalf("GATEWAY_IMAGE=%q, must name the previous gateway after the revert:\n%s", got, h.envBytes())
	}
	if got := h.envValue("CONTROL_PLANE_IMAGE"); got != "qubesight/control-plane:"+newVersion {
		t.Fatalf("the rest of the release must stay committed, CONTROL_PLANE_IMAGE=%q", got)
	}
	calls := h.d.callLog()
	first, second := h.d.indexOf("recreate gateway image=qubesight/gateway:"+newVersion, 0), -1
	for i, c := range calls {
		if strings.HasPrefix(c, "recreate gateway") && i > first {
			second = i
		}
	}
	if first < 0 || second < 0 {
		t.Fatalf("the gateway must be recreated on the new image and then on the old one: %v", calls)
	}
	var kept bool
	for _, ev := range h.events(run.ID) {
		kept = kept || ev.Key == "patch.ev.self.gateway_kept_old"
	}
	if !kept {
		t.Fatal("a warning event must say the gateway was kept on the old image")
	}
	// the release record and rollback data are intact: control-plane was not rolled back
	for _, name := range []string{"control-plane", "ui", "worker"} {
		if h.d.indexOf("rollback "+name, 0) >= 0 {
			t.Fatalf("%s must not be rolled back for a gateway problem: %v", name, calls)
		}
	}
}

func TestUpdaterSelfUpdateHandover(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"control-plane", "updater"}}))
	newUpdaterID := ""
	for _, id := range h.d.loadMap["updater.tar"].refs {
		newUpdaterID = id
	}
	// the helper container replaces the updater service and the old updater process is stopped
	h.d.onSelfUpdate = func(image string) {
		h.d.mu.Lock()
		for _, c := range h.d.cs {
			if c.service == "updater" {
				c.imageRef, c.imageID = image, newUpdaterID
			}
		}
		h.d.mu.Unlock()
		go func() { time.Sleep(20 * time.Millisecond); h.stop() }()
	}
	run := h.start(rec)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && h.ctx.Err() == nil {
		time.Sleep(5 * time.Millisecond)
	}
	if h.ctx.Err() == nil {
		t.Fatal("the old updater was never stopped by the hand-over")
	}
	time.Sleep(100 * time.Millisecond)
	mid, _ := h.store.LoadRun(run.ID)
	if mid.Terminal() {
		t.Fatalf("the run must stay open across the hand-over, got %s", mid.State)
	}
	if stepStatus(mid, "updater.self") == StepDone {
		t.Fatal("the old updater must not mark its own replacement as done")
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	h.ctx = ctx2
	h.eng = h.newEngine(ctx2)
	h.eng.Recover()
	r := h.waitRun(run.ID)
	if r.State != RunSucceeded {
		t.Fatalf("the new updater should finish the run, got %s (%s)", r.State, r.Error)
	}
}

func TestRunLockIsExclusive(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l1, err := st.LockRun()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.LockRun(); !errors.Is(err, ErrBusy) {
		t.Fatalf("second lock must be refused, got %v", err)
	}
	l1.Unlock()
	l2, err := st.LockRun()
	if err != nil {
		t.Fatalf("lock should be free again: %v", err)
	}
	l2.Unlock()
}

func TestUpdateEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	_ = os.WriteFile(path, []byte("# comment\nA=1\nB=two words\nC=\n"), 0o640)
	before, _ := os.Stat(path)
	orig, err := UpdateEnvFile(path, map[string]string{"B": "changed", "NEW_KEY": "x"})
	if err != nil || string(orig) != "# comment\nA=1\nB=two words\nC=\n" {
		t.Fatalf("original content not returned: %q %v", orig, err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "# comment\nA=1\nB=changed\nC=\nNEW_KEY=x\n" {
		t.Fatalf("unexpected result: %q", got)
	}
	// The updater runs as root: rewriting the operator's .env must keep its mode and owner, otherwise docker compose
	// and install.sh (run by the install account) can no longer read it.
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("the mode of an existing .env must be preserved, got %v", fi.Mode().Perm())
	}
	if bs, ok := before.Sys().(*syscall.Stat_t); ok {
		if as, ok := fi.Sys().(*syscall.Stat_t); ok && (as.Uid != bs.Uid || as.Gid != bs.Gid) {
			t.Fatalf("owner changed: %d:%d -> %d:%d", bs.Uid, bs.Gid, as.Uid, as.Gid)
		}
	}
	fresh := filepath.Join(t.TempDir(), ".env")
	if err := atomicWritePreserving(fresh, []byte("X=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(fresh); fi.Mode().Perm() != 0o600 {
		t.Fatalf("a new .env must default to 0600, got %v", fi.Mode().Perm())
	}
	if _, err := UpdateEnvFile(path, map[string]string{"bad key": "x"}); err == nil {
		t.Fatal("invalid keys must be refused")
	}
	if _, err := UpdateEnvFile(path, map[string]string{"A": "x\nINJECTED=1"}); err == nil {
		t.Fatal("values with newlines must be refused")
	}
}

func TestPublicStatusIsCoarse(t *testing.T) {
	h := newHarness(t)
	if s := h.eng.PublicStatus(); s.State != "idle" {
		t.Fatalf("idle expected, got %+v", s)
	}
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.holdNewHealthy["worker"] = true
	run := h.start(rec)
	time.Sleep(50 * time.Millisecond)
	s := h.eng.PublicStatus()
	if s.State != "running" {
		t.Fatalf("running expected, got %+v", s)
	}
	_ = h.eng.Abort(run.ID)
	h.waitRun(run.ID)
}

// ---- recovery of interrupted runs ----

// interruptAtControlPlane starts a run and "kills" the updater right after it created the new control-plane replica
// (the worker has been replaced and retired by then). The run stays open in the journal.
func (h *harness) interruptAtControlPlane(rec *PatchRecord) *Run {
	h.t.Helper()
	killed := make(chan struct{})
	var once sync.Once
	h.d.onScale = func(service string) {
		if service == "control-plane" {
			once.Do(func() { h.stop(); close(killed) })
		}
	}
	run := h.start(rec)
	<-killed
	time.Sleep(100 * time.Millisecond)
	if cur, _ := h.store.LoadRun(run.ID); cur.Terminal() {
		h.t.Fatalf("an interrupted run must stay resumable, got %s", cur.State)
	}
	h.d.onScale = nil
	return run
}

// restartUpdater replaces the engine with a fresh one, like a new updater process, and lets it recover.
func (h *harness) restartUpdater() {
	h.t.Helper()
	ctx2, cancel2 := context.WithCancel(context.Background())
	h.t.Cleanup(cancel2)
	h.ctx = ctx2
	h.eng = h.newEngine(ctx2)
	h.eng.Recover()
}

// An interrupted run whose staged package can no longer be verified must not be abandoned half way (new and old
// replicas side by side, the gateway pinned): it is rolled back from the journal, which needs no package.
func TestRecover_PackageGone_RollsBackFromTheJournal(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.readyPolls = 4
	run := h.interruptAtControlPlane(rec)
	if err := os.RemoveAll(h.store.PatchDir(rec.ID)); err != nil {
		t.Fatal(err)
	}
	h.restartUpdater()
	r := h.waitRun(run.ID)
	if r.State != RunRolledBack || !strings.Contains(r.Error, "can no longer be verified") {
		t.Fatalf("expected a rollback from the journal, got %s (%s)", r.State, r.Error)
	}
	if bad := h.d.unsafeStopLog(); len(bad) != 0 {
		t.Fatalf("a replica was stopped while it was the only healthy one: %v", bad)
	}
	h.requireOldReleaseServing()
	if hist, _ := h.store.History(); len(hist) == 0 || hist[len(hist)-1].RunID != run.ID {
		t.Fatalf("the run must be recorded in the history: %+v", hist)
	}
}

func TestRecover_TooManyResumes_RollsBackInsteadOfAbandoning(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	run := h.interruptAtControlPlane(rec)
	cur, _ := h.store.LoadRun(run.ID)
	cur.Resumes = maxResumes // the next restart is one too many
	if err := h.store.SaveRun(cur); err != nil {
		t.Fatal(err)
	}
	h.restartUpdater()
	r := h.waitRun(run.ID)
	if r.State != RunRolledBack || !strings.Contains(r.Error, "interrupted repeatedly") {
		t.Fatalf("expected a rollback after too many resumes, got %s (%s)", r.State, r.Error)
	}
	h.requireOldReleaseServing()
}

// After the commit nothing in the package is needed any more: the run is completed, not undone, even if the staged
// copy has disappeared in the meantime.
func TestRecover_CommittedRunFinishesWithoutThePackage(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"control-plane", "updater"}}))
	newUpdaterID := ""
	for _, id := range h.d.loadMap["updater.tar"].refs {
		newUpdaterID = id
	}
	h.d.onSelfUpdate = func(image string) {
		h.d.mu.Lock()
		for _, c := range h.d.cs {
			if c.service == "updater" {
				c.imageRef, c.imageID = image, newUpdaterID
			}
		}
		h.d.mu.Unlock()
		go func() { time.Sleep(20 * time.Millisecond); h.stop() }()
	}
	run := h.start(rec)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && h.ctx.Err() == nil {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	mid, _ := h.store.LoadRun(run.ID)
	if mid.Terminal() || !mid.Committed {
		t.Fatalf("setup: the run must be committed and still open, got state=%s committed=%v", mid.State, mid.Committed)
	}
	if err := os.RemoveAll(h.store.PatchDir(rec.ID)); err != nil {
		t.Fatal(err)
	}
	h.restartUpdater()
	r := h.waitRun(run.ID)
	if r.State != RunSucceeded {
		t.Fatalf("a committed run must be completed without the package, got %s (%s)", r.State, r.Error)
	}
	if got := h.d.imageOf("control-plane"); len(got) != 1 || got[0] == h.old["control-plane"] {
		t.Fatalf("the committed release must stay in place: %v", got)
	}
}

func TestRollbackRefusedWhenTheInstallationChangedOutsideTheUpdater(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	if r := h.waitRun(h.start(rec).ID); r.State != RunSucceeded {
		t.Fatalf("setup run: %s %s", r.State, r.Error)
	}
	// somebody ran a different release by hand after the patch
	if _, err := UpdateEnvFile(filepath.Join(h.stack, ".env"), map[string]string{"QUBESIGHT_VERSION": "9.9.9"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Rollback(h.ctx, "alice"); !errors.Is(err, patch.ErrIncompatible) {
		t.Fatalf("an automatic rollback must be refused when the installation was changed outside the updater, got %v", err)
	}
	// and the run lock must not stay taken by the refused call
	if lock, err := h.store.LockRun(); err != nil {
		t.Fatalf("the refused rollback left the run lock held: %v", err)
	} else {
		lock.Unlock()
	}
}

// While a new replica starts, the service name would resolve to it as well; the gateway must already be routing by the
// running replica's own name at that moment, and must stay on it until the new one has been checked.
func TestGatewayRoutesByNameBeforeTheNewReplicaStarts(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{services: []string{"control-plane", "ui"}}))
	pinnedAtStart := map[string]string{}
	h.d.onScale = func(service string) {
		h.gw.mu.Lock()
		pinnedAtStart[service] = h.gw.pins[service].Primary
		h.gw.mu.Unlock()
	}
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("run: %s (%s)", run.State, run.Error)
	}
	for _, svc := range []string{"control-plane", "ui"} {
		want := "http://qsprobe-" + svc + "-1:" + map[string]string{"control-plane": "8080", "ui": "3000"}[svc]
		if got := pinnedAtStart[svc]; got != want {
			t.Fatalf("when the new %s replica was created the gateway pointed at %q, want the running replica %q", svc, got, want)
		}
	}
}

func TestCommit_RetriesClearingTheGatewayPins(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.gw.clearFailures = 2
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunSucceeded {
		t.Fatalf("a transient failure to clear the pins must be retried, got %s (%s)", run.State, run.Error)
	}
	if h.gw.mode != "dns" {
		t.Fatal("the gateway must end in DNS mode")
	}
}

func TestPostVerify_FailsWhenTheGatewayStaysPinned(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.gw.clearFailures = 1 << 20 // the gateway never leaves pinned mode
	run := h.waitRun(h.start(rec).ID)
	if run.ErrorStep != "post_verify" || !strings.Contains(run.Error, "still routes by replica name") {
		t.Fatalf("a stuck pin must fail the post-update verification, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
}

func TestPostVerify_FailsWhenTheGatewayCannotBeInspected(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.onConfigCheck = func() {
		h.gw.mu.Lock()
		h.gw.failSnapshot = true
		h.gw.mu.Unlock()
	}
	run := h.waitRun(h.start(rec).ID)
	if run.ErrorStep != "post_verify" || !strings.Contains(run.Error, "cannot be reached to verify") {
		t.Fatalf("skipping an uninspectable gateway would hide a stuck pin, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
}

// The backup step (a database dump) separates the signature check from the image load. Whatever happens to the staged
// files in that window must be noticed before they reach the Docker daemon.
func TestStagedPayloadChangedDuringBackupIsCaughtBeforeLoading(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	h.d.onExec = func(argv []string) {
		if len(argv) > 0 && argv[0] == "pg_dump" { // the backup is running: the staged archive is swapped underneath it
			files, _ := filepath.Glob(filepath.Join(h.store.PatchDir(rec.ID), "payload", "images", "*.tar"))
			for _, f := range files {
				b, _ := os.ReadFile(f)
				if len(b) > 0 {
					b[0] ^= 0xff
					_ = os.Chmod(f, 0o600) // extracted payload files are read-only; whoever swaps them has the rights to change that
					if err := os.WriteFile(f, b, 0o600); err != nil {
						t.Errorf("test setup: %v", err)
					}
				}
			}
		}
	}
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "load_images" || !strings.Contains(run.Error, "changed before its images were loaded") {
		t.Fatalf("expected the load step to refuse the swapped payload, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	for _, c := range h.d.callLog() {
		if strings.HasPrefix(c, "load ") {
			t.Fatalf("an archive reached docker load after it was swapped: %v", h.d.callLog())
		}
	}
	h.requireOldReleaseServing()
}

// A tag that moves between loading and starting must not start an image nobody verified.
func TestMovedTagIsNotStarted(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	var cpRef string
	for _, sp := range rec.Verification.Manifest.Services {
		if sp.Name == "control-plane" {
			cpRef = sp.Image.Ref
		}
	}
	h.d.onInspect = func(ref string) {
		// the images are verified once at load time; afterwards somebody re-tags the control-plane ref
		h.d.mu.Lock()
		defer h.d.mu.Unlock()
		if ref != cpRef {
			return
		}
		if h.d.loadChecks >= 1 {
			h.d.images[cpRef] = fakeID("an-image-nobody-signed")
		}
		h.d.loadChecks++
	}
	run := h.waitRun(h.start(rec).ID)
	if run.State != RunRolledBack || run.ErrorStep != "control-plane.start" || !strings.Contains(run.Error, "now points to") {
		t.Fatalf("expected control-plane.start to refuse the moved tag, got state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	for _, c := range h.d.callLog() {
		if strings.HasPrefix(c, "scale control-plane") {
			t.Fatalf("the moved tag was started anyway: %v", h.d.callLog())
		}
	}
}

// The updater runs as root while .env belongs to the account that installed the stack. A plain rewrite would hand the file
// to root (0600) and lock that account out of `docker compose` and install.sh. Only meaningful as root, so it is skipped
// on developer machines; scripts/patch-e2e/root-env-ownership.sh runs it inside a Linux container.
func TestEnvRewriteKeepsAnotherUsersOwnership_AsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (the updater's real situation)")
	}
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("A=1\nQUBESIGHT_VERSION=2.0.0\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, 12345, 23456); err != nil {
		t.Skipf("cannot chown here: %v", err)
	}
	check := func(what string) {
		t.Helper()
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if st.Uid != 12345 || st.Gid != 23456 || fi.Mode().Perm() != 0o640 {
			t.Fatalf("%s: owner %d:%d mode %v, want 12345:23456 and 0640", what, st.Uid, st.Gid, fi.Mode().Perm())
		}
	}
	if _, err := UpdateEnvFile(path, map[string]string{"QUBESIGHT_VERSION": "2.1.0"}); err != nil {
		t.Fatal(err)
	}
	check("after the commit's rewrite")
	if err := atomicWritePreserving(path, []byte("A=1\nQUBESIGHT_VERSION=2.0.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("after the rollback's restore")
}

// 2.0.125 (D11): a rebuilt patch with the installed version number is refused with an instruction, not just "downgrades are refused".
func TestSameVersionRebuildRefusalSaysToBumpTheVersion(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{id: oldVersion + "-rebuild", version: oldVersion, min: "1.0.0"}))
	if rec.Compatible || !strings.Contains(rec.CompatError, "same as the installed") || !strings.Contains(rec.CompatError, "bump the version") {
		t.Fatalf("a same-version patch must be refused with the instruction to bump the version: %+v", rec)
	}
	if _, err := h.eng.Start(h.ctx, rec.ID, "alice"); !errors.Is(err, patch.ErrIncompatible) {
		t.Fatalf("Start must refuse it: %v", err)
	}
}

// 2.0.140: a package of the SAME version is installable only after an admin marked it for the source-to-official switch; older stays refused.
func TestSourceSwitchAllowsSameVersionOnlyWhenMarked(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{id: oldVersion + "-official", version: oldVersion, min: "1.0.0"}))
	if rec.Compatible || rec.SourceSwitch {
		t.Fatalf("unmarked same-version package must stay refused: %+v", rec)
	}
	marked, err := h.eng.MarkSourceSwitch(h.ctx, rec.ID)
	if err != nil || !marked.Compatible || !marked.SourceSwitch {
		t.Fatalf("marked package must be compatible: %+v %v", marked, err)
	}
	if r := h.waitRun(h.start(marked).ID); r.State != RunSucceeded {
		t.Fatalf("switch run: %s %s", r.State, r.Error)
	}
	// An older package cannot be marked.
	older := h.stage(h.buildPatch(patchOpts{id: "0.9.0-x", version: "0.9.9", min: "0.9.0"}))
	if _, err := h.eng.MarkSourceSwitch(h.ctx, older.ID); !errors.Is(err, patch.ErrIncompatible) {
		t.Fatalf("older package must not be markable: %v", err)
	}
}
