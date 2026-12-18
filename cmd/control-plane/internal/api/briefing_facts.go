// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

// The facts of the morning summary. Each section is a limited read (a short time limit, at most a few hundred rows); if a section cannot be read the summary comes out
// without it (the reason is written to Missing). The section names are the same as briefingSectionRoles.

type briefingFacts struct {
	Ingest    *briefIngest    `json:"ingest,omitempty"`
	Sources   *briefSources   `json:"sources,omitempty"`
	Security  *briefSecurity  `json:"security,omitempty"`
	Signals   *briefSignals   `json:"signals,omitempty"`
	Alerts    *briefAlerts    `json:"alerts,omitempty"`
	Guardium  *briefGuardium  `json:"guardium,omitempty"`
	Cluster   *briefCluster   `json:"cluster,omitempty"`
	Storage   *briefStorage   `json:"storage,omitempty"`
	ColdTier  *briefColdTier  `json:"coldtier,omitempty"`
	Backup    *briefBackup    `json:"backup,omitempty"`
	License   *briefLicense   `json:"license,omitempty"`
	Update    *briefUpdate    `json:"update,omitempty"`
	Sensitive *briefSensitive `json:"sensitive,omitempty"`
	// Missing: sections that cannot be read / are not in this installation, and the reason (enterprise_required, not_configured, error: ...).
	Missing map[string]string `json:"missing,omitempty"`
}

// only leaves only the given sections (what the role can see).
func (f briefingFacts) only(secs []string) briefingFacts {
	keep := map[string]bool{}
	for _, s := range secs {
		keep[s] = true
	}
	out := briefingFacts{}
	if keep["ingest"] {
		out.Ingest = f.Ingest
	}
	if keep["sources"] {
		out.Sources = f.Sources
	}
	if keep["security"] {
		out.Security = f.Security
	}
	if keep["signals"] {
		out.Signals = f.Signals
	}
	if keep["alerts"] {
		out.Alerts = f.Alerts
	}
	if keep["guardium"] {
		out.Guardium = f.Guardium
	}
	if keep["cluster"] {
		out.Cluster = f.Cluster
	}
	if keep["storage"] {
		out.Storage = f.Storage
	}
	if keep["coldtier"] {
		out.ColdTier = f.ColdTier
	}
	if keep["backup"] {
		out.Backup = f.Backup
	}
	if keep["license"] {
		out.License = f.License
	}
	if keep["update"] {
		out.Update = f.Update
	}
	if keep["sensitive"] {
		out.Sensitive = f.Sensitive
	}
	for k, v := range f.Missing {
		if keep[k] {
			if out.Missing == nil {
				out.Missing = map[string]string{}
			}
			out.Missing[k] = v
		}
	}
	return out
}

// ---- sections ----

type briefIngest struct {
	Last24h  int64              `json:"last_24h"`
	Median7d int64              `json:"median_7d"` // the median of the previous 7 days' daily totals
	Groups   []briefIngestGroup `json:"groups"`
}

type briefIngestGroup struct {
	Name       string `json:"name"` // product: POSTGRESQL, ORACLE, GUARDIUM, KAFKA ...
	Last24h    int64  `json:"last_24h"`
	Median7d   int64  `json:"median_7d"`
	ActiveDays int    `json:"active_days_7d"`
	Change     string `json:"change,omitempty"` // drop | spike
}

type briefSources struct {
	Total   int           `json:"total"`
	Silent  int           `json:"silent"`
	Stopped []briefSource `json:"stopped"` // regular in the previous days, silent now
	Quiet   int           `json:"quiet"`   // the silence of intermittent / sparse sources (a single row)
	QuietEx []string      `json:"quiet_examples,omitempty"`
}

type briefSource struct {
	Asset         string `json:"asset"`
	Engine        string `json:"engine"`
	SilentMinutes int64  `json:"silent_minutes"`
	ActiveDays    int    `json:"active_days_7d"`
	LastEvent     string `json:"last_event,omitempty"`
}

type briefSecurity struct {
	Total      int64           `json:"total_events"`
	Risky      int64           `json:"risky_events"`
	Categories []briefSecCat   `json:"categories"` // only those with a count > 0
	Actors     []briefSecActor `json:"top_actors"`
}

type briefSecCat struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Severity string `json:"severity"`
	Count    int64  `json:"count"`
	Prev     int64  `json:"prev_24h"`
}

type briefSecActor struct {
	User  string `json:"user"`
	Risky int64  `json:"risky_events"`
	Top   string `json:"top_category"`
}

type briefSignals struct {
	Counts map[string]int64 `json:"counts"`
	Top    []briefSignal    `json:"top"`
}

