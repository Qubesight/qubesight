// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBroker simulates the rpk of one broker container: it keeps the cluster property and answers `rpk cluster config get|set`.
type fakeBroker struct {
	mu       sync.Mutex
	value    string // "true" | "false" | free text for an unexpected answer
	getErr   error  // rpk get fails (broker down, wrong credentials, property unknown ...)
	setErr   error
	setStick bool // the write is accepted but the value does not change
	execs    []string
	sets     []string
	replicas []Replica
	listErr  error
}

func newFakeBroker(value string) *fakeBroker {
	return &fakeBroker{value: value, replicas: []Replica{{ID: "b1", Name: "qubesight_redpanda", Service: "redpanda", State: "running", Health: "healthy"}}}
}

func (f *fakeBroker) Exec(ctx context.Context, id string, argv ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(argv, " ")
	f.execs = append(f.execs, line)
	switch line {
	case "rpk cluster config get enable_metrics_reporter":
		if f.getErr != nil {
			return "", f.getErr
		}
		return f.value + "\n", nil
	case "rpk cluster config set enable_metrics_reporter false":
		f.sets = append(f.sets, line)
		if f.setErr != nil {
			return "", f.setErr
		}
		if !f.setStick {
			f.value = "false"
		}
		return "Successfully updated configuration. New configuration version is 7.\n", nil
	}
	return "", fmt.Errorf("unexpected exec %q", line)
}

func (f *fakeBroker) list(ctx context.Context) ([]Replica, error) {
	return f.replicas, f.listErr
}

func (f *fakeBroker) watch(logs *[]string) *BrokerReportWatch {
	return &BrokerReportWatch{
		Docker: f, Broker: f.list,
		Logf: func(format string, args ...any) { *logs = append(*logs, fmt.Sprintf(format, args...)) },
	}
}

func TestBrokerReportAlreadyOffWritesNothing(t *testing.T) {
	f := newFakeBroker("false")
	var logs []string
	w := f.watch(&logs)
	next := w.Once(context.Background(), time.Now())
	if len(f.sets) != 0 {
		t.Fatalf("no write expected, got %v", f.sets)
	}
	if len(f.execs) != 1 {
		t.Fatalf("one read expected, got %v", f.execs)
	}
	if v := w.View(); v.State != BrokerReportOff || v.Changed {
		t.Fatalf("view = %+v", v)
	}
	if next != brokerReportEvery {
		t.Fatalf("next = %v", next)
	}
	if len(logs) != 0 {
		t.Fatalf("nothing to log when it was already off: %v", logs)
	}
}

func TestBrokerReportOnIsSwitchedOffExactlyOnce(t *testing.T) {
	f := newFakeBroker("true")
	var logs []string
	w := f.watch(&logs)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	w.Once(context.Background(), now)
	if len(f.sets) != 1 || f.sets[0] != "rpk cluster config set enable_metrics_reporter false" {
		t.Fatalf("exactly one write of exactly this property expected, got %v", f.sets)
	}
	// read, write, read back: nothing else is run
	if len(f.execs) != 3 {
		t.Fatalf("execs = %v", f.execs)
	}
	v := w.View()
	if v.State != BrokerReportOff || !v.Changed || v.ChangedAt != "2026-12-15T10:00:00Z" {
		t.Fatalf("view = %+v", v)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "enable_metrics_reporter was true") {
		t.Fatalf("one log line expected: %v", logs)
	}
	// the next daily round finds it off: no write, no log, and the change stays on record
	w.Once(context.Background(), now.Add(24*time.Hour))
	if len(f.sets) != 1 || len(logs) != 1 {
		t.Fatalf("second round must be quiet: sets=%v logs=%v", f.sets, logs)
	}
	if v := w.View(); !v.Changed || v.ChangedAt != "2026-12-15T10:00:00Z" || v.State != BrokerReportOff {
		t.Fatalf("view after second round = %+v", v)
	}
}

func TestBrokerReportBrokerDownRetriesWithoutNoise(t *testing.T) {
	f := newFakeBroker("true")
	f.replicas = []Replica{{ID: "b1", Service: "redpanda", State: "restarting"}}
	var logs []string
	w := f.watch(&logs)
	for i := 0; i < 5; i++ {
		if next := w.Once(context.Background(), time.Now()); next != brokerReportRetry {
			t.Fatalf("a broker that is down is retried after %v, got %v", brokerReportRetry, next)
		}
	}
	if len(f.execs) != 0 {
		t.Fatalf("nothing may run in a container that is not ready: %v", f.execs)
	}
	if len(logs) != 1 {
		t.Fatalf("the state change is logged once, not every round: %v", logs)
	}
	if v := w.View(); v.State != BrokerReportUnreachable {
		t.Fatalf("view = %+v", v)
	}
	// the broker comes back: the next round switches it off and says so
	f.replicas = []Replica{{ID: "b1", Service: "redpanda", State: "running", Health: "healthy"}}
	w.Once(context.Background(), time.Now())
	if len(f.sets) != 1 || w.View().State != BrokerReportOff || !w.View().Changed {
		t.Fatalf("sets=%v view=%+v", f.sets, w.View())
	}
	if len(logs) != 2 {
		t.Fatalf("logs = %v", logs)
	}
}

