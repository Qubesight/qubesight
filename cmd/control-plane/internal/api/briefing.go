// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// Good-morning summary (morning summary): every day at a set time (default 06:00, in the screen time zone) the system's last 24 hours are looked at and
// whoever opens the system in the morning is greeted with a short summary: the general state (3-6 sentences) and "Things to look at today" (at most 7 items, each linked to the relevant
// screen).
//
// The facts are collected in code (briefing_facts.go): log ingest (the last 24 hours and the median of 7 days), newly silent regular sources, the Security
// dashboard detections, threat analytics signals, open alarms, Guardium/S-TAP health, the cluster, disk, cold tier, backup, licence,
// update and sensitive data. Each section reads a documented API endpoint as an internal request (the same path as the MCP tools); in Community
// the Enterprise endpoints count as "absent", the summary still comes out.
//
// Text: the active large model (Enterprise) writes it if there is one, otherwise the local model (Gemma), otherwise a rule-based template. The model writes only the summary
// paragraph and the priority of the items; the items' text and links are in code (the model cannot invent a link). The facts are given to the model as
// untrusted data (user/object names can be text written by an attacker); the SQL text never goes.
//
// Permission: the summary is shown to the roles that can see the Security dashboard (admin, analyst, dba, auditor); each section is limited to the endpoint
// that role can see on screen (e.g. cluster and backup admin + auditor, disk and update admin only). If the roles see different section sets a separate text is written for each
// set.
//
// Storage: system_settings (setting: assistant_briefing; each day: assistant_briefing:YYYY-MM-DD), 14 days. No migration needed.

const (
	briefingSettingsKey = "assistant_briefing"
	briefingDayPrefix   = "assistant_briefing:"
	briefingKeepDays    = 14
	briefingMaxItems    = 7
	// lockBriefing: a single node in the cluster produces ("QSBRIEF").
	lockBriefing int64 = 0x5153425249454601
)

var briefingTimeRe = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

// briefingSettings is the morning summary setting in Settings > Assistant.
type briefingSettings struct {
	Enabled   bool       `json:"enabled"`
	Time      string     `json:"time"` // SS:DD, ekran saat diliminde
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
}

func defaultBriefingSettings() briefingSettings {
	return briefingSettings{Enabled: true, Time: "06:00"}
}

// briefingItem is a "Things to look at today" item. The text and link are in code.
type briefingItem struct {
	ID       string `json:"id"`
	Section  string `json:"section"`
	Severity string `json:"severity"` // critical | high | medium | info
	Text     Loc    `json:"text"`
	Link     string `json:"link"`
}

// briefingVariant is the text of a role set (roles that see the same sections).
type briefingVariant struct {
	Roles    []string       `json:"roles"`
	Sections []string       `json:"sections"`
	Summary  Loc            `json:"summary"`
	Focus    []string       `json:"focus"` // item ids, in priority order
	Notes    map[string]Loc `json:"notes,omitempty"`
	Source   string         `json:"source"` // external | local | template
	LLM      *llmUse        `json:"llm,omitempty"`
	Fallback string         `json:"fallback,omitempty"` // the reason if it fell back from the model to the template
	// FallbackEN is the English of the reason (2.0.108: a Turkish error text was visible in the English UI).
	FallbackEN string `json:"fallback_en,omitempty"`
	InTokens   int    `json:"input_tokens,omitempty"`
	OutToks    int    `json:"output_tokens,omitempty"`
	MS         int64  `json:"ms"`
}

// briefingDoc is the summary of a day (stored in system_settings).
type briefingDoc struct {
	Date        string                      `json:"date"` // YYYY-MM-DD, ekran saat diliminde
	Zone        string                      `json:"zone"`
	GeneratedAt time.Time                   `json:"generated_at"`
	Trigger     string                      `json:"trigger"` // schedule | catch_up | first_visit | manual
	By          string                      `json:"by"`
	From        time.Time                   `json:"from"`
	To          time.Time                   `json:"to"`
	Facts       briefingFacts               `json:"facts"`
	Items       []briefingItem              `json:"items"`
	Variants    map[string]*briefingVariant `json:"variants"`
	TookMS      int64                       `json:"took_ms"`
}

