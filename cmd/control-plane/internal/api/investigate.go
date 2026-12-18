// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/qubesight/control-plane/internal/sqlmask"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/llm"
)

// Security dashboard -> Investigate (Community; the large model in Enterprise): for an event (user, client, time, session, SQL) the evidence is
// collected by code - the timeline around the event, the same session, novelties relative to the user's earlier behaviour, sensitive objects touched,
// change record matches and threat signals. Optionally a language model (the active large model or the local Gemma) writes a short
// assessment and recommended decision from this evidence; every finding is tied to evidence IDs (E1, T3, S1 ...). The model sees only this evidence; in SQL
// going to an external model the values are masked according to the provider's setting.

const (
	invWindowDefault = 120 // minutes (either side of the event)
	invTimelineMax   = 60
	invSessionMax    = 40
	invSQLMax        = 400
	invCacheTTL      = 3 * time.Minute
	// Prompt budgets (characters): the local Gemma works with a 4096-token context; the context of external large models is much wider.
	// Lab measurement (Gemma 3 4B, 4 threads): prompt ~23 tokens/s, generation ~5 tokens/s; JSON + Turkish ~1.4 characters/token.
	// 2000 characters ~ 1400 tokens (system prompt cached) ~ 60 s + 300 tokens of answer ~ 60 s.
	invLocalPromptChars    = 2000
	invLocalAnswerTokens   = 480
	invExternalPromptChars = 48000
)

type investigateSubject struct {
	Key       string `json:"key"` // pano tespiti (brute_force, priv_esc ...)
	Title     string `json:"title"`
	Time      string `json:"time"` // RFC 3339 ya da "YYYY-MM-DD HH:MM:SS" (UTC)
	User      string `json:"user"`
	IP        string `json:"ip"`
	Server    string `json:"server"`
	DB        string `json:"db"`
	SessionID string `json:"session_id"`
	Program   string `json:"program"`
	Verb      string `json:"verb"`
	Objects   string `json:"objects"`
	SQL       string `json:"sql"`
	Window    int    `json:"window_minutes"`
}

type invEvent struct {
	ID       string    `json:"id"`
	Time     time.Time `json:"time"`
	User     string    `json:"user"`
	Client   string    `json:"client"`
	Server   string    `json:"server"`
	DB       string    `json:"db"`
	Cls      string    `json:"cls"`
	Verb     string    `json:"verb"`
	Objects  string    `json:"objects"`
	SQL      string    `json:"sql"`
	OK       bool      `json:"ok"`
	Session  string    `json:"session_id,omitempty"`
	Program  string    `json:"program,omitempty"`
	Records  int64     `json:"records,omitempty"`
	Sensitve bool      `json:"sensitive,omitempty"`
}

type invStats struct {
	WindowEvents    uint64            `json:"window_events"`
	WindowFailed    uint64            `json:"window_failed"`
	ByClass         map[string]uint64 `json:"by_class"`
	Objects         []string          `json:"objects"`
	Databases       []string          `json:"databases"`
	BaselineDays    int               `json:"baseline_days"`
	BaselinePerHour float64           `json:"baseline_per_hour"`
	WindowPerHour   float64           `json:"window_per_hour"`
	NewClient       *bool             `json:"new_client,omitempty"`
	NewProgram      *bool             `json:"new_program,omitempty"`
	NewDatabase     *bool             `json:"new_database,omitempty"`
	NewClasses      []string          `json:"new_classes,omitempty"`
	OffHours        bool              `json:"off_hours"`
}

type invSensitive struct {
	ID     string   `json:"id"`
	DB     string   `json:"db"`
	Object string   `json:"object"`
	Level  string   `json:"level"`
	Labels []string `json:"labels"`
}

type invTicket struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Change    string    `json:"change"`
	Status    string    `json:"status"`
	TicketKey string    `json:"ticket_key,omitempty"`
}

type invSignal struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Rule     string    `json:"rule,omitempty"`
	Severity string    `json:"severity"`
	Entity   string    `json:"entity"`
	Template string    `json:"template"`
	LastSeen time.Time `json:"last_seen"`
	Events   uint64    `json:"events"`
}

// invEvidence is the evidence collected by code (independent of the model; always returned).
type invEvidence struct {
	Subject   investigateSubject `json:"subject"`
	From      time.Time          `json:"from"`
	To        time.Time          `json:"to"`
	Focal     *invEvent          `json:"focal,omitempty"`
	Timeline  []invEvent         `json:"timeline"`
	Session   []invEvent         `json:"session"`
	Stats     invStats           `json:"stats"`
	Sensitive []invSensitive     `json:"sensitive"`
	Changes   []invTicket        `json:"changes"`
	Signals   []invSignal        `json:"signals"`
	Notes     []Loc              `json:"notes"`
	Report    *AskReport         `json:"report,omitempty"`
	// Logins: the login pattern within the window (L): successful/failed logins for the user and/or client.
	Logins *invLogins `json:"logins,omitempty"`
}

// invLogins is the login pattern (the meaning of the brute force / failed login detections lies here).
type invLogins struct {
	Failed    uint64 `json:"failed"`
	Succeeded uint64 `json:"succeeded"`
	// AccountsTried: the different accounts tried in failed logins from the same client; ClientsUsed: the clients from which the same account's failed logins came.
	AccountsTried []string   `json:"accounts_tried,omitempty"`
	ClientsUsed   []string   `json:"clients_used,omitempty"`
	FirstFailed   *time.Time `json:"first_failed,omitempty"`
	LastFailed    *time.Time `json:"last_failed,omitempty"`
	// SuccessAfterFailure: whether there is a successful login from the same account/client after the first failed login (the sign of a successful guess).
	SuccessAfterFailure bool     `json:"success_after_failure"`
	PeakPerMinute       uint64   `json:"peak_per_minute"`
	Reasons             []string `json:"reasons,omitempty"` // most frequent error texts (truncated)
}

