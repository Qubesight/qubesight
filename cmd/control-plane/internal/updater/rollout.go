// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/gwstate"
	"github.com/qubesight/control-plane/internal/patch"
)

func replicaURL(r Replica, port int) string { return fmt.Sprintf("http://%s:%d", r.Name, port) }

// partition splits a service's containers into those on the target image and those on any other image.
func partition(reps []Replica, target ImageRef) (onTarget, other []Replica) {
	for _, r := range reps {
		if target.Same(r.ImageID) {
			onTarget = append(onTarget, r)
		} else {
			other = append(other, r)
		}
	}
	return
}

func running(reps []Replica) []Replica {
	var out []Replica
	for _, r := range reps {
		if r.Running() {
			out = append(out, r)
		}
	}
	return out
}

func alive(reps []Replica) []Replica {
	var out []Replica
	for _, r := range reps {
		switch r.State {
		case "running", "created", "restarting":
			out = append(out, r)
		}
	}
	return out
}

// discard stops a replica gracefully (a crash-looping one included: "restarting" counts as running for Docker) and removes it.
func (e *Engine) discard(ctx context.Context, r Replica, grace time.Duration) error {
	switch r.State {
	case "exited", "created", "dead":
	default:
		if err := e.Docker.Stop(ctx, r.ID, grace); err != nil {
			return fmt.Errorf("stopping %s: %w", r.Name, err)
		}
	}
	if err := e.Docker.Remove(ctx, r.ID); err != nil {
		return fmt.Errorf("removing %s: %w", r.Name, err)
	}
	return nil
}

func envFor(service, image string) map[string]string {
	return map[string]string{meta[service].Var: image}
}

// ---- blue/green steps ----

// svcStart starts replicas on the new image next to the running ones (the old ones are not touched).
func (e *Engine) svcStart(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	reps, err := e.Docker.Replicas(ctx, ps.Name)
	if err != nil {
		return err
	}
	newR, oldR := partition(reps, ps.Target)
	want := len(running(oldR))
	if want == 0 {
		want = 1
	}
	have := len(alive(newR))
	if have >= want {
		e.info(rr, ps.Name+".start", "service.already_started", map[string]string{"service": ps.Name}, ps.Name+": the new replica already exists")
		return nil
	}
	total := len(alive(reps)) + (want - have)
	if err := e.verifiedTag(ctx, ps); err != nil {
		return err
	}
	// Until the switch the gateway must route by the running replica's own name: the service name resolves to every
	// replica, so a freshly started one would receive requests before anybody has checked it.
	if m := meta[ps.Name]; m.GW != "" && e.GW != nil {
		if or := running(oldR); len(or) > 0 {
			gen, err := e.GW.SetPin(ctx, m.GW, gwstate.Upstream{Primary: replicaURL(or[0], m.Port)})
			if err != nil {
				return fmt.Errorf("pointing the gateway at the running %s replica: %w", ps.Name, err)
			}
			if err := e.GW.WaitApplied(ctx, gen, e.Cfg.Timeouts.GatewayAck); err != nil {
				return err
			}
		}
	}
	e.info(rr, ps.Name+".start", "service.starting", map[string]string{"service": ps.Name, "image": ps.Target.Ref, "replicas": strconv.Itoa(total)},
		fmt.Sprintf("Starting a %s replica on %s next to the running one", ps.Name, ps.Target.Ref))
	if err := e.Docker.ScaleUp(ctx, ps.Name, total, envFor(ps.Name, ps.Target.Ref)); err != nil {
		return fmt.Errorf("starting the new %s replica: %w", ps.Name, err)
	}
	return nil
}

func (e *Engine) logsOf(ctx context.Context, r Replica) string {
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := e.Docker.Logs(lctx, r.ID, 20)
	if err != nil {
		return ""
	}
	return truncate(redact(out), 1500)
}