// briefingSectionRoles: the roles that can see each section, the same as the source endpoint's role rule (the variables are those endpoints' own lists).
var briefingSectionRoles = map[string][]auth.Role{
	"ingest":    alertReaderRoles,    // Source Health
	"sources":   alertReaderRoles,    // GET /api/v1/assurance/sources/health
	"security":  analysisReaderRoles, // GET /api/v1/analytics/dash?type=security
	"signals":   analysisReaderRoles, // GET /api/v1/analysis/signals
	"alerts":    alertReaderRoles,    // GET /api/v1/assurance/alerts
	"guardium":  analysisReaderRoles, // GET /api/v1/guardium/health/overview (every authenticated role)
	"cluster":   backupReaderRoles,   // GET /api/v1/assurance/cluster/status
	"storage":   {auth.RoleAdmin},    // GET /api/v1/admin/storage-lifecycle
	"coldtier":  coldReaderRoles,     // GET /api/v1/assurance/coldtier/status
	"backup":    backupReaderRoles,   // GET /api/v1/assurance/backup/overview
	"license":   analysisReaderRoles, // GET /api/v1/license
	"update":    {auth.RoleAdmin},    // GET /api/v1/admin/patches/channel
	"sensitive": alertReaderRoles,    // GET /api/v1/assurance/sensitive/overview
}

// briefingSectionOrder: the fixed order of the sections (items of equal importance in this order).
var briefingSectionOrder = []string{"security", "signals", "alerts", "sources", "ingest", "guardium", "cluster", "coldtier", "backup", "storage", "license", "update", "sensitive"}

