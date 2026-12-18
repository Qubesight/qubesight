// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"sort"

	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// Orchestration overview (2.0.139, docs/ORCHESTRATION_AGENTS.md A1): "Awaiting decision" (one row per source), "Workers" (enabled agents
// and automations) and today's numbers. The numbers are the sources' OWN counters (the same function as the row count in the Decisions tab); if a counter fails,
// only that source drops from the response.

// Decision sources (the UI dictionary and the Decisions tab filter depend on these).
const (
	InboxAgentProposals  = "agent_proposals"
	InboxAutoProposals   = "automation_proposals"
	InboxChangeProposals = "change_proposals"
	InboxSensitive       = "sensitive_review"
	InboxMasking         = "masking"
	InboxTickets         = "tickets"
	InboxNeedsMapping    = "needs_mapping"
)

// inboxSources: the order in the overview.
var inboxSources = []string{InboxAgentProposals, InboxAutoProposals, InboxChangeProposals, InboxSensitive, InboxMasking, InboxTickets, InboxNeedsMapping}

// inboxLinks: where the source opens.
var inboxLinks = map[string]string{
	InboxAgentProposals:  "/assistant/hub?tab=decisions&source=" + InboxAgentProposals,
	InboxAutoProposals:   "/assistant/hub?tab=decisions&source=" + InboxAutoProposals,
	InboxChangeProposals: "/assistant/hub?tab=decisions&source=" + InboxChangeProposals,
	InboxSensitive:       "/assurance/sensitive?tab=ai",
	InboxMasking:         "/assurance/sensitive?tab=masking",
	InboxTickets:         "/assurance/tickets",
	InboxNeedsMapping:    "/assistant/hub?tab=automations&sub=mapping",
}

// AIHubInboxItem is the state of a decision source.
type AIHubInboxItem struct {
	Source     string         `json:"source"`
	State      string         `json:"state"` // waiting | clear | needs_setup | unavailable (the counter could not be read and there is no last known value either: the UI shows "-")
	Count      int            `json:"count"`
	Stale      bool           `json:"stale,omitempty"` // the count is the LAST KNOWN value (the refresh did not finish within the time limit); it also comes with unavailable
	Detail     map[string]int `json:"detail,omitempty"`
	Reason     string         `json:"reason,omitempty"` // needs_setup: not_licensed | no_llm | no_smtp
	ReasonText *Loc           `json:"reason_text,omitempty"`
	Link       string         `json:"link"`
}