// invAssessment is the model's assessment.
type invAssessment struct {
	Verdict    string `json:"verdict"`    // benign | suspicious | malicious | needs_more_info
	Confidence string `json:"confidence"` // low | medium | high
	Summary    string `json:"summary"`
	Findings   []struct {
		Text     string   `json:"text"`
		Evidence []string `json:"evidence"`
	} `json:"findings"`
	NextSteps []string `json:"next_steps"`
}

// normalized: the lists are never null in the JSON (a Go nil slice serializes as null; lab build 22: the Dashboards page crashed with "Cannot read properties of null (reading 'map')" when an Investigate
// summary finished: a finding whose ids were all dropped as unknown, or a model answer without next steps, left a nil list). The page also guards.
func (o invAssessment) normalized() invAssessment {
	if o.Findings == nil {
		o.Findings = []struct {
			Text     string   `json:"text"`
			Evidence []string `json:"evidence"`
		}{}
	}
	for i := range o.Findings {
		if o.Findings[i].Evidence == nil {
			o.Findings[i].Evidence = []string{}
		}
	}
	if o.NextSteps == nil {
		o.NextSteps = []string{}
	}
	return o
}

type invCacheEntry struct {
	at time.Time
	ev invEvidence
}

var (
	invCacheMu sync.Mutex
	invCache   = map[string]invCacheEntry{}
)

func (s investigateSubject) cacheKey() string {
	b, _ := json.Marshal(s)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:12])
}

func parseInvTime(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.000", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func (s *investigateSubject) normalize() error {
	for _, p := range []*string{&s.Key, &s.Title, &s.User, &s.IP, &s.Server, &s.DB, &s.SessionID, &s.Program, &s.Verb, &s.Objects} {
		*p = strings.TrimSpace(*p)
		if len(*p) > 300 {
			*p = (*p)[:300]
		}
	}
	if s.User == "?" {
		s.User = ""
	}
	if s.IP == "?" {
		s.IP = ""
	}
	if len(s.SQL) > 4000 {
		s.SQL = s.SQL[:4000]
	}
	if s.User == "" && s.IP == "" && s.SessionID == "" {
		return errL("incelemek için kullanıcı, istemci adresi ya da oturum gerekli", "a user, client address or session is required to investigate")
	}
	if _, ok := parseInvTime(s.Time); !ok {
		return errL("olay zamanı gerekli (RFC 3339)", "the event time is required (RFC 3339)")
	}
	if s.Window <= 0 {
		s.Window = invWindowDefault
	}
	if s.Window > 24*60 {
		s.Window = 24 * 60
	}
	return nil
}

