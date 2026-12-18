// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/license"
)

// Licence-end warnings for Enterprise ingest sources (2.0.140, item 6).
//
// When a licence (after its grace period) or a timed Enterprise period ends, the Kinesis/DAS, CloudWatch Logs and Event Hub readers pause
// WITHOUT loss (worker/license_gate.go; unchanged) but only inside each source's OWN retention: after that the source drops the events.
// This file warns before it happens: 7 days and 1 day before the end and at the pause, naming every configured source, its retention
// and the moment data loss starts. It is a stateful platform alert (kind health_license_end, one fingerprint per period and phase, so
// the alert engine de-duplicates across restarts and nodes and resolves it when a licence arrives or the period is extended).
//
// Decisions: (1) no Enterprise ingest source configured -> no alert (nothing waits in a source; the licence banner still shows the end);
// (2) retention is read from the source where the existing credentials allow it, otherwise a documented default marked "assumed";
// (3) a read never blocks: 5 s per call, cached 6 h (30 min after a failure); (4) nothing here changes the pause itself.

// LicenseEndInfo is what the licence manager says about the end of the Enterprise entitlement.
type LicenseEndInfo struct {
	EndsAt time.Time
	Kind   string // licence | period
	Active bool   // Enterprise is on right now
	OK     bool   // false: nothing ends (no Enterprise entitlement, or one that renews by itself)
}

var (
	licEndMu       sync.RWMutex
	licEndProvider func(now time.Time) LicenseEndInfo
	licEndNow                      = time.Now
	licEndRetain   retentionReader = newRetentionReader()
)

// SetLicenseEndSource installs the provider (main.go: api.SetLicenseEndSource(api.LicenseEndFromManager(licMgr))).
func SetLicenseEndSource(f func(now time.Time) LicenseEndInfo) {
	licEndMu.Lock()
	licEndProvider = f
	licEndMu.Unlock()
}

// LicenseEndFromManager adapts the licence manager (no database access).
func LicenseEndFromManager(m *license.LicenseManager) func(now time.Time) LicenseEndInfo {
	return func(now time.Time) LicenseEndInfo {
		end, kind, active, ok := m.EndInfo(now)
		return LicenseEndInfo{EndsAt: end, Kind: kind, Active: active, OK: ok}
	}
}

func licenseEndInfo(now time.Time) LicenseEndInfo {
	licEndMu.RLock()
	f := licEndProvider
	licEndMu.RUnlock()
	if f == nil {
		return LicenseEndInfo{}
	}
	return f(now)
}

// Phases.
const (
	endPhaseNone    = "none"
	endPhase7d      = "before_7d"
	endPhase1d      = "before_1d"
	endPhasePaused  = "paused"
	retSourceRead   = "read"
	retSourceAssume = "assumed"
)

// licenseEndPhase is pure: which warning phase the install is in.
func licenseEndPhase(in LicenseEndInfo, now time.Time) string {
	if !in.OK || in.EndsAt.IsZero() {
		return endPhaseNone
	}
	if !in.Active && !now.Before(in.EndsAt) {
		return endPhasePaused
	}
	if !in.Active {
		return endPhaseNone // not ended and not active (e.g. not yet loaded): never warn from a transient state
	}
	left := in.EndsAt.Sub(now)
	switch {
	case left <= 24*time.Hour:
		return endPhase1d
	case left <= 7*24*time.Hour:
		return endPhase7d
	}
	return endPhaseNone
}

// ---- configured sources and their retention ----

type endSource struct {
	Kind   string // kinesis | cloudwatch | eventhub
	Name   string
	Label  string
	Region string
	Stream string
	// cloudwatch
	Groups   []string
	Prefix   string
	AccessEn string
	SecretEn string
	RoleARN  string
	External string
}

// SourceWarning is one source in the API answer and in the alert.
type SourceWarning struct {
	Kind              string     `json:"kind"`
	Label             string     `json:"label"`
	RetentionHours    int        `json:"retention_hours"` // 0 = the source keeps events without expiry
	RetentionSource   string     `json:"retention_source"`
	MissingPermission string     `json:"missing_permission"`
	PausedSince       *time.Time `json:"paused_since"`
	LossStartsAt      *time.Time `json:"loss_starts_at"`
}

// LicenseEndWarnings is the body of GET /api/v1/license/end-warnings.
type LicenseEndWarnings struct {
	EndsAt      *time.Time      `json:"ends_at"`
	Kind        string          `json:"kind"`
	Phase       string          `json:"phase"`
	Sources     []SourceWarning `json:"sources"`
	AlertActive bool            `json:"alert_active"`
}

// retentionReader reads retention from the source. A nil error with hours >= 0 is a real read.
type retentionReader interface {
	Kinesis(ctx context.Context, s endSource) (hours int, err error)
	LogGroups(ctx context.Context, s endSource) (hours int, err error)
}

