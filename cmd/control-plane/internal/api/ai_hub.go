// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// AI center (2.0.119, WP-F): collects the assistant's jobs, the availability of each job and the counts awaiting a decision in a single response.
// It is pure aggregation (the language model is not called); the counters are read within a bounded time, in parallel and with a ~30 s cache; if one counter fails only that job's
// count is dropped from the response, the response as a whole never fails. There is no made-up number such as "minutes saved" (decision D2).

// Generated job ids (the UI dictionary and the test depend on these).
const (
	AIJobAsk         = "ask"
	AIJobReport      = "report"
	AIJobAlert       = "alert_explain"
	AIJobTickets     = "tickets"
	AIJobCompliance  = "compliance"
	AIJobSensitive   = "sensitive_review"
	AIJobMasking     = "masking"
	AIJobProposals   = "change_proposals"
	aiHubCacheTTL    = 10 * time.Second // short: pause/resume and decisions also invalidate it explicitly (ai_hub_perf.go)
	aiHubCounterWait = 3 * time.Second
	aiHubCacheMax    = 64
)

// AIHubJob is a job in the center.
type AIHubJob struct {
	ID           string `json:"id"`
	Availability string `json:"availability"`     // ok | needs_setup
	Reason       string `json:"reason,omitempty"` // needs_setup nedeni: not_licensed | no_llm | no_smtp
	ReasonText   *Loc   `json:"reason_text,omitempty"`
	Edition      string `json:"edition"`           // community | enterprise
	Pending      *int   `json:"pending,omitempty"` // count awaiting decision/attention; if there is no counter or it could not be read, the field is absent
	// Detail: the breakdown of the count (e.g. "review" and "false_positive" in sensitive data).
	Detail map[string]int `json:"detail,omitempty"`
	Link   string         `json:"link"`
}

// AIHubAssistant is the assistant's state.
type AIHubAssistant struct {
	Provider       string     `json:"provider,omitempty"` // name of the enabled large model
	Kind           string     `json:"kind,omitempty"`
	ExternalActive bool       `json:"external_active"`
	LocalAvailable bool       `json:"local_available"`
	LastOKAt       *time.Time `json:"last_ok_at,omitempty"`
	CoolingDown    bool       `json:"cooling_down,omitempty"`
}

// AIHubOverview is the GET /api/v1/ai/overview response.
type AIHubOverview struct {
	Assistant AIHubAssistant `json:"assistant"`
	// Jobs: the old job list (stays until the home page card moves to the inbox).
	Jobs []AIHubJob `json:"jobs"`
	// Inbox, AtWork, Today: the Orchestration overview (2.0.139, ai_hub_inbox.go).
	Inbox       []AIHubInboxItem `json:"inbox"`
	AtWork      []AIHubWorker    `json:"at_work"`
	Today       AIHubToday       `json:"today"`
	Paused      bool             `json:"paused"`
	GeneratedAt time.Time        `json:"generated_at"`
}

// aiHubTicketCounts are the pending counts of the person tickets (provided by WP-B).
type aiHubTicketCounts struct{ AwaitingReply, NeedsAttention, Pending int }

var (
	aiHubTicketMu sync.RWMutex
	aiHubTicketFn func(ctx context.Context) (aiHubTicketCounts, error)
)

// SetAIHubTicketSource connects the person-ticket counter (the person tickets package calls it at startup). If not connected, this job's count is absent from the response.
func SetAIHubTicketSource(fn func(ctx context.Context) (awaitingReply, needsAttention, pending int, err error)) {
	aiHubTicketMu.Lock()
	defer aiHubTicketMu.Unlock()
	if fn == nil {
		aiHubTicketFn = nil
		return
	}
	aiHubTicketFn = func(ctx context.Context) (aiHubTicketCounts, error) {
		a, n, p, err := fn(ctx)
		return aiHubTicketCounts{a, n, p}, err
	}
}

// aiHubDeps are the dependencies that build the response; a fake is given in tests. A nil counter means "none" (the field is absent from the response).
type aiHubDeps struct {
	enabled      func(capabilities.CapabilityID) bool
	assistant    func(ctx context.Context) AIHubAssistant
	smtpReady    func(ctx context.Context) (bool, error)
	tickets      func(ctx context.Context) (aiHubTicketCounts, error)
	sensitive    func(ctx context.Context) (review, falsePositive int, err error)
	masking      func(ctx context.Context) (int, error)
	proposals    func(ctx context.Context) (int, error)
	counterLimit time.Duration
	onlySource   string // set: only this decision source is read (GET /api/v1/ai/inbox?source=)
	// 2.0.139 Orchestration overview (ai_hub_inbox.go): decision sources, workers, today's counts.
	inbox aiHubInboxDeps
}

