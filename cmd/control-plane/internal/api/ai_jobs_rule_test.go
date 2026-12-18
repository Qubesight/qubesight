// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Lab round 11 (R11-1, R11-2): the state machine of a job around the model warm-up and "Show the rule-based result now".

// R11-1: a question waiting behind the warm-up is "warming"; after the click the state is "rule" in the answer of the click itself and in every
// later poll (the warm-up behind it keeps running), the model wait is given up (queue place freed, no second model call), the job ends.
func TestRuleNowLeavesWarmingAtOnce(t *testing.T) {
	e := newJobEnv(t, 0)
	lq := &e.a.Assistant.lq
	lq.mu.Lock()
	lq.lastUse = time.Now() // not asleep: the phases below are queue phases only
	lq.mu.Unlock()
	j1 := startSlow(t, e, jobAlice, "warm") // holds the model slot: stands for the warm-up call
	waitCond(t, func() bool { return e.f.inflight.Load() == 1 })
	lq.setWarmup(true)
	j2 := startSlow(t, e, jobBob, "q")
	var v AIJobView
	waitCond(t, func() bool { v, _ = e.job(t, jobBob, j2.ID); return v.State == "warming" })

	w := e.do(jobBob, http.MethodPost, "/api/v1/ai/jobs/"+j2.ID+"/rule-now", nil, nil)
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if got := jobOf(t, w.Body.Bytes()).State; got != "rule" {
		t.Fatalf("the answer of the click says %q, want rule (the old code kept warming)", got)
	}
	// every poll after the click, across several beats (100 ms), stays "rule" until the job ends; the warm-up flag is still set
	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		v, _ = e.job(t, jobBob, j2.ID)
		if v.State == "warming" || v.State == "queued" {
			t.Fatalf("state %q after the click", v.State)
		}
		if v.State == "failed" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	waitCond(t, func() bool { v, _ = e.job(t, jobBob, j2.ID); return v.State == "failed" })
	// the request must never turn a finished job active again (the job ends in milliseconds after the click)
	time.Sleep(300 * time.Millisecond)
	if v, _ = e.job(t, jobBob, j2.ID); v.State != "failed" {
		t.Fatalf("final state changed after the job ended: %q", v.State)
	}
	if lq.waiting() != 0 {
		t.Fatalf("queue place not freed: %d waiting", lq.waiting())
	}
	if n := e.f.inflight.Load(); n != 1 {
		t.Fatalf("%d model calls in flight, want only the warm-up (1)", n)
	}
	lq.setWarmup(false)
	close(e.f.release)
	waitCond(t, func() bool { v, _ = e.job(t, jobAlice, j1.ID); return v.State == "done" })
}

// A job whose model call is running: the click cancels the upstream call, frees the slot, and the state is "rule" until the job ends.
func TestRuleNowCancelsTheRunningModelCall(t *testing.T) {
	e := newJobEnv(t, 0)
	j := startSlow(t, e, jobAlice, "run")
	waitCond(t, func() bool { return e.f.inflight.Load() == 1 })
	w := e.do(jobAlice, http.MethodPost, "/api/v1/ai/jobs/"+j.ID+"/rule-now", nil, nil)
	if got := jobOf(t, w.Body.Bytes()).State; got != "rule" {
		t.Fatalf("state after the click %q", got)
	}
	waitCond(t, func() bool { return e.f.upCancel.Load() == 1 })
	var v AIJobView
	waitCond(t, func() bool { v, _ = e.job(t, jobAlice, j.ID); return v.State == "failed" })
	waitCond(t, func() bool { lq := &e.a.Assistant.lq; lq.mu.Lock(); defer lq.mu.Unlock(); return !lq.busy })
}