type retEntry struct {
	w  SourceWarning
	at time.Time
}

var (
	retMu    sync.Mutex
	retCache = map[string]retEntry{}
)

const (
	retTTL     = 6 * time.Hour
	retFailTTL = 30 * time.Minute
	retTimeout = 5 * time.Second
)

// Documented defaults when the retention cannot be read.
const (
	defaultKinesisHours  = 24 // Kinesis Data Streams default retention
	defaultEventHubHours = 24 // Event Hubs Basic and the Standard default are 1 day
)

const (
	permKinesis   = "kinesis:DescribeStreamSummary"
	permLogGroups = "logs:DescribeLogGroups"
	permEventHub  = "Microsoft.EventHub/namespaces/eventhubs/read (Azure Resource Manager; the Kafka connection string only carries Listen, so QubeSight cannot read the retention)"
)

func accessDenied(err error) bool {
	if err == nil {
		return false
	}
	if awsAccessDenied(err) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "AccessDenied") || strings.Contains(s, "UnauthorizedOperation") || strings.Contains(s, "not authorized")
}

// sourceRetention returns the retention of one source (cached; never blocks longer than retTimeout).
func sourceRetention(ctx context.Context, s endSource, now time.Time) SourceWarning {
	key := s.Kind + "|" + s.Name + "|" + s.Region + "|" + s.Stream + "|" + strings.Join(s.Groups, ",") + "|" + s.Prefix
	retMu.Lock()
	if e, ok := retCache[key]; ok {
		ttl := retTTL
		if e.w.RetentionSource == retSourceAssume {
			ttl = retFailTTL
		}
		if now.Sub(e.at) < ttl {
			retMu.Unlock()
			return e.w
		}
	}
	retMu.Unlock()
	w := SourceWarning{Kind: s.Kind, Label: s.Label}
	rctx, cancel := context.WithTimeout(ctx, retTimeout)
	defer cancel()
	switch s.Kind {
	case "kinesis":
		h, err := licEndRetain.Kinesis(rctx, s)
		switch {
		case err == nil:
			w.RetentionHours, w.RetentionSource = h, retSourceRead
		default:
			w.RetentionHours, w.RetentionSource = defaultKinesisHours, retSourceAssume
			if accessDenied(err) {
				w.MissingPermission = permKinesis
			}
		}
	case "cloudwatch":
		h, err := licEndRetain.LogGroups(rctx, s)
		switch {
		case err == nil:
			w.RetentionHours, w.RetentionSource = h, retSourceRead
		default:
			w.RetentionHours, w.RetentionSource = 0, retSourceAssume // log groups never expire unless a retention is set
			if accessDenied(err) {
				w.MissingPermission = permLogGroups
			}
		}
	default: // eventhub: the Kafka endpoint exposes no retention
		w.RetentionHours, w.RetentionSource, w.MissingPermission = defaultEventHubHours, retSourceAssume, permEventHub
	}
	retMu.Lock()
	retCache[key] = retEntry{w: w, at: now}
	retMu.Unlock()
	return w
}

