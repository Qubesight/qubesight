// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/brokerreport"
)

// Redpanda usage report switch (2.0.141): keeps the cluster property enable_metrics_reporter false on an installation made before 2.0.141 as soon as the
// updater of 2.0.141 runs (what the property does, how it is written and why through rpk in the broker container: internal/brokerreport). The update service is
// the only component with Docker access on a node installed by install.sh. Wizard-built cluster members have no update service; the control plane covers them over
// SSH (api/cluster_broker_report_ee.go).
//
//   - at start and then once a day (or after an update / rollback finished); a broker that is down or does not answer is retried every 5 minutes (1 hour for a
//     reply it does not understand) and the state change is logged once, not every round;
//   - it does nothing while an update is running;
//   - on a cluster every node's update service looks at its own broker; the property is cluster-wide, so the first one that finds it true sets it and the others
//     read false. Two nodes setting the same value at once is harmless (a config version bump), so no lock is taken.

// Aliases of the shared names (broker_report_test.go and /v1/state use them).
const (
	BrokerReportUnknown     = brokerreport.StateUnknown
	BrokerReportOff         = brokerreport.StateOff
	BrokerReportAbsent      = brokerreport.StateAbsent
	BrokerReportUnreachable = brokerreport.StateUnreachable
	BrokerReportError       = brokerreport.StateError

	brokerReportEvery    = brokerreport.Every
	brokerReportRetry    = brokerreport.Retry
	brokerReportRetryErr = brokerreport.RetryErr
)

// BrokerReportView is what GET /v1/state publishes (broker_usage_report).
type BrokerReportView = brokerreport.View

// brokerDocker is the narrow Docker surface the watch uses (a fake is substituted in tests).
type brokerDocker interface {
	Exec(ctx context.Context, id string, argv ...string) (string, error)
}

// BrokerReportWatch keeps enable_metrics_reporter false on this node's broker (and so on the whole cluster).
type BrokerReportWatch struct {
	Docker brokerDocker
	// Broker lists the broker containers of this node (compose service or the external container the operator named).
	Broker func(ctx context.Context) ([]Replica, error)
	Busy   func() bool // whether an update is in progress
	Logf   func(format string, args ...any)

	once    sync.Once
	kick    chan struct{}
	tracker brokerreport.Tracker
}

func (w *BrokerReportWatch) init() {
	w.once.Do(func() {
		if w.Logf == nil {
			w.Logf = log.Printf
		}
		w.kick = make(chan struct{}, 1)
		w.tracker.Logf, w.tracker.Prefix = w.Logf, "[updater] redpanda:"
	})
}

// Kick starts the next check without waiting (an update / rollback has finished). Safe on a nil watch.
func (w *BrokerReportWatch) Kick() {
	if w == nil {
		return
	}
	w.init()
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// View returns the current state (nil on a nil watch, so the field is left out of /v1/state).
func (w *BrokerReportWatch) View() *BrokerReportView {
	if w == nil {
		return nil
	}
	w.init()
	v := w.tracker.View()
	return &v
}

// Run checks until ctx ends: at once, then after the wait the last round asked for (or when kicked).
func (w *BrokerReportWatch) Run(ctx context.Context) {
	w.init()
	for {
		wait := w.Once(ctx, time.Now())
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-w.kick:
			t.Stop()
		case <-t.C:
		}
	}
}

// Once makes one check and returns how long to wait before the next.
func (w *BrokerReportWatch) Once(ctx context.Context, now time.Time) time.Duration {
	w.init()
	if w.Busy != nil && w.Busy() {
		return time.Minute
	}
	o := w.ensure(ctx)
	w.tracker.Record(o, now)
	return o.Next
}

func (w *BrokerReportWatch) ensure(ctx context.Context) brokerreport.Outcome {
	reps, err := w.Broker(ctx)
	if err != nil {
		return brokerreport.Outcome{State: BrokerReportUnreachable, Detail: "the broker container could not be listed", Next: brokerReportRetry}
	}
	id := ""
	for _, r := range reps {
		if r.Ready() {
			id = r.ID
			break
		}
	}
	if id == "" {
		return brokerreport.Outcome{State: BrokerReportUnreachable, Detail: "no healthy broker container", Next: brokerReportRetry}
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	return brokerreport.Ensure(cctx, func(c context.Context, argv ...string) (string, error) { return w.Docker.Exec(c, id, argv...) })
}

// NewBrokerReportWatch wires the watch to this engine's Docker, its broker lookup (including an external broker container) and its busy flag.
func (e *Engine) NewBrokerReportWatch() *BrokerReportWatch {
	return &BrokerReportWatch{
		Docker: e.Docker,
		Broker: func(ctx context.Context) ([]Replica, error) { return e.infraReplicas(ctx, "redpanda") },
		Busy:   e.Busy,
	}
}
