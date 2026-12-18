// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/infraupg"
	"github.com/qubesight/control-plane/internal/restoremode"
)

// The control plane's part of the local MinIO swap, driven against a fake update service and fake collaborators (PostgreSQL, the store, ClickHouse): these
// tests need no database. They prove the ORDER (the durable hold is written before the lock, the vault check is requested before the hold goes) and the
// verdicts. The real gate functions (verifyAgainst, commitProbe) have their own tests; the real swap runs on the lab (docs/plans/INFRA_UPGRADE_MECHANISM.md G).

type fakeUp struct {
	mu       sync.Mutex
	phase    infraupg.MinioPhase
	suite    bool
	swapTo   infraupg.MinioPhase
	log      []string
	finishes []string
	texts    []minioText
	noRB     bool // a rollback that never completes
	failSwap error
}

func (f *fakeUp) rec(s string) { f.mu.Lock(); f.log = append(f.log, s); f.mu.Unlock() }

func (f *fakeUp) run(ctx context.Context) (minioRunView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j := infraupg.MinioJournal{RunID: "r1", Phase: f.phase, NewImage: infraupg.MinIOTargetRef, Snapshot: "/srv/minio_data.minio-sys-before-20261215T100000Z"}
	return minioRunView{Active: f.phase.Open(), Waiting: f.phase == infraupg.MinioWaiting, SuiteRunning: f.suite, Journal: &j}, nil
}

func (f *fakeUp) swap(ctx context.Context, id string) error {
	f.rec("up.swap")
	if f.failSwap != nil {
		return f.failSwap
	}
	f.mu.Lock()
	f.phase = f.swapTo
	f.mu.Unlock()
	return nil
}

func (f *fakeUp) rollback(ctx context.Context, id string) error {
	f.rec("up.rollback")
	f.mu.Lock()
	if !f.noRB {
		f.phase = infraupg.MinioRolledBack
	}
	f.mu.Unlock()
	return nil
}

func (f *fakeUp) progress(ctx context.Context, id, key, state string, t minioText) {
	f.mu.Lock()
	f.texts = append(f.texts, t)
	f.mu.Unlock()
	f.rec("progress " + key + " " + state)
}

func (f *fakeUp) finish(ctx context.Context, id, outcome string, t minioText) error {
	f.mu.Lock()
	f.texts = append(f.texts, t)
	f.finishes = append(f.finishes, outcome+": "+t.EN)
	if outcome == "committed" {
		f.phase, f.suite = infraupg.MinioDone, false
	}
	f.mu.Unlock()
	f.rec("up.finish " + outcome)
	return nil
}

func inv(keys ...string) coldtier.Inventory {
	v := map[string]coldtier.VersionInfo{}
	for _, k := range keys {
		v[k] = coldtier.VersionInfo{Key: k, VersionID: "v-" + k, ETag: "e-" + k, Size: 10, Latest: true, Mode: "COMPLIANCE", Until: time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)}
	}
	return coldtier.Inventory{Bucket: "qubesight-logs", Versioning: "Enabled", Versions: v, Objects: len(keys), Bytes: int64(10 * len(keys))}
}

type mnEnv struct {
	t       *testing.T
	up      *fakeUp
	job     *minioLocalJob
	mu      sync.Mutex
	ops     []string
	hold    restoremode.ColdHold
	holdOn  bool
	renewed int
	before  coldtier.Inventory
	after   coldtier.Inventory // what the store holds after the swap
	rolled  coldtier.Inventory // what the store holds after a rollback
	s3disk  bool
	gotNew  []bool
	lockErr error
	commit  func() (string, error)
	unlocks int
}

func (e *mnEnv) op(s string) { e.mu.Lock(); e.ops = append(e.ops, s); e.mu.Unlock() }
func (e *mnEnv) opList() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.ops...)
}