// svcHealthy waits for the new replicas to pass their health checks.
func (e *Engine) svcHealthy(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	timeout := e.Cfg.Timeouts.Healthy
	if meta[ps.Name].Worker {
		timeout = e.Cfg.Timeouts.Worker
	}
	var want int
	return e.wait(ctx, rr, timeout, ps.Name+" to become healthy", func() (bool, string, error) {
		reps, err := e.Docker.Replicas(ctx, ps.Name)
		if err != nil {
			return false, "", err
		}
		newR, oldR := partition(reps, ps.Target)
		if want == 0 {
			want = len(running(oldR))
			if want == 0 {
				want = 1
			}
		}
		ready := 0
		for _, r := range newR {
			if r.Failed() {
				what := firstNonEmpty(r.Health, r.State)
				if r.State == "restarting" || r.State == "exited" || r.State == "dead" {
					what = r.State
				}
				return false, "", fmt.Errorf("the new %s replica is %s (it cannot become healthy): %s", ps.Name, what, e.logsOf(ctx, r))
			}
			if r.Ready() {
				ready++
			}
		}
		return ready >= want, fmt.Sprintf("%d of %d new replicas healthy", ready, want), nil
	})
}

// execOK runs a check command inside a replica and returns its output.
func (e *Engine) execIn(ctx context.Context, r Replica, argv []string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return e.Docker.Exec(cctx, r.ID, argv...)
}

type versionDoc struct {
	Version string `json:"version"`
}

// svcCanary probes each new replica directly (not through the gateway) and verifies it runs the expected release.
func (e *Engine) svcCanary(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	m := meta[ps.Name]
	reps, err := e.Docker.Replicas(ctx, ps.Name)
	if err != nil {
		return err
	}
	newR, _ := partition(reps, ps.Target)
	checked := 0
	for _, r := range newR {
		if !r.Ready() {
			continue
		}
		if len(m.Ready) > 0 {
			if err := e.wait(ctx, rr, 60*time.Second, ps.Name+" readiness", func() (bool, string, error) {
				_, err := e.execIn(ctx, r, m.Ready)
				if err != nil {
					return false, truncate(redact(err.Error()), 120), nil
				}
				return true, "", nil
			}); err != nil {
				return fmt.Errorf("the new %s replica did not pass its readiness probe: %w", ps.Name, err)
			}
		}
		// A rollback starts the exact image ids recorded before the patch; those builds can legitimately report an older
		// per-image version than the release label (a partial patch leaves untouched services on their own build), so only
		// a forward patch compares the reported version with the one the signed manifest declares.
		if len(m.Version) > 0 && rr.run.Kind == KindPatch {
			out, err := e.execIn(ctx, r, m.Version)
			if err != nil {
				return fmt.Errorf("could not read the version of the new %s replica: %w", ps.Name, err)
			}
			var vd versionDoc
			if json.Unmarshal([]byte(strings.TrimSpace(out)), &vd) == nil && vd.Version != "" {
				if vd.Version != rr.run.ToVersion {
					return fmt.Errorf("the new %s replica reports version %s, the patch declares %s", ps.Name, vd.Version, rr.run.ToVersion)
				}
			} else {
				e.warn(rr, ps.Name+".canary", "canary.noversion", map[string]string{"service": ps.Name}, ps.Name+" does not report a version; the image id match is the only identity check")
			}
		}
		checked++
	}
	if checked == 0 {
		return fmt.Errorf("no ready %s replica to check", ps.Name)
	}
	if m.Worker {
		if err := e.workerGroupJoined(ctx, rr, ps, len(newR)); err != nil {
			return err
		}
	}
	e.info(rr, ps.Name+".canary", "canary.ok", map[string]string{"service": ps.Name}, ps.Name+": the new replica answers its probes and runs the declared release")
	return nil
}

var (
	groupMembersRe = regexp.MustCompile(`(?m)^MEMBERS\s+(\d+)`)
	groupStateRe   = regexp.MustCompile(`(?m)^STATE\s+(\S+)`)
	groupLagRe     = regexp.MustCompile(`(?m)^TOTAL-LAG\s+(\d+)`)
)