// listEndSources lists the enabled Enterprise ingest sources of this install.
func listEndSources(ctx context.Context, db *sql.DB) []endSource {
	var out []endSource
	if db == nil {
		return nil
	}
	if rows, err := db.QueryContext(ctx, `SELECT name, region, stream, access_key_enc, secret_key_enc FROM kinesis_integrations WHERE enabled ORDER BY name`); err == nil {
		for rows.Next() {
			s := endSource{Kind: "kinesis"}
			if rows.Scan(&s.Name, &s.Region, &s.Stream, &s.AccessEn, &s.SecretEn) == nil && s.Stream != "" {
				s.Label = "kinesis:" + s.Name
				out = append(out, s)
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT name, region, array_to_string(log_groups, E'\n'), log_group_prefix, access_key_enc, secret_key_enc, role_arn, external_id
		FROM cloudwatch_logs_integrations WHERE enabled ORDER BY name`); err == nil {
		for rows.Next() {
			s := endSource{Kind: "cloudwatch"}
			var groups string
			if rows.Scan(&s.Name, &s.Region, &groups, &s.Prefix, &s.AccessEn, &s.SecretEn, &s.RoleARN, &s.External) == nil {
				for _, g := range strings.Split(groups, "\n") {
					if g = strings.TrimSpace(g); g != "" {
						s.Groups = append(s.Groups, g)
					}
				}
				s.Label = "cloudwatch:" + s.Name
				out = append(out, s)
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT name FROM eventhub_integrations WHERE enabled ORDER BY name`); err == nil {
		for rows.Next() {
			s := endSource{Kind: "eventhub"}
			if rows.Scan(&s.Name) == nil {
				s.Label = "eventhub:" + s.Name
				out = append(out, s)
			}
		}
		rows.Close()
	}
	return out
}

// pausedSince maps worker pause labels ("kinesis:<name>/<shard>", "cloudwatch:<name>/<group>", "eventhub:<name>") to the earliest pause moment per source label.
func pausedSince(ctx context.Context, db *sql.DB) map[string]time.Time {
	out := map[string]time.Time{}
	if db == nil {
		return out
	}
	rows, err := db.QueryContext(ctx, `SELECT value::text FROM system_settings WHERE key LIKE 'ingest_license_pause/%' AND updated_at > NOW() - INTERVAL '15 minutes'`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var v struct {
			Sources []struct {
				Source string    `json:"source"`
				Since  time.Time `json:"since"`
			} `json:"sources"`
		}
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &v) != nil {
			continue
		}
		for _, s := range v.Sources {
			label := s.Source
			if i := strings.Index(label, "/"); i >= 0 {
				label = label[:i]
			}
			if t, ok := out[label]; !ok || s.Since.Before(t) {
				out[label] = s.Since
			}
		}
	}
	return out
}

// buildEndWarnings assembles the answer. paused may be nil.
func buildEndWarnings(ctx context.Context, srcs []endSource, paused map[string]time.Time, in LicenseEndInfo, now time.Time) LicenseEndWarnings {
	out := LicenseEndWarnings{Kind: "none", Phase: licenseEndPhase(in, now), Sources: []SourceWarning{}}
	if in.OK && !in.EndsAt.IsZero() {
		e := in.EndsAt.UTC()
		out.EndsAt, out.Kind = &e, in.Kind
	}
	for _, s := range srcs {
		w := sourceRetention(ctx, s, now)
		if t, ok := paused[s.Label]; ok {
			tt := t.UTC()
			w.PausedSince = &tt
		}
		if w.RetentionHours > 0 && out.EndsAt != nil {
			base := *out.EndsAt
			if w.PausedSince != nil {
				base = *w.PausedSince
			} else if out.Phase == endPhasePaused {
				base = *out.EndsAt
			}
			l := base.Add(time.Duration(w.RetentionHours) * time.Hour)
			w.LossStartsAt = &l
		}
		out.Sources = append(out.Sources, w)
	}
	sort.SliceStable(out.Sources, func(i, j int) bool { return out.Sources[i].Label < out.Sources[j].Label })
	return out
}

func (a *Assurance) endWarnings(ctx context.Context, now time.Time) LicenseEndWarnings {
	var db *sql.DB
	if a != nil && a.GM != nil {
		db = a.GM.getDB()
	}
	in := licenseEndInfo(now)
	if licenseEndPhase(in, now) == endPhaseNone && !(in.OK && !in.EndsAt.IsZero()) {
		return LicenseEndWarnings{Kind: "none", Phase: endPhaseNone, Sources: []SourceWarning{}}
	}
	w := buildEndWarnings(ctx, listEndSources(ctx, db), pausedSince(ctx, db), in, now)
	if db != nil {
		_ = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM alerts a JOIN alert_rules r ON r.id = a.rule_id WHERE r.kind = 'health_license_end' AND a.status IN ('open','acknowledged') AND a.test = FALSE)`).Scan(&w.AlertActive)
	}
	return w
}

// handleLicenseEndWarnings: GET /api/v1/license/end-warnings (any signed-in user; the session is checked by the server middleware).
func (a *Assurance) handleLicenseEndWarnings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONErrorLoc(w, http.StatusMethodNotAllowed, L("yöntem desteklenmiyor", "method not allowed"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, a.endWarnings(r.Context(), licEndNow()))
}

// ---- alert ----

func fmtMoment(t time.Time, lang string) string { return humantime.DateTime(t.UTC(), lang) + " UTC" }

func retentionText(w SourceWarning, lang string) string {
	assumed := ""
	if w.RetentionSource == retSourceAssume {
		if lang == "tr" {
			assumed = ", varsayılan"
		} else {
			assumed = ", assumed"
		}
	}
	if w.RetentionHours == 0 {
		if lang == "tr" {
			return "süre sınırı yok" + assumed
		}
		return "no expiry" + assumed
	}
	if w.RetentionHours%24 == 0 && w.RetentionHours >= 48 {
		if lang == "tr" {
			return fmt.Sprintf("%d gün saklıyor%s", w.RetentionHours/24, assumed)
		}
		return fmt.Sprintf("keeps %d days%s", w.RetentionHours/24, assumed)
	}
	if lang == "tr" {
		return fmt.Sprintf("%d saat saklıyor%s", w.RetentionHours, assumed)
	}
	return fmt.Sprintf("keeps %d hours%s", w.RetentionHours, assumed)
}

func sourceLines(ws []SourceWarning, lang string) string {
	var b strings.Builder
	for _, w := range ws {
		fmt.Fprintf(&b, "- %s: %s", w.Label, retentionText(w, lang))
		if w.LossStartsAt != nil {
			if lang == "tr" {
				fmt.Fprintf(&b, "; veri kaybı %s sonrasında başlar", fmtMoment(*w.LossStartsAt, lang))
			} else {
				fmt.Fprintf(&b, "; data loss starts after %s", fmtMoment(*w.LossStartsAt, lang))
			}
		}
		if w.MissingPermission != "" {
			if lang == "tr" {
				fmt.Fprintf(&b, " (saklama süresi okunamadı: %s izni yok)", w.MissingPermission)
			} else {
				fmt.Fprintf(&b, " (retention could not be read: missing %s)", w.MissingPermission)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// endAlertTexts builds the alert title and summary in both languages.
func endAlertTexts(w LicenseEndWarnings, now time.Time) (title, titleEN, sum, sumEN string) {
	what, whatEN := "lisans", "licence"
	if w.Kind == "period" {
		what, whatEN = "Enterprise süresi", "Enterprise period"
	}
	end := *w.EndsAt
	switch w.Phase {
	case endPhasePaused:
		title = "Enterprise sona erdi: bulut alım kaynakları duraklatıldı, veri kaybı saati işliyor"
		titleEN = "Enterprise ended: cloud ingest sources are paused and the data-loss clock is running"
		sum = fmt.Sprintf("Enterprise %s %s itibarıyla bitti. Event Hub, Kinesis ve CloudWatch Logs okuması kayıpsız duraklatıldı: olaylar kaynakta bekliyor, ancak her kaynak yalnız kendi saklama süresi kadar tutar. Lisans yüklenince okuma kaldığı yerden sürer.\n%s", what, fmtMoment(end, "tr"), sourceLines(w.Sources, "tr"))
		sumEN = fmt.Sprintf("The Enterprise %s ended at %s. Event Hub, Kinesis and CloudWatch Logs reading is paused without loss: events wait in the source, but each source keeps them only for its own retention. Reading resumes from where it stopped once a licence is installed.\n%s", whatEN, fmtMoment(end, "en"), sourceLines(w.Sources, "en"))
	default:
		days, dayWordEN := "7", "days"
		if w.Phase == endPhase1d {
			days, dayWordEN = "1", "day"
		}
		title = fmt.Sprintf("Enterprise %s %s gün içinde bitiyor: bulut alım kaynakları duraklayacak", what, days)
		titleEN = fmt.Sprintf("Enterprise %s ends within %s %s: cloud ingest sources will pause", whatEN, days, dayWordEN)
		sum = fmt.Sprintf("Enterprise %s %s tarihinde bitiyor. O anda Event Hub, Kinesis ve CloudWatch Logs okuması kayıpsız duraklar; ancak her kaynak olayları yalnız kendi saklama süresi kadar tutar, lisans bu süreden sonra gelirse veri kaybolur.\n%s", what, fmtMoment(end, "tr"), sourceLines(w.Sources, "tr"))
		sumEN = fmt.Sprintf("The Enterprise %s ends at %s. Then Event Hub, Kinesis and CloudWatch Logs reading pauses without loss, but each source keeps events only for its own retention: a licence that arrives later than that loses data.\n%s", whatEN, fmtMoment(end, "en"), sourceLines(w.Sources, "en"))
	}
	return
}

func evalHealthLicenseEnd(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	now := ec.Now
	if now.IsZero() {
		now = licEndNow()
	}
	in := licenseEndInfo(now)
	phase := licenseEndPhase(in, now)
	if phase == endPhaseNone {
		return stateful(nil), nil // licence arrived or the period was extended: the alert resolves
	}
	var db *sql.DB
	if a := e.asr(); a != nil && a.GM != nil {
		db = a.GM.getDB()
	}
	srcs := listEndSources(ctx, db)
	if len(srcs) == 0 {
		return stateful(nil), nil
	}
	w := buildEndWarnings(ctx, srcs, pausedSince(ctx, db), in, now)
	title, titleEN, sum, sumEN := endAlertTexts(w, now)
	sev := map[string]string{endPhase7d: "medium", endPhase1d: "high", endPhasePaused: "critical"}[phase]
	return stateful([]Match{{Fingerprint: fmt.Sprintf("license-end|%s|%d|%s", in.Kind, in.EndsAt.Unix(), phase), Severity: sev, Count: 1,
		Title: title, TitleEN: titleEN, Summary: sum, SummaryEN: sumEN,
		Evidence: map[string]any{"ends_at": in.EndsAt.UTC().Format(time.RFC3339), "kind": in.Kind, "phase": phase, "sources": w.Sources}}}), nil
}