func newMnEnv(t *testing.T) *mnEnv {
	t.Helper()
	e := &mnEnv{t: t, before: inv("2026-12-01/a", "2026-12-02/b"), up: &fakeUp{phase: infraupg.MinioWaiting, suite: true, swapTo: infraupg.MinioSwapped}}
	e.after, e.rolled = e.before, e.before
	e.job = &minioLocalJob{up: e.up, dir: t.TempDir(), poll: time.Millisecond, gateWait: time.Second, swapWait: 2 * time.Second, rollbackMax: 200 * time.Millisecond, renewEvery: 5 * time.Millisecond, lease: time.Minute}
	j := e.job
	j.writeHold = func(ctx context.Context, h restoremode.ColdHold, lease time.Duration) error {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.holdOn {
			e.renewed++
		} else {
			e.ops = append(e.ops, "hold.write")
		}
		e.hold, e.holdOn = h, true
		return nil
	}
	j.readHold = func(ctx context.Context) (restoremode.ColdHold, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if !e.holdOn {
			return restoremode.ColdHold{}, nil
		}
		h := e.hold
		h.Active = true
		return h, nil
	}
	j.clearHold = func(ctx context.Context) error {
		e.mu.Lock()
		e.holdOn = false
		e.ops = append(e.ops, "hold.clear")
		e.mu.Unlock()
		return nil
	}
	j.lock = func(ctx context.Context, wait time.Duration) (func(), error) {
		e.op("lock")
		if e.lockErr != nil {
			return nil, e.lockErr
		}
		return func() { e.mu.Lock(); e.unlocks++; e.ops = append(e.ops, "unlock"); e.mu.Unlock() }, nil
	}
	calls := 0
	j.inventory = func(ctx context.Context) (coldtier.Inventory, error) {
		calls++
		e.op("inventory")
		if calls == 1 {
			return e.before, nil
		}
		return e.rolled, nil
	}
	j.digests = func(ctx context.Context, keys []string) (map[string]string, error) {
		e.op("digests")
		m := map[string]string{}
		for _, k := range keys {
			m[k] = "sha-" + k
		}
		return m, nil
	}
	j.verify = func(ctx context.Context, before coldtier.Inventory, sample []string, digests map[string]string, allowNew bool) (coldtier.Inventory, *gateFailure) {
		e.op("verify")
		e.mu.Lock()
		e.gotNew = append(e.gotNew, allowNew)
		e.mu.Unlock()
		if d := before.Diff(e.after, allowNew, 5); len(d) > 0 {
			return e.after, &gateFailure{Detail: strings.Join(d, "; "), Reason: errors.New(strings.Join(d, "; "))}
		}
		return e.after, nil
	}
	e.commit = func() (string, error) { return "", nil }
	j.commit = func(ctx context.Context) (string, error) { e.op("commit"); return e.commit() }
	j.hasS3Disk = func(ctx context.Context) bool { return e.s3disk }
	j.vaultReq = func(ctx context.Context) { e.op("vaultReq") }
	j.defaults()
	return e
}

func (e *mnEnv) index(op string) int {
	for i, o := range e.opList() {
		if o == op {
			return i
		}
	}
	return -1
}

func (e *mnEnv) bilingual() {
	e.t.Helper()
	e.up.mu.Lock()
	defer e.up.mu.Unlock()
	for _, x := range e.up.texts {
		if strings.TrimSpace(x.TR) == "" || strings.TrimSpace(x.EN) == "" {
			e.t.Fatalf("a text must exist in both languages: %+v", x)
		}
	}
}

func (e *mnEnv) swapPart() {
	e.t.Helper()
	v, _ := e.up.run(context.Background())
	e.job.swapPart(context.Background(), *v.Journal)
}

