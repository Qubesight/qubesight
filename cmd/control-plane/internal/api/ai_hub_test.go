// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"

	"sync/atomic"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

func aiHubJobByID(o AIHubOverview, id string) AIHubJob {
	for _, j := range o.Jobs {
		if j.ID == id {
			return j
		}
	}
	return AIHubJob{}
}

func TestAIHubOverviewAssembly(t *testing.T) {
	d := aiHubDeps{
		enabled:   func(capabilities.CapabilityID) bool { return true },
		assistant: func(context.Context) AIHubAssistant { return AIHubAssistant{LocalAvailable: true} },
		smtpReady: func(context.Context) (bool, error) { return true, nil },
		tickets: func(context.Context) (aiHubTicketCounts, error) {
			return aiHubTicketCounts{AwaitingReply: 2, NeedsAttention: 1, Pending: 3}, nil
		},
		sensitive: func(context.Context) (int, int, error) { return 5, 2, nil },
		masking:   func(context.Context) (int, error) { return 0, errors.New("boom") }, // failing counter
		proposals: nil,                                                                 // missing counter
	}
	o := buildAIHubOverview(context.Background(), d, time.Now())
	if len(o.Jobs) != 8 {
		t.Fatalf("jobs = %d", len(o.Jobs))
	}
	if j := aiHubJobByID(o, AIJobTickets); j.Pending == nil || *j.Pending != 3 || j.Detail["needs_attention"] != 1 || j.Availability != "ok" {
		t.Fatalf("tickets = %+v", j)
	}
	if j := aiHubJobByID(o, AIJobSensitive); j.Pending == nil || *j.Pending != 7 {
		t.Fatalf("sensitive = %+v", j)
	}
	if j := aiHubJobByID(o, AIJobMasking); j.Pending != nil || j.Availability != "ok" {
		t.Fatalf("failing counter must drop only the count: %+v", j)
	}
	if j := aiHubJobByID(o, AIJobProposals); j.Pending != nil {
		t.Fatalf("missing counter must omit the count: %+v", j)
	}
	if j := aiHubJobByID(o, AIJobReport); j.Link != "/reports?tab=create" {
		t.Fatalf("report link = %q", j.Link)
	}
}

func TestAIHubOverviewUnlicensedNoLLMNoSMTP(t *testing.T) {
	d := aiHubDeps{
		enabled:   func(id capabilities.CapabilityID) bool { return id == capabilities.CapAITickets },
		assistant: func(context.Context) AIHubAssistant { return AIHubAssistant{} },
		smtpReady: func(context.Context) (bool, error) { return false, nil },
		sensitive: func(context.Context) (int, int, error) { t.Error("unlicensed counter must not run"); return 0, 0, nil },
	}
	o := buildAIHubOverview(context.Background(), d, time.Now())
	if j := aiHubJobByID(o, AIJobAsk); j.Availability != "needs_setup" || j.Reason != "no_llm" || j.ReasonText == nil {
		t.Fatalf("ask = %+v", j)
	}
	if j := aiHubJobByID(o, AIJobSensitive); j.Reason != "not_licensed" || j.Pending != nil {
		t.Fatalf("sensitive = %+v", j)
	}
	if j := aiHubJobByID(o, AIJobCompliance); j.Reason != "not_licensed" {
		t.Fatalf("compliance = %+v", j)
	}
	if j := aiHubJobByID(o, AIJobTickets); j.Reason != "no_smtp" {
		t.Fatalf("tickets = %+v", j)
	}
}

func TestAIHubCounterTimeoutAndPanic(t *testing.T) {
	d := aiHubDeps{
		counterLimit: 50 * time.Millisecond,
		masking:      func(c context.Context) (int, error) { <-c.Done(); return 0, c.Err() },
		proposals:    func(context.Context) (int, error) { panic("x") },
	}
	start := time.Now()
	o := buildAIHubOverview(context.Background(), d, time.Now())
	if time.Since(start) > 2*time.Second {
		t.Fatal("slow counter blocked the response")
	}
	if aiHubJobByID(o, AIJobMasking).Pending != nil || aiHubJobByID(o, AIJobProposals).Pending != nil {
		t.Fatal("failed counters must be omitted")
	}
}

func TestAIHubCache(t *testing.T) {
	now := time.Unix(1000, 0)
	c := newAIHubCache(30*time.Second, func() time.Time { return now })
	var n int32
	build := func() AIHubOverview { atomic.AddInt32(&n, 1); return AIHubOverview{} }
	c.get("u1", build)
	c.get("u1", build)
	if n != 1 {
		t.Fatalf("builds = %d, want 1", n)
	}
	c.get("u2", build)
	if n != 2 {
		t.Fatalf("other key must build: %d", n)
	}
	now = now.Add(31 * time.Second)
	c.get("u1", build)
	if n != 3 {
		t.Fatalf("expired entry must rebuild: %d", n)
	}
	for i := 0; i < aiHubCacheMax*3; i++ {
		c.get(string(rune('a'+i%26))+string(rune('A'+i/26)), build)
	}
	if len(c.m) > aiHubCacheMax {
		t.Fatalf("cache grew to %d", len(c.m))
	}
}
