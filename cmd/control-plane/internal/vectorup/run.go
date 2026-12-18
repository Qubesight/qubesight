// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/caughtup"
)

// Health is what a node reports about its Vector after (or before) the swap.
type Health struct {
	Running      Version // version the process reports of itself (vector_build_info)
	RunningOK    bool
	PortOpen     bool // the log intake port accepts connections
	ConfigLoaded bool // the configuration on disk is the one loaded (digest at the metrics endpoint equals the file's)
}

// Executor is the surface that touches a node. The single-node implementation talks to the Docker API of the update service and reads the compose
// file under QUBESIGHT_HOST_DIR; the cluster implementation does the same over the node connection. Tests use a fake.
type Executor interface {
	Name() string
	ReadCompose(ctx context.Context) (string, error)
	// WriteCompose replaces the compose file atomically and keeps the previous content so RestoreCompose can bring it back.
	WriteCompose(ctx context.Context, content string) error
	RestoreCompose(ctx context.Context) error
	HasImage(ctx context.Context, ref string) (bool, error)
	// DeliverImage puts the image on the node: online `pull name@sha256:<locked digest>` then tag; offline load from the bundle; cluster: copy from a peer.
	DeliverImage(ctx context.Context, ref string) error
	// ValidateConfig runs `vector validate --no-environment` of the NEW image against the configuration on the node, with the node's Vector environment
	// plus the interpolation switch, in a throwaway container that does not listen on any port and does not touch the disk buffer.
	ValidateConfig(ctx context.Context, image string) (ok bool, output string, err error)
	BufferDepth(ctx context.Context) (Depth, error)
	KafkaReachable(ctx context.Context) (bool, error)
	// Recreate stops the vector container (graceful, so the buffer is flushed to disk) and starts it from the compose file as it is now.
	Recreate(ctx context.Context) error
	Health(ctx context.Context) (Health, error)
	// Fit: this node can take the virtual IP (intake port accepts, gateway answers); a lone node answers true.
	Fit(ctx context.Context) (bool, error)
	Logf(format string, args ...any)
}

// RunningImager is implemented by an Executor that can read the image reference of the Vector container that RUNS on the node (not the compose file text). RunNode
// asks it when the file already names the target: a container that still runs an older Vector makes the node behind. An error or an empty answer (no container,
// not inspectable) falls back to the metrics of the running process (Health) and then to the file.
type RunningImager interface {
	RunningImage(ctx context.Context) (string, error)
}

// ConfigPreparer is implemented by an Executor that can bring the node's Vector configuration to the rendering of THIS release before the new image
// validates it (2.0.141, D10): a patch moves the control plane at once, but the file the control plane renders (pipeline/vector/vector.yaml) was written by the
// previous release and a background loop replaces it only minutes later (reconcileIngestGate waits out the side-by-side switch). Validating the old rendering
// with the new Vector fails with a raw VRL error although nothing is wrong. PrepareConfig installs the current rendering (changed=false: already current);
// an error means the configuration cannot be rendered and the node is left untouched (BlockConfigNotRendered).
type ConfigPreparer interface {
	PrepareConfig(ctx context.Context) (changed bool, err error)
}

// Outcome of one node.
type Outcome string

const (
	OutcomeUnchanged  Outcome = "unchanged"   // already on the target
	OutcomeUpgraded   Outcome = "upgraded"    // new Vector verified
	OutcomeRefused    Outcome = "refused"     // nothing was changed on the node
	OutcomeRolledBack Outcome = "rolled_back" // the swap failed verification; the old definition runs again
	OutcomeFailed     Outcome = "failed"      // the swap failed and the old definition could not be brought back: needs an administrator
)

