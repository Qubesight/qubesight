// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/vectorcheck"
)

// Vector configuration watchdog (2.0.103). Vector watches the configuration written by the control plane and reloads it itself
// (--watch-config). During a side-by-side transition, when the templates of two control planes go back and forth, the disk buffer
// of the Kafka output can stay locked on reload ("failed to lock buffer.lock"): Vector rejects the new configuration and keeps
// running with the old one, and this is fixed only when Vector is restarted (2.0.101 -> 2.0.102 lab install). Since the Docker
// socket on this node exists only in the updater service, the watchdog runs here:
//   - every minute (and immediately whenever an update / rollback finishes) it runs a fixed probe script in the Vector
//     container: the age of the file, the content digest, the digest loaded at the metrics endpoint; plus the last log lines
//     (vectorcheck.Evaluate);
//   - on two consecutive "stale" observations (vectorcheck.Tracker) it restarts Vector. For causes other than the lock error,
//     the configuration is first checked with "vector validate --no-environment": a Vector restarted with an invalid
//     configuration never starts, so it is better for it to keep ingesting logs with the old one (the alarm stays open).
//   - The restart is lossless: events not yet written to Kafka stay in the disk buffer (vector_data volume) and are sent when
//     Vector comes up. For plain TCP syslog lines that are in flight on the connection, see docs/INGEST_DELIVERY.md.
//   - It does not touch anything while an update is in progress (the services are changing anyway); limit: 10 min apart, at
//     most 3 restarts in 6 hours.

// vectorDocker is the narrow Docker surface the watchdog uses (a fake is substituted in tests).
type vectorDocker interface {
	Replicas(ctx context.Context, service string) ([]Replica, error)
	Exec(ctx context.Context, id string, argv ...string) (string, error)
	Logs(ctx context.Context, id string, tail int) (string, error)
	Restart(ctx context.Context, id string, grace time.Duration) error
}

// VectorWatch is the state of the watchdog.
type VectorWatch struct {
	Docker  vectorDocker
	Busy    func() bool // whether an update is in progress
	Every   time.Duration
	Grace   time.Duration // shutdown time granted to Vector on restart (the buffer is written to disk)
	Logf    func(format string, args ...any)
	tracker *vectorcheck.Tracker
	kick    chan struct{}
	once    sync.Once
	gaveUp  map[string]bool
	refused map[string]bool // an invalid configuration is recorded only once
}

func (w *VectorWatch) init() {
	w.once.Do(func() {
		if w.Every <= 0 {
			w.Every = time.Minute
		}
		if w.Grace <= 0 {
			w.Grace = 30 * time.Second
		}
		if w.Logf == nil {
			w.Logf = log.Printf
		}
		w.tracker = vectorcheck.NewTracker()
		w.kick = make(chan struct{}, 1)
		w.gaveUp = map[string]bool{}
		w.refused = map[string]bool{}
	})
}

// Kick starts the next check without waiting (an update / rollback has finished).
func (w *VectorWatch) Kick() {
	if w == nil {
		return
	}
	w.init()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Run, ctx bitene kadar denetler.
func (w *VectorWatch) Run(ctx context.Context) {
	w.init()
	t := time.NewTicker(w.Every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-w.kick:
		}
		w.Once(ctx, time.Now())
	}
}

// Once, bir denetim turudur.
func (w *VectorWatch) Once(ctx context.Context, now time.Time) {
	w.init()
	if w.Busy != nil && w.Busy() {
		return
	}
	reps, err := w.Docker.Replicas(ctx, "vector")
	if err != nil {
		return
	}
	for _, r := range reps {
		if !r.Running() {
			continue
		}
		w.check(ctx, r, now)
	}
}

func (w *VectorWatch) check(ctx context.Context, r Replica, now time.Time) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := w.Docker.Exec(cctx, r.ID, "sh", "-c", vectorcheck.ProbeScript)
	if err != nil {
		return // the container is restarting or the probe did not run: no decision is made
	}
	logs, _ := w.Docker.Logs(cctx, r.ID, 300)
	v := vectorcheck.Evaluate(vectorcheck.ParseProbe(out, logs, now))
	switch w.tracker.Observe(r.Name, v, now) {
	case vectorcheck.Wait:
		if !v.Stale {
			delete(w.gaveUp, r.Name)
			delete(w.refused, r.Name)
		}
		return
	case vectorcheck.GiveUp:
		if !w.gaveUp[r.Name] {
			w.gaveUp[r.Name] = true
			w.Logf("[vector-watch] %s: Vector yapılandırmayı yine yüklemedi (%s); yeniden başlatma sınırına ulaşıldı, elle bakılmalı", r.Name, v.Reason)
		}
		return
	case vectorcheck.NeedVerify:
		if _, err := w.Docker.Exec(cctx, r.ID, "vector", "validate", "--no-environment", vectorcheck.ConfigPath); err != nil {
			if w.refused[r.Name] {
				return
			}
			w.refused[r.Name] = true
			w.Logf("[vector-watch] %s: Vector diskteki yapılandırmayı yüklemedi (%s) ama yapılandırma doğrulanamadı; yeniden başlatılmıyor (eskisiyle log almaya devam eder): %s",
				r.Name, v.Reason, firstLine(err.Error()))
			return
		}
	}
	w.Logf("[vector-watch] %s: Vector diskteki yapılandırmayı yüklemedi (%s, kilit=%v, özet=%s); yeniden başlatılıyor (Kafka'ya yazılmamış olaylar disk tamponunda kalır)",
		r.Name, v.Reason, v.Lock, v.Want)
	if err := w.Docker.Restart(ctx, r.ID, w.Grace); err != nil {
		w.Logf("[vector-watch] %s: yeniden başlatılamadı: %v", r.Name, err)
		return
	}
	w.tracker.Restarted(r.Name, now)
	delete(w.refused, r.Name)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