// The click arrives on ANOTHER node: the row says "rule" at once and the node that runs the job does not write "warming" over it again.
func TestRuleNowFromAnotherNodeKeepsRuleState(t *testing.T) {
	e := newJobEnv(t, 0)
	// the second node's job manager closes the jobs of "its" node at its first use (the test nodes share the empty node name): start it before the jobs exist
	e2 := newJobEnvOn(t, e.f, e.pg)
	e2.a.aiJobsM()
	lq := &e.a.Assistant.lq
	lq.mu.Lock()
	lq.lastUse = time.Now()
	lq.mu.Unlock()
	startSlow(t, e, jobAlice, "w")
	waitCond(t, func() bool { return e.f.inflight.Load() == 1 })
	lq.setWarmup(true)
	j2 := startSlow(t, e, jobBob, "q")
	waitCond(t, func() bool { v, _ := e.job(t, jobBob, j2.ID); return v.State == "warming" })
	w := e2.do(jobBob, http.MethodPost, "/api/v1/ai/jobs/"+j2.ID+"/rule-now", nil, nil)
	if got := jobOf(t, w.Body.Bytes()).State; got != "rule" {
		t.Fatalf("answer of the click on node 2: %q", got)
	}
	for i := 0; i < 8; i++ { // beats of node 1 (100 ms) read the request and must keep the state
		if v, _ := e.job(t, jobBob, j2.ID); v.State == "warming" || v.State == "queued" {
			t.Fatalf("beat overwrote the state: %q", v.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitCond(t, func() bool { v, _ := e.job(t, jobBob, j2.ID); return v.State == "failed" })
	lq.setWarmup(false)
	close(e.f.release)
}

// R11-2: a question created while the warm-up runs reports "warming" in the very first answer (202, handed over at once), not "running".
func TestJobCreatedDuringWarmupIsWarmingFromTheFirstPoll(t *testing.T) {
	e := newJobEnv(t, 0)
	lq := &e.a.Assistant.lq
	lq.mu.Lock()
	lq.lastUse = time.Now()
	lq.mu.Unlock()
	startSlow(t, e, jobAlice, "w") // the warm-up call holds the slot
	waitCond(t, func() bool { return e.f.inflight.Load() == 1 })
	e.a.Assistant.warmMu.Lock()
	e.a.Assistant.warming = true // what warmPrompt sets before it asks for the slot
	e.a.Assistant.warmMu.Unlock()
	t0 := time.Now()
	j2 := startSlow(t, e, jobBob, "q")
	if j2.State != "warming" {
		t.Fatalf("first view of the job: state %q, want warming", j2.State)
	}
	if d := time.Since(t0); d >= aiJobGraceLocal {
		t.Fatalf("the job was handed over after %v: not at once", d)
	}
	// the node's own beat must not turn it back into "running" while it waits
	for i := 0; i < 6; i++ {
		if v, _ := e.job(t, jobBob, j2.ID); v.State == "running" {
			t.Fatalf("state fell back to running while waiting")
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.a.Assistant.warmMu.Lock()
	e.a.Assistant.warming = false
	e.a.Assistant.warmMu.Unlock()
	close(e.f.release)
	waitCond(t, func() bool { v, _ := e.job(t, jobBob, j2.ID); return v.State == "done" })
}

// Without a warm-up the first view is as before ("running").
func TestJobWithoutWarmupStartsRunning(t *testing.T) {
	e := newJobEnv(t, 0)
	e.a.Assistant.lq.mu.Lock()
	e.a.Assistant.lq.lastUse = time.Now()
	e.a.Assistant.lq.mu.Unlock()
	j := startSlow(t, e, jobAlice, "x")
	if j.State == "warming" || j.State == "rule" {
		t.Fatalf("state %q", j.State)
	}
	close(e.f.release)
}

func jobOf(t *testing.T, body []byte) AIJobView {
	t.Helper()
	var out struct {
		Job AIJobView `json:"job"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Job
}

// Entry point: alert explanation. "Show the rule-based result now" ends the model wait; the explanation is the template (mode rule_based) with the
// note that the user asked for it, and no model request is made (also when the question would have waited in the person's own queue).
func TestAlertExplainRuleNowMakesNoModelCall(t *testing.T) {
	f := newFakeLlama(t, 0)
	gm := &GuardiumManager{}
	a := &Assurance{GM: gm}
	a.Assistant = NewAssistantService(a)
	a.Assistant.envURL = f.srv.URL
	jc := newJobCtl()
	jc.ruleNow()
	al := Alert{ID: 7, RuleID: "r", Title: "Disk", Summary: "s", Severity: "high", Evidence: map[string]any{}}
	out, note := a.explainAlert(withJobCtl(context.Background(), jc), al, AlertRule{Kind: "host_disk"}, "en", "ali")
	if out.Mode != "rule_based" {
		t.Fatalf("mode %q", out.Mode)
	}
	if note == nil || !strings.Contains(note.EN, "as you asked") || !strings.Contains(note.TR, "siz istediniz") {
		t.Fatalf("note %+v", note)
	}
	if n := f.chatHits.Load(); n != 0 {
		t.Fatalf("%d model requests after the click", n)
	}
	if got := jc.snapshot().Phase; got != "" && got != "rule" {
		t.Fatalf("job phase %q", got)
	}
}
