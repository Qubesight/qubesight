// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/qubesight/control-plane/internal/rpupgrade"
)

// The door of a single server (docs/plans/INFRA_UPGRADE_MECHANISM.md 5.3.1). The one outside Kafka port of the broker is published by docker-compose.yml as
// "${QS_KAFKA_PLAIN_BIND:-${BIND_PUBLIC:-0.0.0.0}}:${KAFKA_PORT:-9092}:9092". The step closes it by recreating the broker with QS_KAFKA_PLAIN_BIND=127.0.0.1 in the
// environment of the compose command (an environment value wins over .env, so .env is never edited and "the original bind" is whatever .env says, restored by
// recreating without the override). A sender on another machine then meets a refused connection, which a Filebeat retries without losing anything (a refused
// authorisation is NOT retried: docs/testing/2.0.141/lab-cluster/filebeat-quiesce). The internal listener (redpanda:29092: worker, Vector, the control plane) is
// not published and keeps working. The broker stays closed through the drain, the replacement and the bootstrap, and opens again in resume-input (forward) or
// restore-input / the broker's start of the rollback (way back).
//
// The record <state dir>/redpanda-door.json is written BEFORE the broker is recreated: "the door may be closed". It is what the way back and the start of the update
// service look at, so an update service that dies in the middle cannot leave the install closed for good: the rerun continues from its saved step and opens it
// (resume-input), the way back opens it, and a record with no saved job state behind it is opened at start (recoverRedpandaDoor). The rerun does not wait for an
// operator: the update service continues an unfinished job with intake down by itself when it starts (infra_redpanda_continue.go).

// rpDoorEnv is the compose environment that closes the outside Kafka port of the single server.
var rpDoorEnv = map[string]string{"QS_KAFKA_PLAIN_BIND": "127.0.0.1"}

type rpDoorRecord struct {
	ClosedAt string `json:"closed_at"`
	// Env is what was set to close it (for the operator reading the file).
	Env map[string]string `json:"env"`
}

func (e *Engine) rpDoorPath() string { return filepath.Join(e.Store.Dir, "redpanda-door.json") }

func (e *Engine) rpDoorMarked() bool {
	if e.Store == nil {
		return false
	}
	_, err := os.Stat(e.rpDoorPath())
	return err == nil
}

func (e *Engine) rpDoorMark() error {
	return writeJSON(e.rpDoorPath(), &rpDoorRecord{ClosedAt: time.Now().UTC().Format(time.RFC3339), Env: rpDoorEnv}, 0o600)
}

func (e *Engine) rpDoorClear() {
	if err := os.Remove(e.rpDoorPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("[updater] redpanda door: the record could not be removed: %v", err)
	}
}

// rpDownPolls: how many looks (infraPoll apart) may find the broker container exited, dead or restarting before the wait gives up. A container that is starting is
// "running"; one that has exited (stopped by hand, killed, crashing at start) does not come back by waiting, and every minute the wait goes on the outside Kafka port is
// closed and the senders retry (found on AWS, 2.0.141 single-door test: the new broker was stopped, the step waited the whole 15 minutes before the rollback).
const rpDownPolls = 5

// rpRestartLimit: how often the engine may restart the broker container during one wait before the wait gives up. A broker that cannot start (a data directory it
// cannot write, found on AWS on Podman with SELinux enforcing: 1000+ restarts in 7 minutes) is "running" at most polls, so the state check above never sees it.
const rpRestartLimit = 3

// waitBrokerHealthy waits until the broker container runs and reports Healthy: true. It gives up early when the container is down (exited, dead or crash-looping).
func (x *rpExec) waitBrokerHealthy(ctx context.Context) error {
	e := x.e()
	down := 0
	baseline := -1
	var fatal error
	err := infraWait(ctx, infraAnswerWait, func() (bool, string) {
		r, ok := e.brokerReplica(ctx)
		if ok {
			if baseline < 0 {
				baseline = r.Restarts
			}
			if r.Restarts-baseline >= rpRestartLimit && !r.Ready() {
				fatal = fmt.Errorf("the broker container keeps restarting (%d restarts while waiting) and does not start: not waiting for it any longer", r.Restarts-baseline)
				return true, ""
			}
		}
		if !ok || !r.Running() {
			if ok && (r.State == "exited" || r.State == "dead" || r.State == "restarting") {
				down++
				if down >= rpDownPolls {
					fatal = fmt.Errorf("the broker container is %s and does not start: not waiting for it any longer", r.State)
					return true, ""
				}
			}
			return false, "the broker is not running"
		}
		out, err := e.rpk(ctx, r.ID, "cluster", "health")
		if err != nil {
			return false, err.Error()
		}
		h, found := rpupgrade.ParseClusterHealthy(out)
		return h && found, "the broker does not report Healthy: true yet"
	})
	if err != nil {
		return err
	}
	return fatal
}