func TestBrokerReportNoContainerListingAndRpkFailureDoNotPanic(t *testing.T) {
	f := newFakeBroker("true")
	f.listErr = errors.New("docker unavailable")
	var logs []string
	w := f.watch(&logs)
	w.Once(context.Background(), time.Now())
	if w.View().State != BrokerReportUnreachable {
		t.Fatalf("view = %+v", w.View())
	}
	f.listErr = nil
	f.getErr = &CmdError{Cmd: "docker exec", Code: 1, Stderr: "unable to connect to 127.0.0.1:9644: connection refused"}
	for i := 0; i < 3; i++ {
		w.Once(context.Background(), time.Now())
	}
	v := w.View()
	if v.State != BrokerReportUnreachable || !strings.Contains(v.Detail, "connection refused") {
		t.Fatalf("view = %+v", v)
	}
	if len(f.sets) != 0 {
		t.Fatalf("no write when the value could not be read: %v", f.sets)
	}
	if len(logs) != 2 { // docker unavailable, then the rpk failure: two different states, each once
		t.Fatalf("logs = %v", logs)
	}
}

func TestBrokerReportUnexpectedAnswerIsReportedOnce(t *testing.T) {
	f := newFakeBroker("[1 2 3]")
	var logs []string
	w := f.watch(&logs)
	for i := 0; i < 4; i++ {
		if next := w.Once(context.Background(), time.Now()); next != brokerReportRetryErr {
			t.Fatalf("next = %v", next)
		}
	}
	if len(f.sets) != 0 {
		t.Fatalf("an answer that is not true/false must not trigger a write: %v", f.sets)
	}
	if v := w.View(); v.State != BrokerReportError || !strings.Contains(v.Detail, "unexpected answer") {
		t.Fatalf("view = %+v", v)
	}
	if len(logs) != 1 {
		t.Fatalf("logged once: %v", logs)
	}
}

func TestBrokerReportWriteThatDoesNotTakeIsAnError(t *testing.T) {
	f := newFakeBroker("true")
	f.setStick = true
	var logs []string
	w := f.watch(&logs)
	w.Once(context.Background(), time.Now())
	v := w.View()
	if v.State != BrokerReportError || v.Changed || !strings.Contains(v.Detail, "still true") {
		t.Fatalf("view = %+v", v)
	}
	if len(logs) != 1 || strings.Contains(logs[0], "set it to false") {
		t.Fatalf("must not claim success: %v", logs)
	}

	g := newFakeBroker("true")
	g.setErr = &CmdError{Cmd: "docker exec", Code: 1, Stderr: "error setting property: 403 Forbidden"}
	logs = nil
	w = g.watch(&logs)
	w.Once(context.Background(), time.Now())
	if v := w.View(); v.State != BrokerReportError || !strings.Contains(v.Detail, "403") {
		t.Fatalf("view = %+v", v)
	}
	if len(g.sets) != 1 {
		t.Fatalf("one attempt per round, got %v", g.sets)
	}
}

func TestBrokerReportPropertyAbsentIsNotAnError(t *testing.T) {
	f := newFakeBroker("true")
	f.getErr = &CmdError{Cmd: "docker exec", Code: 1, Stderr: `property "enable_metrics_reporter" not found`}
	var logs []string
	w := f.watch(&logs)
	if next := w.Once(context.Background(), time.Now()); next != brokerReportEvery {
		t.Fatalf("next = %v", next)
	}
	if w.View().State != BrokerReportAbsent || len(f.sets) != 0 {
		t.Fatalf("view=%+v sets=%v", w.View(), f.sets)
	}
}

func TestBrokerReportWaitsWhileAnUpdateRuns(t *testing.T) {
	f := newFakeBroker("true")
	var logs []string
	w := f.watch(&logs)
	w.Busy = func() bool { return true }
	w.Once(context.Background(), time.Now())
	if len(f.execs) != 0 || w.View().State != BrokerReportUnknown {
		t.Fatalf("nothing may run during an update: %v %+v", f.execs, w.View())
	}
}

func TestBrokerReportNilWatchIsHarmless(t *testing.T) {
	var w *BrokerReportWatch
	w.Kick()
	if w.View() != nil {
		t.Fatal("a nil watch publishes nothing")
	}
}

func TestBrokerReportRunStopsOnContext(t *testing.T) {
	f := newFakeBroker("true")
	var logs []string
	w := f.watch(&logs)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for w.View().State != BrokerReportOff && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if w.View().State != BrokerReportOff {
		t.Fatalf("view = %+v", w.View())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop")
	}
}
