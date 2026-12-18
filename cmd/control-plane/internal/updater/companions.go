// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"log"
	"strings"
	"time"
)

// Companion services: optional services that run the image of a managed service (compose shares the image variable) but are
// never part of a patch plan. The assistant runs the control-plane image (llama-server is inside it, "assistant" compose
// profile). Before 2.0.104 no step recreated it, so on the install.sh node it kept the image it was first created with: the
// lab's source node ran its assistant on control-plane:2.0.80 while everything else was on 2.0.103 (wizard nodes were fine,
// their cluster agent recreates every app service, appServiceImages in the api package).
//
// After a successful patch or rollback the updater recreates a companion that is RUNNING on another image than the one the
// run committed for its parent. A companion that is not running (profile off, stopped by the operator) is left alone, so a
// disabled assistant stays disabled. A failure is a warning, not a failed run: the assistant is optional and the patch itself
// already passed its checks.
var companionServices = map[string][]string{"control-plane": {"assistant"}}

// imageVarOf is the compose image variable a service runs: its own for managed services, the parent's for companions.
func imageVarOf(service string) string {
	if m, ok := meta[service]; ok {
		return m.Var
	}
	for parent, cs := range companionServices {
		for _, c := range cs {
			if c == service {
				return meta[parent].Var
			}
		}
	}
	return ""
}

// followCompanions brings running companions onto the image the run committed for their parent.
func (e *Engine) followCompanions(ctx context.Context, rr *runtimeRun) {
	for _, ps := range rr.run.Services {
		for _, c := range companionServices[ps.Name] {
			reps, err := e.Docker.Replicas(ctx, c)
			if err != nil {
				e.warn(rr, "post_verify", "companion.inspect", map[string]string{"service": c, "error": err.Error()},
					"Could not inspect the "+c+" service: "+err.Error())
				continue
			}
			running, stale := false, false
			for _, r := range reps {
				if r.Running() {
					running = true
					if !ps.Target.Same(r.ImageID) {
						stale = true
					}
				}
			}
			if !running || !stale {
				continue
			}
			v := meta[ps.Name].Var
			ref := ReadEnvValue(e.Cfg.EnvFile, v) // what the commit step pinned (tag, or image id on a rollback)
			if ref == "" {
				if ref = ps.Target.Ref; ref == "" {
					ref = ps.Target.PinRef()
				}
			}
			if err := e.Docker.Recreate(ctx, c, map[string]string{v: ref}); err != nil {
				e.warn(rr, "post_verify", "companion.failed", map[string]string{"service": c, "error": err.Error()},
					"Could not move "+c+" to the new image; it keeps running on the previous one: "+err.Error())
				continue
			}
			e.info(rr, "post_verify", "companion.recreated", map[string]string{"service": c, "image": ref},
				c+" now runs the new "+ps.Name+" image ("+ref+")")
		}
	}
}

// ImageDrift is a running QubeSight container whose image is not the one configured for its service in .env.
type ImageDrift struct {
	Service    string `json:"service"`
	Container  string `json:"container"`
	Running    string `json:"running"`
	Configured string `json:"configured"`
}

// driftServices are checked against .env: the managed services and their companions.
func driftServices() []string {
	out := append([]string(nil), managedServices...)
	for _, p := range managedServices {
		out = append(out, companionServices[p]...)
	}
	return out
}

// normRef drops the registry prefixes Docker and Podman add or leave out ("docker.io/qubesight/x:1" = "qubesight/x:1").
func normRef(ref string) string {
	ref = strings.TrimSpace(ref)
	for _, p := range []string{"docker.io/", "index.docker.io/", "localhost/"} {
		ref = strings.TrimPrefix(ref, p)
	}
	return strings.TrimPrefix(ref, "library/")
}

// imageDrift compares every running replica with the image .env configures for its service. A service without an
// explicit variable is skipped (nothing to compare); a pin by image id compares the id. Not computed while a run is active
// (blue/green deliberately runs two images).
func (e *Engine) imageDrift(ctx context.Context) []ImageDrift {
	var out []ImageDrift
	for _, s := range driftServices() {
		v := imageVarOf(s)
		if v == "" {
			continue
		}
		want := ReadEnvValue(e.Cfg.EnvFile, v)
		if want == "" {
			continue
		}
		reps, err := e.Docker.Replicas(ctx, s)
		if err != nil {
			continue
		}
		for _, r := range reps {
			if !r.Running() {
				continue
			}
			if strings.HasPrefix(want, "sha256:") {
				if r.ImageID == want {
					continue
				}
			} else if normRef(r.Image) == normRef(want) {
				continue
			}
			out = append(out, ImageDrift{Service: s, Container: r.Name, Running: r.Image, Configured: want})
		}
	}
	return out
}

// Companion watch: a patch is executed by the updater that was installed BEFORE it (the new one only takes over at the
// end), so the first release that carries followCompanions cannot use it for its own apply; installs that already drifted
// (the lab's assistant on 2.0.80) would stay stale until the release after. The watch closes that gap: some time after the
// updater starts, and then periodically, a RUNNING companion whose image differs from the one .env configures for it is
// recreated on the configured image. Never during a run, at most once an hour per service, and never for a stopped one.
const (
	companionWatchFirst = 2 * time.Minute
	companionWatchEvery = 10 * time.Minute
	companionRetryGap   = time.Hour
)

// RunCompanionWatch runs until ctx ends.
func (e *Engine) RunCompanionWatch(ctx context.Context) {
	last := map[string]time.Time{}
	wait := companionWatchFirst
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = companionWatchEvery
		e.reconcileCompanions(ctx, last, time.Now())
	}
}

// reconcileCompanions recreates drifted, running companions (see RunCompanionWatch). It returns the services it recreated.
func (e *Engine) reconcileCompanions(ctx context.Context, last map[string]time.Time, now time.Time) []string {
	if e.Busy() || e.currentSummary() != nil {
		return nil
	}
	isCompanion := map[string]bool{}
	for _, cs := range companionServices {
		for _, c := range cs {
			isCompanion[c] = true
		}
	}
	var done []string
	seen := map[string]bool{}
	for _, d := range e.imageDrift(ctx) {
		if !isCompanion[d.Service] || seen[d.Service] {
			continue
		}
		seen[d.Service] = true
		if t, ok := last[d.Service]; ok && now.Sub(t) < companionRetryGap {
			continue
		}
		last[d.Service] = now
		if err := e.Docker.Recreate(ctx, d.Service, map[string]string{imageVarOf(d.Service): d.Configured}); err != nil {
			log.Printf("[updater] companion %s runs %s instead of %s and could not be recreated: %v", d.Service, d.Running, d.Configured, err)
			continue
		}
		log.Printf("[updater] companion %s moved from %s to the configured image %s", d.Service, d.Running, d.Configured)
		done = append(done, d.Service)
	}
	return done
}