func TestMinioJob_CommitInTheSafeOrder(t *testing.T) {
	e := newMnEnv(t)
	e.job.up.(*fakeUp).swapTo = infraupg.MinioSwapped
	e.swapPart()
	ops := e.opList()
	// the durable hold comes first, then the session lock, then the inventory; the vault check is requested before the hold goes
	want := []string{"hold.write", "lock", "inventory", "digests", "verify", "commit", "vaultReq", "hold.clear", "unlock"}
	if strings.Join(ops, ",") != strings.Join(want, ",") {
		t.Fatalf("order:\n got %v\nwant %v", ops, want)
	}
	last := e.up.log[len(e.up.log)-1]
	if last != "up.finish committed" || !strings.Contains(strings.Join(e.up.finishes, "|"), "committed") {
		t.Fatalf("verdict: %v", e.up.log)
	}
	if e.job.gatePath("r1") == "" {
		t.Fatal("path")
	}
	if _, err := os.Stat(e.job.gatePath("r1")); err == nil {
		t.Fatal("the gate file must be removed after the verdict")
	}
	if e.hold.By != minioHoldBy {
		t.Fatalf("hold: %+v", e.hold)
	}
	// the swap is called after the inventory and before the gate
	pos := func(s string) int {
		for i, l := range e.up.log {
			if l == s {
				return i
			}
		}
		return -1
	}
	if pos("up.swap") < 0 || pos("progress gate running") < pos("up.swap") || pos("progress hold done") > pos("up.swap") {
		t.Fatalf("log: %v", e.up.log)
	}
	e.bilingual()
}

// A renewal that fires while the job settles must never write the hold again after it was cleared (that would keep the cold-store writers held until the lease ended; it
// also made TestMinioJob_CommitInTheSafeOrder fail now and then when the machine was busy: the ticker ran between "hold.clear" and the deferred stop).
func TestMinioJob_NoRenewalAfterTheHoldIsCleared(t *testing.T) {
	for i := 0; i < 200; i++ {
		e := newMnEnv(t)
		e.job.renewEvery = 50 * time.Microsecond
		e.up.swapTo = infraupg.MinioSwapped
		e.swapPart()
		time.Sleep(time.Millisecond) // a stray renewal would show up now
		ops := e.opList()
		clearAt := -1
		for k, o := range ops {
			if o == "hold.clear" {
				clearAt = k
			}
			if o == "hold.write" && k > 0 {
				t.Fatalf("round %d: the hold was written again (%d) after the start: %v", i, k, ops)
			}
		}
		if clearAt < 0 {
			t.Fatalf("round %d: the hold was not cleared: %v", i, ops)
		}
		e.mu.Lock()
		on := e.holdOn
		e.mu.Unlock()
		if on {
			t.Fatalf("round %d: the hold is on after the job ended: %v", i, ops)
		}
	}
}

func TestMinioJob_HoldIsRenewedWhileTheSwapRuns(t *testing.T) {
	e := newMnEnv(t)
	e.up.swapTo = infraupg.MinioWaiting // the host half is slow
	go func() {
		time.Sleep(60 * time.Millisecond)
		e.up.mu.Lock()
		e.up.phase = infraupg.MinioSwapped
		e.up.mu.Unlock()
	}()
	e.swapPart()
	e.mu.Lock()
	n := e.renewed
	e.mu.Unlock()
	if n < 3 {
		t.Fatalf("the lease must be renewed while the host half runs, got %d renewals", n)
	}
}

func TestMinioJob_NoHoldNoSwap(t *testing.T) {
	e := newMnEnv(t)
	e.lockErr = errors.New("busy")
	e.swapPart()
	ops := strings.Join(e.opList(), ",")
	if ops != "hold.write,lock,hold.clear" {
		t.Fatalf("ops: %s", ops)
	}
	if strings.Contains(strings.Join(e.up.log, ","), "up.swap") {
		t.Fatal("a store whose writers could not be held must not be swapped")
	}
	if len(e.up.finishes) != 1 || !strings.HasPrefix(e.up.finishes[0], "failed") {
		t.Fatalf("finishes: %v", e.up.finishes)
	}
	e.bilingual()
}

func TestMinioJob_StrictWithoutAnS3DiskAdmitsNewWithOne(t *testing.T) {
	for _, disk := range []bool{false, true} {
		e := newMnEnv(t)
		e.s3disk = disk
		e.after = inv("2026-12-01/a", "2026-12-02/b", "2026-12-03/clickhouse-own")
		e.swapPart()
		if len(e.up.finishes) == 0 {
			t.Fatalf("disk=%v: no verdict", disk)
		}
		got := e.up.finishes[0]
		if disk && !strings.HasPrefix(got, "committed") {
			t.Fatalf("with a ClickHouse S3 disk the new object of ClickHouse is admitted: %s", got)
		}
		if !disk && !strings.HasPrefix(got, "rolled_back") {
			t.Fatalf("without one an extra version is a difference: %s", got)
		}
		if len(e.gotNew) == 0 || e.gotNew[0] != disk {
			t.Fatalf("allowNew=%v, want %v", e.gotNew, disk)
		}
	}
}