// collectEvidence collects the evidence. It reads from the hot tier (the dashboard events come from there too); a note is added for history in the archive.
func (a *Assurance) collectEvidence(ctx context.Context, subj investigateSubject) (invEvidence, error) {
	key := subj.cacheKey()
	invCacheMu.Lock()
	for k, e := range invCache {
		if time.Since(e.at) > invCacheTTL {
			delete(invCache, k)
		}
	}
	if e, ok := invCache[key]; ok {
		invCacheMu.Unlock()
		return e.ev, nil
	}
	invCacheMu.Unlock()
	if !a.chReady() {
		return invEvidence{}, errAssistantNoCH
	}
	gm := a.GM
	if err := gm.ensureGuardiumSentenceLookup(ctx); err != nil {
		return invEvidence{}, err
	}
	at, _ := parseInvTime(subj.Time)
	w := time.Duration(subj.Window) * time.Minute
	ev := invEvidence{Subject: subj, From: at.Add(-w), To: at.Add(w), Timeline: []invEvent{}, Session: []invEvent{}, Sensitive: []invSensitive{},
		Changes: []invTicket{}, Signals: []invSignal{}, Notes: []Loc{}}
	ev.Stats.ByClass, ev.Stats.Objects, ev.Stats.Databases = map[string]uint64{}, []string{}, []string{} // never null in the JSON when a query fails
	cls := commandClassExpr()
	cols := `sql_timestamp, db_user, client_ip, server_ip, db_name, ` + cls + `, ` + guardiumEffectiveVerbExpr + `, objects, substring(sql_query, 1, ` +
		fmt.Sprint(invSQLMax) + `), succeeded, session_id, source_program, toInt64OrZero(toString(records_affected))`
	scan := func(q string, args ...any) ([]invEvent, error) {
		rows, err := gm.Repo.Conn.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []invEvent
		for rows.Next() {
			var e invEvent
			var succ string
			if err := rows.Scan(&e.Time, &e.User, &e.Client, &e.Server, &e.DB, &e.Cls, &e.Verb, &e.Objects, &e.SQL, &succ, &e.Session, &e.Program, &e.Records); err != nil {
				return nil, err
			}
			e.Time = e.Time.UTC()
			e.OK = !(succ == "0" || strings.EqualFold(succ, "false") || strings.EqualFold(succ, "partial"))
			out = append(out, e)
		}
		return out, rows.Err()
	}
	// Person condition: user and client (if both are present, either of them; the timeline also shows the attacker's attempts on other accounts).
	var who []string
	var whoArgs []any
	if subj.User != "" {
		who, whoArgs = append(who, "db_user = ?"), append(whoArgs, subj.User)
	}
	if subj.IP != "" {
		who, whoArgs = append(who, "client_ip = ?"), append(whoArgs, subj.IP)
	}
	if len(who) == 0 {
		who, whoArgs = []string{"session_id = ?"}, []any{subj.SessionID}
	}
	whoCond := "(" + strings.Join(who, " OR ") + ")"
	// Session connections are activity too: the events of the brute force / failed login detections are SESSION_CONNECT rows (2.0.95 lab: since Investigate
	// did not take these rows, in a brute force event the timeline was empty and the window had 0 events; the model only repeated the fields).
	sqlOnly := "request_type IN ('DB_SQL', 'DB_ACCESS', 'EXCEPTION', 'LOGIN_FAILED', 'SESSION_CONNECT')"
	timeArgs := []any{ev.From.Format("2006-01-02 15:04:05.000"), ev.To.Format("2006-01-02 15:04:05.000")}
	timeCond := "sql_timestamp >= toDateTime64(?, 3, 'UTC') AND sql_timestamp <= toDateTime64(?, 3, 'UTC')"

	// Focus event + timeline: the events closest to the focus time (on both sides), in time order. First the user's own events; the events of other accounts
	// from the same client (e.g. the other accounts the attacker tried) are added as far as they fit in the remaining space.
	near := `ORDER BY abs(dateDiff('millisecond', sql_timestamp, toDateTime64(?, 3, 'UTC'))) LIMIT ?`
	atArg := at.Format("2006-01-02 15:04:05.000")
	var tl []invEvent
	var err error
	if subj.User != "" {
		tl, err = scan(`SELECT `+cols+` FROM global_db_activity_logs PREWHERE `+timeCond+` WHERE db_user = ? AND `+sqlOnly+` `+near,
			append(append([]any{}, timeArgs...), subj.User, atArg, invTimelineMax*2/3)...)
		if err != nil {
			return ev, err
		}
		if subj.IP != "" {
			others, err := scan(`SELECT `+cols+` FROM global_db_activity_logs PREWHERE `+timeCond+` WHERE client_ip = ? AND db_user != ? AND `+sqlOnly+` `+near,
				append(append([]any{}, timeArgs...), subj.IP, subj.User, atArg, invTimelineMax-len(tl))...)
			if err != nil {
				return ev, err
			}
			tl = append(tl, others...)
		}
	} else {
		tl, err = scan(`SELECT `+cols+` FROM global_db_activity_logs PREWHERE `+timeCond+` WHERE `+whoCond+` AND `+sqlOnly+` `+near,
			append(append(append([]any{}, timeArgs...), whoArgs...), atArg, invTimelineMax)...)
		if err != nil {
			return ev, err
		}
	}
	sort.SliceStable(tl, func(i, j int) bool { return tl[i].Time.Before(tl[j].Time) })
	best := -1
	for i, e := range tl {
		e.ID = fmt.Sprintf("T%d", i+1)
		tl[i] = e
		if subj.SQL != "" && strings.HasPrefix(subj.SQL, strings.TrimRight(e.SQL, "…")) && (best < 0 || absDur(e.Time.Sub(at)) < absDur(tl[best].Time.Sub(at))) {
			best = i
		}
	}
	if best < 0 {
		for i, e := range tl {
			if best < 0 || absDur(e.Time.Sub(at)) < absDur(tl[best].Time.Sub(at)) {
				best = i
			}
		}
	}
	if best >= 0 {
		f := tl[best]
		f.ID = "E1"
		ev.Focal = &f
	} else if subj.SQL != "" {
		f := invEvent{ID: "E1", Time: at, User: subj.User, Client: subj.IP, Server: subj.Server, DB: subj.DB, Verb: subj.Verb, Objects: subj.Objects, SQL: trunc(subj.SQL, invSQLMax), OK: true}
		ev.Focal = &f
		ev.Notes = append(ev.Notes, L("odak olay sıcak katmanda bulunamadı (arşivde olabilir); panodaki bilgiler kullanıldı", "the focal event is not in the hot tier (it may be archived); the dashboard's details were used"))
	}
	ev.Timeline = tl

	// Window statistics (no limit; a count): if a user is given, only their events (so they can be compared with the baseline).
	statCond, statArgs := whoCond, whoArgs
	if subj.User != "" {
		statCond, statArgs = "db_user = ?", []any{subj.User}
	}
	var total, failed uint64
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT `+cls+` AS c, count(), countIf(succeeded IN ('0','FALSE','false','PARTIAL')) FROM global_db_activity_logs
		PREWHERE `+timeCond+` WHERE `+statCond+` AND `+sqlOnly+` GROUP BY c`, append(append([]any{}, timeArgs...), statArgs...)...)
	if err == nil {
		ev.Stats.ByClass = map[string]uint64{}
		for rows.Next() {
			var c string
			var n, f uint64
			if rows.Scan(&c, &n, &f) == nil {
				ev.Stats.ByClass[c] = n
				total += n
				failed += f
			}
		}
		rows.Close()
	}
	ev.Stats.WindowEvents, ev.Stats.WindowFailed = total, failed
	hours := 2 * w.Hours()
	if hours > 0 {
		ev.Stats.WindowPerHour = float64(total) / hours
	}
	objs, dbs := map[string]bool{}, map[string]bool{}
	for _, e := range tl {
		for _, o := range splitObjects(e.Objects) {
			objs[o] = true
		}
		if e.DB != "" {
			dbs[e.DB] = true
		}
	}
	ev.Stats.Objects, ev.Stats.Databases = invSortedKeys(objs, 30), invSortedKeys(dbs, 10)
	if h := at.In(a.Assistant.displayLoc(ctx)).Hour(); h < 7 || h >= 20 || at.In(a.Assistant.displayLoc(ctx)).Weekday() == time.Saturday || at.In(a.Assistant.displayLoc(ctx)).Weekday() == time.Sunday {
		ev.Stats.OffHours = true
	}

	// Login pattern (L): login rows for the user and/or client within the window.
	{
		failedCond := "(succeeded IN ('0','FALSE','false') OR request_type = 'LOGIN_FAILED' OR positionCaseInsensitive(" + guardiumEffectiveVerbExpr + ", 'LOGIN FAILED') > 0)"
		loginCond := "(request_type IN ('SESSION_CONNECT', 'LOGIN_FAILED') OR (request_type = 'EXCEPTION' AND positionCaseInsensitive(" + guardiumEffectiveVerbExpr + ", 'LOGIN') > 0))"
		var lg invLogins
		var first, last time.Time
		var saf bool
		q := `SELECT countIf(f), countIf(NOT f), groupUniqArrayIf(15)(db_user, f AND db_user != ''), groupUniqArrayIf(15)(client_ip, f AND client_ip != ''),
			minIf(sql_timestamp, f), maxIf(sql_timestamp, f),
			countIf(NOT f AND sql_timestamp > (SELECT minIf(sql_timestamp, f2) FROM (SELECT sql_timestamp, ` + failedCond + ` AS f2 FROM global_db_activity_logs
				PREWHERE ` + timeCond + ` WHERE ` + whoCond + ` AND ` + loginCond + `))) > 0
			FROM (SELECT sql_timestamp, db_user, client_ip, ` + failedCond + ` AS f FROM global_db_activity_logs PREWHERE ` + timeCond + ` WHERE ` + whoCond + ` AND ` + loginCond + `)`
		args := append(append(append(append([]any{}, timeArgs...), whoArgs...), timeArgs...), whoArgs...)
		if err := gm.Repo.Conn.QueryRow(ctx, q, args...).Scan(&lg.Failed, &lg.Succeeded, &lg.AccountsTried, &lg.ClientsUsed, &first, &last, &saf); err == nil && lg.Failed+lg.Succeeded > 0 {
			if lg.Failed > 0 {
				f, l := first.UTC(), last.UTC()
				lg.FirstFailed, lg.LastFailed = &f, &l
			}
			lg.SuccessAfterFailure = saf && lg.Failed > 0
			sort.Strings(lg.AccountsTried)
			sort.Strings(lg.ClientsUsed)
			var peak uint64
			if err := gm.Repo.Conn.QueryRow(ctx, `SELECT max(n) FROM (SELECT toStartOfMinute(sql_timestamp) m, count() n FROM global_db_activity_logs
				PREWHERE `+timeCond+` WHERE `+whoCond+` AND `+loginCond+` AND `+failedCond+` GROUP BY m)`, append(append([]any{}, timeArgs...), whoArgs...)...).Scan(&peak); err == nil {
				lg.PeakPerMinute = peak
			}
			rows, err := gm.Repo.Conn.Query(ctx, `SELECT substring(sql_query, 1, 160) s, count() n FROM global_db_activity_logs PREWHERE `+timeCond+`
				WHERE `+whoCond+` AND `+loginCond+` AND `+failedCond+` AND sql_query != '' GROUP BY s ORDER BY n DESC LIMIT 3`, append(append([]any{}, timeArgs...), whoArgs...)...)
			if err == nil {
				for rows.Next() {
					var s string
					var n uint64
					if rows.Scan(&s, &n) == nil {
						lg.Reasons = append(lg.Reasons, fmt.Sprintf("%s (×%d)", s, n))
					}
				}
				rows.Close()
			}
			ev.Logins = &lg
		}
	}

	// The user's previous 14 days (excluding the window): the hourly average and novelties (new client, program, database, operation class).
	if subj.User != "" {
		ev.Stats.BaselineDays = 14
		bFrom := ev.From.Add(-14 * 24 * time.Hour).Format("2006-01-02 15:04:05.000")
		bTo := ev.From.Format("2006-01-02 15:04:05.000")
		row := gm.Repo.Conn.QueryRow(ctx, `SELECT count(), countIf(client_ip = ?), countIf(source_program = ?), countIf(db_name = ?), groupUniqArray(20)(`+cls+`)
			FROM global_db_activity_logs PREWHERE sql_timestamp >= toDateTime64(?, 3, 'UTC') AND sql_timestamp < toDateTime64(?, 3, 'UTC')
			WHERE db_user = ? AND `+sqlOnly, subj.IP, subj.Program, subj.DB, bFrom, bTo, subj.User)
		var n, nIP, nProg, nDB uint64
		var seenCls []string
		if err := row.Scan(&n, &nIP, &nProg, &nDB, &seenCls); err == nil {
			ev.Stats.BaselinePerHour = float64(n) / (14 * 24)
			if n > 0 {
				b := func(x uint64, ok bool) *bool {
					if !ok {
						return nil
					}
					v := x == 0
					return &v
				}
				ev.Stats.NewClient, ev.Stats.NewProgram, ev.Stats.NewDatabase = b(nIP, subj.IP != ""), b(nProg, subj.Program != ""), b(nDB, subj.DB != "")
				for c := range ev.Stats.ByClass {
					if c != "" && !containsStr(seenCls, c) {
						ev.Stats.NewClasses = append(ev.Stats.NewClasses, c)
					}
				}
				sort.Strings(ev.Stats.NewClasses)
			} else {
				ev.Notes = append(ev.Notes, L("kullanıcının önceki 14 günde sıcak katmanda etkinliği yok (yeni hesap ya da arşivlenmiş geçmiş)", "the user has no activity in the hot tier in the previous 14 days (new account or archived history)"))
			}
		}
	}

	// Same session.
	if subj.SessionID != "" {
		sess, err := scan(`SELECT `+cols+` FROM global_db_activity_logs PREWHERE sql_timestamp >= toDateTime64(?, 3, 'UTC') AND sql_timestamp <= toDateTime64(?, 3, 'UTC')
			WHERE session_id = ? ORDER BY sql_timestamp LIMIT ?`, at.Add(-24*time.Hour).Format("2006-01-02 15:04:05.000"), at.Add(24*time.Hour).Format("2006-01-02 15:04:05.000"),
			subj.SessionID, invSessionMax)
		if err == nil {
			for i := range sess {
				sess[i].ID = fmt.Sprintf("Q%d", i+1)
			}
			ev.Session = sess
		}
	}

	// Sensitive objects (catalog): the objects in the timeline (including the schemaless form).
	if db := a.GM.getDB(); db != nil && len(objs) > 0 {
		var names []string
		for o := range objs {
			names = append(names, strings.ToLower(o))
			if i := strings.LastIndexByte(o, '.'); i >= 0 {
				names = append(names, strings.ToLower(o[i+1:]))
			}
		}
		rows, err := db.QueryContext(ctx, `SELECT db_name, obj, level, labels FROM sensitive_catalog WHERE lower(obj) = ANY($1) AND level <> 'none'
			ORDER BY CASE level WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END LIMIT 20`, pq.Array(names))
		if err == nil {
			i := 0
			sens := map[string]bool{}
			for rows.Next() {
				var x invSensitive
				var labels []byte
				if rows.Scan(&x.DB, &x.Object, &x.Level, &labels) == nil {
					i++
					x.ID = fmt.Sprintf("S%d", i)
					_ = json.Unmarshal(labels, &x.Labels)
					ev.Sensitive = append(ev.Sensitive, x)
					sens[strings.ToLower(x.Object)] = true
				}
			}
			rows.Close()
			for k := range ev.Timeline {
				for _, o := range splitObjects(ev.Timeline[k].Objects) {
					lo := strings.ToLower(o)
					if j := strings.LastIndexByte(lo, '.'); sens[lo] || (j >= 0 && sens[lo[j+1:]]) {
						ev.Timeline[k].Sensitve = true
					}
				}
			}
		}
	}

	// Change record matches (Enterprise; if the table is empty the list stays empty).
	if db := a.GM.getDB(); db != nil && subj.User != "" && enterpriseOn() {
		rows, err := db.QueryContext(ctx, `SELECT event_time, cls || ' ' || verb || ' ' || objects, status, ticket_key FROM change_matches
			WHERE upper(db_user) = upper($1) AND event_time BETWEEN $2 AND $3 ORDER BY event_time LIMIT 20`, subj.User, ev.From, ev.To)
		if err == nil {
			i := 0
			for rows.Next() {
				var x invTicket
				if rows.Scan(&x.Time, &x.Change, &x.Status, &x.TicketKey) == nil {
					i++
					x.ID, x.Time = fmt.Sprintf("K%d", i), x.Time.UTC()
					if x.Status == changeStatusRejected {
						x.TicketKey = "" // the person rejected this record: it does not support the change (2.0.94 lab: "Rejected - CHG..." looked as if it were linked)
					}
					ev.Changes = append(ev.Changes, x)
				}
			}
			rows.Close()
		}
	}

	// Threat signals (last 7 days; user and program).
	if a.Analysis != nil {
		if rules, err := a.Analysis.loadRules(ctx); err == nil {
			i := 0
			seenSig := map[string]int{}
			for _, ent := range []string{subj.User, subj.Program} {
				if ent == "" {
					continue
				}
				sigs, _, err := a.Analysis.listSignals(ctx, signalQuery{Entity: ent, Days: 7, Limit: 10}, rules)
				if err != nil {
					continue
				}
				for _, sg := range sigs {
					if !invSignalBelongs(sg, ent, subj.Server) {
						continue
					}
					// The same pattern arrives as both a user and a program signal (2.0.94 lab: G1 and G2 for the same DROP): a single signal, entities combined.
					key := sg.Kind + "|" + sg.RuleID + "|" + sg.TemplateHash
					if j, ok := seenSig[key]; ok {
						if !strings.Contains(ev.Signals[j].Entity, sg.Entity) {
							ev.Signals[j].Entity += ", " + sg.Entity
						}
						continue
					}
					i++
					seenSig[key] = len(ev.Signals)
					ev.Signals = append(ev.Signals, invSignal{ID: fmt.Sprintf("G%d", i), Kind: sg.Kind, Rule: sg.RuleName, Severity: sg.Severity, Entity: sg.Entity,
						Template: trunc(sg.Template, 200), LastSeen: sg.LastSeen.UTC(), Events: sg.Events})
				}
			}
		}
	}

	// Open in report: all the user's events in the window (the same template as Ask a question's report mapping).
	if subj.User != "" {
		rep := askReportFor(askPlan{Filters: []askFilter{{Key: "user", Kind: "user", Value: subj.User}}}, map[string]bool{}, "", ev.From, ev.To)
		ev.Report = rep
	}
	ev.Notes = append(ev.Notes, L("kanıt sıcak katmandan okundu; daha eski geçmiş için Raporda aç", "evidence is read from the hot tier; use Open in report for older history"))

	invCacheMu.Lock()
	invCache[key] = invCacheEntry{at: time.Now(), ev: ev}
	invCacheMu.Unlock()
	return ev, nil
}

// invSignalBelongs: listSignals looks up by the entity name "contains" (case-insensitive substring) matching; the evidence, however, is this account's own signals.
// Signals that do not match the full name (SYS inside SYSTEM) and that were seen on another server while the subject's server is known (PostgreSQL "qs_X" and HANA "QS_X" differ
// only in letter case) belong to another account; if they enter the evidence, the model attributes another account's event to this account, such as "GRANT was also seen in the same session"
// (2.0.120 lab: while explaining a HANA user's alert, a PostgreSQL user's GRANT signal came).
func invSignalBelongs(sg ThreatSignal, entity, server string) bool {
	if !strings.EqualFold(strings.TrimSpace(sg.Entity), strings.TrimSpace(entity)) {
		return false
	}
	server = strings.TrimSpace(server)
	if server == "" || len(sg.Assets) == 0 {
		return true
	}
	for _, a := range sg.Assets {
		if strings.EqualFold(strings.TrimSpace(a), server) {
			return true
		}
	}
	return false
}

func splitObjects(s string) []string {
	var out []string
	for _, o := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' }) {
		o = strings.Trim(o, `"[]`+"`")
		if len(o) >= 2 {
			out = append(out, o)
		}
	}
	return out
}

func invSortedKeys(m map[string]bool, max int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	if len(out) > max {
		out = out[:max]
	}
	return out
}

// ---- model assessment ----

const invSystemPrompt = `You are a senior database security analyst. You get evidence about one database activity event collected by a monitoring system.
Assess ONLY from the evidence; never invent users, objects or numbers. Evidence ids: E1 = the focal event, T* = timeline events around it,
Q* = events of the same session, S* = sensitive objects, K* = change-ticket matches, G* = threat-analytics signals, B = baseline statistics.
Write in %s. Be brief: summary at most 45 words; 2-3 findings of at most 15 words each, each citing the evidence ids it rests on;
1-2 concrete next steps of at most 12 words each.
verdict: benign (expected, routine), suspicious (unusual, needs a person), malicious (clear attack or abuse), needs_more_info (evidence too thin).` + orgCoreNote

func invSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"verdict":{"type":"string","enum":["benign","suspicious","malicious","needs_more_info"]},` +
		`"confidence":{"type":"string","enum":["low","medium","high"]},` +
		`"summary":{"type":"string"},` +
		`"findings":{"type":"array","maxItems":3,"items":{"type":"object","properties":{"text":{"type":"string"},"evidence":{"type":"array","maxItems":6,"items":{"type":"string"}}},"required":["text","evidence"]}},` +
		`"next_steps":{"type":"array","maxItems":2,"items":{"type":"string"}}},` +
		`"required":["verdict","confidence","summary","findings","next_steps"]}`)
}