func aiHubPtr(n int) *int { return &n }

func aiHubNeedsSetup(j *AIHubJob, reason string, tr, en string) {
	j.Availability, j.Reason, j.ReasonText = "needs_setup", reason, &Loc{TR: tr, EN: en}
}

// buildAIHubOverview builds the jobs. The counters run in parallel and each with its own time limit.
func buildAIHubOverview(ctx context.Context, d aiHubDeps, now time.Time) AIHubOverview {
	if d.counterLimit <= 0 {
		d.counterLimit = aiHubCounterWait
	}
	// The old job list and "Awaiting decision" use the same counters: within one build every counter runs once (2.0.139 lab D6).
	d.smtpReady = once1(d.smtpReady)
	d.tickets = once1(d.tickets)
	d.sensitive = once2(d.sensitive)
	d.masking = once1(d.masking)
	d.proposals = once1(d.proposals)
	d.inbox.changeProposals = once2(d.inbox.changeProposals)
	// The assistant info is a light read (hubStatus: cached provider + local model "refresh when stale"; previously the full status was read in sequence with HTTP calls
	// before the counters).
	asst := AIHubAssistant{}
	if d.assistant != nil {
		asst = d.assistant(ctx)
	}
	llmOK := asst.ExternalActive || asst.LocalAvailable
	on := func(c capabilities.CapabilityID) bool { return d.enabled == nil || d.enabled(c) }

	jobs := []AIHubJob{
		{ID: AIJobAsk, Edition: "community", Link: "/assistant"},
		{ID: AIJobReport, Edition: "community", Link: "/reports?tab=create"},
		{ID: AIJobAlert, Edition: "community", Link: "/assurance/alerts"},
		{ID: AIJobTickets, Edition: "enterprise", Link: "/assurance/tickets"},
		{ID: AIJobCompliance, Edition: "enterprise", Link: "/assurance/audit?tab=compliance"},
		{ID: AIJobSensitive, Edition: "enterprise", Link: "/assurance/sensitive?tab=ai"},
		{ID: AIJobMasking, Edition: "community", Link: "/assurance/sensitive?tab=masking"},
		{ID: AIJobProposals, Edition: "community", Link: "/assistant"},
	}
	idx := map[string]*AIHubJob{}
	for i := range jobs {
		jobs[i].Availability = "ok"
		idx[jobs[i].ID] = &jobs[i]
	}
	noLLM := func(j *AIHubJob) {
		aiHubNeedsSetup(j, "no_llm", "Dil modeli yok: yerel model indirilmemiş ve büyük model tanımlı değil", "No language model: the local model is not available and no large model is set up")
	}
	notLicensed := func(j *AIHubJob) {
		aiHubNeedsSetup(j, "not_licensed", "Enterprise özelliği", "Enterprise feature")
	}
	if !llmOK {
		noLLM(idx[AIJobAsk])
		noLLM(idx[AIJobReport])
		noLLM(idx[AIJobAlert])
	}
	if !on(capabilities.CapAITickets) {
		notLicensed(idx[AIJobTickets])
	}
	if !on(capabilities.CapAuditExport) {
		notLicensed(idx[AIJobCompliance])
	}
	if !on(capabilities.CapSensitiveAIReview) {
		notLicensed(idx[AIJobSensitive])
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	run := func(f func(c context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = recover() }() // a crash in one counter does not bring the response down
			c, cancel := context.WithTimeout(ctx, d.counterLimit)
			defer cancel()
			f(c)
		}()
	}
	set := func(id string, n int, detail map[string]int) {
		mu.Lock()
		defer mu.Unlock()
		idx[id].Pending, idx[id].Detail = aiHubPtr(n), detail
	}
	setup := func(id, reason, tr, en string) {
		mu.Lock()
		defer mu.Unlock()
		if idx[id].Availability == "ok" {
			aiHubNeedsSetup(idx[id], reason, tr, en)
		}
	}

	if idx[AIJobTickets].Availability == "ok" {
		if d.smtpReady != nil {
			run(func(c context.Context) {
				if ok, err := d.smtpReady(c); err == nil && !ok {
					setup(AIJobTickets, "no_smtp", "Giden e-posta sunucusu (SMTP) tanımlı değil", "No outgoing mail server (SMTP) is set up")
				}
			})
		}
		if d.tickets != nil {
			run(func(c context.Context) {
				if n, err := d.tickets(c); err == nil || isStaleValue(err) {
					set(AIJobTickets, n.Pending, map[string]int{"awaiting_reply": n.AwaitingReply, "needs_attention": n.NeedsAttention})
				}
			})
		}
	}
	if idx[AIJobSensitive].Availability == "ok" && d.sensitive != nil {
		run(func(c context.Context) {
			if r, fp, err := d.sensitive(c); err == nil || isStaleValue(err) {
				set(AIJobSensitive, r+fp, map[string]int{"review": r, "false_positive": fp})
			}
		})
	}
	if d.masking != nil {
		run(func(c context.Context) {
			if n, err := d.masking(c); err == nil || isStaleValue(err) {
				set(AIJobMasking, n, nil)
			}
		})
	}
	if d.proposals != nil {
		run(func(c context.Context) {
			if n, err := d.proposals(c); err == nil {
				set(AIJobProposals, n, nil)
			}
		})
	}
	var ib aiHubInboxResult
	run(func(c context.Context) {
		r := buildAIHubInbox(c, d, on, llmOK, asst.ExternalActive)
		mu.Lock()
		ib = r
		mu.Unlock()
	})
	wg.Wait()
	return AIHubOverview{Assistant: asst, Jobs: jobs, Inbox: ib.inbox, AtWork: ib.atWork, Today: ib.today, Paused: ib.paused, GeneratedAt: now.UTC()}
}

