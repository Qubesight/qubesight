// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package rpupgrade

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Executor is everything the upgrade needs from the outside world. The generic infrastructure-update mechanism implements it (ssh/agent, compose,
// rpk, the cluster definition); the lab harness can implement it with scripts. Contract:
//   - Run executes ONE step and is idempotent: repeating a step that already happened changes nothing and succeeds. The runner repeats the step that
//     was running when a previous run died.
//   - Run never deletes data. KindRetireVolume renames; the retired volume is removed only by an explicit later administrator action.
//   - SampleGroup returns the parsed "rpk group describe <worker group>" from any running broker.
type Executor interface {
	Run(ctx context.Context, s Step) (note string, err error)
	SampleGroup(ctx context.Context) (Group, error)
}

// StepObserver is optional on an Executor. The drain proof is run by the Runner itself (Run is not called for it), so an executor that reports progress per
// step (the update service's step list) would never hear of it and the step would stay "pending" in a finished run: the Runner tells it instead.
type StepObserver interface {
	Observe(s Step, state string) // state: running | done | failed
}

// State is what the runner persists after every step (the mechanism stores it with its per-node records), so a run resumes where it stopped.
type State struct {
	Fingerprint string   `json:"fingerprint"` // target + node names: a saved state belongs to one plan
	Done        []string `json:"done"`        // ids of finished steps, in order
	Failed      string   `json:"failed,omitempty"`
	Error       string   `json:"error,omitempty"`
	RolledBack  bool     `json:"rolled_back,omitempty"`
	// Shape: the note of the capture-shape step ("topic=partitions:replicas ..."): the drain proof and the re-creation of the topics need it after a
	// restart of the process, when the old cluster may already be stopped.
	Shape string `json:"shape,omitempty"`
	// RollbackStarted: a rollback was begun (it may have stopped halfway). The forward steps recorded in Done no longer describe the nodes (the retired
	// volumes may have their name back), so Run refuses to continue forward; the way on is Rollback again, which repeats its idempotent steps.
	RollbackStarted bool `json:"rollback_started,omitempty"`
	// Committed: a step failed AFTER the new brokers may have taken events from outside senders (resume-input: the outside port was opened, Vector started).
	// Going back would put the old data directory in place and lose them, so Rollback refuses; the way on is Run again, which repeats that step.
	Committed bool `json:"committed,omitempty"`
}

// IntakeMayBeDown says whether the saved state of an unfinished job may have left log intake closed: the job got past the capture of the topic shape (the next step
// closes intake), intake has not been reopened on the new brokers yet, and the job is not rolled back. It is a statement about the record only; the executor looks at
// the nodes before it acts on it.
func (s State) IntakeMayBeDown() bool {
	if s.RolledBack {
		return false
	}
	if s.Committed || s.RollbackStarted {
		return true
	}
	done := map[string]bool{}
	for _, id := range s.Done {
		done[id] = true
	}
	return done[string(KindCaptureShape)] && !done[string(KindResumeInput)]
}

// Store persists State. Load reports ok=false when there is none.
type Store interface {
	Load() (State, bool, error)
	Save(State) error
}

// Event is one audit record (who/when is added by the caller's audit trail).
type Event struct {
	Step   string
	Phase  string // start | ok | fail | skip
	Note   string
	Detail string
}

// Runner runs a Plan against an Executor.
type Runner struct {
	Exec  Executor
	Store Store
	Audit func(Event)
	// Rule builds the drain rule from the topic list the capture-shape step stored (the executor returns it as the note of that step in the
	// form "raw-db-logs=6:3 filebeat-db-logs=1:3", see TopicShape); DrainTimeout bounds the wait; Poll is the sampling interval.
	Rule         func(shape []TopicInfo) DrainRule
	DrainTimeout time.Duration
	Poll         time.Duration
	Now          func() time.Time
	Sleep        func(context.Context, time.Duration) error
	// shape is the topic shape captured in this process or restored from the capture note; the drain rule is built from it.
	shape []TopicInfo
}

// ErrStateMismatch: a saved state belongs to a different plan (other target or nodes); it is never mixed into this one.
var ErrStateMismatch = errors.New("saved upgrade state belongs to a different plan")

// ErrCommitted: an executor wraps it in the error of a step that failed after the new brokers may have accepted events (see State.Committed).
var ErrCommitted = errors.New("the new brokers may already have accepted events")

// ErrRollbackPending: a rollback was started and not finished; finish it with Rollback.
var ErrRollbackPending = errors.New("a rollback was started and is not finished; run the rollback again")

// ErrBlocked: the plan has blocks or nothing to run.
var ErrBlocked = errors.New("upgrade plan is blocked")

// Fingerprint identifies a plan.
func Fingerprint(target string, order []string) string {
	o := append([]string(nil), order...)
	sort.Strings(o)
	return target + "|" + strings.Join(o, ",")
}

func (r *Runner) audit(e Event) {
	if r.Audit != nil {
		r.Audit(e)
	}
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	if r.Sleep != nil {
		return r.Sleep(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Run executes the plan from the first step that is not done. A failing step stops the run (State.Failed names it); calling Run again with the same
// plan resumes at that step. A finished plan returns nil. target is the image reference the plan was made for.
func (r *Runner) Run(ctx context.Context, target string, plan Plan) error {
	if plan.Done {
		return nil
	}
	if !plan.OK || len(plan.Steps) == 0 {
		return ErrBlocked
	}
	fp := Fingerprint(target, plan.Order)
	st, ok, err := r.Store.Load()
	if err != nil {
		return fmt.Errorf("load upgrade state: %w", err)
	}
	if !ok {
		st = State{Fingerprint: fp}
	} else if st.Fingerprint != fp {
		return ErrStateMismatch
	}
	if st.RolledBack {
		return errors.New("this upgrade was rolled back; start a new one")
	}
	if st.RollbackStarted {
		return ErrRollbackPending
	}
	done := map[string]bool{}
	for _, id := range st.Done {
		done[id] = true
	}
	if st.Shape != "" {
		if r.shape, err = ParseShapeNote(st.Shape); err != nil {
			return fmt.Errorf("saved upgrade state: %w", err)
		}
	}
	for _, s := range plan.Steps {
		if done[s.ID] {
			r.audit(Event{Step: s.ID, Phase: "skip"})
			continue
		}
		if err := r.runStep(ctx, &st, s); err != nil {
			return err
		}
	}
	return nil
}

// CommitRetry bounds the automatic continuation of a job past its commit point. Past it the new brokers may already hold events, so going back is not allowed and
// the only way on is to repeat the step that reopens intake: Max repeats, Backoff(i) apart (i counts from 0).
type CommitRetry struct {
	Max     int
	Backoff func(i int) time.Duration
}

// DefaultCommitRetry: five repeats over about nine minutes (10 s, 30 s, 1 min, 2 min, 5 min): long enough for an engine that is still starting after a host reboot,
// short enough that an operator is told within a coffee break when it does not work.
var DefaultCommitRetry = CommitRetry{Max: 5, Backoff: func(i int) time.Duration {
	d := []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}
	return d[min(i, len(d)-1)]
}}

// RunContinuing is Run for a job that nobody is watching (the update service continues it after a crash): when a step fails past the commit point
// (ErrCommitted) it is repeated with backoff, at most cr.Max times. Any other failure, and the failure that is left after the last repeat, is returned as Run
// returns it: errors.Is(err, ErrCommitted) tells the caller that going back is not possible and the job has to be left for an operator.
func (r *Runner) RunContinuing(ctx context.Context, target string, plan Plan, cr CommitRetry) error {
	err := r.Run(ctx, target, plan)
	for i := 0; err != nil && errors.Is(err, ErrCommitted) && i < cr.Max; i++ {
		d := 10 * time.Second
		if cr.Backoff != nil {
			d = cr.Backoff(i)
		}
		r.audit(Event{Step: "resume-input", Phase: "retry", Detail: fmt.Sprintf("repeat %d of %d in %s: %v", i+1, cr.Max, d, err)})
		if serr := r.sleep(ctx, d); serr != nil {
			return errors.Join(err, serr)
		}
		err = r.Run(ctx, target, plan)
	}
	return err
}

// Rollback runs RollbackSteps for the state saved by a failed or interrupted run. It refuses once input was resumed on the new cluster.
func (r *Runner) Rollback(ctx context.Context, target string, plan Plan) error {
	st, ok, err := r.Store.Load()
	if err != nil {
		return err
	}
	if !ok || st.Fingerprint != Fingerprint(target, plan.Order) {
		return ErrStateMismatch
	}
	done := map[string]bool{}
	for _, id := range st.Done {
		done[id] = true
	}
	if st.Committed {
		return errors.New("rollback is no longer possible: the new brokers may already have accepted events (the step that reopened intake failed; run the job again to continue it)")
	}
	steps, can := RollbackSteps(plan, done)
	if !can {
		return errors.New("rollback is no longer possible: input was resumed on the new brokers (or the mode has no rollback)")
	}
	st.Failed, st.Error = "", ""
	st.RollbackStarted = true
	if err := r.Store.Save(st); err != nil {
		return fmt.Errorf("save upgrade state before the rollback: %w", err)
	}
	for _, s := range steps {
		if err := r.runStep(ctx, &st, s); err != nil {
			return err
		}
	}
	st.RolledBack = true
	return r.Store.Save(st)
}

func (r *Runner) runStep(ctx context.Context, st *State, s Step) error {
	r.audit(Event{Step: s.ID, Phase: "start"})
	if s.Kind == KindBootstrap {
		s.Shape = st.Shape
	}
	var note string
	var err error
	if s.Kind == KindDrain {
		obs, _ := r.Exec.(StepObserver)
		if obs != nil {
			obs.Observe(s, "running")
		}
		note, err = r.drain(ctx)
		if obs != nil {
			if err != nil {
				obs.Observe(s, "failed")
			} else {
				obs.Observe(s, "done")
			}
		}
	} else {
		note, err = r.Exec.Run(ctx, s)
		if err == nil && s.Kind == KindCaptureShape {
			if r.shape, err = ParseShapeNote(note); err == nil {
				st.Shape = note
			}
		}
	}
	if err != nil {
		if errors.Is(err, ErrCommitted) {
			st.Committed = true
		}
		st.Failed, st.Error = s.ID, err.Error()
		r.audit(Event{Step: s.ID, Phase: "fail", Detail: err.Error()})
		if serr := r.Store.Save(*st); serr != nil {
			return fmt.Errorf("%s: %w (and the state could not be saved: %v)", s.ID, err, serr)
		}
		return fmt.Errorf("%s: %w", s.ID, err)
	}
	st.Failed, st.Error = "", ""
	st.Done = append(st.Done, s.ID)
	r.audit(Event{Step: s.ID, Phase: "ok", Note: note})
	if err := r.Store.Save(*st); err != nil {
		return fmt.Errorf("save upgrade state after %s: %w", s.ID, err)
	}
	return nil
}

func (r *Runner) drain(ctx context.Context) (string, error) {
	if len(r.shape) == 0 {
		return "", errors.New("drain: the topic shape is unknown (capture-shape has not run in this process; resume re-runs it)")
	}
	rule := DefaultDrainRule(r.shape)
	if r.Rule != nil {
		rule = r.Rule(r.shape)
	}
	timeout := r.DrainTimeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	poll := r.Poll
	if poll <= 0 {
		// Samples agreeing over a span: with the default rule (3 samples, 20 s) the interval must be at least Span/(Samples-1), or the window of the last
		// samples can never be wide enough and the proof never holds.
		poll = rule.Span/time.Duration(max(rule.Samples-1, 1)) + time.Second
	}
	deadline := r.now().Add(timeout)
	var samples []Sample
	last := ""
	for {
		g, err := r.Exec.SampleGroup(ctx)
		if err != nil {
			last = err.Error()
			samples = nil // an unreadable moment breaks the run of agreeing samples
		} else {
			samples = append(samples, Sample{At: r.now(), Group: g})
			if len(samples) > 3*rule.Samples+10 {
				samples = samples[len(samples)-(3*rule.Samples+10):]
			}
			if err := stillWriting(samples, rule); err != nil {
				return "", err
			}
			ok, why := Drained(samples, rule)
			if ok {
				return fmt.Sprintf("drained: %d samples agree", rule.Samples), nil
			}
			last = why
		}
		if !r.now().Before(deadline) {
			return "", fmt.Errorf("not drained after %s: %s", timeout, last)
		}
		if err := r.sleep(ctx, poll); err != nil {
			return "", err
		}
	}
}

// ParseShapeNote parses the note of KindCaptureShape: TopicShape output "topic=partitions:replicas ..." back to topics.
func ParseShapeNote(note string) ([]TopicInfo, error) {
	var res []TopicInfo
	for _, f := range strings.Fields(note) {
		var name string
		var p, rep int
		i := strings.LastIndex(f, "=")
		if i <= 0 {
			return nil, fmt.Errorf("capture-shape note: bad entry %q", f)
		}
		name = f[:i]
		if _, err := fmt.Sscanf(f[i+1:], "%d:%d", &p, &rep); err != nil || p < 1 || rep < 1 {
			return nil, fmt.Errorf("capture-shape note: bad shape in %q", f)
		}
		res = append(res, TopicInfo{Name: name, Partitions: p, Replicas: rep})
	}
	if len(res) == 0 {
		return nil, errors.New("capture-shape note: no topics")
	}
	return res, nil
}