func (e *Engine) groupInfo(ctx context.Context) (members int, state string, lag int, err error) {
	reps, err := e.infraReplicas(ctx, "redpanda")
	if err != nil || len(reps) == 0 {
		return 0, "", 0, fmt.Errorf("redpanda is not available")
	}
	var id string
	for _, r := range reps {
		if r.Ready() {
			id = r.ID
		}
	}
	if id == "" {
		return 0, "", 0, fmt.Errorf("redpanda is not ready")
	}
	out, err := e.execIn(ctx, Replica{ID: id}, []string{"rpk", "group", "describe", e.Cfg.ConsumerGroup})
	if err != nil {
		return 0, "", 0, err
	}
	if m := groupMembersRe.FindStringSubmatch(out); m != nil {
		members, _ = strconv.Atoi(m[1])
	}
	if m := groupStateRe.FindStringSubmatch(out); m != nil {
		state = m[1]
	}
	if m := groupLagRe.FindStringSubmatch(out); m != nil {
		lag, _ = strconv.Atoi(m[1])
	}
	return members, state, lag, nil
}

// workerGroupJoined checks that the new worker joined the Kafka consumer group next to the old one. A broker that
// cannot be inspected downgrades this to a warning: the replica's own readiness probe has already passed.
func (e *Engine) workerGroupJoined(ctx context.Context, rr *runtimeRun, ps *PlanService, newCount int) error {
	err := e.wait(ctx, rr, 90*time.Second, "the new worker to join the consumer group", func() (bool, string, error) {
		members, state, _, gerr := e.groupInfo(ctx)
		if gerr != nil {
			return false, "", gerr
		}
		return members >= newCount && state == "Stable", fmt.Sprintf("members=%d state=%s", members, state), nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "timed out") {
			return fmt.Errorf("the new worker did not join the Kafka consumer group: %w", err)
		}
		e.warn(rr, ps.Name+".canary", "canary.group_unchecked", map[string]string{"error": truncate(err.Error(), 100)}, "The consumer group could not be inspected: "+truncate(redact(err.Error()), 100))
	}
	return nil
}

// svcSwitch moves traffic to the new replica while keeping the previous one as fallback.
func (e *Engine) svcSwitch(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	m := meta[ps.Name]
	reps, err := e.Docker.Replicas(ctx, ps.Name)
	if err != nil {
		return err
	}
	newR, oldR := partition(reps, ps.Target)
	var nr *Replica
	for i := range newR {
		if newR[i].Ready() {
			nr = &newR[i]
			break
		}
	}
	if nr == nil {
		return fmt.Errorf("no ready %s replica to switch to", ps.Name)
	}
	up := gwstate.Upstream{Primary: replicaURL(*nr, m.Port)}
	if oldRun := running(oldR); len(oldRun) > 0 {
		up.Fallback = replicaURL(oldRun[0], m.Port)
	}
	gen, err := e.GW.SetPin(ctx, m.GW, up)
	if err != nil {
		return fmt.Errorf("writing the gateway routing: %w", err)
	}
	if err := e.GW.WaitApplied(ctx, gen, e.Cfg.Timeouts.GatewayAck); err != nil {
		return err
	}
	if err := e.wait(ctx, rr, e.Cfg.Timeouts.GatewayAck, "the gateway to see the new replica healthy", func() (bool, string, error) {
		snap, err := e.GW.Snapshot(ctx)
		if err != nil {
			return false, "", err
		}
		s := snap.Services[m.GW]
		return s.Primary.URL == up.Primary && s.Primary.Healthy, "primary " + s.Primary.URL, nil
	}); err != nil {
		return err
	}
	e.info(rr, ps.Name+".switch", "switch.ok", map[string]string{"service": ps.Name, "to": nr.Name},
		fmt.Sprintf("Traffic for %s now goes to %s; the previous replica stays as fallback", ps.Name, nr.Name))
	return nil
}