// evidencePrompt turns the evidence into the short JSON that goes to the model (mask: SQL values are smart-masked; mask=false for the local model). maxChars:
// the prompt budget (the local model's context is small); if it does not fit, first identical SQL statements are merged, then the SQL is shortened, then the timeline is narrowed
// to those near the focus event.
func evidencePrompt(ev invEvidence, mask bool, maxChars int) string {
	pol := dataOpen
	if mask {
		pol = dataSmart
	}
	return evidencePromptPolicy(ev, pol, maxChars)
}

// evidencePromptPolicy: evidencePrompt with a data policy (data_policy.go: open | smart | strict).
func evidencePromptPolicy(ev invEvidence, pol dataPolicy, maxChars int) string {
	cls := columnClassFn(context.Background())
	sqlOf := func(s string) string {
		if pol == dataOpen || s == "" {
			return s
		}
		var st modelMaskStats
		st.Signals = map[string]bool{}
		m, _ := maskStatement(s, pol, cls, sqlmask.DialectUnknown, &st)
		return m
	}
	type item map[string]any
	build := func(sqlLen, maxTimeline int, dedupe bool, maxList int) string {
		evt := func(e invEvent) item {
			it := item{"id": e.ID, "time": e.Time.Format("2006-01-02 15:04:05"), "user": e.User, "client": e.Client, "db": e.DB,
				"op": strings.TrimSpace(e.Cls + " " + e.Verb), "objects": e.Objects, "sql": trunc(sqlOf(e.SQL), sqlLen)}
			if !e.OK {
				it["failed"] = true
			}
			if e.Sensitve {
				it["sensitive"] = true
			}
			return it
		}
		list := func(evs []invEvent) []item {
			// The maxTimeline events closest to the focus event (time order preserved); dedupe: the same user + same SQL once, with its count.
			idx := make([]int, len(evs))
			for i := range idx {
				idx[i] = i
			}
			if ev.Focal != nil && len(evs) > maxTimeline {
				sort.SliceStable(idx, func(a, b int) bool {
					return absDur(evs[idx[a]].Time.Sub(ev.Focal.Time)) < absDur(evs[idx[b]].Time.Sub(ev.Focal.Time))
				})
				idx = idx[:maxTimeline]
				sort.Ints(idx)
			}
			var out []item
			seen := map[string]int{}
			for _, i := range idx {
				e := evs[i]
				if dedupe {
					k := e.User + "\x00" + sqlOf(e.SQL)
					if j, ok := seen[k]; ok {
						out[j]["repeats"] = toInt(out[j]["repeats"]) + 1
						continue
					}
					seen[k] = len(out)
				}
				out = append(out, evt(e))
			}
			return out
		}
		out := item{"subject": item{"detection": ev.Subject.Key, "title": ev.Subject.Title, "user": ev.Subject.User, "client": ev.Subject.IP, "time": ev.Subject.Time}}
		if ev.Focal != nil {
			out["focal"] = evt(*ev.Focal)
		}
		out["timeline"] = list(ev.Timeline)
		if len(ev.Session) > 0 {
			out["session"] = list(ev.Session)
		}
		st := ev.Stats
		if len(st.Objects) > maxList*2 {
			st.Objects = st.Objects[:maxList*2]
		}
		out["B"] = st
		if ev.Logins != nil {
			lg := *ev.Logins
			lg.Reasons = append([]string(nil), lg.Reasons...) // so the cached evidence does not change
			if pol != dataOpen {
				for i := range lg.Reasons {
					lg.Reasons[i] = sqlOf(lg.Reasons[i])
				}
			}
			out["L"] = lg
		}
		capN := func(n int) int { return min(n, maxList) }
		if len(ev.Sensitive) > 0 {
			out["sensitive"] = ev.Sensitive[:capN(len(ev.Sensitive))]
		}
		if len(ev.Changes) > 0 {
			out["change_tickets"] = ev.Changes[:capN(len(ev.Changes))]
		}
		if len(ev.Signals) > 0 {
			sigs := make([]invSignal, capN(len(ev.Signals)))
			copy(sigs, ev.Signals)
			for i := range sigs {
				sigs[i].Template = trunc(sqlOf(sigs[i].Template), sqlLen)
			}
			out["signals"] = sigs
		}
		// Without HTML escaping: so the smart mask's tokens ('<NUM len=11>') do not reach the model as <.
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(out)
		return strings.TrimRight(buf.String(), "\n")
	}
	var last string
	for _, step := range []struct {
		sqlLen, maxTL int
		dedupe        bool
		maxList       int
	}{{240, invTimelineMax, false, 20}, {240, invTimelineMax, true, 20}, {160, 40, true, 8}, {120, 25, true, 6}, {90, 15, true, 4}, {70, 8, true, 3},
		{60, 5, true, 2}, {50, 3, true, 1}} {
		last = build(step.sqlLen, step.maxTL, step.dedupe, step.maxList)
		if maxChars <= 0 || len(last) <= maxChars {
			return last
		}
	}
	return last
}