// NodeResult is the record of one node (it feeds the audit log and the job screen).
type NodeResult struct {
	Node    string
	Outcome Outcome
	Block   *Block
	Err     error
	Steps   []string
	// The disk buffer hand-over (only on an Executor that implements BufferHandover): BufferBefore is the number of events the stopped old Vector left in the
	// disk buffer (exact, from its ledger), BufferFound what the new Vector reported to have found; -1 = not known. BufferChecked says the comparison was made.
	BufferBefore  int64
	BufferFound   int64
	BufferChecked bool
	// CarryFailed: the swap was judged bad by the hand-over check (the new Vector did not take over the disk buffer), not by the health verify.
	CarryFailed bool
}

// Runner holds the timing; the zero value uses the defaults.
type Runner struct {
	Drain      DrainPolicy
	VerifyWait time.Duration // how long a started Vector may take to report healthy (default 90 s)
	FitWait    time.Duration // how long a node of a cluster may take to become fit again before the next node is touched (default 2 min)
	Sleep      func(ctx context.Context, d time.Duration) error
	Now        func() time.Time
}

func (r Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r Runner) verifyWait() time.Duration {
	if r.VerifyWait > 0 {
		return r.VerifyWait
	}
	return 90 * time.Second
}

func (r Runner) fitWait() time.Duration {
	if r.FitWait > 0 {
		return r.FitWait
	}
	return 2 * time.Minute
}

// RunNode upgrades one node: image, configuration check with the new image, compose patch, drain, swap, verify; rolls back when the verify fails.
// Nothing on the node changes before the last refusal point (the compose is written only after the drain verdict).
func (r Runner) RunNode(ctx context.Context, ex Executor) NodeResult {
	res := NodeResult{Node: ex.Name(), BufferBefore: -1, BufferFound: -1}
	step := func(s string) { res.Steps = append(res.Steps, s); ex.Logf("vector upgrade %s: %s", ex.Name(), s) }
	refuse := func(code, detail string) NodeResult {
		res.Outcome, res.Block = OutcomeRefused, &Block{Node: ex.Name(), Code: code, Detail: detail}
		return res
	}
	fail := func(err error) NodeResult { res.Outcome, res.Err = OutcomeRefused, err; return res }

	step("read compose")
	content, err := ex.ReadCompose(ctx)
	if err != nil {
		return fail(err)
	}
	st, err := InspectCompose(content)
	if err != nil {
		return refuse(BlockCompose, err.Error())
	}
	if st.Done() {
		// The file already names the target. Unless the running container is known to be older (the file was edited but the container never
		// recreated), there is nothing to do. The container is read first by its image (RunningImager), then by what the process reports of itself.
		behind, known := false, false
		if ri, ok := ex.(RunningImager); ok {
			if img, err := ri.RunningImage(ctx); err == nil && strings.TrimSpace(img) != "" {
				behind, known = RunningBehind(img), true
			}
		}
		if !known {
			if h, err := ex.Health(ctx); err == nil && h.RunningOK && h.Running.Less(Target()) {
				behind = true
			}
		}
		if !behind {
			res.Outcome = OutcomeUnchanged
			return res
		}
		step("the file names the target but the container runs an older Vector")
	}
	if st.VersionOK && Target().Less(st.Version) {
		return refuse(BlockDowngrade, st.Version.String())
	}
	// The image the node is moved to. A file that already names the target (or a newer Vector) is recreated from as it is: nothing in it is rewritten.
	image, patched := TargetImage, content
	if st.Done() {
		image = st.Image
	} else if patched, _, err = PatchCompose(content, TargetImage); err != nil {
		return refuse(BlockCompose, err.Error())
	}

	step("image")
	have, err := ex.HasImage(ctx, image)
	if err != nil {
		return fail(err)
	}
	if !have {
		if err := ex.DeliverImage(ctx, image); err != nil {
			return refuse(BlockNoImage, err.Error())
		}
	}
	if p, ok := ex.(ConfigPreparer); ok {
		step("prepare the configuration of this release")
		if _, err := p.PrepareConfig(ctx); err != nil {
			return refuse(BlockConfigNotRendered, err.Error())
		}
	}
	step("validate configuration with the new image")
	ok, out, err := ex.ValidateConfig(ctx, image)
	if err != nil {
		return fail(err)
	}
	if !ok {
		return refuse(BlockConfigInvalid, out)
	}

	step("drain the Kafka output buffer")
	if code, detail := r.waitDrain(ctx, ex); code != "" {
		return refuse(code, detail)
	}

	step("write compose and recreate")
	if err := ex.WriteCompose(ctx, patched); err != nil {
		return fail(err)
	}
	// The old Vector is stopped on its own first when the executor can read the buffer position of a stopped container: the number of events it leaves in the
	// disk buffer is then exact (nothing can change it) and the new Vector must find every one of them (2.0.141: the first proof of the cross-version buffer read).
	h, hasHandover := ex.(BufferHandover)
	var before Ledger
	var recErr error
	if hasHandover {
		step("stop the old Vector and read its disk buffer")
		before, recErr = h.StopForSwap(ctx)
		if recErr == nil {
			if n, ok := before.Pending(); ok {
				res.BufferBefore = int64(n)
			}
		}
	}
	if recErr == nil {
		recErr = ex.Recreate(ctx)
	}
	if recErr == nil {
		step("verify")
		recErr = r.verify(ctx, ex)
	}
	if recErr == nil && hasHandover {
		step("check that the new Vector took over the disk buffer")
		recErr = r.checkHandover(ctx, h, before, &res)
		res.CarryFailed = recErr != nil
	}
	if recErr == nil {
		res.Outcome = OutcomeUpgraded
		return res
	}
	// The new Vector did not come up healthy: bring the old definition back (the disk buffer is never touched or deleted).
	res.Err = recErr
	step("rollback")
	if err := ex.RestoreCompose(ctx); err != nil {
		res.Outcome, res.Err = OutcomeFailed, errors.Join(recErr, err)
		return res
	}
	if err := ex.Recreate(ctx); err != nil {
		res.Outcome, res.Err = OutcomeFailed, errors.Join(recErr, err)
		return res
	}
	res.Outcome = OutcomeRolledBack
	return res
}