// AIHubWorker is an enabled agent or automation in the "Workers" list.
type AIHubWorker struct {
	Kind           string     `json:"kind"` // agent | rule
	ID             int64      `json:"id"`
	Key            string     `json:"key,omitempty"`
	Name           string     `json:"name"`
	NameEN         string     `json:"name_en,omitempty"`
	Mode           string     `json:"mode"`
	Running        bool       `json:"running"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	TodayRuns      int        `json:"today_runs"`
	TodayProposals int        `json:"today_proposals"`
	Link           string     `json:"link"`
}

// AIHubToday is today's (UTC) counts.
type AIHubToday struct {
	Runs      int `json:"runs"`
	Proposals int `json:"proposals"`
	Tokens    int `json:"tokens"`
}

// aiHubInboxDeps: a nil counter means "no source".
type aiHubInboxDeps struct {
	agentsAvailable func(ctx context.Context) (ok bool, reason string)
	agentProposals  func(ctx context.Context) (int, error)
	autoProposals   func(ctx context.Context) (int, error)
	needsMapping    func(ctx context.Context) (int, error)
	changeProposals func(ctx context.Context) (chat, mcp int, err error)
	workers         []func(ctx context.Context) ([]AIHubWorker, AIHubToday, error)
	paused          func(ctx context.Context) (bool, error)
}

type aiHubInboxResult struct {
	inbox  []AIHubInboxItem
	atWork []AIHubWorker
	today  AIHubToday
	paused bool
}

var inboxSetupText = map[string]Loc{
	"not_licensed": L("Enterprise özelliği", "Enterprise feature"),
	"no_llm":       L("Büyük dil modeli tanımlı değil", "No large language model is set up"),
	"no_smtp":      L("Giden e-posta sunucusu (SMTP) tanımlı değil", "No outgoing mail server (SMTP) is set up"),
}

// buildAIHubInbox reads the decision sources and the workers in parallel (each with its own time limit).
func buildAIHubInbox(ctx context.Context, d aiHubDeps, on func(capabilities.CapabilityID) bool, llmOK, external bool) aiHubInboxResult {
	_ = llmOK
	limit := d.counterLimit
	if limit <= 0 {
		limit = aiHubCounterWait
	}
	ib := d.inbox
	items := map[string]*AIHubInboxItem{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	run := func(f func(c context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = recover() }()
			c, cancel := context.WithTimeout(ctx, limit)
			defer cancel()
			f(c)
		}()
	}
	setup := func(src, reason string) {
		t := inboxSetupText[reason]
		mu.Lock()
		items[src] = &AIHubInboxItem{Source: src, State: "needs_setup", Reason: reason, ReasonText: &t, Link: inboxLinks[src]}
		mu.Unlock()
	}
	count := func(src string, n int, detail map[string]int, stale bool) {
		st := "clear"
		if n > 0 {
			st = "waiting"
		}
		mu.Lock()
		items[src] = &AIHubInboxItem{Source: src, State: st, Count: n, Stale: stale, Detail: detail, Link: inboxLinks[src]}
		mu.Unlock()
	}
	counter := func(src string, f func(context.Context) (int, error)) {
		if f == nil {
			return
		}
		run(func(c context.Context) {
			if n, err := f(c); err == nil || isStaleValue(err) {
				count(src, n, nil, err != nil)
			}
		})
	}
	ee := on(capabilities.CapOrchestration)    // agent and automation proposals (orchestration)
	eeTickets := on(capabilities.CapAITickets) // person tickets
	want := func(src string) bool { return d.onlySource == "" || d.onlySource == src }

	// Agent proposals: only if agents are available (Enterprise + enabled large model).
	if ib.agentProposals != nil && want(InboxAgentProposals) {
		switch {
		case !ee:
			setup(InboxAgentProposals, "not_licensed")
		case !external:
			setup(InboxAgentProposals, "no_llm")
		default:
			counter(InboxAgentProposals, ib.agentProposals)
		}
	}
	switch {
	case !ee:
		if want(InboxAutoProposals) {
			setup(InboxAutoProposals, "not_licensed")
		}
	default:
		if want(InboxAutoProposals) {
			counter(InboxAutoProposals, ib.autoProposals)
		}
		if want(InboxNeedsMapping) {
			counter(InboxNeedsMapping, ib.needsMapping)
		}
	}
	if ib.changeProposals != nil && want(InboxChangeProposals) {
		run(func(c context.Context) {
			if chat, mcp, err := ib.changeProposals(c); err == nil || isStaleValue(err) {
				count(InboxChangeProposals, chat+mcp, map[string]int{"chat": chat, "mcp": mcp}, err != nil)
			}
		})
	}
	if !want(InboxSensitive) {
	} else if !on(capabilities.CapSensitiveAIReview) {
		setup(InboxSensitive, "not_licensed")
	} else if d.sensitive != nil {
		run(func(c context.Context) {
			if r, fp, err := d.sensitive(c); err == nil || isStaleValue(err) {
				count(InboxSensitive, r+fp, map[string]int{"review": r, "false_positive": fp}, err != nil)
			}
		})
	}
	if want(InboxMasking) {
		counter(InboxMasking, d.masking)
	}
	if !want(InboxTickets) {
	} else if !eeTickets {
		setup(InboxTickets, "not_licensed")
	} else {
		if d.smtpReady != nil {
			run(func(c context.Context) {
				if ok, err := d.smtpReady(c); err == nil && !ok {
					setup(InboxTickets, "no_smtp")
				}
			})
		}
		if d.tickets != nil {
			run(func(c context.Context) {
				if n, err := d.tickets(c); err == nil || isStaleValue(err) {
					mu.Lock()
					cur := items[InboxTickets]
					mu.Unlock()
					if cur == nil || cur.State != "needs_setup" {
						count(InboxTickets, n.NeedsAttention, nil, err != nil)
					}
				}
			})
		}
	}

	var res aiHubInboxResult
	for _, w := range ib.workers {
		if w == nil || d.onlySource != "" {
			continue
		}
		w := w
		run(func(c context.Context) {
			list, today, err := w(c)
			if err != nil {
				return
			}
			mu.Lock()
			res.atWork = append(res.atWork, list...)
			res.today.Runs += today.Runs
			res.today.Proposals += today.Proposals
			res.today.Tokens += today.Tokens
			mu.Unlock()
		})
	}
	if ib.paused != nil && d.onlySource == "" {
		run(func(c context.Context) {
			if p, err := ib.paused(c); err == nil {
				mu.Lock()
				res.paused = p
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	// The SMTP read may have finished after the counter: the setup row overrides the count (if there is no mail, the ticket source is the "set up" row).
	res.inbox = []AIHubInboxItem{}
	for _, src := range inboxSources {
		if it := items[src]; it != nil {
			res.inbox = append(res.inbox, *it)
		}
	}
	if res.atWork == nil {
		res.atWork = []AIHubWorker{}
	}
	sortWorkers(res.atWork)
	return res
}

// sortWorkers: first those running now, then those whose last run is newer, then by name.
func sortWorkers(ws []AIHubWorker) {
	sort.SliceStable(ws, func(i, j int) bool {
		a, b := ws[i], ws[j]
		if a.Running != b.Running {
			return a.Running
		}
		switch {
		case a.LastRunAt != nil && b.LastRunAt != nil && !a.LastRunAt.Equal(*b.LastRunAt):
			return a.LastRunAt.After(*b.LastRunAt)
		case (a.LastRunAt == nil) != (b.LastRunAt == nil):
			return a.LastRunAt != nil
		}
		return a.Name < b.Name
	})
}

// aiHubInboxDepsFor are the production dependencies. The agent and automation counters are in Enterprise code (aiHubInboxEnterpriseDeps, orchestration_ee.go);
// in the Community build these sources have no counter.
func (a *Assurance) aiHubInboxDepsFor(reg *capabilities.Registry, userID string) aiHubInboxDeps {
	d := aiHubInboxDeps{}
	if a.GM == nil || a.pg() == nil {
		return d
	}
	d.changeProposals = func(ctx context.Context) (int, int, error) { return a.countPendingChangeProposals(ctx, userID) }
	a.aiHubInboxEnterpriseDeps(reg, &d)
	return d
}