// svcDrain waits for requests that are still running on the old replica to finish.
func (e *Engine) svcDrain(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	m := meta[ps.Name]
	if m.GW == "" || e.GW == nil {
		e.info(rr, ps.Name+".drain", "drain.graceful", map[string]string{"service": ps.Name}, ps.Name+": the old replica is stopped gracefully in the next step")
		return nil
	}
	err := e.wait(ctx, rr, e.Cfg.Timeouts.Drain, "in-flight requests to finish", func() (bool, string, error) {
		snap, err := e.GW.Snapshot(ctx)
		if err != nil {
			return false, "", err
		}
		s := snap.Services[m.GW]
		if s.Fallback == nil {
			return true, "", nil
		}
		return s.Fallback.InFlight == 0, fmt.Sprintf("%d requests still running on the old replica", s.Fallback.InFlight), nil
	})
	if err != nil && strings.Contains(err.Error(), "timed out") {
		e.warn(rr, ps.Name+".drain", "drain.timeout", map[string]string{"service": ps.Name}, "Some long-running requests were still open; they will be retried by their clients")
		return nil
	}
	if err == nil {
		e.info(rr, ps.Name+".drain", "drain.ok", map[string]string{"service": ps.Name}, ps.Name+": no requests are running on the old replica")
	}
	return err
}

// svcRetire stops and removes the old replicas (graceful stop) and drops the gateway fallback.
func (e *Engine) svcRetire(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	m := meta[ps.Name]
	reps, err := e.Docker.Replicas(ctx, ps.Name)
	if err != nil {
		return err
	}
	newR, oldR := partition(reps, ps.Target)
	if len(running(newR)) == 0 {
		return fmt.Errorf("refusing to retire the old %s replica: no replica on the new image is running", ps.Name)
	}
	for _, r := range oldR {
		e.info(rr, ps.Name+".retire", "retire.stopping", map[string]string{"service": ps.Name, "replica": r.Name}, "Stopping "+r.Name+" gracefully")
		if err := e.discard(ctx, r, m.Grace); err != nil {
			return err
		}
	}
	if m.GW != "" && e.GW != nil {
		if len(running(newR)) > 0 {
			if gen, err := e.GW.SetPin(ctx, m.GW, gwstate.Upstream{Primary: replicaURL(running(newR)[0], m.Port)}); err == nil {
				if err := e.GW.WaitApplied(ctx, gen, e.Cfg.Timeouts.GatewayAck); err != nil {
					return err
				}
			} else {
				return err
			}
		}
	}
	if m.Worker {
		err := e.wait(ctx, rr, 90*time.Second, "the consumer group to settle", func() (bool, string, error) {
			members, state, _, gerr := e.groupInfo(ctx)
			if gerr != nil {
				return true, "", nil // cannot inspect: the replica probes already passed
			}
			return members >= len(running(newR)) && state == "Stable", fmt.Sprintf("members=%d state=%s", members, state), nil
		})
		if err != nil {
			return err
		}
	}
	e.info(rr, ps.Name+".retire", "retire.ok", map[string]string{"service": ps.Name}, ps.Name+": the previous replica was retired")
	return nil
}

// ---- edge (recreate) and self-update steps ----