// checkHandover asks the new Vector what it found in the disk buffer and compares it with the ledger of the stopped old one. A buffer that cannot be compared
// (ledger not readable) is reported as not checked and does not fail the swap; a buffer the new Vector did not take over (fewer events found, record ids that went
// back, an error in its buffer log) fails it, and the caller rolls back to the old definition, which reads the same buffer again.
func (r Runner) checkHandover(ctx context.Context, h BufferHandover, before Ledger, res *NodeResult) error {
	f, err := h.BufferFound(ctx)
	if err != nil {
		return nil // the new Vector answers (verify passed); what it logged could not be read: not checked
	}
	if f.EventsKnown {
		res.BufferFound = f.Events
	}
	problem, checked := CheckHandover(before, f)
	res.BufferChecked = checked
	if problem != "" {
		return errors.New(problem)
	}
	return nil
}

// waitDrain polls the depth until DecideDrain says ready or refuse; it returns the refusal code ("" = ready).
func (r Runner) waitDrain(ctx context.Context, ex Executor) (string, string) {
	p := r.Drain.withDefaults()
	var waited, sinceProgress time.Duration
	last := -1.0
	// the readings carry the time the wait has measured (the runner's clock may be a fake): the rate is events per second of the wait
	base := time.Unix(0, 0)
	win := caughtup.NewWindow(8)
	for {
		d, derr := ex.BufferDepth(ctx)
		kafka, _ := ex.KafkaReachable(ctx)
		if last >= 0 && d.Found && d.Events < last {
			sinceProgress = 0
		}
		if d.Found {
			last = d.Events
		}
		if derr == nil && d.Found {
			win.Add(d.Reading(base.Add(waited)))
		}
		v, code := DecideDrain(DrainFacts{Depth: d, DepthErr: derr, KafkaReachable: kafka, Waited: waited, SinceProgress: sinceProgress, Window: win.Readings()}, p)
		switch v {
		case DrainReady:
			return "", ""
		case DrainRefuse:
			return code, fmt.Sprintf("%.0f events", d.Events)
		}
		if err := r.sleep(ctx, p.Poll); err != nil {
			return DrainNotEmpty, err.Error()
		}
		waited += p.Poll
		sinceProgress += p.Poll
	}
}