// closeDoor recreates the (old) broker with the outside Kafka port published on loopback only and waits until it is healthy. It is repeatable: a rerun records
// again and recreates again. When the recreate itself fails the broker is put back on its original bind before the error goes up, so the way back finds a running
// broker.
func (x *rpExec) closeDoor(ctx context.Context) error {
	e := x.e()
	if err := e.rpDoorMark(); err != nil {
		return fmt.Errorf("the record of the closed Kafka port could not be written: %w", err)
	}
	if err := e.Docker.Recreate(ctx, "redpanda", rpDoorEnv); err != nil {
		x.reopenAfterFailedClose(ctx)
		return fmt.Errorf("the Kafka port could not be closed to outside senders (Redpanda could not be recreated): %w", err)
	}
	if err := x.waitBrokerHealthy(ctx); err != nil {
		x.reopenAfterFailedClose(ctx)
		return fmt.Errorf("the broker did not become healthy after its Kafka port was closed to outside senders: %w", err)
	}
	return nil
}

func (x *rpExec) reopenAfterFailedClose(ctx context.Context) {
	e := x.e()
	if err := e.Docker.Recreate(ctx, "redpanda", nil); err != nil {
		log.Printf("[updater] redpanda door: the broker could not be put back on its bind after a failed close: %v", err)
		return // the record stays: the way back and the start of the service open it
	}
	e.rpDoorClear()
}

// openDoor puts the broker back on its configured bind (the compose file and .env as the install has them) and removes the record. Without a record the door
// is open and nothing is done.
func (x *rpExec) openDoor(ctx context.Context) error {
	e := x.e()
	if !e.rpDoorMarked() {
		return nil
	}
	if err := e.Docker.Recreate(ctx, "redpanda", nil); err != nil {
		return fmt.Errorf("Redpanda could not be recreated on its configured address (the Kafka port is still closed to outside senders): %w", err)
	}
	if err := x.waitBrokerHealthy(ctx); err != nil {
		return fmt.Errorf("the broker did not become healthy on its configured address: %w", err)
	}
	e.rpDoorClear()
	return nil
}

// startNewBroker starts the target broker on the empty directory with the door still closed.
func (x *rpExec) startBroker(ctx context.Context, back bool) error {
	e := x.e()
	if back {
		// the old broker on its original bind
		if err := e.Docker.Recreate(ctx, "redpanda", nil); err != nil {
			return fmt.Errorf("Redpanda could not be started: %w", err)
		}
		e.rpDoorClear()
		return nil
	}
	if !e.rpDoorMarked() { // a job that was resumed after its record was lost: closed again, not open
		if err := e.rpDoorMark(); err != nil {
			return fmt.Errorf("the record of the closed Kafka port could not be written: %w", err)
		}
	}
	if err := e.Docker.Recreate(ctx, "redpanda", rpDoorEnv); err != nil {
		return fmt.Errorf("Redpanda could not be started: %w", err)
	}
	return nil
}

// recoverRedpandaDoor runs at start of the update service. A record with a saved job state behind it belongs to a job that is continued (or rolled back) by its
// rerun: the Redpanda screen shows it as unfinished and the preview says the Kafka port is closed. A record with no job state, or with a finished rollback, is
// an orphan (the service died between the record and the saved state, or after the way back): the broker is put back on its bind and Vector is started.
func (e *Engine) recoverRedpandaDoor(ctx context.Context) {
	if e.Store == nil {
		return
	}
	if e.rpAutoActive() { // an unfinished job with intake down is continued by the update service itself (infra_redpanda_continue.go)
		e.rpAutoContinue(ctx)
		return
	}
	if !e.rpDoorMarked() {
		return
	}
	if st, ok, _ := (rpStore{e.rpStatePath()}).Load(); ok && !st.RolledBack {
		log.Printf("[updater] redpanda door: the Kafka port is closed by an unfinished Redpanda job that the update service does not continue by itself any more (it stopped past the commit point or ran out of starts); start the job again from Update infrastructure to continue it")
		return
	}
	var lock *RunLock
	for i := 0; i < 60; i++ { // no infrastructure run starts in the middle of this
		l, err := e.Store.LockRun()
		if err == nil {
			lock = l
			break
		}
		if ctx.Err() != nil {
			return
		}
		sleepCtx(ctx, 5*time.Second)
	}
	if lock == nil {
		log.Printf("[updater] redpanda door: the run lock stayed busy; it is retried at the next start")
		return
	}
	defer lock.Unlock()
	for i := 0; i < 24; i++ { // the daemon may not be up yet after a reboot
		if _, err := e.Docker.Ping(ctx); err == nil {
			break
		}
		sleepCtx(ctx, 5*time.Second)
	}
	if !e.rpDoorMarked() { // closed by someone else while the lock was awaited
		return
	}
	x := &rpExec{d: &redpandaDriver{e}}
	if err := x.openDoor(ctx); err != nil {
		log.Printf("[updater] redpanda door: orphan record, the broker could not be reopened: %v", err)
		return
	}
	if err := x.startVector(ctx); err != nil {
		log.Printf("[updater] redpanda door: reopened; Vector could not be started: %v", err)
		return
	}
	log.Printf("[updater] redpanda door: an orphan record was found at start; the broker is back on its configured address and Vector runs")
}
