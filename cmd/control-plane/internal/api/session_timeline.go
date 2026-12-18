// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Session timeline (2.0.139, docs/SESSION_TIMELINE.md): the whole story of a session (connect -> statements -> errors -> identity changes -> disconnect)
// on a single screen. Long sessions are folded into phases (at most 24), events are read page by page (at most 500).
//
//	GET /api/v1/analysis/session-timeline         summary + phases + one page of events (include=events: only the page)
//	GET /api/v1/analysis/session-timeline/export  the same rows as CSV (export permission: administrator or reports:export)
//
// Every query is bounded by a PREWHERE sql_timestamp window (monthly partition pruning + primary key range) and by the session key (session_id bloom
// index + server_ip); it does not scan the table (TestSessionTimelineQueriesUsePartitionAndIndex).

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/db"
)

const (
	stlMaxSpan        = 7 * 24 * time.Hour
	stlResolveWindow  = 24 * time.Hour
	stlMaxBoundaries  = 1000
	stlMaxBuckets     = 1440
	stlMaxPhases      = 24
	stlMaxObjectLists = 2000
	stlMaxPage        = 500
	stlDefaultPage    = 200
	stlFoldAt         = 500
	stlExportMax      = 100000
	stlExportChunk    = 5000
	stlDerivedIdle    = 30 * time.Minute
	stlSQLMax         = 4000
	stlErrMax         = 1000
	stlParamMax       = 256
	stlSettings       = " SETTINGS max_execution_time = 30"

	stlTypes = "request_type IN ('DB_SQL','DB_ACCESS','SESSION_CONNECT','SESSION_DISCONNECT','EXCEPTION','POLICY_VIOLATION','LOGIN_FAILED')"
	// The order of events in the same millisecond: connect first, statement, error/violation (after the statement), disconnect last; then ingest order and log_id.
	stlRankExpr = "multiIf(request_type = 'SESSION_CONNECT', 0, request_type = 'SESSION_DISCONNECT', 3, request_type IN ('EXCEPTION','POLICY_VIOLATION','LOGIN_FAILED'), 2, 1)"
	stlErrExpr  = "(request_type IN ('EXCEPTION','LOGIN_FAILED') OR succeeded IN ('0','FALSE','false'))"
	stlLoginBad = "(request_type = 'LOGIN_FAILED' OR (request_type = 'SESSION_CONNECT' AND succeeded IN ('0','FALSE','false')))"
	stlTimeCond = "sql_timestamp >= toDateTime64(?, 3, 'UTC') AND sql_timestamp <= toDateTime64(?, 3, 'UTC')"
	stlTimeFmt  = "2006-01-02 15:04:05.000"
)

// Identity change: the mark of the ingest pipeline (worker/sessionswitch.go, only in monitored sessions) or the statement itself (the same patterns).
const stlSwitchRe = `(?is)^\s*(set\s+(session\s+|local\s+)?role\b|set\s+(session\s+|local\s+)?session\s+authorization\b|reset\s+(role|session\s+authorization)\b|exec(ute)?\s+as\s+(user|login)\b|revert\b|select\s+set_config\s*\(\s*.role.)`

// Reconnaissance (catalog read) patterns: for the phase's "recon" label.
const stlReconRe = `information_schema|pg_catalog|pg_stat|\bsys\.|\bdba_|\ball_tab|\buser_tab|sysobjects|\bmysql\.|\bv\$`

// Object name splitting: the ClickHouse expression and the Go function (stlSplitObjects) apply the SAME rule (the screen and the export give the same sensitive count).
const (
	stlObjStrip = "[\"\\[\\]`]"
	stlObjSplit = `[,;\s]+`
)

var (
	stlObjStripRe = regexp.MustCompile(stlObjStrip)
	stlObjSplitRe = regexp.MustCompile(stlObjSplit)
	stlSwitchGoRe = regexp.MustCompile(stlSwitchRe)
)

func stlObjArrExpr() string {
	return "arrayFilter(x -> length(x) >= 2, splitByRegexp(?, replaceRegexpAll(lowerUTF8(objects), ?, '')))"
}

// stlSplitObjects: splits the objects text into lowercase names (the same rule as ClickHouse stlObjArrExpr).
func stlSplitObjects(s string) []string {
	s = stlObjStripRe.ReplaceAllString(strings.ToLower(s), "")
	var out []string
	for _, p := range stlObjSplitRe.Split(s, -1) {
		if len([]rune(p)) >= 2 {
			out = append(out, p)
		}
	}
	return out
}

func stlLastPart(o string) string {
	if i := strings.LastIndexByte(o, '.'); i >= 0 {
		return o[i+1:]
	}
	return o
}

// stlMaskText: the statement and error text shown on screen/in the export. The owner's 4 December rule: the statement as it is, only recognised sensitive values
// are masked (a valid Turkish national ID number -> <TCKN>, e-mail -> <EMAIL>); the same function as the masking of the agent records.
func stlMaskText(s string) string { return agentScrub(s, dataSmart) }

// ---- anahtar ----