// verify waits for the new Vector to report the target version, accept connections and have loaded the configuration on disk.
func (r Runner) verify(ctx context.Context, ex Executor) error {
	deadline := r.verifyWait()
	const poll = 3 * time.Second
	var last Health
	for waited := time.Duration(0); ; waited += poll {
		h, err := ex.Health(ctx)
		if err == nil {
			last = h
			if h.RunningOK && !h.Running.Less(Target()) && h.PortOpen && h.ConfigLoaded {
				return nil
			}
		}
		if waited >= deadline {
			return fmt.Errorf("the new Vector is not healthy after %s (version %s known=%v, port open=%v, configuration loaded=%v)",
				deadline, last.Running, last.RunningOK, last.PortOpen, last.ConfigLoaded)
		}
		if err := r.sleep(ctx, poll); err != nil {
			return err
		}
	}
}

// RunCluster upgrades the nodes of a plan one at a time in plan order and stops at the first node that is not upgraded: the nodes after it keep their
// old Vector, the nodes before it keep the new one (both run side by side, which is why the configuration is valid on both). After each node of a
// cluster with peers the runner waits until that node is fit again before it touches the next one, so at most one node is ever down.
func (r Runner) RunCluster(ctx context.Context, plan ClusterPlan, execs map[string]Executor) []NodeResult {
	return r.RunClusterWith(ctx, plan, execs, nil)
}

// RunClusterWith is RunCluster with a callback for a node that finished (Upgraded or Unchanged), called before the runner waits for the node to be fit
// again and moves on: the caller records the node's new generation there. A callback error stops the run at that node (the node runs the new Vector, the
// record says it does not; a new start finds the node already on the target and records it).
func (r Runner) RunClusterWith(ctx context.Context, plan ClusterPlan, execs map[string]Executor, after func(ctx context.Context, res NodeResult) error) []NodeResult {
	var results []NodeResult
	if !plan.OK {
		return results
	}
	for _, name := range plan.Order {
		ex := execs[name]
		if ex == nil {
			results = append(results, NodeResult{Node: name, Outcome: OutcomeRefused, Err: fmt.Errorf("no connection to node %s", name)})
			return results
		}
		res := r.RunNode(ctx, ex)
		results = append(results, res)
		if res.Outcome != OutcomeUpgraded && res.Outcome != OutcomeUnchanged {
			return results
		}
		if after != nil {
			if err := after(ctx, res); err != nil {
				results[len(results)-1].Outcome, results[len(results)-1].Err = OutcomeFailed, err
				return results
			}
		}
		if plan.Single {
			continue
		}
		if err := r.waitFit(ctx, ex); err != nil {
			results = append(results, NodeResult{Node: name, Outcome: OutcomeRefused, Err: err,
				Block: &Block{Node: name, Code: BlockPeerUpgraded, Detail: err.Error()}})
			return results
		}
	}
	return results
}

func (r Runner) waitFit(ctx context.Context, ex Executor) error {
	const poll = 5 * time.Second
	for waited := time.Duration(0); ; waited += poll {
		if ok, err := ex.Fit(ctx); err == nil && ok {
			return nil
		}
		if waited >= r.fitWait() {
			return fmt.Errorf("node %s is not fit to take the virtual IP %s after its Vector was upgraded", ex.Name(), r.fitWait())
		}
		if err := r.sleep(ctx, poll); err != nil {
			return err
		}
	}
}