func toInt(v any) int {
	n, _ := v.(int)
	if n == 0 {
		return 1
	}
	return n
}

// invPromptBudget: the prompt budget by provider type. Ollama's default context is small (it silently truncates the excess); the context of OpenAI-compatible
// servers is unknown; the context of cloud models is wide.
func invPromptBudget(k llm.Kind) int {
	switch k {
	case llm.Ollama:
		return 4000
	case llm.Custom:
		return 12000
	}
	return invExternalPromptChars
}

// invRequests: for Investigate, the large model request (given policy and budget) and the local model fallback request (local budget, local organization instruction
// limit, open policy because the data stays on the server). If there is no large model both are built with the same budget.
func invRequests(ev invEvidence, language, reminder, org string, pol dataPolicy, budget, maxTok int) (llm.Request, llm.Request) {
	mk := func(p dataPolicy, b, tok int, local bool) llm.Request {
		return llm.Request{System: fmt.Sprintf(invSystemPrompt, language) + orgBlock(org, local),
			Messages:   []llm.Message{{Role: "user", Content: "Evidence:\n" + evidencePromptPolicy(ev, p, b) + reminder}},
			JSONSchema: invSchema(), SchemaName: "investigation", MaxTokens: tok, Temperature: 0.1}
	}
	return mk(pol, budget, maxTok, budget == invLocalPromptChars), mk(dataOpen, invLocalPromptChars, invLocalAnswerTokens, true)
}

