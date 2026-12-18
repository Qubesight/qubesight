// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package infraupg is the generic "Update infrastructure" mechanism (2.0.141, docs/plans/INFRA_UPGRADE_MECHANISM.md): an ordered, resumable,
// health-gated sequence that moves an infrastructure service (ClickHouse first; Redpanda and Vector plug in the same way) from one definition
// generation to the next, node by node, with a rollback rule that depends on whether the new version has already opened the data.
//
// The package knows nothing about SSH, Docker or PostgreSQL. The caller (the cluster job in internal/api for several nodes, the update service for
// a single node) implements Hooks for one service; the engine decides the order of the calls, what is skipped on a resume, when to stop and what
// to do with the old definition. Everything here is unit-tested with fakes (engine_test.go).
//
// Finish is called whenever Run was entered, also when Prepare was not reached (a run with nothing to do calls Finish(true) only), so a Finish
// must tolerate "nothing was prepared".
package infraupg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Text is a message in both languages.
type Text struct{ TR, EN string }

// Mode is how the nodes of a service are moved.
type Mode string

const (
	// ModeRolling: one node at a time; the other replicas keep serving (versions differ for minutes to hours, which the vendor allows inside its
	// compatibility window only).
	ModeRolling Mode = "rolling"
	// ModeAllStop: every node is quiesced and stopped first, then the nodes are started on the new version one after the other, the first one
	// alone. Used when the vendor does not support two versions side by side (release gap above its window). The node that is started last stays
	// untouched (old data, old definition) until the first one has passed its gate. The call order is: Prepare, Quiesce of every node, Drain (hooks that
	// implement Drainer), Stop of every node, then per node Apply, Gate, Commit. While the i-th node is gated the nodes after it are stopped.
	ModeAllStop Mode = "all_stop"
)

// Node is what the engine needs to know about one node of the service.
type Node struct {
	Name string
	Gen  int // definition generation the node runs now
}

// Plan is the verdict of the read-only planning (the same plan is shown in the preview and executed).
type Plan struct {
	Service string
	Mode    Mode
	// TargetGen is the generation every node ends on.
	TargetGen int
	// Order: the nodes to move, in order (nodes already on TargetGen are not in it; a re-run after a failure therefore resumes).
	Order []string
	// Done: nodes already on the target generation.
	Done []string
	// Refresh: nodes of Order that only change the image of the SAME version (the data directory is opened by the same binary). A failure after the new container started puts
	// the old definition back on these, as it does before the data was opened.
	Refresh []string
	// Verify: nodes on the target generation whose earlier run ended failed or unfinished AFTER the point of no return (the health gate did not pass on the new
	// version). The run does only what is left for them: the gate, the commit, the cleanup (Finish). Nothing is stopped, replaced or rolled back.
	Verify []string
	// Resume: the plan finishes an all-stop run that stopped half-way (2.0.141): at least one node already runs the new version and the nodes in Stopped were left stopped on the
	// old one. The run never starts an old version (it would run next to the new one, two lines apart): it does not drain, quiesce or stop the nodes in Stopped, gates and commits
	// the nodes in Verify first (the nodes that run the new version without a recorded generation), then moves the nodes of Order to the new version one after the other, and a
	// failure puts the old definition back without starting it.
	Resume bool
	// Stopped: nodes of Order that an earlier run left stopped on the old definition (Resume only).
	Stopped []string
}

func (p Plan) stoppedEarlier(node string) bool {
	for _, n := range p.Stopped {
		if n == node {
			return true
		}
	}
	return false
}

func (p Plan) refreshes(node string) bool {
	for _, n := range p.Refresh {
		if n == node {
			return true
		}
	}
	return false
}

// Opened tells the engine how far the new version got on the node when Apply returned.
type Opened int

const (
	// NotOpened: the new version has not touched the data directory (failed before the new container was created and started).
	NotOpened Opened = iota
	// MaybeOpened: the new container was started; the data directory may have been opened (and converted) by the new version. Rollback to the old
	// image is NOT attempted: the vendor does not support a downgrade after the data was opened.
	MaybeOpened
)