// briefingSectionsFor are the sections the role can see (in order).
func briefingSectionsFor(role auth.Role) []string {
	role = auth.NormalizeRole(role)
	var out []string
	for _, s := range briefingSectionOrder {
		for _, r := range briefingSectionRoles[s] {
			if r == role {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

func briefingVariantKey(sections []string) string { return strings.Join(sections, ",") }

// BriefingService is the scheduler and store of the morning summary.
type BriefingService struct {
	a   *Assurance
	mux http.Handler

	mu        sync.Mutex
	running   bool
	lastErr   string
	lastErrEN string
	lastAt    time.Time

	// Live checklist (GET /api/v1/analysis/briefing/live): a 60 s in-memory cache per section set, a single computation at a time.
	liveMu    sync.Mutex
	live      map[string]*briefingLive
	liveFlows map[string]*briefingLiveFlow

	// Tests replace it.
	now     func() time.Time
	collect func(ctx context.Context, from, to time.Time) briefingFacts
	narrate func(ctx context.Context, f briefingFacts, items []briefingItem, zone string) *briefingVariant
	store   briefingStore
}

// briefingStore is where the days are stored (PostgreSQL system_settings; memory in tests).
type briefingStore interface {
	loadSettings(ctx context.Context) (briefingSettings, error)
	saveSettings(ctx context.Context, s briefingSettings) error
	load(ctx context.Context, date string) (*briefingDoc, error) // nil, nil if none
	save(ctx context.Context, d *briefingDoc) error
	dates(ctx context.Context) ([]string, error) // yeniden eskiye
	prune(ctx context.Context, keepFrom string) error
	lock(ctx context.Context) (release func(), ok bool, err error)
}

// ---- PostgreSQL deposu ----

type pgBriefingStore struct{ db func() *sql.DB }

var errBriefingNoDB = errL("özet deposu yok (PostgreSQL)", "no briefing store (PostgreSQL)")

func (p pgBriefingStore) loadSettings(ctx context.Context) (briefingSettings, error) {
	st := defaultBriefingSettings()
	db := p.db()
	if db == nil {
		return st, errBriefingNoDB
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, briefingSettingsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return defaultBriefingSettings(), err
	}
	if !briefingTimeRe.MatchString(st.Time) {
		st.Time = "06:00"
	}
	return st, nil
}

func (p pgBriefingStore) put(ctx context.Context, key string, v any) error {
	db := p.db()
	if db == nil {
		return errBriefingNoDB
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, key, string(b))
	return err
}

func (p pgBriefingStore) saveSettings(ctx context.Context, s briefingSettings) error {
	return p.put(ctx, briefingSettingsKey, s)
}

func (p pgBriefingStore) save(ctx context.Context, d *briefingDoc) error {
	return p.put(ctx, briefingDayPrefix+d.Date, d)
}

func (p pgBriefingStore) load(ctx context.Context, date string) (*briefingDoc, error) {
	db := p.db()
	if db == nil {
		return nil, errBriefingNoDB
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, briefingDayPrefix+date).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d briefingDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func (p pgBriefingStore) dates(ctx context.Context) ([]string, error) {
	db := p.db()
	if db == nil {
		return nil, errBriefingNoDB
	}
	rows, err := db.QueryContext(ctx, `SELECT substr(key, $2) FROM system_settings WHERE key LIKE $1 ORDER BY key DESC LIMIT 60`,
		briefingDayPrefix+"%", len(briefingDayPrefix)+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if rows.Scan(&d) == nil {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

func (p pgBriefingStore) prune(ctx context.Context, keepFrom string) error {
	db := p.db()
	if db == nil {
		return errBriefingNoDB
	}
	_, err := db.ExecContext(ctx, `DELETE FROM system_settings WHERE key LIKE $1 AND key < $2`, briefingDayPrefix+"%", briefingDayPrefix+keepFrom)
	return err
}

func (p pgBriefingStore) lock(ctx context.Context) (func(), bool, error) {
	return clusterTryLock(ctx, p.db(), lockBriefing)
}

// ---- zamanlama ----

// NewBriefingService sets up the service. mux: the router the facts are read from (all the API endpoints).
func NewBriefingService(a *Assurance, mux http.Handler) *BriefingService {
	b := &BriefingService{a: a, mux: mux, now: time.Now}
	b.store = pgBriefingStore{db: func() *sql.DB {
		if a == nil || a.GM == nil {
			return nil
		}
		return a.pg()
	}}
	b.collect = b.collectFacts
	b.narrate = b.narrateWithModel
	return b
}

func (b *BriefingService) loc(ctx context.Context) *time.Location {
	if b.a != nil && b.a.Assistant != nil {
		return b.a.Assistant.displayLoc(ctx)
	}
	return time.UTC
}

// scheduledAt is the summary moment of the given day (in the screen time zone).
func briefingScheduledAt(day time.Time, hhmm string, loc *time.Location) time.Time {
	m := briefingTimeRe.FindStringSubmatch(hhmm)
	h, mi := 6, 0
	if m != nil {
		h = int(m[1][0]-'0')*10 + int(m[1][1]-'0')
		mi = int(m[2][0]-'0')*10 + int(m[2][1]-'0')
	}
	d := day.In(loc)
	return time.Date(d.Year(), d.Month(), d.Day(), h, mi, 0, 0, loc)
}

// due returns the day to be produced if today's summary is due but absent ("" = not needed).
func (b *BriefingService) due(ctx context.Context) (date string, late bool, err error) {
	st, err := b.store.loadSettings(ctx)
	if err != nil && !errors.Is(err, errBriefingNoDB) {
		return "", false, err
	}
	if !st.Enabled {
		return "", false, nil
	}
	loc := b.loc(ctx)
	now := b.now().In(loc)
	at := briefingScheduledAt(now, st.Time, loc)
	if now.Before(at) {
		return "", false, nil
	}
	date = now.Format("2006-01-02")
	d, err := b.store.load(ctx, date)
	if err != nil {
		return "", false, err
	}
	if d != nil {
		return "", false, nil
	}
	return date, now.Sub(at) > 15*time.Minute, nil
}

// Start starts the scheduler: it looks once a minute; also at startup (a missed summary is produced at once).
func (b *BriefingService) Start(ctx context.Context) {
	go func() {
		t := time.NewTimer(45 * time.Second) // at startup let the other services (ClickHouse, the Guardium read) be ready
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			b.tick(ctx)
			t.Reset(time.Minute)
		}
	}()
}

func (b *BriefingService) tick(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	date, late, err := b.due(cctx)
	cancel()
	if err != nil || date == "" {
		return
	}
	trigger := "schedule"
	if late {
		trigger = "catch_up"
	}
	_ = b.generate(ctx, trigger, "system", false)
}

var errBriefingBusy = errL("özet zaten üretiliyor", "a briefing is already being generated")

// generate produces and stores today's summary. force: produces again even if today's summary exists ("Create now").
func (b *BriefingService) generate(ctx context.Context, trigger, by string, force bool) error {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return errBriefingBusy
	}
	b.running = true
	b.mu.Unlock()
	err := b.generateLocked(ctx, trigger, by, force)
	b.mu.Lock()
	b.running, b.lastAt = false, b.now()
	// If another node is producing (the lock is on it) this is not an error; it is not shown as "Last generation error" (2.0.101 AWS finding:
	// the English UI said "summary is already being produced"). The previous real error is not deleted either.
	if !errors.Is(err, errBriefingBusy) {
		b.lastErr, b.lastErrEN = "", ""
		if err != nil {
			b.lastErr, b.lastErrEN = trunc(err.Error(), 300), trunc(errTextEN(err), 300)
		}
	}
	b.mu.Unlock()
	return err
}

func (b *BriefingService) generateLocked(ctx context.Context, trigger, by string, force bool) error {
	// No total time limit (2.0.124): the local model can be slow on the CPU; it waits at background priority (interactive requests go first),
	// if the local server dies the health watcher cuts the call. An external provider has its own per-call limit.
	ctx = withBackgroundJob(ctx, jobKindBriefing)
	if by != "" && by != "system" {
		m := jobMetaOf(ctx)
		m.User = by // a manual refresh: the administrator screen shows who asked for it
		ctx = withJobMeta(ctx, m)
	}
	release, ok, err := b.store.lock(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errBriefingBusy // another node is producing
	}
	defer release()
	loc := b.loc(ctx)
	start := b.now()
	date := start.In(loc).Format("2006-01-02")
	if !force {
		if d, err := b.store.load(ctx, date); err != nil {
			return err
		} else if d != nil {
			return nil // another node just produced
		}
	}
	to := start.UTC().Truncate(time.Minute)
	from := to.Add(-24 * time.Hour)
	facts := b.collect(ctx, from, to)
	items := buildBriefingItems(facts)
	doc := &briefingDoc{Date: date, Zone: loc.String(), Trigger: trigger, By: by, From: from, To: to, Facts: facts, Items: items,
		Variants: map[string]*briefingVariant{}}
	// One text for each different section set (from the reader roles).
	for _, role := range analysisReaderRoles {
		secs := briefingSectionsFor(role)
		key := briefingVariantKey(secs)
		if v, ok := doc.Variants[key]; ok {
			v.Roles = append(v.Roles, string(role))
			continue
		}
		vf := facts.only(secs)
		vi := itemsIn(items, secs)
		v := b.narrate(ctx, vf, vi, loc.String())
		if v == nil {
			v = templateBriefing(vf, vi)
		}
		v.Roles, v.Sections = []string{string(role)}, secs
		doc.Variants[key] = v
	}
	doc.GeneratedAt = b.now().UTC()
	doc.TookMS = b.now().Sub(start).Milliseconds()
	if err := b.store.save(ctx, doc); err != nil {
		return err
	}
	keepFrom := start.In(loc).AddDate(0, 0, -(briefingKeepDays - 1)).Format("2006-01-02")
	_ = b.store.prune(ctx, keepFrom)
	if b.a != nil && b.a.Audit != nil {
		sources := map[string]string{}
		for k, v := range doc.Variants {
			sources[k] = v.Source
		}
		b.a.Audit.Enqueue(AuditEvent{Category: AuditCatSystem, Action: "briefing_generated", Outcome: "success", Actor: by, ActorRole: "system",
			AuthMethod: "system", TargetType: "briefing", TargetID: date,
			Details: map[string]any{"trigger": trigger, "items": len(items), "variants": len(doc.Variants), "sources": sources, "took_ms": doc.TookMS}})
	}
	return nil
}

// ---- okuma ----

// briefingView is the summary a role sees.
type briefingView struct {
	Status      string           `json:"status"` // ready | generating | none
	Date        string           `json:"date,omitempty"`
	Today       string           `json:"today"`
	IsToday     bool             `json:"is_today"`
	GeneratedAt *time.Time       `json:"generated_at,omitempty"`
	Zone        string           `json:"zone,omitempty"`
	From        *time.Time       `json:"from,omitempty"`
	To          *time.Time       `json:"to,omitempty"`
	Summary     *Loc             `json:"summary,omitempty"`
	Items       []briefingItemV  `json:"items"`
	More        int              `json:"more"` // number of items not shown
	Source      string           `json:"source,omitempty"`
	LLM         *llmUse          `json:"llm,omitempty"`
	Fallback    string           `json:"fallback,omitempty"`
	FallbackEN  string           `json:"fallback_en,omitempty"`
	Usage       *briefingUsage   `json:"usage,omitempty"` // the model cost of this role set's text
	Facts       *briefingFacts   `json:"facts,omitempty"`
	History     []string         `json:"history"`
	Generating  bool             `json:"generating"`
	LastError   string           `json:"last_error,omitempty"` // only to the administrator
	LastErrorEN string           `json:"last_error_en,omitempty"`
	Settings    briefingSettings `json:"settings"`
	NextAt      *time.Time       `json:"next_at,omitempty"`
	CanGenerate bool             `json:"can_generate"`
}

// briefingUsage is the token count and duration of the model call that wrote the text.
type briefingUsage struct {
	InputTokens  int   `json:"input_tokens"`
	OutputTokens int   `json:"output_tokens"`
	MS           int64 `json:"ms"`
}

// briefingItemV is a shown item (with the model's short note).
type briefingItemV struct {
	briefingItem
	Note *Loc `json:"note,omitempty"`
}

// view filters the document with the role's sections and puts the items in priority order.
func (d *briefingDoc) view(role auth.Role) (briefingView, bool) {
	secs := briefingSectionsFor(role)
	v := d.Variants[briefingVariantKey(secs)]
	if v == nil { // an old document or the role set changed: the template
		f := d.Facts.only(secs)
		v = templateBriefing(f, itemsIn(d.Items, secs))
	}
	allowed := map[string]bool{}
	for _, s := range secs {
		allowed[s] = true
	}
	byID := map[string]briefingItem{}
	var visible []briefingItem
	for _, it := range d.Items {
		if allowed[it.Section] {
			byID[it.ID] = it
			visible = append(visible, it)
		}
	}
	var out []briefingItemV
	seen := map[string]bool{}
	add := func(it briefingItem) {
		if seen[it.ID] {
			return
		}
		seen[it.ID] = true
		iv := briefingItemV{briefingItem: it}
		if n, ok := v.Notes[it.ID]; ok && (n.TR != "" || n.EN != "") {
			nn := n
			iv.Note = &nn
		}
		out = append(out, iv)
	}
	for _, id := range v.Focus {
		if it, ok := byID[id]; ok {
			add(it)
		}
	}
	for _, it := range sortBriefingItems(visible) {
		add(it)
	}
	more := 0
	if len(out) > briefingMaxItems {
		more = len(out) - briefingMaxItems
		out = out[:briefingMaxItems]
	}
	f := d.Facts.only(secs)
	gen, from, to := d.GeneratedAt, d.From, d.To
	sum := v.Summary
	return briefingView{Status: "ready", Date: d.Date, GeneratedAt: &gen, Zone: d.Zone, From: &from, To: &to, Summary: &sum, Items: out,
		More: more, Source: v.Source, LLM: v.LLM, Fallback: v.Fallback, FallbackEN: v.FallbackEN, Usage: &briefingUsage{InputTokens: v.InTokens, OutputTokens: v.OutToks, MS: v.MS},
		Facts: &f}, true
}

var briefingSevRank = map[string]int{"critical": 0, "high": 1, "medium": 2, "info": 3}

func sortBriefingItems(in []briefingItem) []briefingItem {
	out := append([]briefingItem(nil), in...)
	order := map[string]int{}
	for i, s := range briefingSectionOrder {
		order[s] = i
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := briefingSevRank[out[i].Severity], briefingSevRank[out[j].Severity]
		if ri != rj {
			return ri < rj
		}
		return order[out[i].Section] < order[out[j].Section]
	})
	return out
}

func itemsIn(items []briefingItem, secs []string) []briefingItem {
	allowed := map[string]bool{}
	for _, s := range secs {
		allowed[s] = true
	}
	var out []briefingItem
	for _, it := range items {
		if allowed[it.Section] {
			out = append(out, it)
		}
	}
	return out
}

// ---- live checklist ----

// briefingLiveTTL: how long the live list is kept in memory for the same section set (protects the databases).
const briefingLiveTTL = 60 * time.Second

// briefingLiveTimeout: the upper bound of the live computation. The producer sets no time limit (waits at background priority); since a read request is a request it is limited.
const briefingLiveTimeout = 2 * time.Minute

type briefingLive struct {
	at    time.Time
	items []briefingItem
	more  int
}

// briefingLiveFlow: the computation in progress; those waiting share the same result.
type briefingLiveFlow struct {
	done chan struct{}
	res  *briefingLive
	err  error
}

// briefingLiveView: the GET /api/v1/analysis/briefing/live response.
type briefingLiveView struct {
	GeneratedAt time.Time       `json:"generated_at"`
	Items       []briefingItemV `json:"items"`
	More        int             `json:"more"`
}

// liveItems gives the current checklist for the role's sections. The facts and items come from the code the summary is produced by (collect + buildBriefingItems);
// the model is not called, nothing is written to the store. The result is kept for 60 s per section set; calls arriving at the same time share a single computation.
func (b *BriefingService) liveItems(ctx context.Context, role auth.Role) (*briefingLive, error) {
	secs := briefingSectionsFor(role)
	key := briefingVariantKey(secs)
	for {
		b.liveMu.Lock()
		if c := b.live[key]; c != nil && b.now().Sub(c.at) < briefingLiveTTL {
			b.liveMu.Unlock()
			return c, nil
		}
		if fl := b.liveFlows[key]; fl != nil {
			b.liveMu.Unlock()
			select {
			case <-fl.done:
				if fl.err != nil {
					return nil, fl.err
				}
				return fl.res, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		fl := &briefingLiveFlow{done: make(chan struct{})}
		if b.liveFlows == nil {
			b.liveFlows = map[string]*briefingLiveFlow{}
		}
		b.liveFlows[key] = fl
		b.liveMu.Unlock()

		// The computation is independent of the caller's context (those waiting benefit too) but limited.
		cctx, cancel := context.WithTimeout(withBackgroundJob(context.WithoutCancel(ctx), jobKindBriefing), briefingLiveTimeout)
		now := b.now()
		to := now.UTC().Truncate(time.Minute)
		facts := b.collect(cctx, to.Add(-24*time.Hour), to)
		err := cctx.Err()
		cancel()
		if err == nil {
			sorted := sortBriefingItems(itemsIn(buildBriefingItems(facts), secs))
			more := 0
			if len(sorted) > briefingMaxItems {
				more = len(sorted) - briefingMaxItems
				sorted = sorted[:briefingMaxItems]
			}
			fl.res = &briefingLive{at: now, items: sorted, more: more}
		} else {
			fl.err = err
		}
		b.liveMu.Lock()
		if fl.res != nil {
			if b.live == nil {
				b.live = map[string]*briefingLive{}
			}
			b.live[key] = fl.res
		}
		delete(b.liveFlows, key)
		b.liveMu.Unlock()
		close(fl.done)
		if fl.err != nil {
			return nil, fl.err
		}
		return fl.res, nil
	}
}

// ---- HTTP ----

var briefingDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// RegisterBriefingRoutes: GET /api/v1/analysis/briefing, POST /api/v1/analysis/briefing/generate, GET/PUT /api/v1/analysis/briefing/settings.
// mux is the router the facts are read from (the same as MCP).
func (a *Assurance) RegisterBriefingRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	if a.Briefing == nil {
		a.Briefing = NewBriefingService(a, mux)
	}
	b := a.Briefing
	mux.HandleFunc("GET /api/v1/analysis/briefing", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		date := strings.TrimSpace(r.URL.Query().Get("date"))
		if date != "" && !briefingDateRe.MatchString(date) {
			writeJSONErrorLoc(w, http.StatusBadRequest, L("tarih YYYY-AA-GG biçiminde olmalı", "date must be YYYY-MM-DD"))
			return
		}
		v, err := b.viewFor(r.Context(), u, date)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("özet okunamadı: ", "the briefing could not be read: ", err))
			return
		}
		writeJSON(w, http.StatusOK, v)
	}))
	// Live checklist: a read (no audit record), the same gate and the same section filter as the saved summary; the model is not called, nothing is written to the store.
	mux.HandleFunc("GET /api/v1/analysis/briefing/live", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		live, err := b.liveItems(r.Context(), u.Role)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("canlı liste okunamadı: ", "the live checklist could not be read: ", err))
			return
		}
		items := make([]briefingItemV, 0, len(live.items))
		for _, it := range live.items {
			items = append(items, briefingItemV{briefingItem: it})
		}
		writeJSON(w, http.StatusOK, briefingLiveView{GeneratedAt: live.at.UTC(), Items: items, More: live.more})
	}))
	mux.HandleFunc("POST /api/v1/analysis/briefing/generate", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		b.mu.Lock()
		busy := b.running
		b.mu.Unlock()
		if busy {
			writeJSONErrorLoc(w, http.StatusConflict, L("özet zaten üretiliyor; birkaç dakika sonra bakın", "the briefing is already being generated; check again in a few minutes"))
			return
		}
		go func() { _ = b.generate(context.WithoutCancel(r.Context()), "manual", u.Username, true) }()
		a.auditReq(r, AuditCatConfig, "briefing_generate", "success", "briefing", "today", nil)
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "generating"})
	}))
	mux.HandleFunc("GET /api/v1/analysis/briefing/settings", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
			return
		}
		st, err := b.store.loadSettings(r.Context())
		if err != nil && !errors.Is(err, errBriefingNoDB) {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("ayar okunamadı: ", "the setting could not be read: ", err))
			return
		}
		writeJSON(w, http.StatusOK, st)
	}))
	mux.HandleFunc("PUT /api/v1/analysis/briefing/settings", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, auth.RoleAdmin)
		if !ok {
			return
		}
		var in struct {
			Enabled *bool   `json:"enabled"`
			Time    *string `json:"time"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		st, err := b.store.loadSettings(r.Context())
		if err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("ayar okunamadı: ", "the setting could not be read: ", err))
			return
		}
		if in.Enabled != nil {
			st.Enabled = *in.Enabled
		}
		if in.Time != nil {
			t := strings.TrimSpace(*in.Time)
			if !briefingTimeRe.MatchString(t) {
				writeJSONErrorLoc(w, http.StatusBadRequest, L("saat SS:DD biçiminde olmalı (ör. 06:00)", "time must be HH:MM (e.g. 06:00)"))
				return
			}
			st.Time = t
		}
		now := b.now().UTC()
		st.UpdatedAt, st.UpdatedBy = &now, u.Username
		if err := b.store.saveSettings(r.Context(), st); err != nil {
			writeJSONErrorLoc(w, http.StatusServiceUnavailable, locPrefix("ayar kaydedilemedi: ", "the setting could not be saved: ", err))
			return
		}
		a.auditReq(r, AuditCatConfig, "briefing_settings_updated", "success", "briefing", "settings", map[string]any{"enabled": st.Enabled, "time": st.Time})
		writeJSON(w, http.StatusOK, st)
	}))
}

// StartBriefing starts the morning summary scheduler (called after RegisterBriefingRoutes).
func (a *Assurance) StartBriefing(ctx context.Context) {
	if a.Briefing != nil {
		a.Briefing.Start(ctx)
	}
}

// viewFor builds the summary the user sees. If date is empty today's (if none the latest) summary; if its time has passed but it has not been produced it starts the production.
func (b *BriefingService) viewFor(ctx context.Context, u *auth.User, date string) (briefingView, error) {
	loc := b.loc(ctx)
	now := b.now().In(loc)
	today := now.Format("2006-01-02")
	st, err := b.store.loadSettings(ctx)
	if err != nil && !errors.Is(err, errBriefingNoDB) {
		return briefingView{}, err
	}
	dates, err := b.store.dates(ctx)
	if err != nil {
		return briefingView{}, err
	}
	if dates == nil {
		dates = []string{}
	}
	// First visit: its time has passed but it has not been produced (the node was off at that hour) -> produce in the background.
	if date == "" {
		if d, _, derr := b.due(ctx); derr == nil && d != "" {
			go func() { _ = b.generate(context.Background(), "first_visit", "system", false) }()
		}
	}
	pick := date
	if pick == "" && len(dates) > 0 {
		pick = dates[0]
	}
	var doc *briefingDoc
	if pick != "" {
		if doc, err = b.store.load(ctx, pick); err != nil {
			return briefingView{}, err
		}
	}
	var v briefingView
	if doc != nil {
		v, _ = doc.view(u.Role)
	} else {
		v = briefingView{Status: "none", Items: []briefingItemV{}}
	}
	isAdmin := auth.NormalizeRole(u.Role) == auth.RoleAdmin
	b.mu.Lock()
	v.Generating = b.running
	if isAdmin {
		v.LastError, v.LastErrorEN = b.lastErr, b.lastErrEN
	}
	b.mu.Unlock()
	if !isAdmin {
		v.Fallback, v.FallbackEN = "", "" // the provider's error text only to the administrator
	}
	if v.Status == "none" && v.Generating {
		v.Status = "generating"
	}
	v.Today, v.IsToday, v.History, v.Settings = today, v.Date == today, dates, st
	v.CanGenerate = isAdmin
	if st.Enabled {
		next := briefingScheduledAt(now, st.Time, loc)
		if !now.Before(next) {
			next = briefingScheduledAt(now.AddDate(0, 0, 1), st.Time, loc)
		}
		nu := next.UTC()
		v.NextAt = &nu
	}
	return v, nil
}