func TestMinioJob_ChangedOldVersionFailsTheGateEvenWithAnS3Disk(t *testing.T) {
	e := newMnEnv(t)
	e.s3disk = true
	changed := inv("2026-12-01/a", "2026-12-02/b")
	v := changed.Versions["2026-12-01/a"]
	v.Mode, v.Until = "", time.Time{} // a retention that disappeared
	changed.Versions["2026-12-01/a"] = v
	e.after = changed
	e.swapPart()
	if !strings.HasPrefix(e.up.finishes[0], "rolled_back") {
		t.Fatalf("finishes: %v", e.up.finishes)
	}
}

func TestMinioJob_GateFailureRollsBackComparesAgainAndDoesNotCommit(t *testing.T) {
	e := newMnEnv(t)
	e.after = inv("2026-12-01/a") // a version is gone after the swap
	e.swapPart()
	ops := strings.Join(e.opList(), ",")
	if strings.Contains(ops, "commit") || strings.Contains(ops, "vaultReq") {
		t.Fatalf("a failed gate must not commit or request the vault check: %s", ops)
	}
	if !strings.Contains(strings.Join(e.up.log, ","), "up.rollback") {
		t.Fatalf("log: %v", e.up.log)
	}
	// inventory: before, then once more after the rollback
	if strings.Count(ops, "inventory") != 2 {
		t.Fatalf("ops: %s", ops)
	}
	f := e.up.finishes[0]
	if !strings.HasPrefix(f, "rolled_back") || !strings.Contains(f, "identical") {
		t.Fatalf("verdict: %s", f)
	}
	if e.index("hold.clear") < 0 {
		t.Fatal("the hold goes after a settled rollback")
	}
	e.bilingual()
}

func TestMinioJob_RollbackThatLeavesADifferentInventoryIsSaidSo(t *testing.T) {
	e := newMnEnv(t)
	e.after = inv("2026-12-01/a")
	e.rolled = inv("2026-12-01/a") // still not the same after the way back
	e.swapPart()
	if f := e.up.finishes[0]; !strings.Contains(f, "BUT after the rollback the inventory differs") {
		t.Fatalf("verdict: %s", f)
	}
}

func TestMinioJob_UpdateServiceThatRolledBackItselfIsComparedToo(t *testing.T) {
	e := newMnEnv(t)
	e.up.swapTo = infraupg.MinioRolledBack
	e.swapPart()
	ops := strings.Join(e.opList(), ",")
	if strings.Contains(ops, "verify") || strings.Contains(ops, "commit") {
		t.Fatalf("no gate and no commit after an automatic rollback: %s", ops)
	}
	if strings.Count(ops, "inventory") != 2 || !strings.HasPrefix(e.up.finishes[0], "rolled_back") {
		t.Fatalf("ops %s finishes %v", ops, e.up.finishes)
	}
}

func TestMinioJob_SwapThatWasAbortedByTheUpdateServiceReleasesTheHold(t *testing.T) {
	e := newMnEnv(t)
	e.up.swapTo = infraupg.MinioAborted
	e.swapPart()
	ops := strings.Join(e.opList(), ",")
	if strings.Contains(ops, "verify") || !strings.Contains(ops, "hold.clear") {
		t.Fatalf("ops: %s", ops)
	}
}

func TestMinioJob_CommitProbeFailureKeepsTheNewStoreAndStillRequestsTheCheck(t *testing.T) {
	e := newMnEnv(t)
	e.commit = func() (string, error) { return "lock", errors.New("delete was allowed") }
	e.swapPart()
	f := e.up.finishes[0]
	if !strings.HasPrefix(f, "failed") || !strings.Contains(f, "lock probe") || !strings.Contains(f, "no exact way back") {
		t.Fatalf("verdict: %s", f)
	}
	if e.index("vaultReq") < 0 || strings.Contains(strings.Join(e.up.log, ","), "up.rollback") {
		t.Fatalf("ops %v log %v", e.opList(), e.up.log)
	}
	e.bilingual()
}