// RollbackKind is what Hooks.Rollback is asked to do.
type RollbackKind int

const (
	// RestoreAndStart: put the old definition back and start the old version (the node was running before).
	RestoreAndStart RollbackKind = iota
	// RestoreOnly: put the old definition back but leave the service stopped (a peer already runs the new version; starting the old one next to it
	// would mix versions outside the vendor's window).
	RestoreOnly
)

// Hooks is everything a service implements ("how to add a service" in the plan document). All methods are called by the engine, one at a time, in
// plan order; a hook never needs to know the order. Every method must be idempotent enough to be repeated after an interruption.
type Hooks interface {
	// Prepare runs once, before anything changes on any node: preflight re-check under the job lock, images on the nodes, the locks that keep other
	// jobs away, the ingest hold. An error here changes nothing.
	Prepare(ctx context.Context, p Plan) error
	// Quiesce makes one node ready to be stopped (the service's queues are drained, no other job runs). Nothing is stopped yet.
	Quiesce(ctx context.Context, node string) error
	// Stop stops the service on the node gracefully (no data is lost; the old container is kept so that it can be started again).
	Stop(ctx context.Context, node string) error
	// Apply writes the new definition on the node and starts the new version. It reports how far the new version got when it fails.
	Apply(ctx context.Context, node string) (Opened, error)
	// Gate is the health gate after Apply: the service answers, is not read-only, its queues drain and a round trip (canary) passes on this node.
	Gate(ctx context.Context, node string) error
	// Commit records the new generation of the node durably (after Gate). A failure here leaves the node running the new version with the old
	// generation recorded: the run stops and says so.
	Commit(ctx context.Context, node string) error
	// Rollback puts the old definition back on a node whose new version did not open the data.
	Rollback(ctx context.Context, node string, kind RollbackKind) error
	// Finish runs once at the end, always (success or failure): the locks are released, ingest is resumed. When ok, the service-level reference
	// (the image of the cluster definition) moves to the target.
	Finish(ctx context.Context, ok bool) error
}

// Drainer is an optional extension of Hooks for the all-stop mode: Drain runs once, after every node was quiesced and before the first node is stopped (nothing is
// changed yet, so an error refuses the run and nothing has to be put back). The hook reports progress and notes through note (level info | warn); warn notes are
// kept in Result.Notes. A hook that does not implement it is not asked.
type Drainer interface {
	Drain(ctx context.Context, p Plan, note func(level, tr, en string)) error
}

// Event is one line of the run's journal.
type Event struct {
	At    time.Time
	Step  string // prepare | quiesce | drain | stop | apply | gate | commit | rollback | finish
	Node  string
	Level string // info | warn | error
	Text  Text
}

// Journal receives the events (the caller persists them in the job record).
type Journal func(Event)

// NodeResult is the outcome for one node.
type NodeResult struct {
	Node string
	// Down: how long the service was stopped on this node (Stop start to Gate passed).
	Down time.Duration
	// Done: the node ends on the target generation.
	Done bool
}

// Result is what a run reports.
type Result struct {
	Nodes []NodeResult
	// Outage: how long no replica of the service answered (AllStop: first Stop to first Gate passed; rolling with several nodes: zero by design,
	// a lone node: its own downtime).
	Outage time.Duration
	// RolledBack: the failing node was put back on the old definition.
	RolledBack []string
	// Stopped names the node the run stopped at, and Opened says whether its data directory may have been opened by the new version.
	StoppedAt string
	Opened    Opened
	// Notes: warnings of the run that did not stop it (for example a drain that timed out); the caller records them with the result.
	Notes []Text
	// LeftStopped: when the run failed in an all-stop mode, the nodes that stay stopped on the old version (not started, not moved); a new run finishes them. Empty when every
	// node is running again or the failure left nothing stopped.
	LeftStopped []string
}

// Error classes of a failed run.
var (
	// ErrRolledBack: the failure happened before the new version opened the data; the node is back on the old version.
	ErrRolledBack = errors.New("failed before the new version opened the data; the old definition was put back")
	// ErrPointOfNoReturn: the new version may have opened the data; no rollback was attempted.
	ErrPointOfNoReturn = errors.New("failed after the new version may have opened the data; no rollback was attempted")
)