// assess requests the model's assessment from the evidence. If an external model is active and the provider wants masking, SQL values are masked.
func (a *Assurance) assess(ctx context.Context, ev invEvidence, lang string) (invAssessment, llmUse, error) {
	s := a.Assistant
	// Prompt budget: the local model's context is 4096 tokens (Turkish and JSON ~3 characters/token, room is reserved for the answer); wide for the large model.
	pol, budget, maxTok := dataOpen, invLocalPromptChars, invLocalAnswerTokens
	if act, prov := s.activeLLM(ctx); act != nil && prov != nil && enterpriseOn() {
		pol, budget, maxTok = act.dataPolicy(), invPromptBudget(act.Kind), 900
		s.llm.mu.Lock()
		if time.Now().Before(s.llm.coolUntil) {
			budget, maxTok = invLocalPromptChars, invLocalAnswerTokens // just failed: will fall back to the local model
		}
		s.llm.mu.Unlock()
	}
	// Language: the UI language. The small local model can miss the language instruction in the system prompt (2.0.94 lab: an English answer in the Turkish UI):
	// the instruction is given once more after the evidence, right before generation.
	language, reminder := "Turkish", "\n\nYanıtı TÜRKÇE yaz: summary, findings[].text ve next_steps alanlarının hepsi Türkçe olmalı. "+
		"Kanıt kimliklerini (E1, T3, S1 …) ve kullanıcı/nesne adlarını olduğu gibi bırak."
	if lang == "en" {
		language, reminder = "English", "\n\nAnswer in English."
	}
	// The organization instruction goes last; shortened if it will go to the local model (budget local). If the large model fails and it falls back to the local model, a separate request
	// with the local budget goes (evidence and organization instruction only as much as fits Gemma's context; 2.0.99 - previously the 2000-character instruction and the evidence
	// with the large model's budget went as they were).
	org := a.orgText(ctx, "investigate")
	req, localReq := invRequests(ev, language, reminder, org, pol, budget, maxTok)
	resp, use, err := s.completeWith(ctx, req, &localReq, false)
	if errors.Is(err, errLocalTruncated) {
		return invRuleAssessment(ev, lang), llmUse{Source: "rule", Fallback: &Loc{TR: "yerel modelin cevabı iki denemede de yarım kaldı; kural tabanlı değerlendirme gösteriliyor", EN: "the local model's answer was cut off twice; the rule-based assessment is shown"}}, nil
	}
	if err != nil {
		return invAssessment{}, use, err
	}
	var out invAssessment
	if resp.Truncated {
		return invRuleAssessment(ev, lang), llmUse{Source: "rule", Fallback: &Loc{TR: "model cevabı yarım kaldı; kural tabanlı değerlendirme gösteriliyor", EN: "the model's answer was cut off; the rule-based assessment is shown"}}, nil
	}
	if err := json.Unmarshal([]byte(llm.ExtractJSON(resp.Text)), &out); err != nil {
		// An answer that cannot be parsed is not shown with the raw error: the rule-based assessment is given, stating the reason explicitly.
		return invRuleAssessment(ev, lang), llmUse{Source: "rule", Fallback: &Loc{TR: "model cevabı okunamadı; kural tabanlı değerlendirme gösteriliyor", EN: "the model's answer could not be read; the rule-based assessment is shown"}}, nil
	}
	// The model cannot invent an identity that is not in the evidence: unknown identities are dropped.
	known := map[string]bool{"E1": ev.Focal != nil, "B": true, "L": ev.Logins != nil}
	for _, e := range ev.Timeline {
		known[e.ID] = true
	}
	for _, e := range ev.Session {
		known[e.ID] = true
	}
	for _, x := range ev.Sensitive {
		known[x.ID] = true
	}
	for _, x := range ev.Changes {
		known[x.ID] = true
	}
	for _, x := range ev.Signals {
		known[x.ID] = true
	}
	for i := range out.Findings {
		var keep []string
		for _, id := range out.Findings[i].Evidence {
			if known[strings.TrimSpace(id)] {
				keep = append(keep, strings.TrimSpace(id))
			}
		}
		out.Findings[i].Evidence = keep
	}
	switch out.Verdict {
	case "benign", "suspicious", "malicious", "needs_more_info":
	default:
		out.Verdict = "needs_more_info"
	}
	switch out.Confidence {
	case "low", "medium", "high":
	default:
		out.Confidence = "low"
	}
	return out, use, nil
}