func TestMinioJob_RollbackThatNeverCompletesKeepsTheHoldForItsLease(t *testing.T) {
	e := newMnEnv(t)
	e.after = inv()
	e.up.noRB = true
	e.swapPart()
	if e.index("hold.clear") >= 0 {
		t.Fatalf("an unproven store keeps its writers held until the lease ends: %v", e.opList())
	}
	if f := e.up.finishes[0]; !strings.HasPrefix(f, "failed") || !strings.Contains(f, "did not finish") {
		t.Fatalf("verdict: %s", f)
	}
	e.bilingual()
}

func TestMinioJob_ResumeAfterARestartUsesTheSavedInventory(t *testing.T) {
	e := newMnEnv(t)
	// a first process took the inventory and saved it, then died after the swap
	g := minioGate{Inv: e.before, Versions: e.before.Versions, Sample: e.before.SampleKeys(8), Digests: map[string]string{}, AllowNew: false}
	if err := e.job.saveGate("r1", g); err != nil {
		t.Fatal(err)
	}
	e.up.phase = infraupg.MinioSwapped
	v, _ := e.up.run(context.Background())
	e.job.resumeGate(context.Background(), *v.Journal)
	ops := strings.Join(e.opList(), ",")
	if !strings.HasPrefix(ops, "hold.write,lock,verify,commit,vaultReq") || !strings.HasPrefix(e.up.finishes[0], "committed") {
		t.Fatalf("ops %s finishes %v", ops, e.up.finishes)
	}
}

func TestMinioJob_ResumeWithoutTheInventoryProvesNothingAndRollsBackNothing(t *testing.T) {
	for name, damage := range map[string]func(j *minioLocalJob){
		"missing": func(j *minioLocalJob) {},
		"corrupt": func(j *minioLocalJob) {
			p := j.gatePath("r1")
			b, _ := os.ReadFile(p)
			b[len(b)/2] ^= 0xff
			_ = os.WriteFile(p, b, 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMnEnv(t)
			if name == "corrupt" {
				g := minioGate{Inv: e.before, Versions: e.before.Versions}
				_ = e.job.saveGate("r1", g)
			}
			damage(e.job)
			e.up.phase = infraupg.MinioSwapped
			v, _ := e.up.run(context.Background())
			e.job.resumeGate(context.Background(), *v.Journal)
			if strings.Contains(strings.Join(e.up.log, ","), "up.rollback") {
				t.Fatal("nothing may be rolled back by guess")
			}
			if f := e.up.finishes[0]; !strings.HasPrefix(f, "unverified") || !strings.Contains(f, "could not be proven") {
				t.Fatalf("verdict: %s", f)
			}
			if e.index("vaultReq") < 0 {
				t.Fatal("the vault check must be requested")
			}
			e.bilingual()
		})
	}
}