type stlKey struct {
	Session string    `json:"session"`
	Server  string    `json:"server"`
	Split   string    `json:"split_user,omitempty"` // reused id: the session was narrowed to this login user
	User    string    `json:"user,omitempty"`       // derived key: the login user
	Client  string    `json:"client,omitempty"`
	Program string    `json:"program,omitempty"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	KeyedBy string    `json:"keyed_by"` // session | derived
	// PrevDiscAt: SQL Server reuses a session id at once, so the previous session's disconnect can carry the same millisecond as this
	// session's connect (= From). That one disconnect row belongs to the previous session and is left out (RFC 3339, ms).
	PrevDiscAt *time.Time `json:"prev_disc_at,omitempty"`
	// NextConnAt: the same at the end: the next session's connect with the millisecond of this session's disconnect (= To) is left out.
	NextConnAt *time.Time `json:"next_conn_at,omitempty"`
}

func (k stlKey) derived() bool { return k.KeyedBy == "derived" }

// cond: the session key condition (time separately in PREWHERE).
func (k stlKey) cond() (string, []any) {
	w, args := "session_id = ?", []any{k.Session}
	if k.Server != "" {
		// The server is the asset the screens show (assetExpr): for a source with no IP (e.g. SQL Server that arrives only with the server name) the name or the source.
		w += " AND (server_ip = ? OR " + assetExpr + " = ?)"
		args = append(args, k.Server, k.Server)
	}
	if k.derived() {
		w += " AND db_user = ? AND client_ip = ?"
		args = append(args, k.User, k.Client)
		if k.Program != "" {
			w += " AND source_program = ?"
			args = append(args, k.Program)
		}
	} else if k.Split != "" {
		w += " AND db_user = ?"
		args = append(args, k.Split)
	}
	if k.PrevDiscAt != nil {
		w += " AND NOT (request_type = 'SESSION_DISCONNECT' AND sql_timestamp = toDateTime64(?, 3, 'UTC'))"
		args = append(args, stlFmt(*k.PrevDiscAt))
	}
	if k.NextConnAt != nil {
		w += " AND NOT (request_type = 'SESSION_CONNECT' AND sql_timestamp = toDateTime64(?, 3, 'UTC'))"
		args = append(args, stlFmt(*k.NextConnAt))
	}
	return w, args
}

func stlFmt(t time.Time) string { return t.UTC().Format(stlTimeFmt) }

// where: PREWHERE time + WHERE key + types (+ extra condition). The returned text is the "FROM ... PREWHERE ... WHERE ..." part.
func (k stlKey) where(from, to time.Time, extra string, extraArgs ...any) (string, []any) {
	c, args := k.cond()
	q := " FROM global_db_activity_logs PREWHERE " + stlTimeCond + " WHERE " + c + " AND " + stlTypes
	all := append([]any{stlFmt(from), stlFmt(to)}, args...)
	if extra != "" {
		q += " AND " + extra
		all = append(all, extraArgs...)
	}
	return q, all
}

// ---- istek ----

type stlReq struct {
	at       time.Time
	hasAt    bool
	session  string
	hasSess  bool
	server   string
	user     string
	client   string
	program  string
	split    string
	from, to time.Time
	hasRange bool
	prevDisc *time.Time
	nextConn *time.Time
	summary  bool
	after    *stlCursor
	before   *stlCursor
	start    time.Time
	hasStart bool
	around   bool
	limit    int
}

func stlParse(r *http.Request) (stlReq, Loc) {
	qp := r.URL.Query()
	var q stlReq
	for name, p := range map[string]*string{"session": &q.session, "server": &q.server, "user": &q.user, "client": &q.client, "program": &q.program, "split_user": &q.split} {
		*p = qp.Get(name)
		if name != "session" {
			*p = strings.TrimSpace(*p)
		}
		if len(*p) > stlParamMax {
			return q, L(name+" çok uzun (en çok 256 karakter)", name+" is too long (at most 256 characters)")
		}
	}
	_, q.hasSess = qp["session"]
	tm := func(name string) (time.Time, bool, Loc) {
		v := strings.TrimSpace(qp.Get(name))
		if v == "" {
			return time.Time{}, false, Loc{}
		}
		t, ok := parseInvTime(v)
		if !ok {
			return t, false, L(name+" zamanı geçersiz (RFC 3339)", name+" is not a valid time (RFC 3339)")
		}
		return t, true, Loc{}
	}
	var bad Loc
	var hasFrom, hasTo bool
	if q.at, q.hasAt, bad = tm("at"); bad.EN != "" {
		return q, bad
	}
	if q.from, hasFrom, bad = tm("from"); bad.EN != "" {
		return q, bad
	}
	if q.to, hasTo, bad = tm("to"); bad.EN != "" {
		return q, bad
	}
	if q.start, q.hasStart, bad = tm("start"); bad.EN != "" {
		return q, bad
	}
	if hasFrom != hasTo {
		return q, L("from ve to birlikte verilmelidir", "from and to must be given together")
	}
	if pd, has, bad := tm("prev_disc_at"); bad.EN != "" {
		return q, bad
	} else if has {
		q.prevDisc = &pd
	}
	if nc, has, bad := tm("next_conn_at"); bad.EN != "" {
		return q, bad
	} else if has {
		q.nextConn = &nc
	}
	q.hasRange = hasFrom
	if q.hasRange {
		if q.to.Before(q.from) {
			return q, L("to, from'dan önce olamaz", "to cannot be before from")
		}
		if q.to.Sub(q.from) > stlMaxSpan {
			return q, L("pencere en çok 7 gün olabilir", "the window can be at most 7 days")
		}
	} else if !q.hasAt {
		return q, L("at (olay zamanı) ya da from + to gerekli", "at (event time) or from + to is required")
	}
	if !q.hasSess || q.session == "" {
		if q.user == "" || q.client == "" {
			return q, L("oturum kimliği ya da (oturum kimliği yoksa) kullanıcı ve istemci gerekli", "a session id, or (without one) a user and a client, is required")
		}
	}
	switch inc := strings.TrimSpace(qp.Get("include")); inc {
	case "", "summary,events", "events,summary", "summary":
		q.summary = true
	case "events":
	default:
		return q, L("include summary,events ya da events olmalıdır", "include must be summary,events or events")
	}
	var err error
	if v := qp.Get("after"); v != "" {
		if q.after, err = stlParseCursor(v); err != nil {
			return q, L("after imleci geçersiz", "the after cursor is invalid")
		}
	}
	if v := qp.Get("before"); v != "" {
		if q.before, err = stlParseCursor(v); err != nil {
			return q, L("before imleci geçersiz", "the before cursor is invalid")
		}
	}
	if q.after != nil && q.before != nil {
		return q, L("after ve before birlikte verilemez", "after and before cannot be combined")
	}
	q.around = qp.Get("around") == "1"
	q.limit = stlDefaultPage
	if v := qp.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return q, L("limit 1 ile 500 arasında olmalıdır", "limit must be between 1 and 500")
		}
		q.limit = min(n, stlMaxPage)
	}
	return q, Loc{}
}

// ---- cursor ----

type stlCursor struct {
	ts, recv time.Time
	rank     int
	id       string
}

var stlUUIDRe = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)

func (c stlCursor) String() string {
	return fmt.Sprintf("%d_%d_%d_%s", c.ts.UnixMilli(), c.rank, c.recv.UnixMilli(), c.id)
}

func stlParseCursor(s string) (*stlCursor, error) {
	p := strings.Split(s, "_")
	if len(p) != 4 || !stlUUIDRe.MatchString(p[3]) {
		return nil, fmt.Errorf("bad cursor")
	}
	ts, e1 := strconv.ParseInt(p[0], 10, 64)
	rank, e2 := strconv.Atoi(p[1])
	recv, e3 := strconv.ParseInt(p[2], 10, 64)
	if e1 != nil || e2 != nil || e3 != nil || rank < -1 || rank > 3 {
		return nil, fmt.Errorf("bad cursor")
	}
	return &stlCursor{ts: time.UnixMilli(ts).UTC(), rank: rank, recv: time.UnixMilli(recv).UTC(), id: strings.ToLower(p[3])}, nil
}

// ---- response ----

type stlEvent struct {
	ID             string `json:"id"`
	Cursor         string `json:"cursor"`
	Time           string `json:"time"`
	GapMs          int64  `json:"gap_ms"` // since the previous event; -1: unknown (the session's first event)
	Kind           string `json:"kind"`   // connect | login_failed | statement | error | violation | switch | disconnect
	RequestType    string `json:"request_type"`
	Class          string `json:"class"`
	Verb           string `json:"verb"`
	Objects        string `json:"objects"`
	Sensitive      bool   `json:"sensitive"`
	SQL            string `json:"sql"`
	OK             bool   `json:"ok"`
	Error          string `json:"error"`
	User           string `json:"user"`
	EffectiveUser  string `json:"effective_user"`
	Client         string `json:"client"`
	ClientHost     string `json:"client_host"`
	Program        string `json:"program"`
	Server         string `json:"server"`
	Database       string `json:"database"`
	Rows           string `json:"rows"`
	ResponseMs     string `json:"response_ms"`
	Switch         bool   `json:"switch"`
	MaskedAtIngest bool   `json:"masked_at_ingest"`
	Risk           uint8  `json:"risk"`
	Rule           string `json:"rule"`
	SessionID      string `json:"session_id"`
	ts             time.Time
}

type stlSummary struct {
	Start          string            `json:"start"`
	End            string            `json:"end"`
	DurationMs     int64             `json:"duration_ms"`
	ApproxStart    bool              `json:"approx_start"`
	ApproxEnd      bool              `json:"approx_end"`
	Total          uint64            `json:"total"`
	Statements     uint64            `json:"statements"`
	Errors         uint64            `json:"errors"`
	FailedLogins   uint64            `json:"failed_logins"`
	Violations     uint64            `json:"violations"`
	Switches       uint64            `json:"switches"`
	Sensitive      uint64            `json:"sensitive"`
	ByClass        map[string]uint64 `json:"by_class"`
	Users          []string          `json:"users"`
	EffectiveUsers []string          `json:"effective_users"`
	Clients        []string          `json:"clients"`
	ClientHosts    []string          `json:"client_hosts"`
	Programs       []string          `json:"programs"`
	Databases      []string          `json:"databases"`
	Servers        []string          `json:"servers"`
	MaxGapMs       int64             `json:"max_gap_ms"`
	LongPauseMs    int64             `json:"long_pause_ms"`
	Reused         bool              `json:"reused"`
	Alternatives   []stlAlt          `json:"alternatives"`
}

type stlAlt struct {
	Server string `json:"server"`
	Events uint64 `json:"events"`
}

type stlPhase struct {
	Index      int               `json:"index"`
	From       string            `json:"from"`
	To         string            `json:"to"`
	DurationMs int64             `json:"duration_ms"`
	GapBefore  int64             `json:"gap_before_ms"`
	Count      uint64            `json:"count"`
	ByClass    map[string]uint64 `json:"by_class"`
	Errors     uint64            `json:"errors"`
	Switches   uint64            `json:"switches"`
	Sensitive  uint64            `json:"sensitive"`
	Recon      uint64            `json:"recon"`
	Violations uint64            `json:"violations"`
	Kind       string            `json:"kind"`
	Flags      []string          `json:"flags"`
	TopVerbs   []string          `json:"top_verbs"`
	TopObjects []string          `json:"top_objects"`
	first      time.Time
	last       time.Time
}

type stlSensObj struct {
	DB     string   `json:"db"`
	Object string   `json:"object"`
	Level  string   `json:"level"`
	Labels []string `json:"labels"`
}

type stlPage struct {
	HasOlder bool   `json:"has_older"`
	HasNewer bool   `json:"has_newer"`
	Older    string `json:"older,omitempty"`
	Newer    string `json:"newer,omitempty"`
}

// ---- resolution ----

// resolve: finds the session key and its bounds from the request. If a bound is given (from/to) it is used as it is.
func (a *Assurance) stlResolve(ctx context.Context, q stlReq) (stlKey, stlSummary, []Loc, error) {
	conn := a.GM.Repo.Conn
	var notes []Loc
	sum := stlSummary{Alternatives: []stlAlt{}}
	k := stlKey{Session: q.session, Server: q.server, Split: q.split, KeyedBy: "session"}
	if !q.hasSess || q.session == "" {
		k.Session, k.KeyedBy, k.User, k.Client, k.Program = "", "derived", q.user, q.client, q.program
	}
	if q.hasRange {
		k.From, k.To = q.from, q.to
		k.PrevDiscAt, k.NextConnAt = q.prevDisc, q.nextConn
		return k, sum, notes, nil
	}
	wFrom, wTo := q.at.Add(-stlResolveWindow), q.at.Add(stlResolveWindow)
	atArg := stlFmt(q.at)
	if k.derived() {
		// No session id: the activity run around the anchor with no gap longer than 30 minutes (from the minute counts).
		frag, args := k.where(wFrom, wTo, "")
		rows, err := conn.Query(ctx, `SELECT toStartOfMinute(sql_timestamp) AS m, count()`+frag+` GROUP BY m ORDER BY m LIMIT 2880`+stlSettings, args...)
		if err != nil {
			return k, sum, notes, err
		}
		var mins []time.Time
		for rows.Next() {
			var m time.Time
			var n uint64
			if err := rows.Scan(&m, &n); err != nil {
				rows.Close()
				return k, sum, notes, err
			}
			mins = append(mins, m.UTC())
		}
		rows.Close()
		notes = append(notes, L("Oturum kimliği yok: oturum, kullanıcı + istemci (+ program) için 30 dakikadan uzun ara vermeyen etkinlikten türetildi",
			"No session id: the session is derived from the user + client (+ program) activity without a pause longer than 30 minutes"))
		if len(mins) == 0 {
			k.From, k.To = wFrom, wTo
			return k, sum, notes, nil
		}
		am := q.at.Truncate(time.Minute)
		ai := sort.Search(len(mins), func(i int) bool { return !mins[i].Before(am) })
		if ai == len(mins) {
			ai = len(mins) - 1
		} else if ai > 0 && mins[ai].Sub(am) > am.Sub(mins[ai-1]) {
			ai--
		}
		lo, hi := ai, ai
		for lo > 0 && mins[lo].Sub(mins[lo-1]) <= stlDerivedIdle {
			lo--
		}
		for hi < len(mins)-1 && mins[hi+1].Sub(mins[hi]) <= stlDerivedIdle {
			hi++
		}
		k.From, k.To = mins[lo], mins[hi].Add(time.Minute-time.Millisecond)
		return k, sum, notes, nil
	}

	// Server: if not given, the server of the event nearest to the anchor; the other servers carrying the same id return as options.
	{
		frag, args := (stlKey{Session: k.Session}).where(wFrom, wTo, "")
		rows, err := conn.Query(ctx, `SELECT toString(`+assetExpr+`) AS srv, count() AS c, min(abs(dateDiff('millisecond', sql_timestamp, toDateTime64(?, 3, 'UTC')))) AS d`+frag+
			` GROUP BY srv ORDER BY d, srv LIMIT 20`+stlSettings, append([]any{atArg}, args...)...)
		if err != nil {
			return k, sum, notes, err
		}
		var servers []stlAlt
		for rows.Next() {
			var s stlAlt
			var d uint64
			if err := rows.Scan(&s.Server, &s.Events, &d); err != nil {
				rows.Close()
				return k, sum, notes, err
			}
			servers = append(servers, s)
		}
		rows.Close()
		if k.Server == "" && len(servers) > 0 {
			k.Server = servers[0].Server
		}
		for _, s := range servers {
			if s.Server != k.Server {
				sum.Alternatives = append(sum.Alternatives, s)
			}
		}
		if len(sum.Alternatives) > 0 {
			sum.Reused = true
			notes = append(notes, Lf("Aynı oturum kimliği pencerede %d başka sunucuda da var; oturum %s sunucusundaki olaylardır",
				"The same session id also appears on other servers in the window (%d); this is the session on server %s", len(sum.Alternatives), k.Server))
		}
	}

	// Connect / disconnect rows: the lifecycle containing the anchor (a reused id is split into separate sessions).
	var lastConn, lastDisc, firstDisc, nextConn time.Time
	connects := 0
	// An anchor that comes with second precision (some screens truncate the event time to the whole second) counts as the end of that second: when the event is at 47.013 and the connect
	// at 47.005, an anchor of 47.000 would open the previous session (using the same id) (lab finding T2).
	at := q.at
	if at.Nanosecond() == 0 {
		at = at.Add(999 * time.Millisecond)
	}
	at = at.Truncate(time.Millisecond)
	// The nearest bounds on both sides of the anchor are read (first: newest to oldest, then: oldest to newest). A single-bound query reading from the start of the window
	// was cut off before reaching the anchor on SPIDs whose id is reused hundreds of times a day.
	type stlBoundary struct {
		ts time.Time
		rt string
	}
	var bounds []stlBoundary
	for _, side := range []struct {
		from, to time.Time
		order    string
	}{{wFrom, at, "DESC"}, {at.Add(time.Millisecond), wTo, "ASC"}} {
		if side.to.Before(side.from) {
			continue
		}
		frag, args := k.where(side.from, side.to, "request_type IN ('SESSION_CONNECT','SESSION_DISCONNECT')")
		rows, err := conn.Query(ctx, `SELECT sql_timestamp, request_type`+frag+` ORDER BY sql_timestamp `+side.order+` LIMIT `+strconv.Itoa(stlMaxBoundaries)+stlSettings, args...)
		if err != nil {
			return k, sum, notes, err
		}
		for rows.Next() {
			var b stlBoundary
			if err := rows.Scan(&b.ts, &b.rt); err != nil {
				rows.Close()
				return k, sum, notes, err
			}
			b.ts = b.ts.UTC()
			bounds = append(bounds, b)
		}
		rows.Close()
	}
	sort.SliceStable(bounds, func(i, j int) bool { return bounds[i].ts.Before(bounds[j].ts) })
	var discs []time.Time
	for _, b := range bounds {
		ts := b.ts
		switch b.rt {
		case "SESSION_CONNECT":
			connects++
			if !ts.After(at) {
				lastConn = ts
			} else if nextConn.IsZero() {
				nextConn = ts
			}
		case "SESSION_DISCONNECT":
			discs = append(discs, ts)
		}
	}
	// Disconnects are classified after the connect is known: a disconnect in the SAME millisecond as the connect belongs to the previous session (SQL Server reissues the SPID immediately;
	// 2.0.139 FB8: this disconnect pushed the start beyond the connect, the session stayed a single event with "connect not seen").
	for _, ts := range discs {
		if !lastConn.IsZero() && ts.Equal(lastConn) {
			prev := ts
			k.PrevDiscAt = &prev
			continue
		}
		if ts.Before(at) {
			lastDisc = ts
		} else if firstDisc.IsZero() {
			firstDisc = ts
		}
	}
	k.From, k.To = wFrom, wTo
	if !lastConn.IsZero() {
		k.From = lastConn
	}
	if !lastDisc.IsZero() && !lastDisc.Before(k.From) {
		k.From = lastDisc.Add(time.Millisecond)
	}
	if k.PrevDiscAt != nil && !k.PrevDiscAt.Equal(k.From) {
		k.PrevDiscAt = nil // the window does not start at that connect: nothing to leave out
	}
	if !firstDisc.IsZero() {
		k.To = firstDisc
	}
	if !firstDisc.IsZero() && firstDisc.Equal(nextConn) {
		// Same reuse at the other end: this session's disconnect and the next session's connect share the millisecond.
		next := nextConn
		k.NextConnAt = &next
	} else if !nextConn.IsZero() && nextConn.Add(-time.Millisecond).Before(k.To) {
		k.To = nextConn.Add(-time.Millisecond)
	}
	if connects > 1 || (!lastDisc.IsZero()) || (!nextConn.IsZero()) || k.PrevDiscAt != nil {
		sum.Reused = true
		notes = append(notes, L("Bu oturum kimliği pencerede birden çok kez kullanılmış; bağlanma/kopma kayıtlarıyla açılan olayı içeren oturum ayrıldı",
			"This session id was used more than once in the window; the session that contains the anchor event was cut out by its connect/disconnect records"))
	}
	// If there is no connect record at all and the id is seen with more than one login user: the anchor is narrowed to the event's user (in a real session the
	// login user does not change; an identity change changes current_db_user).
	if connects == 0 && k.Split == "" {
		frag, args := k.where(k.From, k.To, "db_user != ''")
		rows, err := conn.Query(ctx, `SELECT db_user, min(abs(dateDiff('millisecond', sql_timestamp, toDateTime64(?, 3, 'UTC')))) AS d`+frag+
			` GROUP BY db_user ORDER BY d, db_user LIMIT 50`+stlSettings, append([]any{atArg}, args...)...)
		if err != nil {
			return k, sum, notes, err
		}
		var users []string
		for rows.Next() {
			var u string
			var d uint64
			if rows.Scan(&u, &d) == nil {
				users = append(users, u)
			}
		}
		rows.Close()
		if len(users) > 1 {
			k.Split = users[0]
			if q.user != "" && containsStr(users, q.user) {
				k.Split = q.user
			}
			sum.Reused = true
			notes = append(notes, Lf("Bağlanma kaydı yok ve kimlik %d giriş kullanıcısında görülüyor: oturum %s kullanıcısına daraltıldı",
				"No connect records and the id is used by %d login users: the session is narrowed to user %s", len(users), k.Split))
		}
	}
	return k, sum, notes, nil
}

// ---- hassas nesneler ----

// stlSensitive: the sensitive objects in the catalog from the session's object lists (the same mapping as Investigate: full name or schema-less name, level <> 'none').
func (a *Assurance) stlSensitive(ctx context.Context, k stlKey) ([]string, []stlSensObj, error) {
	pg := a.GM.getDB()
	if pg == nil {
		return nil, []stlSensObj{}, nil
	}
	frag, args := k.where(k.From, k.To, "objects != ''")
	rows, err := a.GM.Repo.Conn.Query(ctx, `SELECT objects, count() AS n`+frag+` GROUP BY objects ORDER BY n DESC, objects LIMIT `+strconv.Itoa(stlMaxObjectLists)+stlSettings, args...)
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	var names []string
	for rows.Next() {
		var o string
		var n uint64
		if err := rows.Scan(&o, &n); err != nil {
			rows.Close()
			return nil, nil, err
		}
		for _, x := range stlSplitObjects(o) {
			for _, v := range []string{x, stlLastPart(x)} {
				if !seen[v] {
					seen[v] = true
					names = append(names, v)
				}
			}
		}
	}
	rows.Close()
	objs := []stlSensObj{}
	if len(names) == 0 {
		return nil, objs, nil
	}
	prow, err := pg.QueryContext(ctx, `SELECT db_name, obj, level, labels FROM sensitive_catalog WHERE lower(obj) = ANY($1) AND level <> 'none'
		ORDER BY CASE level WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END, obj LIMIT 200`, pq.Array(names))
	if err != nil {
		return nil, nil, err
	}
	defer prow.Close()
	set := map[string]bool{}
	var out []string
	for prow.Next() {
		var x stlSensObj
		var labels []byte
		if err := prow.Scan(&x.DB, &x.Object, &x.Level, &labels); err != nil {
			return nil, nil, err
		}
		_ = json.Unmarshal(labels, &x.Labels)
		if x.Labels == nil {
			x.Labels = []string{}
		}
		objs = append(objs, x)
		if lo := strings.ToLower(x.Object); !set[lo] {
			set[lo] = true
			out = append(out, lo)
		}
	}
	sort.Strings(out)
	return out, objs, prow.Err()
}

// stlSensExpr: whether one of the row's objects is sensitive (constant 0 if sens is empty).
func stlSensExpr(sens []string) (string, []any) {
	if len(sens) == 0 {
		return "0", nil
	}
	return "arrayExists(o -> (has(?, o) OR has(?, arrayElement(splitByChar('.', o), -1))), " + stlObjArrExpr() + ")", []any{sens, sens, stlObjSplit, stlObjStrip}
}

func stlRowSensitive(objects string, sens map[string]bool) bool {
	if len(sens) == 0 {
		return false
	}
	for _, o := range stlSplitObjects(objects) {
		if sens[o] || sens[stlLastPart(o)] {
			return true
		}
	}
	return false
}

// ---- summary + phases ----

func stlClsExpr() string {
	return "multiIf(request_type = 'SESSION_CONNECT', 'CONNECT', request_type = 'SESSION_DISCONNECT', 'DISCONNECT', " + commandClassExpr() + ")"
}

func stlSwitchExpr() (string, []any) {
	return "(JSONExtractString(additional_info, 'qs_identity_switch') != '' OR match(sql_query, ?))", []any{stlSwitchRe}
}

func (a *Assurance) stlSummarize(ctx context.Context, k stlKey, sum *stlSummary, sens []string) ([]stlPhase, error) {
	conn := a.GM.Repo.Conn
	sw, swArgs := stlSwitchExpr()
	se, seArgs := stlSensExpr(sens)
	sel := `SELECT count(), countIf(request_type IN ('DB_SQL','DB_ACCESS')), countIf(` + stlErrExpr + `), countIf(` + stlLoginBad + `),
		countIf(request_type = 'POLICY_VIOLATION'), countIf(` + sw + `), countIf(` + se + `),
		countIf(request_type = 'SESSION_CONNECT'), countIf(request_type = 'SESSION_DISCONNECT'), min(sql_timestamp), max(sql_timestamp),
		groupUniqArrayIf(10)(toString(db_user), db_user != ''), groupUniqArrayIf(10)(toString(current_db_user), current_db_user != '' AND current_db_user != db_user),
		groupUniqArrayIf(10)(toString(client_ip), client_ip != ''), groupUniqArrayIf(10)(toString(client_hostname), client_hostname != ''),
		groupUniqArrayIf(10)(toString(source_program), source_program != ''), groupUniqArrayIf(10)(toString(db_name), db_name != ''),
		groupUniqArrayIf(10)(toString(server_ip), server_ip != '')`
	frag, args := k.where(k.From, k.To, "")
	var connects, disconnects uint64
	var first, last time.Time
	if err := conn.QueryRow(ctx, sel+frag+stlSettings, append(append(append([]any{}, swArgs...), seArgs...), args...)...).Scan(&sum.Total, &sum.Statements, &sum.Errors,
		&sum.FailedLogins, &sum.Violations, &sum.Switches, &sum.Sensitive, &connects, &disconnects, &first, &last, &sum.Users, &sum.EffectiveUsers, &sum.Clients,
		&sum.ClientHosts, &sum.Programs, &sum.Databases, &sum.Servers); err != nil {
		return nil, err
	}
	sum.ByClass = map[string]uint64{}
	for _, p := range []*[]string{&sum.Users, &sum.EffectiveUsers, &sum.Clients, &sum.ClientHosts, &sum.Programs, &sum.Databases, &sum.Servers} {
		if *p == nil {
			*p = []string{}
		}
		sort.Strings(*p)
	}
	if sum.Total == 0 {
		return []stlPhase{}, nil
	}
	first, last = first.UTC(), last.UTC()
	sum.Start, sum.End, sum.DurationMs = stlTime(first), stlTime(last), last.Sub(first).Milliseconds()
	sum.ApproxStart, sum.ApproxEnd = connects == 0, disconnects == 0
	// The longest gap (with a window function; since the session is bounded the rows read are the session's rows).
	if err := conn.QueryRow(ctx, `SELECT max(g) FROM (SELECT toUnixTimestamp64Milli(sql_timestamp) - lagInFrame(toUnixTimestamp64Milli(sql_timestamp), 1, toUnixTimestamp64Milli(sql_timestamp))
		OVER (ORDER BY sql_timestamp ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS g`+frag+`)`+stlSettings, args...).Scan(&sum.MaxGapMs); err != nil {
		return nil, err
	}

	// Kovalar -> evreler.
	span := last.Sub(first).Milliseconds() + 1
	step := int64(math.Ceil(float64(span) / float64(stlMaxBuckets)))
	if step < 1 {
		step = 1
	}
	re, reArgs := "match(lowerUTF8(concat(objects, ' ', substring(sql_query, 1, 400))), ?)", []any{stlReconRe}
	cls := stlClsExpr()
	q := `SELECT toInt64(intDiv(toUnixTimestamp64Milli(sql_timestamp) - toInt64(?), toInt64(?))) AS b, count(), min(sql_timestamp), max(sql_timestamp),
		tupleElement(sumMap([` + cls + `], [toUInt64(1)]), 1), tupleElement(sumMap([` + cls + `], [toUInt64(1)]), 2),
		countIf(` + stlErrExpr + `), countIf(` + sw + `), countIf(` + se + `), countIf(` + re + `), countIf(request_type = 'POLICY_VIOLATION'),
		topKIf(3)(toString(` + guardiumEffectiveVerbExpr + `), ` + guardiumEffectiveVerbExpr + ` != ''), topKIf(3)(objects, objects != '')` + frag + ` GROUP BY b ORDER BY b` + stlSettings
	qa := append([]any{first.UnixMilli(), step}, swArgs...)
	qa = append(append(append(qa, seArgs...), reArgs...), args...)
	rows, err := conn.Query(ctx, q, qa...)
	if err != nil {
		return nil, err
	}
	var buckets []stlPhase
	for rows.Next() {
		var b int64
		var p stlPhase
		var ck []string
		var cv []uint64
		if err := rows.Scan(&b, &p.Count, &p.first, &p.last, &ck, &cv, &p.Errors, &p.Switches, &p.Sensitive, &p.Recon, &p.Violations, &p.TopVerbs, &p.TopObjects); err != nil {
			rows.Close()
			return nil, err
		}
		p.first, p.last = p.first.UTC(), p.last.UTC()
		p.ByClass = map[string]uint64{}
		for i := range ck {
			if i < len(cv) {
				c := ck[i]
				if c == "" {
					c = "OTHER"
				}
				p.ByClass[c] += cv[i]
				sum.ByClass[c] += cv[i]
			}
		}
		buckets = append(buckets, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pause := time.Duration(max(int64(60_000), span/40)) * time.Millisecond
	sum.LongPauseMs = pause.Milliseconds()
	return stlPhases(buckets, pause, sum.Total, span), nil
}

// stlPhases: splits the buckets at long gaps; if there are more than 24, the neighbours separated by the shortest gap are merged.
func stlPhases(buckets []stlPhase, pause time.Duration, total uint64, spanMs int64) []stlPhase {
	var ph []stlPhase
	for _, b := range buckets {
		if n := len(ph); n > 0 && b.first.Sub(ph[n-1].last) <= pause {
			stlMerge(&ph[n-1], b)
			continue
		}
		b.ByClass = copyCounts(b.ByClass)
		ph = append(ph, b)
	}
	for len(ph) > stlMaxPhases {
		best := 1
		for i := 2; i < len(ph); i++ {
			if ph[i].first.Sub(ph[i-1].last) < ph[best].first.Sub(ph[best-1].last) {
				best = i
			}
		}
		stlMerge(&ph[best-1], ph[best])
		ph = append(ph[:best], ph[best+1:]...)
	}
	avg := float64(total) / math.Max(float64(spanMs), 1)
	for i := range ph {
		p := &ph[i]
		p.Index = i
		p.From, p.To, p.DurationMs = stlTime(p.first), stlTime(p.last), p.last.Sub(p.first).Milliseconds()
		if i > 0 {
			p.GapBefore = p.first.Sub(ph[i-1].last).Milliseconds()
		}
		p.Kind = stlPhaseKind(*p)
		p.Flags = []string{}
		if p.Errors > 0 {
			p.Flags = append(p.Flags, "errors")
		}
		if p.Sensitive > 0 {
			p.Flags = append(p.Flags, "sensitive")
		}
		if p.Switches > 0 || p.ByClass["DCL"] > 0 {
			p.Flags = append(p.Flags, "privilege")
		}
		if p.ByClass["DDL"] > 0 {
			p.Flags = append(p.Flags, "schema")
		}
		if p.Violations > 0 {
			p.Flags = append(p.Flags, "violations")
		}
		if rate := float64(p.Count) / math.Max(float64(p.DurationMs), 1); p.Count >= 20 && len(ph) > 1 && rate > 5*avg {
			p.Flags = append(p.Flags, "burst")
		}
		if p.TopVerbs == nil {
			p.TopVerbs = []string{}
		}
		if p.TopObjects == nil {
			p.TopObjects = []string{}
		}
		if len(p.TopVerbs) > 3 {
			p.TopVerbs = p.TopVerbs[:3]
		}
		if len(p.TopObjects) > 3 {
			p.TopObjects = p.TopObjects[:3]
		}
	}
	if ph == nil {
		ph = []stlPhase{}
	}
	return ph
}

func copyCounts(m map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func stlMerge(dst *stlPhase, b stlPhase) {
	dst.Count += b.Count
	if b.first.Before(dst.first) {
		dst.first = b.first
	}
	if b.last.After(dst.last) {
		dst.last = b.last
	}
	if dst.ByClass == nil {
		dst.ByClass = map[string]uint64{}
	}
	for k, v := range b.ByClass {
		dst.ByClass[k] += v
	}
	dst.Errors += b.Errors
	dst.Switches += b.Switches
	dst.Sensitive += b.Sensitive
	dst.Recon += b.Recon
	dst.Violations += b.Violations
	for _, v := range b.TopVerbs {
		if !containsStr(dst.TopVerbs, v) {
			dst.TopVerbs = append(dst.TopVerbs, v)
		}
	}
	for _, v := range b.TopObjects {
		if !containsStr(dst.TopObjects, v) {
			dst.TopObjects = append(dst.TopObjects, v)
		}
	}
}

// stlPhaseKind: the dominant work of the phase (priority on a tie: privilege > schema > change > reconnaissance > read > execution > session).
func stlPhaseKind(p stlPhase) string {
	c := p.ByClass
	scores := []struct {
		kind string
		n    uint64
	}{
		{"privilege", c["DCL"] + p.Switches},
		{"schema", c["DDL"]},
		{"change", c["DML"]},
		{"recon", p.Recon},
		{"read", sat(c["SELECT"], p.Recon)},
		{"exec", c["EXEC"] + c["PROC"]},
		{"session", c["SESSION"] + c["TCL"] + c["ADMIN"] + c["CONNECT"] + c["DISCONNECT"] + c["OTHER"]},
	}
	best := scores[len(scores)-1]
	for _, s := range scores {
		if s.n > best.n {
			best = s
		}
	}
	if best.n == 0 {
		return "session"
	}
	if best.kind == "session" && c["CONNECT"] > 0 && c["CONNECT"]+c["DISCONNECT"] == p.Count {
		return "connect"
	}
	return best.kind
}

func sat(a, b uint64) uint64 {
	if b >= a {
		return 0
	}
	return a - b
}

func stlTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

// ---- olaylar ----

func stlEventCols() (string, []any) {
	sw, args := stlSwitchExpr()
	return `sql_timestamp, ` + stlRankExpr + ` AS rk, received_at, toString(log_id), request_type, ` + stlClsExpr() + `, toString(` + guardiumEffectiveVerbExpr + `), objects,
		substring(sql_query, 1, ` + strconv.Itoa(stlSQLMax) + `), succeeded, substring(error, 1, ` + strconv.Itoa(stlErrMax) + `), toString(db_user), toString(current_db_user),
		JSONExtractString(additional_info, 'qs_effective_user'), toString(client_ip), toString(client_hostname), toString(source_program), toString(server_ip), toString(db_name),
		records_affected, response_time, ` + sw + `, JSONExtractString(additional_info, 'qs_masked') = '1', risk_score, toString(rule_description), session_id`, args
}

const stlOrderAsc = " ORDER BY sql_timestamp, rk, received_at, log_id"
const stlOrderDesc = " ORDER BY sql_timestamp DESC, rk DESC, received_at DESC, log_id DESC"

func stlCursorCond(op string) string {
	return "(sql_timestamp, " + stlRankExpr + ", received_at, log_id) " + op + " (toDateTime64(?, 3, 'UTC'), ?, toDateTime64(?, 3, 'UTC'), toUUID(?))"
}

func (c stlCursor) args() []any { return []any{stlFmt(c.ts), c.rank, stlFmt(c.recv), c.id} }

// stlFetchSQL: the event page query (the EXPLAIN test uses this too).
func stlFetchSQL(k stlKey, from, to time.Time, cur *stlCursor, desc bool, n int) (string, []any) {
	cols, colArgs := stlEventCols()
	extra, extraArgs := "", []any(nil)
	if cur != nil {
		op := ">"
		if desc {
			op = "<"
		}
		extra, extraArgs = stlCursorCond(op), cur.args()
	}
	frag, args := k.where(from, to, extra, extraArgs...)
	order := stlOrderAsc
	if desc {
		order = stlOrderDesc
	}
	return `SELECT ` + cols + frag + order + ` LIMIT ` + strconv.Itoa(n) + stlSettings, append(colArgs, args...)
}

// stlFetch: at most n rows after (asc) or before (desc) the cursor in the key's [from, to] range, in time order.
func (a *Assurance) stlFetch(ctx context.Context, k stlKey, from, to time.Time, cur *stlCursor, desc bool, n int, sens map[string]bool) ([]stlEvent, error) {
	q, qa := stlFetchSQL(k, from, to, cur, desc, n)
	rows, err := a.GM.Repo.Conn.Query(ctx, q, qa...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []stlEvent
	for rows.Next() {
		var e stlEvent
		var rk uint8
		var recv time.Time
		var succ, effGate string
		if err := rows.Scan(&e.ts, &rk, &recv, &e.ID, &e.RequestType, &e.Class, &e.Verb, &e.Objects, &e.SQL, &succ, &e.Error, &e.User, &e.EffectiveUser,
			&effGate, &e.Client, &e.ClientHost, &e.Program, &e.Server, &e.Database, &e.Rows, &e.ResponseMs, &e.Switch, &e.MaskedAtIngest, &e.Risk, &e.Rule, &e.SessionID); err != nil {
			return nil, err
		}
		e.ts = e.ts.UTC()
		e.Time = stlTime(e.ts)
		e.Cursor = stlCursor{ts: e.ts, rank: int(rk), recv: recv.UTC(), id: e.ID}.String()
		if e.EffectiveUser == "" {
			e.EffectiveUser = effGate
		}
		if strings.EqualFold(e.EffectiveUser, e.User) {
			e.EffectiveUser = ""
		}
		e.OK = !mmFailedValue(succ) && e.RequestType != "EXCEPTION" && e.RequestType != "LOGIN_FAILED"
		e.SQL, e.Error = stlMaskText(e.SQL), stlMaskText(e.Error)
		e.Sensitive = stlRowSensitive(e.Objects, sens)
		switch {
		case e.RequestType == "SESSION_CONNECT" && !e.OK, e.RequestType == "LOGIN_FAILED":
			e.Kind = "login_failed"
		case e.RequestType == "SESSION_CONNECT":
			e.Kind = "connect"
		case e.RequestType == "SESSION_DISCONNECT":
			e.Kind = "disconnect"
		case e.RequestType == "EXCEPTION":
			e.Kind = "error"
		case e.RequestType == "POLICY_VIOLATION":
			e.Kind = "violation"
		case e.Switch:
			e.Kind = "switch"
		default:
			e.Kind = "statement"
		}
		e.GapMs = -1
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if desc {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out, nil
}

// stlGaps: the time between consecutive events; if prev is given the gap of the first row too.
func stlGaps(evs []stlEvent, prev *time.Time) {
	for i := range evs {
		switch {
		case i > 0:
			evs[i].GapMs = evs[i].ts.Sub(evs[i-1].ts).Milliseconds()
		case prev != nil:
			evs[i].GapMs = evs[i].ts.Sub(*prev).Milliseconds()
		}
	}
}

// stlEvents: one page. Start: the after/before cursor, otherwise start (or around: around start), otherwise the start of the session.
func (a *Assurance) stlEvents(ctx context.Context, k stlKey, q stlReq, sens map[string]bool) ([]stlEvent, stlPage, error) {
	var pg stlPage
	n := q.limit
	switch {
	case q.before != nil:
		evs, err := a.stlFetch(ctx, k, k.From, k.To, q.before, true, n+1, sens)
		if err != nil {
			return nil, pg, err
		}
		pg.HasNewer = true
		var prev *time.Time
		if len(evs) > n {
			p := evs[0].ts
			prev, evs, pg.HasOlder = &p, evs[1:], true
		}
		stlGaps(evs, prev)
		return evs, stlPageInfo(evs, pg), nil
	case q.after != nil:
		evs, err := a.stlFetch(ctx, k, k.From, k.To, q.after, false, n+1, sens)
		if err != nil {
			return nil, pg, err
		}
		pg.HasOlder = true
		if len(evs) > n {
			evs, pg.HasNewer = evs[:n], true
		}
		p := q.after.ts
		stlGaps(evs, &p)
		return evs, stlPageInfo(evs, pg), nil
	}
	// Start moment: if there is no start (phase or anchor) the start of the session. around: half a page before the anchor is also read.
	start := k.From
	if q.hasStart && q.start.After(k.From) {
		start = q.start
	} else if q.around && q.hasAt && q.at.After(k.From) {
		start = q.at
	}
	var older []stlEvent
	if q.around && start.After(k.From) {
		var err error
		older, err = a.stlFetch(ctx, k, k.From, start.Add(-time.Millisecond), nil, true, n/2+1, sens)
		if err != nil {
			return nil, pg, err
		}
	}
	newer, err := a.stlFetch(ctx, k, start, k.To, nil, false, n-min(len(older), n/2)+1, sens)
	if err != nil {
		return nil, pg, err
	}
	keepOld := min(len(older), n/2)
	if len(newer) > n-keepOld {
		newer, pg.HasNewer = newer[:n-keepOld], true
	}
	var prev *time.Time
	if len(older) > keepOld {
		p := older[len(older)-keepOld-1].ts
		prev, pg.HasOlder = &p, true
		older = older[len(older)-keepOld:]
	}
	evs := append(older, newer...)
	if prev == nil && len(evs) > 0 && evs[0].ts.After(k.From) {
		// Previous event (if any): a single row for the gap of the first row and the "older" information.
		c, _ := stlParseCursor(evs[0].Cursor)
		if c != nil {
			before, err := a.stlFetch(ctx, k, k.From, k.To, c, true, 1, nil)
			if err != nil {
				return nil, pg, err
			}
			if len(before) == 1 {
				p := before[0].ts
				prev, pg.HasOlder = &p, true
			}
		}
	}
	stlGaps(evs, prev)
	return evs, stlPageInfo(evs, pg), nil
}

func stlPageInfo(evs []stlEvent, pg stlPage) stlPage {
	if len(evs) == 0 {
		return pg
	}
	if pg.HasOlder {
		pg.Older = evs[0].Cursor
	}
	if pg.HasNewer {
		pg.Newer = evs[len(evs)-1].Cursor
	}
	return pg
}

// ---- HTTP ----

// RegisterSessionTimelineRoutes: GET /api/v1/analysis/session-timeline (+ /export).
func (a *Assurance) RegisterSessionTimelineRoutes(mux *http.ServeMux, reg *capabilities.Registry) {
	mux.HandleFunc("GET /api/v1/analysis/session-timeline", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, a.SessionTimelineHandler))
	mux.HandleFunc("GET /api/v1/analysis/session-timeline/export", capabilities.RequireCapabilityFunc(reg, capabilities.CapAnalytics, a.SessionTimelineExportHandler))
}

func (a *Assurance) stlPrepare(w http.ResponseWriter, r *http.Request) (stlReq, bool) {
	if _, ok := requireRole(w, r, analysisReaderRoles...); !ok {
		return stlReq{}, false
	}
	q, bad := stlParse(r)
	if bad.EN != "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, bad)
		return q, false
	}
	if !a.chReady() {
		writeJSONErrorFrom(w, http.StatusServiceUnavailable, errAssistantNoCH)
		return q, false
	}
	return q, true
}

// SessionTimelineHandler: GET /api/v1/analysis/session-timeline.
func (a *Assurance) SessionTimelineHandler(w http.ResponseWriter, r *http.Request) {
	q, ok := a.stlPrepare(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if err := a.GM.ensureGuardiumSentenceLookup(ctx); err != nil {
		writeJSONErrorFrom(w, http.StatusBadGateway, err)
		return
	}
	k, sum, notes, err := a.stlResolve(ctx, q)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("oturum okunamadı: ", "the session could not be read: ", err))
		return
	}
	sensList, sensObjs, err := a.stlSensitive(ctx, k)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("hassas nesneler okunamadı: ", "sensitive objects could not be read: ", err))
		return
	}
	sens := map[string]bool{}
	for _, s := range sensList {
		sens[s] = true
	}
	out := map[string]any{"display_zone": db.DisplayZone(), "sensitive_objects": sensObjs,
		"masking": map[string]any{"rule": "sensitive_values", "note": L("ifadeler olduğu gibi; yalnız tanınan hassas değerler (geçerli T.C. kimlik no, e-posta) maskeli; alımda maskelenen satırlar işaretli",
			"statements as recorded; only detected sensitive values (valid Turkish ID numbers, e-mail addresses) are masked; rows masked at ingest are marked")}}
	if q.summary {
		phases, err := a.stlSummarize(ctx, k, &sum, sensList)
		if err != nil {
			writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("oturum özeti okunamadı: ", "the session summary could not be read: ", err))
			return
		}
		if sum.Total > 0 {
			// The bounds are narrowed to the real first/last event (next page requests read a narrower window).
			k.From, _ = parseInvTime(sum.Start)
			k.To, _ = parseInvTime(sum.End)
		} else {
			notes = append(notes, L("Bu oturumun sıcak katmanda olayı yok (arşivde olabilir); daha eski geçmiş için Raporlar", "This session has no events in the hot tier (it may be archived); use Reports for older history"))
		}
		out["summary"], out["phases"], out["folded"] = sum, phases, sum.Total > stlFoldAt
		if sum.Total <= stlFoldAt && q.after == nil && q.before == nil {
			// A session that is not folded: the first page is the whole session (even if around the anchor is requested, from the start, at most 500 rows).
			q.around, q.hasStart, q.limit = false, false, stlMaxPage
		}
		if a.Audit != nil {
			a.auditReq(r, AuditCatAccess, "session_timeline_view", "success", "session", k.Server+"|"+k.Session, map[string]any{
				"from": stlTime(k.From), "to": stlTime(k.To), "keyed_by": k.KeyedBy, "user": orStr(k.User, k.Split), "client": k.Client, "events": sum.Total})
		}
	}
	evs, page, err := a.stlEvents(ctx, k, q, sens)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("oturum olayları okunamadı: ", "the session events could not be read: ", err))
		return
	}
	if evs == nil {
		evs = []stlEvent{}
	}
	if notes == nil {
		notes = []Loc{}
	}
	out["key"], out["events"], out["page"], out["notes"] = k, evs, page, notes
	writeJSON(w, http.StatusOK, out)
}

var stlExportHeader = []string{"seq", "time_utc", "gap_ms", "kind", "request_type", "class", "verb", "objects", "sensitive", "rows", "response_ms", "ok", "error",
	"login_user", "effective_user", "identity_switch", "client_ip", "client_host", "program", "server_ip", "database", "session_id", "masked_at_ingest", "sql"}

// SessionTimelineExportHandler: GET /api/v1/analysis/session-timeline/export (CSV; administrator or reports:export).
func (a *Assurance) SessionTimelineExportHandler(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFromContext(r.Context())
	q, ok := a.stlPrepare(w, r)
	if !ok {
		return
	}
	// The middleware (auth.Decide 6.4) already requires it; the handler checks too (for internal calls that connect directly).
	if u == nil || (auth.NormalizeRole(u.Role) != auth.RoleAdmin && !containsStr(u.Permissions, string(auth.ActionExportReports))) {
		writeJSONErrorLoc(w, http.StatusForbidden, L("dışa aktarmak açık 'reports:export' izni gerektirir", "exporting requires the explicit 'reports:export' permission"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if err := a.GM.ensureGuardiumSentenceLookup(ctx); err != nil {
		writeJSONErrorFrom(w, http.StatusBadGateway, err)
		return
	}
	k, _, _, err := a.stlResolve(ctx, q)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("oturum okunamadı: ", "the session could not be read: ", err))
		return
	}
	var total uint64
	frag, args := k.where(k.From, k.To, "")
	if err := a.GM.Repo.Conn.QueryRow(ctx, `SELECT count()`+frag+stlSettings, args...).Scan(&total); err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("oturum okunamadı: ", "the session could not be read: ", err))
		return
	}
	if total > stlExportMax {
		writeJSONErrorLoc(w, http.StatusRequestEntityTooLarge, L(fmt.Sprintf("oturumda %s olay var; en çok %s satır dışa aktarılır: bir evreyi dışa aktarın", nTR(int64(total)), nTR(int64(stlExportMax))),
			fmt.Sprintf("the session has %s events; at most %s rows are exported: export one phase", nEN(int64(total)), nEN(int64(stlExportMax)))))
		return
	}
	sensList, _, err := a.stlSensitive(ctx, k)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusBadGateway, locPrefix("hassas nesneler okunamadı: ", "sensitive objects could not be read: ", err))
		return
	}
	sens := map[string]bool{}
	for _, s := range sensList {
		sens[s] = true
	}
	name := fmt.Sprintf("qubesight_session_%s_%s.csv", stlFileSafe(orStr(k.Session, "derived")), time.Now().UTC().Format("20060102T150405Z"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	_, _ = w.Write([]byte("\xef\xbb\xbf"))
	cw := csv.NewWriter(w)
	_ = cw.Write(stlExportHeader)
	fs := csvFormulaSafe
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	written := 0
	var cur *stlCursor
	var prev *time.Time
	for written < stlExportMax {
		evs, err := a.stlFetch(ctx, k, k.From, k.To, cur, false, stlExportChunk, sens)
		if err != nil {
			break // header sent: a half file; the audit record writes the row count
		}
		stlGaps(evs, prev)
		for _, e := range evs {
			written++
			_ = cw.Write([]string{strconv.Itoa(written), e.Time, strconv.FormatInt(e.GapMs, 10), e.Kind, e.RequestType, e.Class, fs(e.Verb), fs(e.Objects), b(e.Sensitive), fs(e.Rows),
				fs(e.ResponseMs), b(e.OK), fs(e.Error), fs(e.User), fs(e.EffectiveUser), b(e.Switch), fs(e.Client), fs(e.ClientHost), fs(e.Program), fs(e.Server), fs(e.Database),
				fs(e.SessionID), b(e.MaskedAtIngest), fs(e.SQL)})
		}
		cw.Flush()
		if len(evs) < stlExportChunk {
			break
		}
		last := evs[len(evs)-1]
		cur, _ = stlParseCursor(last.Cursor)
		p := last.ts
		prev = &p
	}
	cw.Flush()
	if a.Audit != nil {
		a.auditReq(r, AuditCatExport, "session_timeline_export", "success", "session", k.Server+"|"+k.Session, map[string]any{
			"from": stlTime(k.From), "to": stlTime(k.To), "keyed_by": k.KeyedBy, "rows": written, "total": total})
	}
}

var stlFileRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func stlFileSafe(s string) string {
	s = stlFileRe.ReplaceAllString(s, "_")
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}
