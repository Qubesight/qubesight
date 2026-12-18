// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"

	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// 2.0.139 Orchestration overview: decision sources, setup rows, workers and "the number in the overview = the row count in the Decisions tab".

func inboxItem(o AIHubOverview, src string) *AIHubInboxItem {
	for i := range o.Inbox {
		if o.Inbox[i].Source == src {
			return &o.Inbox[i]
		}
	}
	return nil
}

func TestOrchestrationInboxStatesAndSetupLines(t *testing.T) {
	last := time.Now().Add(-time.Hour)
	d := aiHubDeps{
		enabled:   func(capabilities.CapabilityID) bool { return true },
		assistant: func(context.Context) AIHubAssistant { return AIHubAssistant{ExternalActive: true, Provider: "p"} },
		smtpReady: func(context.Context) (bool, error) { return false, nil },
		tickets:   func(context.Context) (aiHubTicketCounts, error) { return aiHubTicketCounts{NeedsAttention: 4}, nil },
		sensitive: func(context.Context) (int, int, error) { return 0, 0, nil },
		masking:   func(context.Context) (int, error) { return 0, errors.New("boom") },
		inbox: aiHubInboxDeps{
			agentProposals:  func(context.Context) (int, error) { return 2, nil },
			autoProposals:   func(context.Context) (int, error) { return 3, nil },
			needsMapping:    func(context.Context) (int, error) { return 0, nil },
			changeProposals: func(context.Context) (int, int, error) { return 1, 2, nil },
			workers: []func(context.Context) ([]AIHubWorker, AIHubToday, error){
				func(context.Context) ([]AIHubWorker, AIHubToday, error) {
					return []AIHubWorker{{Kind: "rule", ID: 1, Name: "b", LastRunAt: &last}, {Kind: "rule", ID: 2, Name: "a"}}, AIHubToday{Runs: 5, Proposals: 1}, nil
				},
				func(context.Context) ([]AIHubWorker, AIHubToday, error) {
					return []AIHubWorker{{Kind: "agent", ID: 9, Name: "z", Running: true}}, AIHubToday{Runs: 2, Tokens: 900}, nil
				},
			},
			paused: func(context.Context) (bool, error) { return true, nil },
		},
	}
	o := buildAIHubOverview(context.Background(), d, time.Now())
	if it := inboxItem(o, InboxChangeProposals); it == nil || it.Count != 3 || it.State != "waiting" || it.Detail["chat"] != 1 || it.Detail["mcp"] != 2 {
		t.Fatalf("change proposals must count chat AND mcp: %+v", it)
	}
	if it := inboxItem(o, InboxAgentProposals); it == nil || it.Count != 2 {
		t.Fatalf("agent proposals = %+v", it)
	}
	if it := inboxItem(o, InboxSensitive); it == nil || it.State != "clear" {
		t.Fatalf("empty source must be 'clear': %+v", it)
	}
	if it := inboxItem(o, InboxMasking); it != nil {
		t.Fatalf("failed counter must be absent: %+v", it)
	}
	if it := inboxItem(o, InboxTickets); it == nil || it.State != "needs_setup" || it.Reason != "no_smtp" {
		t.Fatalf("no SMTP must be a setup line, not a count: %+v", it)
	}
	if o.Today.Runs != 7 || o.Today.Proposals != 1 || o.Today.Tokens != 900 || !o.Paused {
		t.Fatalf("today/paused = %+v %v", o.Today, o.Paused)
	}
	if len(o.AtWork) != 3 || o.AtWork[0].ID != 9 || o.AtWork[1].ID != 1 || o.AtWork[2].ID != 2 {
		t.Fatalf("at work must be running first, then last run: %+v", o.AtWork)
	}
	if len(o.Jobs) != 8 {
		t.Fatalf("legacy jobs[] must stay for the home card: %d", len(o.Jobs))
	}
}

func TestOrchestrationInboxCommunityAndNoModel(t *testing.T) {
	d := aiHubDeps{
		enabled:   func(id capabilities.CapabilityID) bool { return id == capabilities.CapAnalytics },
		assistant: func(context.Context) AIHubAssistant { return AIHubAssistant{} },
		inbox: aiHubInboxDeps{
			agentProposals: func(context.Context) (int, error) {
				t.Error("agent counter must not run without the edition")
				return 0, nil
			},
			autoProposals: func(context.Context) (int, error) {
				t.Error("automation counter must not run without ai_tickets")
				return 0, nil
			},
			changeProposals: func(context.Context) (int, int, error) { return 0, 0, nil },
		},
	}
	o := buildAIHubOverview(context.Background(), d, time.Now())
	for _, src := range []string{InboxAgentProposals, InboxAutoProposals, InboxSensitive, InboxTickets} {
		if it := inboxItem(o, src); it == nil || it.State != "needs_setup" || it.Reason != "not_licensed" || it.ReasonText == nil {
			t.Fatalf("%s = %+v", src, it)
		}
	}
	if it := inboxItem(o, InboxNeedsMapping); it != nil {
		t.Fatalf("needs mapping must not repeat the edition line: %+v", it)
	}
	if it := inboxItem(o, InboxChangeProposals); it == nil || it.State != "clear" {
		t.Fatalf("change proposals (community) = %+v", it)
	}
	// There is an edition but no large model: agent proposals are the "set up a language model" row.
	d.enabled = func(capabilities.CapabilityID) bool { return true }
	d.inbox.agentProposals = func(context.Context) (int, error) { t.Error("must not count without a model"); return 0, nil }
	d.inbox.autoProposals = nil
	o = buildAIHubOverview(context.Background(), d, time.Now())
	if it := inboxItem(o, InboxAgentProposals); it == nil || it.Reason != "no_llm" {
		t.Fatalf("agents without a large model = %+v", it)
	}
}