// RunError wraps the cause with the class and the node.
type RunError struct {
	Node  string
	Step  string
	Class error // ErrRolledBack, ErrPointOfNoReturn or nil (a failure before anything changed)
	Cause error
}

func (e *RunError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s: %v", e.Step, e.Node, e.Cause)
	if e.Class != nil {
		b.WriteString(" (" + e.Class.Error() + ")")
	}
	return b.String()
}
func (e *RunError) Unwrap() []error { return []error{e.Cause, e.Class} }

// Clock is time.Now in production.
type Clock func() time.Time

// Run executes the plan. Nodes already on the target generation are not in plan.Order, so a re-run after an interruption continues where the
// earlier run stopped. Finish is always called (with ok=false on any failure).
func Run(ctx context.Context, p Plan, h Hooks, j Journal, now Clock) (res Result, err error) {
	if now == nil {
		now = time.Now
	}
	if j == nil {
		j = func(Event) {}
	}
	emit := func(step, node, level string, tr, en string) {
		j(Event{At: now(), Step: step, Node: node, Level: level, Text: Text{TR: tr, EN: en}})
	}
	if len(p.Order) == 0 && len(p.Verify) == 0 {
		emit("finish", "", "info", "yapılacak bir şey yok: bütün düğümler hedef sürümde", "nothing to do: every node is on the target version")
		return res, h.Finish(ctx, true)
	}
	if len(p.Order) == 0 {
		return runVerify(ctx, p, h, emit)
	}
	defer func() {
		// Finish uses a context that survives a cancelled run: the locks must be released and ingest resumed in every case.
		fctx := context.WithoutCancel(ctx)
		ferr := h.Finish(fctx, err == nil)
		if ferr != nil {
			emit("finish", "", "error", "bitirme adımı başarısız: "+ferr.Error(), "the finish step failed: "+ferr.Error())
			if err == nil {
				err = &RunError{Step: "finish", Cause: ferr}
			}
		}
	}()
	fail := func(node, step string, cause error, class error) error {
		res.StoppedAt = node
		return &RunError{Node: node, Step: step, Class: class, Cause: cause}
	}
	emit("prepare", "", "info", "hazırlık: ön koşullar, imajlar, kilitler", "preparing: preconditions, images, locks")
	if err = h.Prepare(ctx, p); err != nil {
		return res, fail("", "prepare", err, nil)
	}
	stopped := map[string]time.Time{}
	var firstStop time.Time
	quiesceNode := func(n string) error {
		emit("quiesce", n, "info", n+": durdurulmaya hazırlanıyor", n+": getting ready to be stopped")
		if err := h.Quiesce(ctx, n); err != nil {
			return fail(n, "quiesce", err, nil)
		}
		return nil
	}
	stopNode := func(n string) error {
		emit("stop", n, "info", n+": servis durduruluyor", n+": stopping the service")
		stopped[n] = now()
		if firstStop.IsZero() {
			firstStop = stopped[n]
		}
		if err := h.Stop(ctx, n); err != nil {
			return fail(n, "stop", err, nil)
		}
		return nil
	}
	if p.Mode == ModeAllStop {
		// Every node is made ready first (nothing is stopped yet, so a refusal changes nothing), then everyone is stopped before the first node
		// starts on the new version: two versions never run side by side. A node an earlier run already stopped (Resume) is left as it is.
		for _, n := range p.Order {
			if p.stoppedEarlier(n) {
				continue
			}
			if err = quiesceNode(n); err != nil {
				return res, err
			}
		}
		// Before the first stop: the replication queues are drained, so a part one replica wrote last is on the others when they stop. A resume does not drain: its peers are
		// stopped already and the queue of the running node can only empty when they are back.
		if d, ok := h.(Drainer); ok && !p.Resume {
			note := func(level, tr, en string) {
				emit("drain", "", level, tr, en)
				if level == "warn" {
					res.Notes = append(res.Notes, Text{TR: tr, EN: en})
				}
			}
			if err = d.Drain(ctx, p, note); err != nil {
				return res, fail("", "drain", err, nil) // nothing was stopped: nothing to put back
			}
		}
		for _, n := range p.Order {
			if p.stoppedEarlier(n) {
				emit("stop", n, "info", n+": önceki çalıştırma bu düğümü eski sürümde durdurmuştu; eski sürüm başlatılmıyor", n+": an earlier run left this node stopped on the old version; the old version is not started")
				continue
			}
			if err = stopNode(n); err != nil {
				// Nothing was started on the new version: put every node that was stopped (or was being stopped) back on the old one. A resume has a node on the new version
				// already, so nothing is started: the old definition is put back and the nodes stay stopped.
				kind := RestoreAndStart
				if p.Resume {
					kind = RestoreOnly
					res.LeftStopped = slices.Clone(p.Stopped)
				}
				res.RolledBack = rollbackAll(ctx, h, stoppedNames(p.Order, stopped), kind, emit)
				return res, err
			}
		}
	}
	// Nodes that already run the new version (a resume): their health gate and their record come first, while the nodes to move are still stopped.
	if len(p.Verify) > 0 {
		for _, n := range p.Verify {
			emit("gate", n, "info", n+": zaten yeni sürümde; sağlık kapısı çalışıyor (diğer düğümler hâlâ durdurulmuş)", n+": already on the new version; the health gate runs (the other nodes are still stopped)")
			if err = h.Gate(ctx, n); err != nil {
				res.Opened, res.LeftStopped = MaybeOpened, slices.Clone(p.Order)
				return res, fail(n, "gate", err, ErrPointOfNoReturn)
			}
			if err = h.Commit(ctx, n); err != nil {
				res.Opened, res.LeftStopped = MaybeOpened, slices.Clone(p.Order)
				return res, fail(n, "commit", err, ErrPointOfNoReturn)
			}
			res.Nodes = append(res.Nodes, NodeResult{Node: n, Done: true})
			emit("commit", n, "info", n+": yeni sürümde, kapı geçildi, kayıt yazıldı", n+": on the new version, gate passed, the record is written")
		}
	}
	upgraded := 0
	outageSet := false
	for i, n := range p.Order {
		if p.Mode == ModeRolling {
			if err = quiesceNode(n); err != nil {
				return res, err // nothing was stopped: nothing to put back
			}
			if err = stopNode(n); err != nil {
				res.RolledBack = append(res.RolledBack, rollbackAll(ctx, h, []string{n}, RestoreAndStart, emit)...)
				return res, err
			}
		}
		emit("apply", n, "info", n+": yeni sürüm başlatılıyor", n+": starting the new version")
		op, aerr := h.Apply(ctx, n)
		if aerr == nil {
			emit("gate", n, "info", n+": sağlık kapısı (yanıt, salt-okunur değil, kuyruk, deneme kaydı)", n+": health gate (answers, not read-only, queue, canary)")
			if aerr = h.Gate(ctx, n); aerr != nil {
				op = MaybeOpened // the new version runs: the data directory was opened
			}
		}
		if aerr != nil {
			rest := p.Order[i+1:]
			if p.refreshes(n) {
				op = NotOpened // same version: the old image reads the data directory the new container touched
			}
			res.Opened = op
			if op == NotOpened {
				emit("rollback", n, "warn", n+": yeni sürüm veriyi açmadan başarısız oldu, eski tanım geri konuyor", n+": failed before the new version opened the data, putting the old definition back")
				kind := RestoreAndStart
				if p.Mode == ModeAllStop && (upgraded > 0 || p.Resume) {
					kind = RestoreOnly // a peer already runs the new version and the old one must not start next to it (outside the vendor window)
				}
				res.RolledBack = append(res.RolledBack, rollbackAll(ctx, h, []string{n}, kind, emit)...)
				if p.Mode == ModeAllStop {
					// the nodes after n are stopped and untouched: back to the old version if nobody runs the new one, otherwise they stay stopped
					res.RolledBack = append(res.RolledBack, rollbackAll(ctx, h, rest, kind, emit)...)
					if kind == RestoreOnly {
						res.LeftStopped = append([]string{n}, rest...)
					}
				}
				return res, fail(n, "apply", aerr, ErrRolledBack)
			}
			emit("apply", n, "error", n+": yeni sürüm veriyi açmış olabilir; geri alma denenmedi (satıcı, veri açıldıktan sonra eski sürüme dönüşü desteklemez)",
				n+": the new version may have opened the data; no rollback attempted (the vendor does not support going back once the data was opened)")
			if p.Mode == ModeAllStop {
				res.LeftStopped = slices.Clone(rest) // the nodes after n are stopped on the old version, untouched
			}
			return res, fail(n, "apply", aerr, ErrPointOfNoReturn)
		}
		var down time.Duration // a node an earlier run stopped has no stop time here
		if t, ok := stopped[n]; ok {
			down = now().Sub(t)
		}
		if err = h.Commit(ctx, n); err != nil {
			res.Opened = MaybeOpened
			if p.Mode == ModeAllStop {
				res.LeftStopped = slices.Clone(p.Order[i+1:])
			}
			return res, fail(n, "commit", err, ErrPointOfNoReturn)
		}
		upgraded++
		res.Nodes = append(res.Nodes, NodeResult{Node: n, Down: down, Done: true})
		if !outageSet && !firstStop.IsZero() && (p.Mode == ModeAllStop || len(p.Order) == 1) {
			res.Outage, outageSet = now().Sub(firstStop), true
		}
		emit("commit", n, "info", fmt.Sprintf("%s: yeni sürümde, kapı geçildi (servis %.0f sn kapalıydı)", n, down.Seconds()),
			fmt.Sprintf("%s: on the new version, gate passed (the service was down %.0f s)", n, down.Seconds()))
	}
	return res, nil
}