// aiHubCache keeps the responses for a short time per key (user); the pending proposal count is user-specific. Concurrent
// requests for the same key share a single computation.
type aiHubCache struct {
	mu  sync.Mutex
	m   map[string]*aiHubCacheEntry
	now func() time.Time
	ttl time.Duration
}

type aiHubCacheEntry struct {
	at   time.Time
	val  AIHubOverview
	busy sync.Mutex
	ok   bool
}

func newAIHubCache(ttl time.Duration, now func() time.Time) *aiHubCache {
	if now == nil {
		now = time.Now
	}
	return &aiHubCache{m: map[string]*aiHubCacheEntry{}, now: now, ttl: ttl}
}

func (c *aiHubCache) get(key string, build func() AIHubOverview) AIHubOverview {
	c.mu.Lock()
	e := c.m[key]
	if e == nil {
		if len(c.m) >= aiHubCacheMax {
			c.evictLocked()
		}
		e = &aiHubCacheEntry{}
		c.m[key] = e
	}
	c.mu.Unlock()
	e.busy.Lock()
	defer e.busy.Unlock()
	if e.ok && c.now().Sub(e.at) < c.ttl {
		return e.val
	}
	e.val, e.at, e.ok = build(), c.now(), true
	return e.val
}

// invalidate drops the cached response of all users (pause/resume, decision made: 2.0.139 lab D4).
func (c *aiHubCache) invalidate() {
	c.mu.Lock()
	c.m = map[string]*aiHubCacheEntry{}
	c.mu.Unlock()
}

func (c *aiHubCache) evictLocked() {
	type kv struct {
		k string
		t time.Time
	}
	all := make([]kv, 0, len(c.m))
	for k, e := range c.m {
		all = append(all, kv{k, e.at})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].t.Before(all[j].t) })
	for i := 0; i < len(all)/2; i++ {
		delete(c.m, all[i].k)
	}
}

var aiHubOverviewCache = newAIHubCache(aiHubCacheTTL, nil)