// The count of every list source in the overview equals the row count of the Decisions tab for that source (the same counter functions).
func TestOrchestrationInboxCountEqualsDecisionRows(t *testing.T) {
	now := time.Now()
	auto := []orchAutoProposal{{TicketID: "t1", RuleID: 1, Rule: "r", Subject: "s", CreatedAt: now}, {TicketID: "t2", RuleID: 1, Rule: "r", Subject: "s2", CreatedAt: now}}
	sum, _ := json.Marshal(aiChangeSummary{Title: L("a", "a"), ObjectType: "alert_rule"})
	chat := []aiPendingView{{ID: 1, Summary: sum, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}}
	mcp := []aiPendingView{{ID: 2, APIKey: "k1", Summary: sum, PayloadHash: "h", CreatedAt: now, ExpiresAt: now.Add(time.Minute)}, {ID: 3, APIKey: "k1", Summary: sum, CreatedAt: now, ExpiresAt: now.Add(time.Minute)}}
	dd := orchDecisionDeps{canAct: true, ee: true,
		autoProposals: func(context.Context) ([]orchAutoProposal, error) { return auto, nil },
		chatProposals: func(context.Context) ([]aiPendingView, error) { return chat, nil },
		mcpProposals:  func(context.Context) ([]aiPendingView, error) { return mcp, nil },
		sensitive:     func(context.Context) (int, int, error) { return 2, 1, nil },
		masking:       func(context.Context) (int, error) { return 0, nil },
		ticketsAttn:   func(context.Context) (int, error) { return 5, nil },
		needsMapping:  func(context.Context) (int, error) { return 6, nil },
	}
	rows, failed := buildOrchDecisions(context.Background(), dd)
	if len(failed) != 0 {
		t.Fatalf("failed = %v", failed)
	}
	per := map[string]int{}
	for _, r := range rows {
		if r.Count > 0 && r.ID == r.Source { // summary row: its count is in its own field
			per[r.Source] += r.Count
			continue
		}
		per[r.Source]++
	}
	hub := aiHubDeps{
		enabled:   func(capabilities.CapabilityID) bool { return true },
		assistant: func(context.Context) AIHubAssistant { return AIHubAssistant{ExternalActive: true} },
		sensitive: dd.sensitive, masking: dd.masking,
		tickets: func(c context.Context) (aiHubTicketCounts, error) {
			n, err := dd.ticketsAttn(c)
			return aiHubTicketCounts{NeedsAttention: n}, err
		},
		inbox: aiHubInboxDeps{
			autoProposals: func(c context.Context) (int, error) { l, err := dd.autoProposals(c); return len(l), err },
			needsMapping:  dd.needsMapping,
			changeProposals: func(c context.Context) (int, int, error) {
				a, _ := dd.chatProposals(c)
				b, _ := dd.mcpProposals(c)
				return len(a), len(b), nil
			},
		},
	}
	o := buildAIHubOverview(context.Background(), hub, time.Now())
	for _, it := range o.Inbox {
		if it.State == "needs_setup" {
			continue
		}
		if it.Count != per[it.Source] {
			t.Fatalf("%s: overview %d != decisions %d", it.Source, it.Count, per[it.Source])
		}
	}
	// Actions are the source's rule: a chat proposal is only opened (the token is on the chat card), an MCP proposal is approved/rejected, an automation is bulk.
	for _, r := range rows {
		switch {
		case r.Source == InboxChangeProposals && r.Who == "chat" && (len(r.Actions) != 1 || r.Actions[0] != "open"):
			t.Fatalf("chat proposal actions = %v", r.Actions)
		case r.Source == InboxAutoProposals && (!r.Bulk || len(r.Actions) != 3):
			t.Fatalf("automation proposal = %+v", r)
		case r.Source == InboxSensitive && r.Count != 3:
			t.Fatalf("sensitive row = %+v", r)
		}
	}
	// The reader (auditor) only opens.
	dd.canAct = false
	rows, _ = buildOrchDecisions(context.Background(), dd)
	for _, r := range rows {
		if r.Source == InboxAutoProposals && (len(r.Actions) != 1 || r.Actions[0] != "open") {
			t.Fatalf("reader must only open: %v", r.Actions)
		}
	}
}
