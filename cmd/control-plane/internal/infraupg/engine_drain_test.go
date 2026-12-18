// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// drainFake is the fake of engine_test.go with the optional drain step.
type drainFake struct {
	*fake
	drainErr  error
	drainNote string // a warn note the drain writes ("" = none)
}

func (d *drainFake) Drain(ctx context.Context, p Plan, note func(level, tr, en string)) error {
	d.rec("drain")
	if d.drainNote != "" {
		note("warn", d.drainNote, d.drainNote)
	}
	return d.drainErr
}

func runDrain(t *testing.T, p Plan, d *drainFake) (Result, error) {
	t.Helper()
	return Run(context.Background(), p, d, func(Event) {}, d.now)
}

func TestAllStopDrainsBeforeTheFirstStop(t *testing.T) {
	d := &drainFake{fake: newFake()}
	if _, err := runDrain(t, Plan{Mode: ModeAllStop, Order: []string{"n2", "n1"}}, d); err != nil {
		t.Fatal(err)
	}
	want := "prepare quiesce:n2 quiesce:n1 drain stop:n2 stop:n1 apply:n2 gate:n2 commit:n2 apply:n1 gate:n1 commit:n1 finish:true"
	if calls(d.fake) != want {
		t.Fatalf("order\n got %s\nwant %s", calls(d.fake), want)
	}
}

func TestAllStopDrainTimeoutIsANoteAndTheRunContinues(t *testing.T) {
	d := &drainFake{fake: newFake(), drainNote: "the queues did not empty in 2m0s"}
	res, err := runDrain(t, Plan{Mode: ModeAllStop, Order: []string{"n2", "n1"}}, d)
	if err != nil {
		t.Fatalf("a drain that did not finish must not fail the job: %v", err)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0].EN, "did not empty") {
		t.Fatalf("the note must be kept in the result: %+v", res.Notes)
	}
	if !strings.Contains(calls(d.fake), "stop:n2 stop:n1 apply:n2") || len(res.Nodes) != 2 {
		t.Fatalf("the run must go on: %s", calls(d.fake))
	}
}

func TestAllStopDrainErrorStopsBeforeAnythingIsStopped(t *testing.T) {
	d := &drainFake{fake: newFake(), drainErr: errors.New("queue entry fails repeatedly")}
	res, err := runDrain(t, Plan{Mode: ModeAllStop, Order: []string{"n2", "n1"}}, d)
	var re *RunError
	if !errors.As(err, &re) || re.Step != "drain" || re.Class != nil {
		t.Fatalf("a drain error is a refusal before anything changed: %v", err)
	}
	c := calls(d.fake)
	if strings.Contains(c, "stop:") || strings.Contains(c, "apply:") || strings.Contains(c, "rollback") {
		t.Fatalf("nothing may be stopped, applied or rolled back: %s", c)
	}
	if !strings.HasSuffix(c, "finish:false") || len(res.RolledBack) != 0 {
		t.Fatalf("Finish(false) must still run: %s %+v", c, res)
	}
}

func TestRollingRunNeverDrains(t *testing.T) {
	d := &drainFake{fake: newFake()}
	if _, err := runDrain(t, Plan{Mode: ModeRolling, Order: []string{"n2", "n1"}}, d); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(calls(d.fake), "drain") {
		t.Fatalf("the rolling path is unchanged: %s", calls(d.fake))
	}
}

func TestHooksWithoutADrainStepRunAsBefore(t *testing.T) {
	f := newFake()
	if _, err := run(t, Plan{Mode: ModeAllStop, Order: []string{"n2", "n1"}}, f); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(calls(f), "drain") || !strings.Contains(calls(f), "quiesce:n1 stop:n2 stop:n1") {
		t.Fatalf("%s", calls(f))
	}
}