func (e *Engine) svcRecreate(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	if err := e.verifiedTag(ctx, ps); err != nil {
		return err
	}
	e.info(rr, ps.Name+".recreate", "recreate.start", map[string]string{"service": ps.Name}, "Replacing "+ps.Name+" in place (a short interruption of its listener is expected)")
	if err := e.Docker.Recreate(ctx, ps.Name, envFor(ps.Name, ps.Target.Ref)); err != nil {
		return fmt.Errorf("recreating %s: %w", ps.Name, err)
	}
	if err := e.wait(ctx, rr, e.Cfg.Timeouts.Healthy, ps.Name+" to become healthy", func() (bool, string, error) {
		reps, err := e.Docker.Replicas(ctx, ps.Name)
		if err != nil {
			return false, "", err
		}
		newR, _ := partition(reps, ps.Target)
		for _, r := range newR {
			if r.Failed() {
				return false, "", fmt.Errorf("the new %s container is %s: %s", ps.Name, firstNonEmpty(r.Health, r.State), e.logsOf(ctx, r))
			}
			if r.Ready() {
				return true, "", nil
			}
		}
		return false, "not ready yet", nil
	}); err != nil {
		return err
	}
	return e.svcCanary(ctx, rr, ps)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// svcSelf replaces the gateway (in place) or hands the run over to a new updater container.
func (e *Engine) svcSelf(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	reps, err := e.Docker.Replicas(ctx, ps.Name)
	if err != nil {
		return err
	}
	newR, _ := partition(reps, ps.Target)
	if len(running(newR)) > 0 && len(running(newR)) == len(running(reps)) {
		e.info(rr, ps.Name+".self", "self.done", map[string]string{"service": ps.Name}, ps.Name+" already runs the new image")
		return nil
	}
	if err := e.verifiedTag(ctx, ps); err != nil {
		return err
	}
	switch ps.Name {
	case "gateway":
		e.info(rr, ps.Name+".self", "self.gateway", nil, "Replacing the gateway (the front door is unavailable for a few seconds)")
		err := e.Docker.Recreate(ctx, "gateway", envFor("gateway", ps.Target.Ref))
		if err == nil {
			err = e.wait(ctx, rr, e.Cfg.Timeouts.Healthy, "the gateway to become healthy", func() (bool, string, error) {
				reps, err := e.Docker.Replicas(ctx, "gateway")
				if err != nil {
					return false, "", err
				}
				n, _ := partition(reps, ps.Target)
				for _, r := range n {
					if r.Ready() {
						return true, "", nil
					}
				}
				return false, "not ready yet", nil
			})
		}
		if err == nil {
			return nil
		}
		return e.keepOldGateway(ctx, rr, ps, err)
	case "updater":
		e.info(rr, ps.Name+".self", "self.updater", nil, "Handing the run over to the new updater")
		if err := e.Docker.SelfUpdate(ctx, ps.Target.Ref, rr.run.ID); err != nil {
			return fmt.Errorf("starting the updater hand-over: %w", err)
		}
		// This process is about to be replaced; wait to be stopped. The new updater resumes the run from its journal.
		select {
		case <-ctx.Done():
			return errHandoff
		case <-time.After(3 * time.Minute):
			return fmt.Errorf("the updater hand-over did not happen within 3 minutes")
		}
	}
	return nil
}

// errGatewayKeptOld ends the gateway step of a run whose release is otherwise fully in place: the new gateway did not come up healthy and the previous
// one runs again. It is not a failure of the run (the application, the UI and the worker are on the new release and healthy; the front door is the same
// one that served before): rolling the whole release back for it would take a working system away. The step is closed as skipped with the reason, a warning is
// logged and the standing notice shows the gateway as behind until a later patch replaces it.
type errGatewayKeptOld struct{ reason string }

func (e errGatewayKeptOld) Error() string { return e.reason }

// keepOldGateway puts the previous gateway image back after the new one did not become healthy and waits for it. Only the gateway moves: on a cluster
// every node has its own gateway (the node update runs the same step per node), so a bad image is undone on the node where it failed and nowhere else.
// .env keeps naming the previous image (the commit step wrote the new one), otherwise the next compose run would bring the failed image back.
// cause is the reason the new gateway was not accepted; it is returned unchanged when the old one cannot be restored (the run then rolls back as a whole).
func (e *Engine) keepOldGateway(ctx context.Context, rr *runtimeRun, ps *PlanService, cause error) error {
	if ctx.Err() != nil || errors.Is(cause, errAborted) || ps.Previous.ID == "" || ps.Target.Same(ps.Previous.ID) {
		return cause
	}
	e.warn(rr, ps.Name+".self", "self.gateway_revert", map[string]string{"error": truncate(cause.Error(), 160)},
		"The new gateway did not become healthy ("+cause.Error()+"): putting the previous gateway back, the rest of the release stays")
	if err := e.Docker.Recreate(ctx, "gateway", envFor("gateway", ps.Previous.ID)); err != nil {
		return fmt.Errorf("%w (the previous gateway could not be restored: %v)", cause, err)
	}
	if err := e.wait(ctx, rr, e.Cfg.Timeouts.Healthy, "the previous gateway to return", func() (bool, string, error) {
		reps, err := e.Docker.Replicas(ctx, "gateway")
		if err != nil {
			return false, "", err
		}
		o, _ := partition(reps, ps.Previous)
		for _, r := range o {
			if r.Ready() {
				return true, "", nil
			}
		}
		return false, "not ready yet", nil
	}); err != nil {
		return fmt.Errorf("%w (the previous gateway did not return: %v)", cause, err)
	}
	if ref := strings.TrimSpace(ps.Previous.Ref); ref != "" {
		if _, err := UpdateEnvFile(e.Cfg.EnvFile, map[string]string{meta["gateway"].Var: ref}); err != nil {
			return fmt.Errorf("%w (the previous gateway runs again but .env could not be reset: %v)", cause, err)
		}
	}
	return errGatewayKeptOld{reason: "the new gateway did not become healthy (" + truncate(cause.Error(), 160) + "); the previous gateway runs again"}
}

// ---- rollback ----

// rollback restores the previous release after a failure: .env first (when already committed), then every service in
// reverse order, then the gateway routing.
func (e *Engine) rollback(ctx context.Context, rr *runtimeRun) {
	run := rr.run
	rr.with(e.Store, func(r *Run) { r.State = RunRollingBack })
	e.logEvent(rr, "warn", "", "rollback.start", nil, "Rolling back to the previous release")
	// A cancelled run context (updater shutdown) must not abandon a rollback half way: finish with a fresh one,
	// but stay resumable when the whole updater is stopping.
	if ctx.Err() != nil {
		return
	}
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if rr.isCommitted() {
		if data, err := readFileLimited(run.BackupDir + "/env.snapshot"); err == nil {
			note(atomicWritePreserving(e.Cfg.EnvFile, data, 0o600))
		} else {
			note(fmt.Errorf("restoring .env: %w", err))
		}
		// forget the release record this run wrote
		if data, err := readFileLimited(run.BackupDir + "/release.snapshot.json"); err == nil {
			var prev Release
			if uerr := json.Unmarshal(data, &prev); uerr != nil {
				// An unreadable snapshot says nothing about the previous record: keep the current one rather than delete it.
				note(fmt.Errorf("restoring release record: snapshot unreadable: %w", uerr))
			} else if prev.Version != "" {
				note(e.Store.SaveRelease(&prev))
				_ = syncVersionFile(e.Cfg.StackDir, prev.Version) // best effort
			} else {
				_ = os.Remove(e.Store.releaseFile())
			}
		} else {
			note(fmt.Errorf("restoring release record: %w", err))
		}
		rr.with(e.Store, func(r *Run) { r.Committed = false })
	}

	for i := len(run.Services) - 1; i >= 0; i-- {
		ps := &run.Services[i]
		if ps.Previous.ID == "" || ps.Target.Same(ps.Previous.ID) || ps.Strategy == patch.StrategySelf && ps.Name == "updater" {
			continue
		}
		if ctx.Err() != nil {
			return // updater is shutting down: the run stays in rolling_back and resumes later
		}
		if err := e.rollbackService(ctx, rr, ps); err != nil {
			e.logEvent(rr, "error", ps.Name, "rollback.service_failed", map[string]string{"service": ps.Name, "error": truncate(err.Error(), 200)}, "Rollback of "+ps.Name+" failed: "+err.Error())
			note(err)
		}
	}
	if ctx.Err() != nil {
		return
	}
	if e.GW != nil {
		if gen, err := e.GW.ClearPins(ctx); err != nil {
			note(err)
		} else if err := e.GW.WaitApplied(ctx, gen, e.Cfg.Timeouts.GatewayAck); err != nil {
			e.logEvent(rr, "warn", "", "rollback.gateway", map[string]string{"error": truncate(err.Error(), 120)}, "Gateway did not confirm DNS routing: "+err.Error())
		}
	}
	for i := range run.Steps {
		if run.Steps[i].Status == StepDone || run.Steps[i].Status == StepRunning {
			e.markStep(rr, &run.Steps[i], StepRolledBack, "")
		}
	}
	if firstErr != nil {
		e.logEvent(rr, "error", "", "rollback.failed", map[string]string{"error": truncate(firstErr.Error(), 200)}, "The automatic rollback did not complete: "+firstErr.Error())
		e.finish(rr, RunFailed, "")
		return
	}
	e.logEvent(rr, "info", "", "rollback.ok", nil, "The previous release is running again")
	e.finish(rr, RunRolledBack, "")
}

// rollbackService makes sure a replica of the previous image is serving and removes every replica on the target image.
func (e *Engine) rollbackService(ctx context.Context, rr *runtimeRun, ps *PlanService) error {
	m := meta[ps.Name]
	reps, err := e.Docker.Replicas(ctx, ps.Name)
	if err != nil {
		return err
	}
	newR, oldR := partition(reps, ps.Target)
	if len(newR) == 0 {
		return nil // never started or already gone
	}
	switch ps.Strategy {
	case patch.StrategyRecreate:
		if err := e.Docker.Recreate(ctx, ps.Name, envFor(ps.Name, ps.Previous.ID)); err != nil {
			return err
		}
		return e.wait(ctx, rr, e.Cfg.Timeouts.Healthy, ps.Name+" to return", func() (bool, string, error) {
			rs, err := e.Docker.Replicas(ctx, ps.Name)
			if err != nil {
				return false, "", err
			}
			o, _ := partition(rs, ps.Previous)
			for _, r := range o {
				if r.Ready() {
					return true, "", nil
				}
			}
			return false, "not ready yet", nil
		})
	case patch.StrategySelf:
		if ps.Name == "gateway" {
			return e.Docker.Recreate(ctx, "gateway", envFor("gateway", ps.Previous.ID))
		}
		return nil
	}

	// blue/green: bring the old image back when it was already retired, route to it, then remove the new replicas.
	if len(running(oldR)) == 0 {
		total := len(alive(reps)) + 1
		e.info(rr, ps.Name, "rollback.restart_old", map[string]string{"service": ps.Name}, "Starting "+ps.Name+" on the previous image again")
		if err := e.Docker.ScaleUp(ctx, ps.Name, total, envFor(ps.Name, ps.Previous.ID)); err != nil {
			return fmt.Errorf("restarting the previous %s image: %w", ps.Name, err)
		}
		if err := e.wait(ctx, rr, e.Cfg.Timeouts.Healthy+e.Cfg.Timeouts.Worker, "the previous "+ps.Name+" image to become healthy", func() (bool, string, error) {
			rs, err := e.Docker.Replicas(ctx, ps.Name)
			if err != nil {
				return false, "", err
			}
			o, _ := partition(rs, ps.Previous)
			for _, r := range o {
				if r.Ready() {
					return true, "", nil
				}
			}
			return false, "not ready yet", nil
		}); err != nil {
			return err
		}
		reps, _ = e.Docker.Replicas(ctx, ps.Name)
		newR, oldR = partition(reps, ps.Target)
	}
	if m.GW != "" && e.GW != nil {
		if or := running(oldR); len(or) > 0 {
			// Only move traffic back when the gateway was actually pointed at a new replica.
			switched := false
			if snap, err := e.GW.Snapshot(ctx); err == nil {
				cur := snap.Services[m.GW].Primary.URL
				for _, r := range newR {
					if cur == replicaURL(r, m.Port) {
						switched = true
					}
				}
			}
			if switched {
				up := gwstate.Upstream{Primary: replicaURL(or[0], m.Port)}
				if gen, err := e.GW.SetPin(ctx, m.GW, up); err == nil {
					_ = e.GW.WaitApplied(ctx, gen, e.Cfg.Timeouts.GatewayAck)
				}
			}
		}
	}
	for _, r := range newR {
		if err := e.discard(ctx, r, m.Grace); err != nil {
			return err
		}
	}
	return nil
}