// RegisterInvestigateRoutes: POST /api/v1/analysis/investigate (read-only; reader roles including auditor).
func (a *Assurance) RegisterInvestigateRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	mux.HandleFunc("POST /api/v1/analysis/investigate", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, a.aiJobbed("investigate", nil, func(w http.ResponseWriter, r *http.Request) {
		u, ok := requireRole(w, r, analysisReaderRoles...)
		if !ok {
			return
		}
		var in struct {
			investigateSubject
			AI   bool   `json:"ai"`
			Lang string `json:"lang"`
		}
		if !decodeJSON(w, r, &in) {
			return
		}
		subj := in.investigateSubject
		if err := subj.normalize(); err != nil {
			writeJSONErrorFrom(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		ev, err := a.collectEvidence(ctx, subj)
		if err != nil {
			writeJSONErrorFrom(w, http.StatusBadGateway, err)
			return
		}
		out := map[string]any{"evidence": ev}
		details := map[string]any{"user": subj.User, "ip": subj.IP, "key": subj.Key, "ai": in.AI}
		if in.AI {
			release, busy := a.Assistant.acquireAskCtx(r.Context(), u.Username)
			if busy != nil {
				w.Header().Set("Retry-After", "5")
				writeJSONErrorLoc(w, http.StatusTooManyRequests, *busy)
				return
			}
			as, use, err := a.assess(r.Context(), ev, in.Lang) // no total duration limit (2.0.124; ai_jobs.go)
			release()
			out["llm"] = use
			details["model_source"], details["model"] = use.Source, use.Model
			if err != nil {
				le := locOfErr(err)
				var stopped *adminStopErr
				if errors.As(err, &stopped) { // a deliberate stop is not a failure: say what happened, not "failed" (lab build 23)
					sl := stopped.Loc()
					out["ai_error"] = L("yapay zeka değerlendirmesi "+sl.TR+"; olaylar ve bağlam aşağıda", "the AI assessment was "+sl.EN+"; the events and context are below")
				} else {
					out["ai_error"] = L("değerlendirme yapılamadı: "+le.TR, "the assessment failed: "+le.EN)
				}
			} else {
				out["assessment"] = as.normalized()
				details["verdict"] = as.Verdict
			}
		}
		a.auditReq(r, AuditCatAccess, "investigation_run", "success", "activity", subj.User+"@"+subj.IP, details)
		writeJSON(w, http.StatusOK, out)
	})))
}