type briefSignal struct {
	Rule     string `json:"rule"`
	Kind     string `json:"kind"`
	Entity   string `json:"entity"`
	Severity string `json:"severity"`
}

type briefAlerts struct {
	Open       int64            `json:"open"`
	New24h     int64            `json:"new_24h"`
	ByCategory map[string]int64 `json:"open_by_category"`
	NewByCat   map[string]int64 `json:"new_by_category"`
	NewTop     []briefAlert     `json:"new_top"` // newly opened, other than source silence
	RulesFail  int64            `json:"rules_failing"`
}

type briefAlert struct {
	Title    Loc    `json:"title"`
	Category string `json:"category"`
	Severity string `json:"severity"`
}

type briefGuardium struct {
	Verdict       string   `json:"verdict"`
	AgentsTotal   int64    `json:"agents_total"`
	AgentsDown    int64    `json:"agents_down"`
	AgentsUnknown int64    `json:"agents_unknown"`
	UnitsTotal    int64    `json:"units_total"`
	UnitsDown     int64    `json:"units_down"`
	Issues        []string `json:"issues,omitempty"`
	BadAgents     []string `json:"bad_agents,omitempty"`
	// TLSUntrusted: units that are running but whose certificate is not trusted (S-TAP status cannot be read) - name and SHA-256 fingerprint.
	TLSUntrusted []briefTLSUnit `json:"tls_untrusted,omitempty"`
	// AgentsUnreadable: agents whose status cannot be read only because of the collector certificate (not counted as "down or unknown").
	AgentsUnreadable int64 `json:"agents_unreadable,omitempty"`
	Violations24h    int64 `json:"policy_violations_24h"`
	OpenHealthAlms   int64 `json:"open_health_alarms"`
}

type briefTLSUnit struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256,omitempty"`
}

type briefCluster struct {
	Problems []string `json:"problems"`
}

type briefStorage struct {
	UsedPercent float64 `json:"used_percent"`
	Threshold   int64   `json:"threshold_percent"`
	Hold        string  `json:"hold,omitempty"`
	Dropped24h  int64   `json:"dropped_24h"`
}

type briefColdTier struct {
	LagSeconds int64  `json:"lag_seconds"`
	Backlog    int64  `json:"backlog_blocks"`
	Violations int64  `json:"violations"`
	Tampered   int64  `json:"tampered"`
	Reachable  bool   `json:"reachable"`
	LastError  string `json:"last_error,omitempty"` // the time if there is an error in the last 24 hours
}

type briefBackup struct {
	Status    string   `json:"status"`
	LastOK    string   `json:"last_success,omitempty"`
	LastFail  string   `json:"last_failure,omitempty"`
	Failed30d int64    `json:"failed_30d"`
	Checks    []string `json:"failing_checks,omitempty"`
	ChecksEN  []string `json:"-"` // the English titles of the same checks (for the English summary item)
}

type briefLicense struct {
	Valid         bool   `json:"valid"`
	Edition       string `json:"edition"`
	DaysRemaining int64  `json:"days_remaining"`
	Grace         bool   `json:"in_grace_period"`
	Monitored     int64  `json:"monitored_databases"`
	MaxMonitored  int64  `json:"max_monitored_databases"`
}

type briefUpdate struct {
	Installed   string `json:"installed"`
	Staged      string `json:"staged,omitempty"`       // a newer version downloaded, waiting to be installed
	ApplyFailed string `json:"apply_failed,omitempty"` // a failed installation (version) in the last 24 hours
	CheckFailed bool   `json:"check_failed"`
}

type briefSensitive struct {
	// Groups (Assurance Center > Groups): new members waiting for review, members added in the window, groups opened in the window.
	GroupsPending      int64    `json:"groups_pending_review,omitempty"`
	GroupsPendingNames []string `json:"groups_pending_names,omitempty"`
	// English names (name_en of the built-in groups; the name if none): for the English summary item.
	GroupsPendingNamesEN []string `json:"-"`
	GroupsCreatedEN      []string `json:"-"`
	GroupsAdded          int64    `json:"groups_members_added,omitempty"`
	GroupsCreated        []string `json:"groups_created,omitempty"`
	Total                int64    `json:"total"`
	Critical             int64    `json:"critical"`
	CriticalHits         int64    `json:"critical_access_24h"` // access rows to critical objects in the last days
	Users                []string `json:"users,omitempty"`
	Objects              []string `json:"objects,omitempty"`
}

// ---- collector ----

// briefingSystemUser is the internal identity that reads the facts. The sections read are filtered with what the role can see when shown.
var briefingSystemUser = &auth.User{ID: "system:briefing", Username: "system:briefing", Role: auth.RoleAdmin}

func (b *BriefingService) call() *mcpCall {
	r, _ := http.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "tr")
	r.RemoteAddr = "127.0.0.1:0"
	return &mcpCall{a: b.a, mux: b.mux, r: r, user: briefingSystemUser}
}