// aiHubDepsFor builds the production dependencies.
func (a *Assurance) aiHubDepsFor(reg *capabilities.Registry, userID string) aiHubDeps {
	d := aiHubDeps{
		enabled: func(id capabilities.CapabilityID) bool { return reg != nil && reg.IsEnabled(id) },
	}
	if a.Assistant != nil {
		// The full status makes HTTP calls to the local model server and probes the cluster; the overview uses the light read (ai_hub_perf.go).
		d.assistant = a.Assistant.hubStatus
	}
	if a.GM != nil {
		d.smtpReady = func(ctx context.Context) (bool, error) {
			g, err := loadGeneralMail(ctx, a.pg())
			return g.Host != "" && g.From != "", err
		}
		// Change proposals awaiting a decision: chat AND MCP (2.0.139; previously only MCP). Same filter and limit as the list in the Decisions tab.
		d.proposals = func(ctx context.Context) (int, error) {
			chat, mcp, err := a.countPendingChangeProposals(ctx, userID)
			return chat + mcp, err
		}
	}
	aiHubTicketMu.RLock()
	if tf := aiHubTicketFn; tf != nil {
		d.tickets = func(ctx context.Context) (aiHubTicketCounts, error) { return hubTicketsSWR.get(ctx, tf) }
	}
	aiHubTicketMu.RUnlock()
	a.aiHubSensitiveDeps(&d) // Sensitive Data > Assistant analysis counter (Enterprise; absent in the Community build)
	a.aiHubMaskingDeps(&d)   // Masking suggestions counter (Enterprise; absent in the Community build)
	d.inbox = a.aiHubInboxDepsFor(reg, userID)
	return d
}

// RegisterAIHubRoutes - AI center summary (Community analytics).
func (a *Assurance) RegisterAIHubRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	a.registerAIJobRoutes(mux, reg)
	a.registerOrchestrationCommunityRoutes(mux, reg) // Decisions, Runs, statistics (Community)
	a.registerOrchestrationRoutes(mux, reg)          // 2.0.139: Orchestration > Decisions, Runs, Agents (agents_http.go)
	mux.HandleFunc("GET /api/v1/ai/overview", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		out := aiHubOverviewCache.get(u.ID, func() AIHubOverview {
			return buildAIHubOverview(r.Context(), a.aiHubDepsFor(reg, u.ID), time.Now())
		})
		writeJSON(w, http.StatusOK, out)
	}))
	// Decision Center: the count of a SINGLE decision source. So that the rows do not wait for each other, the UI asks for each source separately; the server reads only that source's counter
	// (with its own time limit; the cached heavy counters are emptied on write). It does not compute all the jobs and workers of the overview.
	mux.HandleFunc("GET /api/v1/ai/inbox", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		src := strings.TrimSpace(r.URL.Query().Get("source"))
		if !slices.Contains(inboxSources, src) {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("geçersiz karar kaynağı", "invalid decision source"))
			return
		}
		noStore(w)
		writeJSON(w, http.StatusOK, map[string]any{"item": a.inboxItem(r.Context(), reg, u.ID, src), "generated_at": time.Now().UTC()})
	}))
}

// inboxItem reads the row of a single decision source (nil: the source does not exist in this version/role or the counter could not be read).
func (a *Assurance) inboxItem(ctx context.Context, reg *capabilities.Registry, userID, src string) *AIHubInboxItem {
	d := a.aiHubDepsFor(reg, userID)
	d.onlySource = src
	d.once()
	external := false
	if src == InboxAgentProposals && d.assistant != nil {
		external = d.assistant(ctx).ExternalActive
	}
	on := func(c capabilities.CapabilityID) bool { return d.enabled == nil || d.enabled(c) }
	return pickInboxItem(buildAIHubInbox(ctx, d, on, false, external).inbox, src)
}

// pickInboxItem: for a known source "no row" is never returned (2.0.139: item:null, the badge/title/total diverged). If the counter could not be read because of the time
// limit/an error and there is no last known value either, or the source does not exist in this version, "unavailable" is returned; the UI shows "-".
func pickInboxItem(items []AIHubInboxItem, src string) *AIHubInboxItem {
	for _, it := range items {
		if it.Source == src {
			it := it
			return &it
		}
	}
	return &AIHubInboxItem{Source: src, State: "unavailable", Stale: true, Link: inboxLinks[src]}
}

// once builds the same one-shot wrappers as the overview (within one build every counter runs once).
func (d *aiHubDeps) once() {
	d.smtpReady = once1(d.smtpReady)
	d.tickets = once1(d.tickets)
	d.sensitive = once2(d.sensitive)
	d.masking = once1(d.masking)
	d.proposals = once1(d.proposals)
	d.inbox.changeProposals = once2(d.inbox.changeProposals)
}