func TestMinioJob_DriveSettlesOnlyItsOwnHoldAndEndsWhenTheRunIsOver(t *testing.T) {
	e := newMnEnv(t)
	e.up.phase, e.up.suite = infraupg.MinioDone, false
	e.holdOn, e.hold = true, restoremode.ColdHold{By: "someone else"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	e.job.drive(ctx)
	if e.index("hold.clear") >= 0 {
		t.Fatal("a hold written by somebody else must stay")
	}
	e.holdOn, e.hold = true, restoremode.ColdHold{By: minioHoldBy}
	e.job.drive(ctx)
	if e.index("hold.clear") < 0 {
		t.Fatal("our own hold left behind by a closed swap must be cleared")
	}
}

func TestMinioJob_DriveRunsTheWholeStepFromTheWaitingJournal(t *testing.T) {
	e := newMnEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e.job.drive(ctx)
	if len(e.up.finishes) != 1 || !strings.HasPrefix(e.up.finishes[0], "committed") {
		t.Fatalf("finishes %v log %v", e.up.finishes, e.up.log)
	}
}

func TestWantsMinio(t *testing.T) {
	if !wantsMinio(nil) || !wantsMinio([]string{"vector", "minio"}) || wantsMinio([]string{"vector", "clickhouse"}) {
		t.Fatal("wantsMinio")
	}
}

func TestMinioGateFileRoundTrip(t *testing.T) {
	j := &minioLocalJob{dir: filepath.Join(t.TempDir(), "gate")}
	in := inv("a/1", "b/2")
	g := minioGate{Inv: in, Versions: in.Versions, Sample: []string{"a/1"}, Digests: map[string]string{"a/1": "x"}, AllowNew: true}
	if err := j.saveGate("run/1", g); err != nil {
		t.Fatal(err)
	}
	got, ok := j.loadGate("run/1")
	if !ok || len(got.Versions) != 2 || got.Versions["a/1"] != in.Versions["a/1"] || !got.AllowNew || got.Digests["a/1"] != "x" || got.Inv.Bucket != "qubesight-logs" {
		t.Fatalf("round trip: %+v ok=%v", got, ok)
	}
	if d := in.Diff(got.inventory(), false, 5); len(d) > 0 {
		t.Fatalf("a restored inventory must equal the original: %v", d)
	}
	if fi, err := os.Stat(j.gatePath("run/1")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the file must be 0600: %v %v", fi, err)
	}
	j.dropGate("run/1")
	if _, ok := j.loadGate("run/1"); ok {
		t.Fatal("dropped")
	}
}

// 2.0.141 AWS test, defect 5: the vault check after the step ran about nine minutes late and said "0 objects" although the store held 155 versions. The step must run the
// check itself, right after the commit probes and before the hold goes, and show the true number of versions in the store.
func TestMinioJob_RunsTheVaultCheckRightAfterTheStepAndShowsTheTrueCount(t *testing.T) {
	e := newMnEnv(t)
	e.job.up.(*fakeUp).swapTo = infraupg.MinioSwapped
	e.job.vaultNow = func(ctx context.Context) (string, string, error) {
		e.op("vaultNow")
		return "kayıtlı nesne yok; depoda 155 sürüm var, bulgu yok", "no recorded objects; the store holds 155 versions, no findings", nil
	}
	e.swapPart()
	want := []string{"hold.write", "lock", "inventory", "digests", "verify", "commit", "vaultReq", "vaultNow", "hold.clear", "unlock"}
	if got := e.opList(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order:\n got %v\nwant %v", got, want)
	}
	var seen bool
	e.up.mu.Lock()
	for _, x := range e.up.texts {
		if strings.Contains(x.EN, "the vault check ran") && strings.Contains(x.EN, "155 versions") && strings.Contains(x.TR, "155 sürüm") {
			seen = true
		}
	}
	e.up.mu.Unlock()
	if !seen {
		t.Fatalf("the step text must carry the true count: %+v", e.up.texts)
	}
	e.bilingual()
}

func TestMinioJob_VaultCheckThatCannotRunNowLeavesTheRequestAndSaysSo(t *testing.T) {
	e := newMnEnv(t)
	e.job.up.(*fakeUp).swapTo = infraupg.MinioSwapped
	e.job.vaultNow = func(ctx context.Context) (string, string, error) {
		return "", "", errors.New("the round holds the lock")
	}
	e.swapPart()
	if e.index("vaultReq") < 0 || !strings.HasPrefix(e.up.log[len(e.up.log)-1], "up.finish committed") {
		t.Fatalf("the step must still commit with the request left behind: %v %v", e.opList(), e.up.log)
	}
	var seen bool
	e.up.mu.Lock()
	for _, x := range e.up.texts {
		if strings.Contains(x.EN, "could not run now") && strings.Contains(x.EN, "within a minute") {
			seen = true
		}
	}
	e.up.mu.Unlock()
	if !seen {
		t.Fatalf("the text must say the request stays: %+v", e.up.texts)
	}
	e.bilingual()
}