// get reads an endpoint with an internal request and decodes the JSON into v.
func (b *BriefingService) get(ctx context.Context, path string, q url.Values, v any) error {
	ctx = auth.ContextWithUser(ctx, briefingSystemUser)
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := b.call().sub(cctx, http.MethodGet, path, q, nil)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func briefMissingReason(err error) string {
	var te *mcpToolError
	if errors.As(err, &te) {
		m := te.msg
		switch {
		case strings.Contains(m, "HTTP 403") && strings.Contains(strings.ToLower(m), "enterprise"):
			return "enterprise_required"
		case strings.Contains(m, "HTTP 404"):
			return "not_available"
		}
		return "error: " + trunc(m, 160)
	}
	return "error: " + trunc(err.Error(), 160)
}

// collectFacts reads all the sections.
func (b *BriefingService) collectFacts(ctx context.Context, from, to time.Time) briefingFacts {
	f := briefingFacts{Missing: map[string]string{}}
	miss := func(sec string, err error) { f.Missing[sec] = briefMissingReason(err) }

	// Log ingest + the sources' day-by-day activity (from the ClickHouse hourly summary, the last 8 days).
	days, ierr := b.assetDays(ctx, to)
	if ierr != nil {
		f.Missing["ingest"] = "error: " + trunc(ierr.Error(), 160)
	} else {
		f.Ingest = ingestFacts(days)
	}

	var sh AssetHealthReport
	if err := b.get(ctx, "/api/v1/assurance/sources/health", nil, &sh); err != nil {
		miss("sources", err)
	} else {
		f.Sources = sourceFacts(sh, days)
	}

	var sec, prev securityDashBrief
	rng := url.Values{"type": {"security"}, "from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}
	if err := b.get(ctx, "/api/v1/analytics/dash", rng, &sec); err != nil {
		miss("security", err)
	} else {
		prq := url.Values{"type": {"security"}, "from": {from.Add(-24 * time.Hour).Format(time.RFC3339)}, "to": {from.Format(time.RFC3339)}}
		if b.get(ctx, "/api/v1/analytics/dash", prq, &prev) != nil {
			prev = securityDashBrief{}
		}
		f.Security = securityFacts(sec, prev)
	}

	var sg signalsBrief
	if err := b.get(ctx, "/api/v1/analysis/signals", url.Values{"days": {"1"}, "limit": {"20"}}, &sg); err != nil {
		miss("signals", err)
	} else {
		f.Signals = signalFacts(sg)
	}

	var al alertsBrief
	if err := b.get(ctx, "/api/v1/assurance/alerts", url.Values{"status": {"open"}, "limit": {"200"}}, &al); err != nil {
		miss("alerts", err)
	} else {
		f.Alerts = alertFacts(al, from)
	}

	var gh guardiumBrief
	if err := b.get(ctx, "/api/v1/guardium/health/overview", nil, &gh); err != nil {
		miss("guardium", err)
	} else if !gh.Configured {
		f.Missing["guardium"] = "not_configured"
	} else {
		f.Guardium = guardiumFacts(gh)
	}

	var cs clusterBrief
	if err := b.get(ctx, "/api/v1/assurance/cluster/status", nil, &cs); err != nil {
		miss("cluster", err)
	} else if !cs.Enabled {
		f.Missing["cluster"] = "not_configured"
	} else {
		f.Cluster = &briefCluster{Problems: briefStrings(cs.Problems, 6)}
	}

	var lc lifecycleBrief
	if err := b.get(ctx, "/api/v1/admin/storage-lifecycle", nil, &lc); err != nil {
		miss("storage", err)
	} else {
		f.Storage = &briefStorage{UsedPercent: lc.Status.EffectivePercent, Threshold: lc.Config.DiskGuard.ThresholdPercent, Hold: lc.Status.Hold,
			Dropped24h: lc.Dropped24hTotal}
		if f.Storage.UsedPercent == 0 {
			f.Storage.UsedPercent = lc.Status.UsedPercent
		}
	}

	var ct coldBrief
	if err := b.get(ctx, "/api/v1/assurance/coldtier/status", nil, &ct); err != nil {
		miss("coldtier", err)
	} else if !ct.Enabled {
		f.Missing["coldtier"] = "not_configured"
	} else {
		c := &briefColdTier{LagSeconds: ct.LagSeconds, Backlog: ct.BacklogBlocks, Violations: ct.Verify.Violations + ct.Daily.DayViolations,
			Tampered: ct.Store.Tampered, Reachable: ct.Store.Reachable}
		// Only an ongoing error: a past error that had healed used to produce an "ingest 0 minutes behind" item (2.0.107 lab).
		if ct.LastError != "" && !ct.LastErrorAt.IsZero() && ct.LastErrorAt.After(from) {
			c.LastError = ct.LastErrorAt.UTC().Format(time.RFC3339)
		}
		f.ColdTier = c
	}

	var bk backupBrief
	if err := b.get(ctx, "/api/v1/assurance/backup/overview", nil, &bk); err != nil {
		miss("backup", err)
	} else if !bk.Configured {
		f.Missing["backup"] = "not_configured"
	} else {
		f.Backup = backupFacts(bk)
	}

	var lic licenseBrief
	if err := b.get(ctx, "/api/v1/license", nil, &lic); err != nil {
		miss("license", err)
	} else {
		f.License = &briefLicense{Valid: lic.Valid, Edition: lic.Edition, DaysRemaining: lic.DaysRemaining, Grace: lic.InGrace,
			Monitored: lic.Current, MaxMonitored: lic.Max}
	}

	var ch channelBrief
	if err := b.get(ctx, "/api/v1/admin/patches/channel", nil, &ch); err != nil {
		miss("update", err)
	} else if ch.Active {
		f.Update = updateFacts(ch, from)
	} else {
		f.Missing["update"] = "not_configured"
	}

	var so sensitiveBrief
	if err := b.get(ctx, "/api/v1/assurance/sensitive/overview", nil, &so); err != nil {
		miss("sensitive", err)
	} else {
		f.Sensitive = sensitiveFacts(so, from)
		b.groupFacts(ctx, f.Sensitive, from)
	}
	if len(f.Missing) == 0 {
		f.Missing = nil
	}
	return f
}

// ---- ClickHouse: events per source day by day ----

// assetDay: the 8-day breakdown of a source. Days[0..6] are the event counts of the previous 7 days (from the oldest), Days[7] of the last 24 hours.
type assetDay struct {
	Asset   string
	Engine  string
	Product string
	Days    [8]int64
}

func (b *BriefingService) assetDays(ctx context.Context, to time.Time) ([]assetDay, error) {
	if b.a == nil || b.a.GM == nil || b.a.GM.Repo == nil || b.a.GM.Repo.Conn == nil {
		return nil, errL("ClickHouse bağlantısı yok", "no ClickHouse connection")
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start := to.Add(-8 * 24 * time.Hour)
	cut := to.Add(-24 * time.Hour)
	rows, err := b.a.GM.Repo.Conn.Query(cctx, `SELECT asset, anyIf(engine, engine != 'UNKNOWN'),
		toUInt8(if(hour >= toDateTime(?), 7, intDiv(toUInt32(hour) - ?, 86400))) AS d, sum(events)
		FROM dash_asset_hourly WHERE hour >= toDateTime(?) AND hour < toDateTime(?) AND asset NOT LIKE 'restore:%' AND asset NOT LIKE 'backfill:%'
		GROUP BY asset, d ORDER BY asset LIMIT 20000`, cut.Unix(), uint32(start.Unix()), start.Unix(), to.Add(time.Hour).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	idx := map[string]*assetDay{}
	var order []string
	for rows.Next() {
		var asset, engine string
		var d uint8
		var n uint64
		if err := rows.Scan(&asset, &engine, &d, &n); err != nil {
			return nil, err
		}
		if d > 7 {
			d = 7
		}
		ad := idx[asset]
		if ad == nil {
			ad = &assetDay{Asset: asset}
			idx[asset] = ad
			order = append(order, asset)
		}
		if engine != "" {
			ad.Engine = engine
		}
		ad.Days[d] += int64(n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]assetDay, 0, len(order))
	for _, k := range order {
		ad := idx[k]
		ad.Product = assetProduct(ad.Asset, ad.Engine)
		out = append(out, *ad)
	}
	return out, nil
}

func median7(d [8]int64) int64 {
	v := append([]int64(nil), d[:7]...)
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return v[3]
}

func activeDays7(d [8]int64) int {
	n := 0
	for _, x := range d[:7] {
		if x > 0 {
			n++
		}
	}
	return n
}

// ingestFacts: the total and per product group the last 24 hours / the median of 7 days. The median does not count the empty days of intermittent (test, running a few days a month) sources
// as a "drop": if most days are empty the median is 0.
func ingestFacts(days []assetDay) *briefIngest {
	groups := map[string]*[8]int64{}
	var total [8]int64
	for _, ad := range days {
		g := groups[ad.Product]
		if g == nil {
			g = &[8]int64{}
			groups[ad.Product] = g
		}
		for i, x := range ad.Days {
			g[i] += x
			total[i] += x
		}
	}
	out := &briefIngest{Last24h: total[7], Median7d: median7(total), Groups: []briefIngestGroup{}}
	for name, g := range groups {
		gr := briefIngestGroup{Name: name, Last24h: g[7], Median7d: median7(*g), ActiveDays: activeDays7(*g)}
		switch {
		case gr.Median7d >= 1000 && gr.ActiveDays >= 5 && gr.Last24h*2 < gr.Median7d:
			gr.Change = "drop"
		case gr.Median7d >= 100 && gr.Last24h > 3*gr.Median7d && gr.Last24h-gr.Median7d >= 10000:
			gr.Change = "spike"
		}
		out.Groups = append(out.Groups, gr)
	}
	sort.Slice(out.Groups, func(i, j int) bool {
		if out.Groups[i].Last24h != out.Groups[j].Last24h {
			return out.Groups[i].Last24h > out.Groups[j].Last24h
		}
		return out.Groups[i].Name < out.Groups[j].Name
	})
	if len(out.Groups) > 12 {
		out.Groups = out.Groups[:12]
	}
	return out
}

// briefRegularDays: in how many of the previous 7 days a source must have had events to count as "regular".
const briefRegularDays = 5

// sourceFacts splits the silent sources in two: those that flowed regularly in the previous days and went silent (told one by one) and the silence of intermittent/sparse
// sources (a single row). Lab and test sources are in the second group.
func sourceFacts(rep AssetHealthReport, days []assetDay) *briefSources {
	byAsset := map[string]assetDay{}
	for _, d := range days {
		byAsset[d.Asset] = d
	}
	out := &briefSources{Stopped: []briefSource{}}
	for _, a := range rep.Assets {
		if a.Status == "historical" || a.StreamAlive {
			continue
		}
		out.Total++
		if a.Status != "silent" && a.Status != "inactive" {
			continue
		}
		out.Silent++
		ad, ok := byAsset[a.Asset]
		act := 0
		if ok {
			act = activeDays7(ad.Days)
		}
		if a.Status == "silent" && !a.Sparse && act >= briefRegularDays {
			s := briefSource{Asset: a.Asset, Engine: assetProduct(a.Asset, a.Engine), SilentMinutes: a.SilentMinutes, ActiveDays: act}
			if a.LastEvent != nil {
				s.LastEvent = a.LastEvent.UTC().Format(time.RFC3339)
			}
			out.Stopped = append(out.Stopped, s)
			continue
		}
		out.Quiet++
		if len(out.QuietEx) < 4 {
			out.QuietEx = append(out.QuietEx, a.Asset)
		}
	}
	sort.Slice(out.Stopped, func(i, j int) bool { return out.Stopped[i].ActiveDays > out.Stopped[j].ActiveDays })
	if len(out.Stopped) > 5 {
		out.Stopped = out.Stopped[:5]
	}
	return out
}

// ---- the fields read from the endpoint responses ----

type securityDashBrief struct {
	TotalEvents int64 `json:"total_events"`
	RiskyEvents int64 `json:"risky_events"`
	Categories  []struct {
		Key      string `json:"key"`
		Label    string `json:"label"`
		Severity string `json:"severity"`
		Count    int64  `json:"count"`
	} `json:"categories"`
	ThreatActors []struct {
		User       string           `json:"user"`
		Risky      int64            `json:"risky_events"`
		Categories map[string]int64 `json:"categories"`
	} `json:"threat_actors"`
}

func securityFacts(cur, prev securityDashBrief) *briefSecurity {
	pv := map[string]int64{}
	for _, c := range prev.Categories {
		pv[c.Key] = c.Count
	}
	out := &briefSecurity{Total: cur.TotalEvents, Risky: cur.RiskyEvents, Categories: []briefSecCat{}, Actors: []briefSecActor{}}
	for _, c := range cur.Categories {
		if c.Count <= 0 {
			continue
		}
		out.Categories = append(out.Categories, briefSecCat{Key: c.Key, Label: c.Label, Severity: c.Severity, Count: c.Count, Prev: pv[c.Key]})
	}
	sort.SliceStable(out.Categories, func(i, j int) bool {
		ri, rj := briefingSevRank[out.Categories[i].Severity], briefingSevRank[out.Categories[j].Severity]
		if ri != rj {
			return ri < rj
		}
		return out.Categories[i].Count > out.Categories[j].Count
	})
	for _, a := range cur.ThreatActors {
		if len(out.Actors) >= 3 {
			break
		}
		top, n := "", int64(0)
		for k, v := range a.Categories {
			if v > n || (v == n && k < top) {
				top, n = k, v
			}
		}
		out.Actors = append(out.Actors, briefSecActor{User: trunc(a.User, 80), Risky: a.Risky, Top: top})
	}
	return out
}

type signalsBrief struct {
	Counts  map[string]int64 `json:"counts"`
	Signals []struct {
		Kind       string `json:"kind"`
		RuleName   string `json:"rule_name"`
		EntityKind string `json:"entity_kind"`
		Entity     string `json:"entity"`
		Severity   string `json:"severity"`
	} `json:"signals"`
}

func signalFacts(s signalsBrief) *briefSignals {
	out := &briefSignals{Counts: map[string]int64{}, Top: []briefSignal{}}
	for k, v := range s.Counts {
		out.Counts[k] = v
	}
	for _, x := range s.Signals {
		if x.Severity != "critical" && x.Severity != "high" {
			continue
		}
		if len(out.Top) >= 3 {
			break
		}
		rule := x.RuleName
		if rule == "" {
			rule = x.Kind
		}
		out.Top = append(out.Top, briefSignal{Rule: trunc(rule, 80), Kind: x.Kind, Entity: trunc(x.EntityKind+" "+x.Entity, 100), Severity: x.Severity})
	}
	return out
}

type alertsBrief struct {
	Alerts []struct {
		Category  string    `json:"category"`
		Severity  string    `json:"severity"`
		Title     string    `json:"title"`
		TitleEN   string    `json:"title_en"`
		FirstSeen time.Time `json:"first_seen"`
		Test      bool      `json:"test"`
	} `json:"alerts"`
	Total int64 `json:"total"`
	Stats struct {
		Open         int64            `json:"open"`
		OpenByCat    map[string]int64 `json:"open_by_category"`
		RulesFailing int64            `json:"rules_failing"`
	} `json:"stats"`
}

func alertFacts(a alertsBrief, from time.Time) *briefAlerts {
	out := &briefAlerts{Open: a.Stats.Open, ByCategory: map[string]int64{}, NewByCat: map[string]int64{}, NewTop: []briefAlert{}, RulesFail: a.Stats.RulesFailing}
	for k, v := range a.Stats.OpenByCat {
		out.ByCategory[k] = v
	}
	if out.Open == 0 {
		out.Open = a.Total
	}
	type cand struct {
		a   briefAlert
		at  time.Time
		sev int
	}
	var news []cand
	for _, x := range a.Alerts {
		if x.Test || x.FirstSeen.Before(from) {
			continue
		}
		out.New24h++
		out.NewByCat[x.Category]++
		if x.Category == "source_health" {
			continue
		}
		news = append(news, cand{a: briefAlert{Title: L(trunc(x.Title, 140), trunc(orStr(x.TitleEN, x.Title), 140)), Category: x.Category, Severity: x.Severity},
			at: x.FirstSeen, sev: briefingSevRank[x.Severity]})
	}
	sort.SliceStable(news, func(i, j int) bool {
		if news[i].sev != news[j].sev {
			return news[i].sev < news[j].sev
		}
		return news[i].at.After(news[j].at)
	})
	for i := 0; i < len(news) && i < 3; i++ {
		out.NewTop = append(out.NewTop, news[i].a)
	}
	return out
}

type guardiumBrief struct {
	Configured bool   `json:"configured"`
	Verdict    string `json:"verdict"`
	Summary    struct {
		Agents struct{ Total, Up, Degraded, Down, Unknown int64 } `json:"agents"`
		Units  struct{ Total, Up, Degraded, Down, Unknown int64 } `json:"units"`
	} `json:"summary"`
	Issues []json.RawMessage `json:"issues"`
	Agents []struct {
		Name   string `json:"name"`
		State  string `json:"state"`
		Reason string `json:"reason"`
	} `json:"agents"`

	Alarms struct {
		OpenHealth int64 `json:"open_health"`
		Violations int64 `json:"policy_violations_24h"`
	} `json:"alarms"`
}

func guardiumFacts(g guardiumBrief) *briefGuardium {
	out := &briefGuardium{Verdict: g.Verdict, AgentsTotal: g.Summary.Agents.Total, AgentsDown: g.Summary.Agents.Down, AgentsUnknown: g.Summary.Agents.Unknown,
		UnitsTotal: g.Summary.Units.Total, UnitsDown: g.Summary.Units.Down, Violations24h: g.Alarms.Violations, OpenHealthAlms: g.Alarms.OpenHealth}
	for _, raw := range g.Issues {
		// A unit whose certificate is not trusted (S-TAP status cannot be read): written as a separate item (2.0.100).
		var is struct {
			Kind   string `json:"kind"`
			Name   string `json:"name"`
			Reason string `json:"reason"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(raw, &is) == nil && is.Reason == reasonTLSUntrusted {
			out.TLSUntrusted = append(out.TLSUntrusted, briefTLSUnit{Name: trunc(is.Name, 80), SHA256: strings.TrimPrefix(is.Detail, "SHA-256 ")})
			continue
		}
		if len(out.Issues) >= 4 {
			break
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			out.Issues = append(out.Issues, trunc(s, 160))
			continue
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			for _, k := range []string{"title", "message", "summary", "text", "detail"} {
				switch v := m[k].(type) {
				case string:
					if v != "" {
						out.Issues = append(out.Issues, trunc(v, 160))
					}
				case map[string]any:
					if t, ok := v["tr"].(string); ok && t != "" {
						out.Issues = append(out.Issues, trunc(t, 160))
					}
				default:
					continue
				}
				break
			}
		}
	}
	for _, a := range g.Agents {
		if a.Reason == reasonParentTLSUntrusted {
			out.AgentsUnreadable++ // the agent is not down: its status could not be read because the collector's certificate is not trusted
			continue
		}
		if a.State == "down" || a.State == "unknown" {
			if len(out.BadAgents) < 4 {
				out.BadAgents = append(out.BadAgents, trunc(a.Name, 80))
			}
		}
	}
	return out
}

type clusterBrief struct {
	Enabled  bool              `json:"enabled"`
	Problems []json.RawMessage `json:"problems"`
}

// briefStrings converts a list made of text or {tr,en,title,message} objects to text.
func briefStrings(in []json.RawMessage, max int) []string {
	out := []string{}
	for _, raw := range in {
		if len(out) >= max {
			break
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			out = append(out, trunc(s, 160))
			continue
		}
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		for _, k := range []string{"tr", "message", "title", "text", "detail", "en"} {
			if v, ok := m[k].(string); ok && v != "" {
				out = append(out, trunc(v, 160))
				break
			}
		}
	}
	return out
}

type lifecycleBrief struct {
	Config struct {
		DiskGuard struct {
			ThresholdPercent int64 `json:"threshold_percent"`
		} `json:"disk_guard"`
	} `json:"config"`
	Dropped24hTotal int64 `json:"dropped_24h_total"`
	Status          struct {
		UsedPercent      float64 `json:"used_percent"`
		EffectivePercent float64 `json:"effective_percent"`
		Hold             string  `json:"hold"`
	} `json:"status"`
}

type coldBrief struct {
	Enabled       bool      `json:"enabled"`
	LagSeconds    int64     `json:"lag_seconds"`
	BacklogBlocks int64     `json:"backlog_blocks"`
	LastErrorAt   time.Time `json:"last_error_at"`
	LastError     string    `json:"last_error"` // the current error (empty if the last round succeeded; LastErrorAt stays filled for a past error too)
	Store         struct {
		Tampered  int64 `json:"tampered"`
		Reachable bool  `json:"reachable"`
	} `json:"store"`
	Verify struct {
		Violations int64 `json:"violations"`
	} `json:"verify"`
	Daily struct {
		DayViolations int64 `json:"day_violations"`
	} `json:"daily"`
}

type backupRunBrief struct {
	Status     string    `json:"status"`
	FinishedAt time.Time `json:"finished_at"`
}

type backupBrief struct {
	Configured bool   `json:"configured"`
	Status     string `json:"status"`
	Postgres   struct {
		Last *backupRunBrief `json:"last"`
	} `json:"postgres"`
	ClickHouse struct {
		Last *backupRunBrief `json:"last"`
	} `json:"clickhouse"`
	Failed30d int64 `json:"failed_30d"`
	Checks    []struct {
		Status string `json:"status"`
		Title  Loc    `json:"title"`
	} `json:"checks"`
}

func backupFacts(b backupBrief) *briefBackup {
	out := &briefBackup{Status: b.Status, Failed30d: b.Failed30d}
	for _, r := range []*backupRunBrief{b.Postgres.Last, b.ClickHouse.Last} {
		if r == nil || r.FinishedAt.IsZero() {
			continue
		}
		t := r.FinishedAt.UTC().Format(time.RFC3339)
		if r.Status == "success" {
			if out.LastOK == "" || t > out.LastOK {
				out.LastOK = t
			}
		} else if out.LastFail == "" || t > out.LastFail {
			out.LastFail = t
		}
	}
	for _, c := range b.Checks {
		if c.Status != "pass" && c.Status != "" && len(out.Checks) < 3 {
			out.Checks = append(out.Checks, trunc(c.Title.TR, 120))
			out.ChecksEN = append(out.ChecksEN, trunc(orStr(c.Title.EN, c.Title.TR), 120))
		}
	}
	return out
}

type licenseBrief struct {
	Valid         bool   `json:"valid"`
	Edition       string `json:"edition"`
	DaysRemaining int64  `json:"days_remaining"`
	InGrace       bool   `json:"in_grace_period"`
	Current       int64  `json:"current_monitored_databases"`
	Max           int64  `json:"max_monitored_databases"`
}

type channelBrief struct {
	Active bool `json:"active"`
	State  struct {
		Installed   string `json:"installed"`
		LastCheckOK *bool  `json:"last_check_ok"`
		Download    *struct {
			Version string `json:"version"`
			State   string `json:"state"`
		} `json:"download"`
		Apply *struct {
			Version    string    `json:"version"`
			State      string    `json:"state"`
			FinishedAt time.Time `json:"finished_at"`
		} `json:"apply"`
	} `json:"state"`
}

func updateFacts(c channelBrief, from time.Time) *briefUpdate {
	out := &briefUpdate{Installed: c.State.Installed}
	if c.State.LastCheckOK != nil && !*c.State.LastCheckOK {
		out.CheckFailed = true
	}
	if d := c.State.Download; d != nil && d.State == "staged" && versionNewer(d.Version, c.State.Installed) {
		out.Staged = d.Version
	}
	// A version that could not be installed is no longer a topic if a newer version was installed meanwhile (lab: 2.0.93 was rolled back, then 2.0.95 was installed).
	if a := c.State.Apply; a != nil && (a.State == "failed" || a.State == "rolled_back") && a.FinishedAt.After(from) && versionNewer(a.Version, c.State.Installed) {
		out.ApplyFailed = a.Version
	}
	return out
}

// versionNewer: a > b (the 2.0.95 form; numeric part by part).
func versionNewer(a, b string) bool {
	pa, pb := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(strings.SplitN(pa[i], "-", 2)[0])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(strings.SplitN(pb[i], "-", 2)[0])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

type sensitiveBrief struct {
	Total   int64            `json:"total"`
	ByLevel map[string]int64 `json:"by_level"`
	Recent  []struct {
		Day    string `json:"day"`
		User   string `json:"user"`
		Object string `json:"object"`
		Level  string `json:"level"`
		Events int64  `json:"events"`
	} `json:"recent_critical"`
}

func sensitiveFacts(s sensitiveBrief, from time.Time) *briefSensitive {
	out := &briefSensitive{Total: s.Total, Critical: s.ByLevel["critical"]}
	day := from.UTC().Format("2006-01-02") // the day the window started and after
	users, objs := map[string]bool{}, map[string]bool{}
	for _, r := range s.Recent {
		if r.Day < day {
			continue
		}
		out.CriticalHits += r.Events
		if !users[r.User] && len(out.Users) < 3 {
			out.Users = append(out.Users, trunc(r.User, 60))
		}
		users[r.User] = true
		if !objs[r.Object] && len(out.Objects) < 3 {
			out.Objects = append(out.Objects, trunc(r.Object, 80))
		}
		objs[r.Object] = true
	}
	return out
}

// groupFacts: sensitive data groups (Assurance Center > Groups) - new members waiting for review, members added in the window and groups
// opened. If it cannot be read the section stays without this information.
func (b *BriefingService) groupFacts(ctx context.Context, out *briefSensitive, from time.Time) {
	if out == nil || b.a == nil || b.a.GM == nil {
		return
	}
	db := b.a.GM.getDB()
	if db == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = db.QueryRowContext(cctx, `SELECT count(*) FROM qs_group_objects WHERE is_new`).Scan(&out.GroupsPending)
	_ = db.QueryRowContext(cctx, `SELECT count(*) FROM qs_group_history WHERE action = 'added' AND at >= $1`, from).Scan(&out.GroupsAdded)
	if rows, err := db.QueryContext(cctx, `SELECT g.description, coalesce(nullif(g.name_en, ''), g.description), count(*) FROM qs_group_objects o JOIN qubesight_groups g ON g.group_id = o.group_id
		WHERE o.is_new GROUP BY 1, 2 ORDER BY count(*) DESC, g.description LIMIT 3`); err == nil {
		for rows.Next() {
			var name, nameEN string
			var n int64
			if rows.Scan(&name, &nameEN, &n) == nil {
				out.GroupsPendingNames = append(out.GroupsPendingNames, fmt.Sprintf("%s (%d)", trunc(name, 60), n))
				out.GroupsPendingNamesEN = append(out.GroupsPendingNamesEN, fmt.Sprintf("%s (%d)", trunc(nameEN, 60), n))
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(cctx, `SELECT description, coalesce(nullif(name_en, ''), description) FROM qubesight_groups WHERE created_at >= $1 AND category = 'sensitive' ORDER BY created_at LIMIT 5`, from); err == nil {
		for rows.Next() {
			var name, nameEN string
			if rows.Scan(&name, &nameEN) == nil {
				out.GroupsCreated = append(out.GroupsCreated, trunc(name, 60))
				out.GroupsCreatedEN = append(out.GroupsCreatedEN, trunc(nameEN, 60))
			}
		}
		rows.Close()
	}
}
