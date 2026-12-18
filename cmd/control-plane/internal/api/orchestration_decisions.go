// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/qubesight/control-plane/internal/auth"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// orchDecision is a row of the Decisions table.
type orchDecision struct {
	Source      string          `json:"source"`
	ID          string          `json:"id"`
	What        Loc             `json:"what"`
	Who         string          `json:"who,omitempty"`    // Turkish (name + English name if any)
	WhoEN       string          `json:"who_en,omitempty"` // English counterpart
	Object      string          `json:"object,omitempty"`
	Count       int             `json:"count,omitempty"`
	CreatedAt   *time.Time      `json:"created_at,omitempty"`
	ExpiresAt   *time.Time      `json:"expires_at,omitempty"`
	Actions     []string        `json:"actions"` // approve | reject | open
	Bulk        bool            `json:"bulk"`    // the source's endpoint supports bulk decision (only within the same source)
	PayloadHash string          `json:"payload_hash,omitempty"`
	Summary     json.RawMessage `json:"summary,omitempty"`
	Link        string          `json:"link"`
	// Explicit fields for a flow/agent proposal (the UI does not infer from the link): via = agent | flow; flow_id/flow_run_id only for a flow; kind = action name.
	Via       string `json:"via,omitempty"`
	FlowID    int64  `json:"flow_id,omitempty"`
	FlowRunID int64  `json:"flow_run_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
	// SourceKind: the row's source type ("flow" for a flow proposal; "agent" for an agent proposal); kind stays as the action name.
	SourceKind string `json:"source_kind,omitempty"`
}

// orchAutoProposal: one automation proposal waiting for approval (the Enterprise automation store's Proposal, reduced to what the table shows).
type orchAutoProposal struct {
	TicketID   string
	RuleID     int64
	Rule       string
	PersonName string
	PersonMail string
	Subject    string
	Count      int
	CreatedAt  time.Time
}

// orchDecisionDeps: a fake is supplied in tests. A nil source is not in the list.
type orchDecisionDeps struct {
	canAct          bool
	ee              bool
	autoProposals   func(ctx context.Context) ([]orchAutoProposal, error)
	mcpProposals    func(ctx context.Context) ([]aiPendingView, error)
	chatProposals   func(ctx context.Context) ([]aiPendingView, error)
	agentProposals  func(ctx context.Context) ([]orchDecision, error)
	sensitive       func(ctx context.Context) (int, int, error)
	masking         func(ctx context.Context) (int, error)
	ticketsAttn     func(ctx context.Context) (int, error)
	needsMapping    func(ctx context.Context) (int, error)
	agentsAvailable bool
}

func tptr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// orchDecisionSourceWait: the time limit per source in Decisions (a source that exceeds it goes to failed_sources, the response does not wait).
const orchDecisionSourceWait = 3 * time.Second

// prefetchOrchDecisions reads the sources AT THE SAME TIME, each with its own time limit; the returned dependencies give the ready result (2.0.139 lab D6:
// the sources used to be read first in sequence and without a limit, one request took 5.4 s).
func prefetchOrchDecisions(ctx context.Context, d orchDecisionDeps) orchDecisionDeps {
	var wg sync.WaitGroup
	run := func(f func(c context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = recover() }()
			c, cancel := context.WithTimeout(ctx, orchDecisionSourceWait)
			defer cancel()
			f(c)
		}()
	}
	errPanic := errLf("kaynak okunamadı", "source could not be read")
	if f := d.agentProposals; f != nil && d.agentsAvailable {
		v, err := []orchDecision(nil), error(errPanic)
		run(func(c context.Context) { v, err = f(c) })
		d.agentProposals = func(context.Context) ([]orchDecision, error) { return v, err }
	}
	if f := d.autoProposals; f != nil && d.ee {
		v, err := []orchAutoProposal(nil), error(errPanic)
		run(func(c context.Context) { v, err = f(c) })
		d.autoProposals = func(context.Context) ([]orchAutoProposal, error) { return v, err }
	}
	if f := d.chatProposals; f != nil {
		v, err := []aiPendingView(nil), error(errPanic)
		run(func(c context.Context) { v, err = f(c) })
		d.chatProposals = func(context.Context) ([]aiPendingView, error) { return v, err }
	}
	if f := d.mcpProposals; f != nil {
		v, err := []aiPendingView(nil), error(errPanic)
		run(func(c context.Context) { v, err = f(c) })
		d.mcpProposals = func(context.Context) ([]aiPendingView, error) { return v, err }
	}
	if f := d.sensitive; f != nil {
		r, fp, err := 0, 0, error(errPanic)
		run(func(c context.Context) { r, fp, err = f(c) })
		d.sensitive = func(context.Context) (int, int, error) { return r, fp, err }
	}
	for _, p := range []*func(context.Context) (int, error){&d.masking, &d.ticketsAttn, &d.needsMapping} {
		if f := *p; f != nil {
			n, err := 0, error(errPanic)
			np, ep := &n, &err
			run(func(c context.Context) { *np, *ep = f(c) })
			*p = func(context.Context) (int, error) { return *np, *ep }
		}
	}
	wg.Wait()
	return d
}

// buildOrchDecisions builds the rows; if a source cannot be read only that source drops (its name returns in the failed list).
func buildOrchDecisions(ctx context.Context, d orchDecisionDeps) (rows []orchDecision, failed []string) {
	d = prefetchOrchDecisions(ctx, d)
	rows = []orchDecision{}
	failed = []string{}
	act := func(extra ...string) []string {
		if d.canAct {
			return append(extra, "open")
		}
		return []string{"open"}
	}
	if d.agentProposals != nil && d.agentsAvailable {
		if list, err := d.agentProposals(ctx); err == nil {
			rows = append(rows, list...)
		} else {
			failed = append(failed, InboxAgentProposals)
		}
	}
	if d.ee && d.autoProposals != nil {
		if ps, err := d.autoProposals(ctx); err == nil {
			for _, p := range ps {
				who := strings.TrimSpace(p.PersonName)
				if p.PersonMail != "" {
					who = strings.TrimSpace(who + " <" + p.PersonMail + ">")
				}
				rows = append(rows, orchDecision{Source: InboxAutoProposals, ID: p.TicketID, What: L(p.Subject, p.Subject), Who: who, Object: p.Rule, Count: p.Count,
					CreatedAt: tptr(p.CreatedAt), Actions: act("approve", "reject"), Bulk: true,
					Link: "/assistant/hub?tab=automations&rule=" + strconv.FormatInt(p.RuleID, 10)})
			}
		} else {
			failed = append(failed, InboxAutoProposals)
		}
	}
	change := func(list []aiPendingView, via string) {
		for _, p := range list {
			var s struct {
				Title      Loc    `json:"title"`
				ObjectType string `json:"object_type"`
			}
			_ = json.Unmarshal(p.Summary, &s)
			row := orchDecision{Source: InboxChangeProposals, ID: strconv.FormatInt(p.ID, 10), What: s.Title, Object: s.ObjectType, CreatedAt: tptr(p.CreatedAt),
				ExpiresAt: tptr(p.ExpiresAt), Summary: p.Summary, PayloadHash: p.PayloadHash}
			if via == aiChangeViaMCP {
				// MCP proposal: the key owner (only their own proposals are listed) approves or rejects it in the console (POST /api/v1/analysis/mcp/proposals/{id}/decision).
				row.Who = "MCP " + p.APIKey
				row.Actions = []string{"approve", "reject"}
				row.Link = "/settings?tab=assistant&sub=mcp"
			} else {
				row.Who = "chat"
				row.Actions = []string{"open"}
				row.Link = "/assistant"
			}
			rows = append(rows, row)
		}
	}
	if d.chatProposals != nil {
		if list, err := d.chatProposals(ctx); err == nil {
			change(list, aiChangeViaChat)
		} else {
			failed = append(failed, InboxChangeProposals)
		}
	}
	if d.mcpProposals != nil {
		if list, err := d.mcpProposals(ctx); err == nil {
			change(list, aiChangeViaMCP)
		} else if !containsStr(failed, InboxChangeProposals) {
			failed = append(failed, InboxChangeProposals)
		}
	}
	agg := func(src string, n int, what Loc) {
		if n > 0 {
			rows = append(rows, orchDecision{Source: src, ID: src, What: what, Count: n, Actions: []string{"open"}, Link: inboxLinks[src]})
		}
	}
	if d.sensitive != nil {
		if r, fp, err := d.sensitive(ctx); err == nil {
			agg(InboxSensitive, r+fp, Lf("%d hassas veri bulgusu gözden geçirilmeyi bekliyor", "%d sensitive data findings wait for review", r+fp))
		} else {
			failed = append(failed, InboxSensitive)
		}
	}
	if d.masking != nil {
		if n, err := d.masking(ctx); err == nil {
			agg(InboxMasking, n, Lf("%d sütun için maskeleme önerisi", "%d columns have a masking suggestion", n))
		} else {
			failed = append(failed, InboxMasking)
		}
	}
	if d.ee && d.ticketsAttn != nil {
		if n, err := d.ticketsAttn(ctx); err == nil {
			agg(InboxTickets, n, Lf("%d ticket ilgi bekliyor", "%d tickets need attention", n))
		} else {
			failed = append(failed, InboxTickets)
		}
	}
	if d.ee && d.needsMapping != nil {
		if n, err := d.needsMapping(ctx); err == nil {
			agg(InboxNeedsMapping, n, L(fmt.Sprintf("%d hesabın kişisi bulunamadı (eşleme gerekiyor)", n), enCount(n, "account has no person yet", "accounts have no person yet")+" (mapping needed)"))
		} else {
			failed = append(failed, InboxNeedsMapping)
		}
	}
	return rows, failed
}

// orchRun is a row of the Runs list (agent or automation).
type orchRun struct {
	Kind        string    `json:"kind"` // agent | rule | flow (flow only when kind=flow / flow=<id> is requested)
	RunID       int64     `json:"run_id"`
	OwnerID     int64     `json:"owner_id"`
	Name        string    `json:"name"`
	NameEN      string    `json:"name_en,omitempty"`
	Trigger     string    `json:"trigger"` // alert_opened | schedule | manual | preview
	TriggerRef  string    `json:"trigger_ref,omitempty"`
	Result      string    `json:"result"` // queued | running | done | failed | cancelled | skipped_budget | skipped_paused
	Steps       *int      `json:"steps,omitempty"`
	ToolCalls   int       `json:"tool_calls"`
	FailedTools int       `json:"failed_tools,omitempty"` // agent run: a tool step that returned an error (even if done, the UI shows a warning)
	Tokens      int       `json:"tokens"`
	Proposals   int       `json:"proposals"`
	DurationMS  *int64    `json:"duration_ms,omitempty"`
	Node        string    `json:"node,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	Summary     string    `json:"summary,omitempty"`
	Error       string    `json:"error,omitempty"`
	Counts      any       `json:"counts,omitempty"` // automation run counts (Enterprise: *automation.Counts)
}

// filterOrchRuns: name (case-insensitive substring), type and result filter; newest to oldest.
func filterOrchRuns(rows []orchRun, q, kind, result string, limit int) []orchRun {
	q = strings.ToLower(strings.TrimSpace(q))
	out := []orchRun{}
	for _, r := range rows {
		if kind != "" && r.Kind != kind {
			continue
		}
		if result != "" && r.Result != result {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Name+" "+r.NameEN), q) {
			continue
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func containsRole(list []auth.Role, r auth.Role) bool {
	r = auth.NormalizeRole(r)
	for _, x := range list {
		if x == r {
			return true
		}
	}
	return false
}