// runVerify finishes a service that is already on the target: for every node in p.Verify the health gate runs again and, when it passes, the commit and the cleanup
// (Finish) close the job. A gate that fails again stops the run with the point-of-no-return class (the new version is running; nothing is rolled back) and leaves the
// node in p.Verify for the next start.
func runVerify(ctx context.Context, p Plan, h Hooks, emit func(step, node, level, tr, en string)) (res Result, err error) {
	defer func() {
		ferr := h.Finish(context.WithoutCancel(ctx), err == nil)
		if ferr != nil {
			emit("finish", "", "error", "bitirme adımı başarısız: "+ferr.Error(), "the finish step failed: "+ferr.Error())
			if err == nil {
				err = &RunError{Step: "finish", Cause: ferr}
			}
		}
	}()
	for _, n := range p.Verify {
		emit("gate", n, "info", n+": sağlık kapısı yeniden çalışıyor (güncelleme yapıldı, son denetim geçmemişti)", n+": the health gate runs again (the update was done, the last check had not passed)")
		if err = h.Gate(ctx, n); err != nil {
			res.StoppedAt, res.Opened = n, MaybeOpened
			return res, &RunError{Node: n, Step: "gate", Class: ErrPointOfNoReturn, Cause: err}
		}
		if err = h.Commit(ctx, n); err != nil {
			res.StoppedAt, res.Opened = n, MaybeOpened
			return res, &RunError{Node: n, Step: "commit", Class: ErrPointOfNoReturn, Cause: err}
		}
		res.Nodes = append(res.Nodes, NodeResult{Node: n, Done: true})
		emit("commit", n, "info", n+": kapı geçildi, kayıt kapatıldı", n+": the gate passed, the record is closed")
	}
	return res, nil
}

func stoppedNames(order []string, stopped map[string]time.Time) []string {
	var out []string
	for _, n := range order {
		if _, ok := stopped[n]; ok {
			out = append(out, n)
		}
	}
	return out
}

func rollbackAll(ctx context.Context, h Hooks, nodes []string, kind RollbackKind, emit func(step, node, level, tr, en string)) []string {
	var done []string
	rctx := context.WithoutCancel(ctx)
	for _, n := range nodes {
		if err := h.Rollback(rctx, n, kind); err != nil {
			emit("rollback", n, "error", n+": eski tanım geri konamadı: "+err.Error(), n+": the old definition could not be put back: "+err.Error())
			continue
		}
		done = append(done, n)
	}
	return done
}
