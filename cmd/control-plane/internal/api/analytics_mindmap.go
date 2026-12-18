// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// User mindmap (Dashboards > Mindmap): lets you examine, per person, a database user's sessions (when opened, when closed),
// the queries run in these sessions, which source/which database they connected to, and their violations.
//
//	GET /api/v1/analytics/mindmap/users   users active in the window (from the summary table, fast)
//	GET /api/v1/analytics/mindmap/user    a user's profile + sessions (+ sources, databases, violations)
//	GET /api/v1/analytics/mindmap/events  a user's events (filtered by session/verb/type, paged, full SQL)
//
// All three are subject to the same capability and role rules as Dashboards; the two user-based endpoints (user, events) are written to the self-audit:
// the answer to the question "who looked at which person's query history" must be auditable.

const (
	mmMaxSessions   = 200
	mmDefaultLimit  = 25
	mmMaxLimit      = 200
	mmSQLMaxChars   = 4000
	mmMaxSourceLen  = 256
	mmMaxSearchLen  = 200
	mmMaxReportedDu = 14 * 24 * time.Hour // sanity limit for the reported session duration
)

const (
	mmQueryTypes     = "request_type IN ('DB_SQL','DB_ACCESS')"
	mmViolationTypes = "request_type IN ('POLICY_VIOLATION','EXCEPTION')"
	// SESSION_DISCONNECT (2.0.101): the closing event (PostgreSQL disconnection, Azure SQL LGO, MySQL DISCONNECT) carries the reported start/end
	// of the session; mmDeriveClose computes the close from it. It does not enter the query/violation counts (mmQueryTypes/mmViolationTypes).
	mmAllTypes = "request_type IN ('DB_SQL','DB_ACCESS','SESSION_CONNECT','SESSION_DISCONNECT','EXCEPTION','POLICY_VIOLATION')"
	// Session counts outside the session list (person picker, totals from the rollup, sources, people of a database): a session is one
	// connect of an id (SQL Server reuses SPIDs, so the distinct-id count says 34 where 1,229 logins happened); the distinct-id count stays
	// the floor for sources that write no connect records. Sessions already open at the window start have no connect in it: the session
	// list (mmLivesSQL) counts them too, so the person map can be higher by at most those.
	mmRollupSessions = "greatest(uniqCombined64Merge(sess), sumIf(events, request_type = 'SESSION_CONNECT'))"
	mmRawSessions    = "greatest(uniqExact(session_id), uniqExactIf(log_id, request_type = 'SESSION_CONNECT'))"
	// The display name of the rule: the rule description, else the policy, else the start of the error text, else the type.
	mmViolationLabel = "if(rule_description != '', rule_description, if(policy_name != '', policy_name, if(error != '', substring(error, 1, 120), request_type)))"
)

// mmFailedValue: sources write failure differently (Guardium "FALSE", Filebeat/Event Hub paths "0"/"false"); the same rule as the dashboards (secFailed).
func mmFailedValue(s string) bool {
	switch strings.TrimSpace(s) {
	case "0", "FALSE", "false":
		return true
	}
	return false
}

func mmKnown(t time.Time) bool { return t.After(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) }

// ---- response shapes ----

type mmUserRow struct {
	User       string `json:"user"`
	Sessions   uint64 `json:"sessions"`
	Queries    uint64 `json:"queries"`
	Failed     uint64 `json:"failed"`
	Violations uint64 `json:"violations"`
	LastSeen   string `json:"last_seen"`
}

type mmOp struct {
	Verb  string `json:"verb"`
	Class string `json:"class"`
	N     uint64 `json:"n"`
}

type mmSession struct {
	ID string `json:"id"`
	// Key: one session = one life of the id on one server (session id, server, its connect in Unix ms; 0 = no connect seen in the window).
	// SQL Server reuses SPIDs: the id alone merges hundreds of logins (2.0.139 FB9). Events of the node are read between EventsFrom and EventsTo.
	Key          string  `json:"key"`
	EventsFrom   string  `json:"events_from"`
	EventsTo     string  `json:"events_to"`
	EventsServer string  `json:"events_server"`
	OpenedAt     string  `json:"opened_at"`
	ClosedAt     *string `json:"closed_at"`
	ClosedApprox bool    `json:"closed_approx"`
	LastActivity string  `json:"last_activity"`
	Status       string  `json:"status"` // closed | no_end
	DurationSec  int64   `json:"duration_s"`
	LoginSeen    bool    `json:"login_seen"`
	LoginFailed  bool    `json:"login_failed"`
	ClientIP     string  `json:"client_ip"`
	ClientHost   string  `json:"client_host"`
	Program      string  `json:"program"`
	Database     string  `json:"database"`
	User         string  `json:"user"` // the session's user (in the database map the sessions may belong to different people)
	ServerIP     string  `json:"server_ip"`
	Queries      uint64  `json:"queries"`
	Execs        uint64  `json:"execs"`
	Failed       uint64  `json:"failed"`
	Violations   uint64  `json:"violations"`
	MaxRisk      uint8   `json:"max_risk"`
	Ops          []mmOp  `json:"ops"`
	ReportedFrom string  `json:"reported_start,omitempty"`
	ReportedTo   string  `json:"reported_end,omitempty"`
}

// mmPerson: in the database map, a person who accesses the database.
type mmPerson struct {
	User       string `json:"user"`
	Queries    uint64 `json:"queries"`
	Sessions   uint64 `json:"sessions"`
	Failed     uint64 `json:"failed"`
	Violations uint64 `json:"violations"`
	LastSeen   string `json:"last_seen"`
}

type mmSource struct {
	IP       string `json:"ip"`
	Host     string `json:"host"`
	Program  string `json:"program"`
	Sessions uint64 `json:"sessions"`
	Queries  uint64 `json:"queries"`
}

type mmObject struct {
	Name string `json:"name"`
	N    uint64 `json:"n"`
}

type mmDatabase struct {
	Name    string     `json:"name"`
	Queries uint64     `json:"queries"`
	Objects []mmObject `json:"objects"`
}

type mmViolation struct {
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Policy string `json:"policy"`
	N      uint64 `json:"n"`
	LastAt string `json:"last_at"`
}

type mmEvent struct {
	ID         string `json:"id"`
	Time       string `json:"time"`
	Kind       string `json:"kind"` // request_type
	Verb       string `json:"verb"`
	Class      string `json:"class"`
	SQL        string `json:"sql"`
	Objects    string `json:"objects"`
	Database   string `json:"database"`
	OK         bool   `json:"ok"`
	Error      string `json:"error"`
	Risk       uint8  `json:"risk"`
	Rule       string `json:"rule"`
	Policy     string `json:"policy"`
	Severity   string `json:"severity"`
	Rows       string `json:"rows"`
	ResponseMs string `json:"response_ms"`
	ClientIP   string `json:"client_ip"`
	Program    string `json:"program"`
	Execs      uint32 `json:"execs"`
	SessionID  string `json:"session_id"`
}

// ---- session times ----

// mmDeriveClose derives the close time of the session. The session start/end values reported by the source are texts that
// specify no time zone (the device clock); their DIFFERENCE is correct independently of the time zone. Since the open moment is
// known as a real instant (the connect event or the first record, UTC), close = open + the reported duration. It cannot fall
// before the last recorded activity. If the open was taken from the first record and not from the connect event, the result is approximate.
//
// End = start (the same second): in the Guardium archive 409 thousand of 935 thousand sessions are like this; for 93% of them the activity lasts at most 2 seconds
// (short sessions closed within the same second), in the rest the activity lasts minutes (the close is after the export: unknown). The rule:
// if the session has activity (query/violation) other than the connect and the activity ended within mmSameSecondClose, the session is
// counted as closed at the last activity moment (approximate); otherwise (only a connect record, long activity) there is no close record.
func mmDeriveClose(opened, last, repStart, repEnd time.Time, haveConnect, activity bool) (closed *time.Time, approx bool) {
	if activity && mmKnown(repStart) && mmKnown(repEnd) && repEnd.Equal(repStart) && !last.Before(opened) && last.Sub(opened) <= mmSameSecondClose {
		c := last
		return &c, true
	}
	if !mmKnown(repStart) || !mmKnown(repEnd) || !repEnd.After(repStart) {
		return nil, false
	}
	dur := repEnd.Sub(repStart)
	if dur > mmMaxReportedDu {
		return nil, false
	}
	c := opened.Add(dur)
	if c.Before(last) {
		c, approx = last, true
	}
	return &c, approx || !haveConnect
}

// mmSameSecondClose: the longest activity duration for which a session reported with end equal to start will be counted as short.
const mmSameSecondClose = 2 * time.Second

func mmRFC3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// ---- input validation ----

type mmQuery struct {
	rg dashRange
	// subject: the centre of the map: "user" (person, default) or "db" (database). In the person map user is the subject, dbName is the filter; in the database
	// map database is the subject, user is the filter.
	subject  string
	database string
	user     string
	session  string
	hasSess  bool
	source   string
	dbName   string
	rule     string
	verb     string
	class    string
	kind     string
	q        string
	order    string
	limit    int
	offset   int
	// src: the raw source read; if the window extends older than the hot partition, the locked archive files of the person's activity days are also read (mmSource).
	src string
	// sessFrom/sessTo: one life of a reused session id (mmSession.EventsFrom/To); zero = the whole window.
	sessFrom, sessTo time.Time
	sessServer       string
}

func mmParse(r *http.Request, needUser bool) (mmQuery, Loc) {
	qp := r.URL.Query()
	m := mmQuery{rg: parseDashRange(r), src: "global_db_activity_logs"}
	m.user = strings.TrimSpace(qp.Get("user"))
	switch sub := strings.TrimSpace(qp.Get("subject")); sub {
	case "", "user":
		m.subject = "user"
		if needUser && (m.user == "" || len(m.user) > mmMaxSourceLen) {
			return m, L("user zorunludur (en çok 256 karakter)", "user is required (at most 256 characters)")
		}
	case "db":
		m.subject = "db"
		m.database = strings.TrimSpace(qp.Get("database"))
		if needUser && (m.database == "" || len(m.database) > mmMaxSourceLen) {
			return m, L("database zorunludur (en çok 256 karakter)", "database is required (at most 256 characters)")
		}
		if len(m.user) > mmMaxSourceLen {
			return m, L("user çok uzun", "user is too long")
		}
	default:
		return m, L("subject user|db olmalıdır", "subject must be user|db")
	}
	m.session = qp.Get("session")
	_, m.hasSess = qp["session"]
	m.source = strings.TrimSpace(qp.Get("source"))
	m.dbName = strings.TrimSpace(qp.Get("db"))
	m.rule = strings.TrimSpace(qp.Get("rule"))
	m.verb = strings.ToUpper(strings.TrimSpace(qp.Get("verb")))
	m.class = strings.ToUpper(strings.TrimSpace(qp.Get("class")))
	m.q = strings.TrimSpace(qp.Get("q"))
	for name, v := range map[string]string{"session": m.session, "source": m.source, "db": m.dbName, "rule": m.rule, "verb": m.verb, "class": m.class} {
		if len(v) > mmMaxSourceLen {
			return m, L(name+" çok uzun", name+" is too long")
		}
	}
	if len(m.q) > mmMaxSearchLen {
		return m, L("q çok uzun (en çok 200 karakter)", "q is too long (at most 200 characters)")
	}
	if f, t := strings.TrimSpace(qp.Get("session_from")), strings.TrimSpace(qp.Get("session_to")); f != "" || t != "" {
		var okF, okT bool
		m.sessFrom, okF = parseInvTime(f)
		m.sessTo, okT = parseInvTime(t)
		if !okF || !okT || m.sessTo.Before(m.sessFrom) {
			return m, L("session_from ve session_to birlikte, geçerli zamanlar olarak verilmelidir (RFC 3339)", "session_from and session_to must be given together as valid times (RFC 3339)")
		}
	}
	if _, has := qp["session_server"]; has {
		m.sessServer = strings.TrimSpace(qp.Get("session_server"))
		if len(m.sessServer) > mmMaxSourceLen {
			return m, L("session_server çok uzun", "session_server is too long")
		}
	}
	switch k := strings.TrimSpace(qp.Get("kind")); k {
	case "", "query":
		m.kind = "query"
	case "violation", "connect", "all":
		m.kind = k
	default:
		return m, L("kind query|violation|connect|all olmalıdır", "kind must be query|violation|connect|all")
	}
	switch o := strings.TrimSpace(qp.Get("order")); o {
	case "", "asc":
		m.order = "ASC"
	case "desc":
		m.order = "DESC"
	default:
		return m, L("order asc|desc olmalıdır", "order must be asc|desc")
	}
	m.limit = mmDefaultLimit
	if n, err := strconv.Atoi(qp.Get("limit")); err == nil && n > 0 {
		m.limit = n
	}
	if m.limit > mmMaxLimit {
		m.limit = mmMaxLimit
	}
	if n, err := strconv.Atoi(qp.Get("offset")); err == nil && n > 0 {
		m.offset = n
	}
	return m, Loc{}
}

// where builds the raw table condition by user, window and optional filters (the type condition is added by the caller).
func (m mmQuery) where(types string) (string, []any) {
	var w string
	var args []any
	if m.subject == "db" {
		w, args = "db_name = ? AND "+m.rg.tw("sql_timestamp")+" AND "+types, []any{m.database}
		if m.user != "" {
			w += " AND db_user = ?"
			args = append(args, m.user)
		}
	} else {
		w, args = "db_user = ? AND "+m.rg.tw("sql_timestamp")+" AND "+types, []any{m.user}
		if m.dbName != "" {
			w += " AND db_name = ?"
			args = append(args, m.dbName)
		}
	}
	if m.source != "" {
		w += " AND client_ip = ?"
		args = append(args, m.source)
	}
	return w, args
}

// subjectName: the name at the centre of the map (a person or a database).
func (m mmQuery) subjectName() string {
	if m.subject == "db" {
		return m.database
	}
	return m.user
}

// mmSource: the numbers in the person list come from the hourly summary (archive days included); the detail must see the same days (2.0.81: in "All time"
// the list showed 659 sessions while the detail had only 1 session in the hot partition). The subject's activity days in the window are read from the summary and
// the raw read is done only for these days; the locked archive files of days older than the hot partition are also included.
//
// On busy accounts reading all the archive days times out (lab: @INDEX "All time" > 30 s). So the detail is limited, starting from the newest days,
// to the days (at most mmDetailMaxDays) that contain at least need sessions; then since becomes the first of these days (zero: no limit) and
// the totals are given from the summary. If the days read are in the hot partition, the archive is not read.
func (a *Assurance) mmSource(ctx context.Context, m mmQuery, need int) (src string, since time.Time) {
	gm := a.GM
	if gm == nil || gm.ColdSource == nil || m.subjectName() == "" {
		return "global_db_activity_logs", time.Time{}
	}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT toDate(hour) AS d, uniqCombined64Merge(sess) FROM dash_facts_hourly
		WHERE `+m.subjectCol()+` = ? AND `+m.rg.fw()+` AND request_type NOT LIKE 'GUARDIUM_%' GROUP BY d ORDER BY d DESC`, m.subjectName())
	if err != nil {
		return "global_db_activity_logs", time.Time{}
	}
	type day struct {
		d time.Time
		n uint64
	}
	var all []day
	for rows.Next() {
		var x day
		if rows.Scan(&x.d, &x.n) == nil {
			all = append(all, x)
		}
	}
	rows.Close()
	if len(all) == 0 {
		return "global_db_activity_logs", time.Time{}
	}
	pick := all
	var cum uint64
	for i, x := range all {
		cum += x.n
		if (need > 0 && cum >= uint64(need)) || i+1 >= mmDetailMaxDays {
			pick = all[:i+1]
			break
		}
	}
	days := map[string]bool{}
	for _, x := range pick {
		days[x.d.UTC().Format("20060102")] = true
	}
	from := m.rg.From
	if len(pick) < len(all) {
		since = pick[len(pick)-1].d.UTC()
		if since.After(from) {
			from = since
		}
	}
	pctx := context.WithValue(ctx, coldDaysKey{}, &coldPrune{coldDays: days, hotCond: dayRangesCond(days), hotDays: days})
	if sub, ok := gm.ColdSource(pctx, from, m.rg.To); ok {
		return "(" + sub + ") AS global_db_activity_logs", since
	}
	// All the days to be read are in the hot partition: the archive is not read; the limit is still applied (scanning the whole window on a busy account is also slow).
	return "global_db_activity_logs", since
}

// mmDefaultSessions: the default number of sessions in the detail (the UI asks for 60).
const mmDefaultSessions = 60

// mmDetailMaxDays: the maximum number of activity days the detail is read from (limits the archive read on busy accounts).
const mmDetailMaxDays = 60

// subjectCol: the subject's column in the summary/raw table.
func (m mmQuery) subjectCol() string {
	if m.subject == "db" {
		return "db_name"
	}
	return "db_user"
}

func (a *Assurance) mmAudit(r *http.Request, m mmQuery, what string) {
	if a == nil || a.Audit == nil {
		return
	}
	target, filterDB := "db_user", m.dbName
	if m.subject == "db" {
		target, filterDB = "db_name", m.database
	}
	a.auditReq(r, AuditCatAccess, "mindmap_view_"+what, "success", target, m.subjectName(), map[string]any{
		"window": m.rg.Key, "from": mmRFC3339(m.rg.From), "to": mmRFC3339(m.rg.To), "session": m.session, "kind": m.kind,
		"verb": m.verb, "source": m.source, "database": filterDB, "user": m.user, "subject": m.subject, "has_search": m.q != "",
	})
}

// ---- GET /api/v1/analytics/mindmap/users ----

func (a *Assurance) MindmapUsersHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	m, bad := mmParse(r, false)
	if bad.TR != "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, bad)
		return
	}
	limit := 40
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 && n <= 200 {
		limit = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	gm := a.GM
	if err := gm.ensureDashTables(ctx); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("özet tabloları hazırlanamadı: ", "summary tables could not be prepared: ", err))
		return
	}
	// Database map: the list is by database name (from the same summary table).
	col := "db_user"
	if m.subject == "db" {
		col = "db_name"
	}
	where := m.rg.fw() + " AND request_type NOT LIKE 'GUARDIUM_%' AND " + col + " != ''"
	var args []any
	if m.q != "" {
		where += " AND positionCaseInsensitiveUTF8(" + col + ", ?) > 0"
		args = append(args, m.q)
	}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT `+col+`,
			sumIf(events + folded, request_type IN ('DB_SQL','DB_ACCESS')) AS queries,
			`+mmRollupSessions+` AS sessions,
			sumIf(events + folded, `+secFailed+` AND request_type IN ('DB_SQL','DB_ACCESS')) AS failed,
			sumIf(events, request_type IN ('POLICY_VIOLATION','EXCEPTION','`+dashLoginFailedType+`')) AS violations,
			max(hour) AS last_hour
		FROM dash_facts_hourly WHERE `+where+fmt.Sprintf(` GROUP BY `+col+` ORDER BY queries DESC, `+col+` LIMIT %d`, limit), args...)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kullanıcılar alınamadı: ", "users could not be retrieved: ", err))
		return
	}
	defer rows.Close()
	users := []mmUserRow{}
	for rows.Next() {
		var u mmUserRow
		var last time.Time
		if err := rows.Scan(&u.User, &u.Queries, &u.Sessions, &u.Failed, &u.Violations, &last); err == nil {
			u.LastSeen = mmRFC3339(last)
			users = append(users, u)
		}
	}
	st := currentDashStatus()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"users": users, "subject": m.subject, "from": mmRFC3339(m.rg.From), "to": mmRFC3339(m.rg.To), "window_hours": m.rg.Hours, "display_zone": db.DisplayZone(),
		"rollup": map[string]any{"ready": st.Ready, "as_of": time.UnixMilli(st.Watermark).UTC().Format(time.RFC3339), "error": st.Err},
	})
}

// ---- GET /api/v1/analytics/mindmap/user ----

func (a *Assurance) MindmapUserHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	m, bad := mmParse(r, true)
	if bad.TR != "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, bad)
		return
	}
	limit := mmDefaultSessions
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = n
	}
	if limit > mmMaxSessions {
		limit = mmMaxSessions
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	conn := a.GM.Repo.Conn
	const settings = " SETTINGS max_execution_time = 30"
	var since time.Time
	m.src, since = a.mmSource(ctx, m, limit)
	full := m // totals are for the whole window (from the summary); if the raw read was limited, the detail is after since
	if !since.IsZero() && since.After(m.rg.From) {
		m.rg.From = since
	}

	where, args := m.where(mmAllTypes)

	// 1) profil: toplamlar
	prof := struct {
		Sessions, Queries, Execs, Failed, Violations, FailedLogins uint64
		First, Last                                                time.Time
		MaxRisk                                                    uint8
	}{}
	if !since.IsZero() {
		// If the detail is limited, the totals are from the same summary as the person list (the whole window; the raw read times out on busy accounts).
		fwhere := full.subjectCol() + " = ? AND " + full.rg.fw() + " AND request_type NOT LIKE 'GUARDIUM_%'"
		fargs := []any{full.subjectName()}
		if err := conn.QueryRow(ctx, `SELECT `+mmRollupSessions+`, sumIf(events + folded, request_type IN ('DB_SQL','DB_ACCESS')),
				sumIf(events + folded, `+secFailed+` AND request_type IN ('DB_SQL','DB_ACCESS')), sumIf(events, request_type IN ('POLICY_VIOLATION','EXCEPTION')),
				sumIf(events, request_type = '`+dashLoginFailedType+`'), min(hour), max(hour) + INTERVAL 1 HOUR - INTERVAL 1 SECOND
			FROM dash_facts_hourly WHERE `+fwhere, fargs...).Scan(&prof.Sessions, &prof.Queries, &prof.Failed, &prof.Violations, &prof.FailedLogins,
			&prof.First, &prof.Last); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kullanıcı özeti alınamadı: ", "user summary could not be retrieved: ", err))
			return
		}
		prof.Execs = prof.Queries
		_ = conn.QueryRow(ctx, `SELECT max(risk_score) FROM `+m.src+` WHERE `+where+settings, args...).Scan(&prof.MaxRisk)
	} else if err := conn.QueryRow(ctx, `SELECT uniqExact(session_id), uniqExactIf(log_id, `+mmQueryTypes+`), sumIf(event_count, `+mmQueryTypes+`),
			uniqExactIf(log_id, `+mmQueryTypes+` AND `+secFailed+`), uniqExactIf(log_id, `+mmViolationTypes+`),
			`+loginFailedAgg()+`, min(sql_timestamp), max(sql_timestamp), max(risk_score)
		FROM `+m.src+` WHERE `+where+settings, args...).Scan(&prof.Sessions, &prof.Queries, &prof.Execs, &prof.Failed, &prof.Violations,
		&prof.FailedLogins, &prof.First, &prof.Last, &prof.MaxRisk); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("kullanıcı özeti alınamadı: ", "user summary could not be retrieved: ", err))
		return
	}

	// 2) sessions (newest first)
	sessions, lives, err := a.mmSessions(ctx, m, where, args, limit)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("oturumlar alınamadı: ", "sessions could not be retrieved: ", err))
		return
	}

	// 3) kaynaklar
	sources := []mmSource{}
	if rows, err := conn.Query(ctx, `SELECT `+db.ClientKeySQL("client_ip")+` AS cip, topKIf(1)(client_hostname, client_hostname != '')[1], topKIf(1)(program, program != '')[1],
			`+mmRawSessions+`, uniqExactIf(log_id, `+mmQueryTypes+`) AS q
		FROM `+m.src+` WHERE `+where+` AND client_ip != '' GROUP BY cip ORDER BY q DESC, cip LIMIT 10`+settings, args...); err == nil {
		for rows.Next() {
			var s mmSource
			if rows.Scan(&s.IP, &s.Host, &s.Program, &s.Sessions, &s.Queries) == nil {
				sources = append(sources, s)
			}
		}
		rows.Close()
	}

	// 4) databases and most used objects (in the database map a single database, more objects)
	objLimit := 6
	if m.subject == "db" {
		objLimit = 15
	}
	databases := []mmDatabase{}
	if rows, err := conn.Query(ctx, `SELECT db_name, uniqExactIf(log_id, `+mmQueryTypes+`) AS q
		FROM `+m.src+` WHERE `+where+` AND db_name != '' GROUP BY db_name ORDER BY q DESC, db_name LIMIT 8`+settings, args...); err == nil {
		var names []string
		for rows.Next() {
			var d mmDatabase
			if rows.Scan(&d.Name, &d.Queries) == nil {
				d.Objects = []mmObject{}
				databases = append(databases, d)
				names = append(names, d.Name)
			}
		}
		rows.Close()
		if len(names) > 0 {
			objArgs := append(append([]any{}, args...), names)
			if orows, err := conn.Query(ctx, `SELECT db_name, obj, count() AS n FROM (SELECT db_name, arrayJoin(`+objectsListExpr+`) AS obj
					FROM `+m.src+` WHERE `+where+` AND `+mmQueryTypes+` AND db_name IN (?))
				GROUP BY db_name, obj ORDER BY n DESC, obj LIMIT `+strconv.Itoa(objLimit)+` BY db_name`+settings, objArgs...); err == nil {
				byDB := map[string]*mmDatabase{}
				for i := range databases {
					byDB[databases[i].Name] = &databases[i]
				}
				for orows.Next() {
					var dbn, obj string
					var n uint64
					if orows.Scan(&dbn, &obj, &n) == nil {
						if d := byDB[dbn]; d != nil {
							d.Objects = append(d.Objects, mmObject{Name: obj, N: n})
						}
					}
				}
				orows.Close()
			}
		}
	}

	// 4b) database map: the people who access this database
	people := []mmPerson{}
	if m.subject == "db" {
		if rows, err := conn.Query(ctx, `SELECT db_user, uniqExactIf(log_id, `+mmQueryTypes+`) AS q, `+mmRawSessions+`, uniqExactIf(log_id, `+mmQueryTypes+` AND `+secFailed+`),
				uniqExactIf(log_id, `+mmViolationTypes+`), max(sql_timestamp)
			FROM `+m.src+` WHERE `+where+` GROUP BY db_user ORDER BY q DESC, db_user LIMIT 15`+settings, args...); err == nil {
			for rows.Next() {
				var p mmPerson
				var last time.Time
				if rows.Scan(&p.User, &p.Queries, &p.Sessions, &p.Failed, &p.Violations, &last) == nil {
					p.LastSeen = mmRFC3339(last)
					people = append(people, p)
				}
			}
			rows.Close()
		}
	}

	// 5) ihlaller ve istisnalar
	violations := []mmViolation{}
	vwhere, vargs := m.where(mmViolationTypes)
	if rows, err := conn.Query(ctx, `SELECT request_type, `+mmViolationLabel+` AS label, topKIf(1)(policy_name, policy_name != '')[1], uniqExact(log_id) AS n, max(sql_timestamp)
		FROM `+m.src+` WHERE `+vwhere+` GROUP BY request_type, label ORDER BY n DESC, label LIMIT 12`+settings, vargs...); err == nil {
		for rows.Next() {
			var v mmViolation
			var last time.Time
			if rows.Scan(&v.Kind, &v.Label, &v.Policy, &v.N, &last) == nil {
				v.LastAt = mmRFC3339(last)
				violations = append(violations, v)
			}
		}
		rows.Close()
	}

	a.mmAudit(r, m, "user")
	detailSince := "" // the detail (sessions, sources, tables, violation rules) is after this moment; the totals are the whole window
	if !since.IsZero() {
		detailSince = mmRFC3339(since)
	}
	userFilter := "" // the person filter is only in the database map (in the person map the person is the subject)
	if m.subject == "db" {
		userFilter = m.user
	}
	// A session is one life of an id on a server (mmLivesSQL); the distinct-id count is a floor when the detail covers only the latest days.
	sessTotal := max(lives, prof.Sessions)
	profile := map[string]any{
		"sessions": sessTotal, "queries": prof.Queries, "execs": prof.Execs, "failed": prof.Failed, "violations": prof.Violations,
		"failed_logins": prof.FailedLogins, "max_risk": prof.MaxRisk,
	}
	if mmKnown(prof.First) {
		profile["first_seen"], profile["last_seen"] = mmRFC3339(prof.First), mmRFC3339(prof.Last)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"user": m.subjectName(), "subject": m.subject, "from": mmRFC3339(m.rg.From), "to": mmRFC3339(m.rg.To), "window_hours": m.rg.Hours, "display_zone": db.DisplayZone(),
		"profile": profile, "sessions": sessions, "sessions_total": sessTotal, "sessions_truncated": uint64(len(sessions)) < sessTotal,
		"detail_since": detailSince,
		"sources":      sources, "databases": databases, "people": people, "violations": violations,
		"filters": map[string]string{"source": m.source, "db": m.dbName, "user": userFilter},
	})
}

// mmSessions fetches the user's sessions and the verb distribution in each session.
func (a *Assurance) mmSessions(ctx context.Context, m mmQuery, where string, args []any, limit int) ([]mmSession, uint64, error) {
	conn := a.GM.Repo.Conn
	const settings = " SETTINGS max_execution_time = 30"
	rows, err := conn.Query(ctx, `SELECT session_id, srv, life, min(sql_timestamp) AS first_ts, max(sql_timestamp) AS last_ts,
			minIf(sql_timestamp, request_type = 'SESSION_CONNECT') AS connect_ts, countIf(request_type = 'SESSION_CONNECT') AS connects,
			maxIf(sql_timestamp, request_type = 'SESSION_DISCONNECT') AS disc_ts, countIf(request_type = 'SESSION_DISCONNECT') AS discs,
			countIf(`+loginFailedRow+`) AS failed_connects,
			uniqExactIf(log_id, `+mmQueryTypes+`) AS queries, sumIf(event_count, `+mmQueryTypes+`) AS execs,
			uniqExactIf(log_id, `+mmQueryTypes+` AND `+secFailed+`) AS failed_queries, uniqExactIf(log_id, `+mmViolationTypes+`) AS violations,
			max(risk_score) AS max_risk,
			minIf(ifNull(parseDateTimeBestEffortOrNull(session_start), toDateTime(0)), session_start != '') AS rs_start,
			maxIf(ifNull(parseDateTimeBestEffortOrNull(session_end), toDateTime(0)), session_end != '') AS rs_end,
			topKIf(1)(`+db.ClientKeySQL("client_ip")+`, client_ip != '')[1], topKIf(1)(client_hostname, client_hostname != '')[1], topKIf(1)(program, program != '')[1],
			topKIf(1)(db_name, db_name != '')[1], topKIf(1)(if(server_ip != '', server_ip, server_hostname), server_ip != '' OR server_hostname NOT IN ('', 'N/A'))[1], topKIf(1)(db_user, db_user != '')[1],
			count() OVER () AS total
		FROM (`+mmLivesSQL(m.src, where, "")+`)`+fmt.Sprintf(` GROUP BY session_id, srv, life ORDER BY first_ts DESC, session_id, srv LIMIT %d`, limit)+settings, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []mmSession{}
	var ids []string
	var total uint64
	for rows.Next() {
		var s mmSession
		var srv string
		var life int64
		var first, last, connect, disc, repStart, repEnd time.Time
		var connects, discs, failedConnects uint64
		if err := rows.Scan(&s.ID, &srv, &life, &first, &last, &connect, &connects, &disc, &discs, &failedConnects, &s.Queries, &s.Execs, &s.Failed, &s.Violations, &s.MaxRisk,
			&repStart, &repEnd, &s.ClientIP, &s.ClientHost, &s.Program, &s.Database, &s.ServerIP, &s.User, &total); err != nil {
			return nil, 0, err
		}
		s.Key = fmt.Sprintf("%s|%s|%d", s.ID, srv, life)
		s.EventsServer = srv
		s.EventsFrom, s.EventsTo = first.UTC().Format(mmMsLayout), last.UTC().Format(mmMsLayout)
		opened := first.UTC()
		s.LoginSeen = connects > 0 && mmKnown(connect)
		if s.LoginSeen {
			opened = connect.UTC()
		}
		s.LoginFailed = failedConnects > 0
		s.OpenedAt = mmRFC3339(opened)
		lastUTC := last.UTC()
		s.LastActivity = mmRFC3339(lastUTC)
		s.Status = "no_end"
		if discs > 0 && mmKnown(disc) && !disc.UTC().Before(opened) {
			// The life's own disconnect record: the exact close.
			cs := mmRFC3339(disc.UTC())
			s.ClosedAt, s.Status = &cs, "closed"
			s.DurationSec = int64(disc.UTC().Sub(opened).Seconds())
		} else if c, approx := mmDeriveClose(opened, lastUTC, repStart, repEnd, s.LoginSeen, s.Queries+s.Violations > 0); c != nil {
			cs := mmRFC3339(*c)
			s.ClosedAt, s.ClosedApprox, s.Status = &cs, approx, "closed"
			s.DurationSec = int64(c.Sub(opened).Seconds())
		} else if lastUTC.After(opened) {
			s.DurationSec = int64(lastUTC.Sub(opened).Seconds())
		}
		if mmKnown(repStart) {
			s.ReportedFrom = repStart.UTC().Format("2006-01-02 15:04:05")
		}
		if mmKnown(repEnd) {
			s.ReportedTo = repEnd.UTC().Format("2006-01-02 15:04:05")
		}
		s.Ops = []mmOp{}
		out = append(out, s)
		ids = append(ids, s.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(ids) == 0 {
		return out, total, nil
	}

	// verb distribution (at most 8 verbs per session). The lifetime number is computed from the same rows in the same partition (same id, same server): the id
	// filter does not change the partition's rows.
	opArgs := append(append([]any{}, args...), ids)
	orows, err := conn.Query(ctx, `SELECT session_id, srv, life, v, `+opClassExpr("v")+` AS cls, n FROM (
			SELECT session_id, srv, life, v, uniqExact(log_id) AS n FROM (`+mmLivesSQL(m.src, where+" AND session_id IN (?)", ", "+opVerbExprNow()+" AS v")+`)
			WHERE `+mmQueryTypes+` GROUP BY session_id, srv, life, v)
		ORDER BY session_id, srv, life, n DESC, v`+settings, opArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer orows.Close()
	idx := map[string]int{}
	for i := range out {
		idx[out[i].Key] = i
	}
	for orows.Next() {
		var sid, srv, verb, class string
		var life int64
		var n uint64
		if orows.Scan(&sid, &srv, &life, &verb, &class, &n) != nil {
			continue
		}
		if i, ok := idx[fmt.Sprintf("%s|%s|%d", sid, srv, life)]; ok && len(out[i].Ops) < 8 {
			out[i].Ops = append(out[i].Ops, mmOp{Verb: verb, Class: class, N: n})
		}
	}
	return out, total, orows.Err()
}

const mmMsLayout = "2006-01-02T15:04:05.000Z07:00"

// mmLivesSQL: the rows of the map with the life they belong to. A life is one connect..disconnect of a session id on one server: the Unix ms of
// the latest SESSION_CONNECT at or before the row (0 = before the first connect in the window). At the same millisecond a disconnect sorts
// before a connect (the previous session ends where the next one starts) and other events after it. One window pass over the map's own rows;
// no per-row subquery on the big table.
func mmLivesSQL(src, where, extra string) string {
	return `SELECT session_id, sql_timestamp, request_type, log_id, event_count, succeeded, error, risk_score, session_start, session_end,
			client_ip, client_hostname, program, db_name, server_ip, server_hostname, db_user` + extra + `,
			if(server_ip != '', server_ip, server_hostname) AS srv,
			max(if(request_type = 'SESSION_CONNECT', toUnixTimestamp64Milli(sql_timestamp), toInt64(0))) OVER (PARTITION BY session_id, srv
				ORDER BY sql_timestamp, multiIf(request_type = 'SESSION_DISCONNECT', 0, request_type = 'SESSION_CONNECT', 1, 2) ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW) AS life
		FROM ` + src + ` WHERE ` + where
}

// ---- GET /api/v1/analytics/mindmap/events ----

func (a *Assurance) MindmapEventsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	m, bad := mmParse(r, true)
	if bad.TR != "" {
		writeJSONErrorLoc(w, http.StatusBadRequest, bad)
		return
	}
	var types string
	switch m.kind {
	case "violation":
		types = mmViolationTypes
	case "connect":
		types = "request_type = 'SESSION_CONNECT'"
	case "all":
		types = mmAllTypes
	default:
		types = mmQueryTypes
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	conn := a.GM.Repo.Conn
	const settings = " SETTINGS max_execution_time = 30"
	// The same days as the detail (mmSource): the session and rule lists come from the sessions in the detail.
	var since time.Time
	m.src, since = a.mmSource(ctx, m, mmDefaultSessions)
	if !since.IsZero() && since.After(m.rg.From) {
		m.rg.From = since
	}
	where, args := m.where(types)
	if m.hasSess {
		where += " AND session_id = ?"
		args = append(args, m.session)
	}
	if !m.sessFrom.IsZero() {
		where += " AND sql_timestamp >= toDateTime64(?, 3, 'UTC') AND sql_timestamp <= toDateTime64(?, 3, 'UTC')"
		args = append(args, m.sessFrom.UTC().Format("2006-01-02 15:04:05.000"), m.sessTo.UTC().Format("2006-01-02 15:04:05.000"))
	}
	if !m.sessFrom.IsZero() && m.sessServer != "" {
		where += " AND if(server_ip != '', server_ip, server_hostname) = ?"
		args = append(args, m.sessServer)
	}
	if m.rule != "" {
		where += " AND " + mmViolationLabel + " = ?"
		args = append(args, m.rule)
	}
	if m.verb != "" {
		where += " AND " + opVerbExprNow() + " = ?"
		args = append(args, m.verb)
	}
	if m.class != "" {
		where += " AND " + opClassOf(opClassesNow(), opVerbExprNow()) + " = ?"
		args = append(args, m.class)
	}
	if m.q != "" {
		where += " AND positionCaseInsensitiveUTF8(sql_query, ?) > 0"
		args = append(args, m.q)
	}

	var total uint64
	if err := conn.QueryRow(ctx, `SELECT uniqExact(log_id) FROM `+m.src+` WHERE `+where+settings, args...).Scan(&total); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olay sayısı alınamadı: ", "event count could not be retrieved: ", err))
		return
	}
	rows, err := conn.Query(ctx, `SELECT toString(log_id), sql_timestamp, request_type, `+opVerbExprNow()+` AS v, `+opClassExpr("v")+` AS cls,
			substring(sql_query, 1, `+strconv.Itoa(mmSQLMaxChars)+`), objects, db_name, succeeded, substring(error, 1, 500), risk_score, rule_description, policy_name,
			severity, records_affected, response_time, client_ip, program, event_count, session_id
		FROM `+m.src+` WHERE `+where+` ORDER BY sql_timestamp `+m.order+`, log_id LIMIT 1 BY log_id`+
		fmt.Sprintf(` LIMIT %d OFFSET %d`, m.limit, m.offset)+settings, args...)
	if err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olaylar alınamadı: ", "events could not be retrieved: ", err))
		return
	}
	defer rows.Close()
	events := []mmEvent{}
	for rows.Next() {
		var e mmEvent
		var ts time.Time
		var succeeded string
		if err := rows.Scan(&e.ID, &ts, &e.Kind, &e.Verb, &e.Class, &e.SQL, &e.Objects, &e.Database, &succeeded, &e.Error, &e.Risk, &e.Rule, &e.Policy,
			&e.Severity, &e.Rows, &e.ResponseMs, &e.ClientIP, &e.Program, &e.Execs, &e.SessionID); err != nil {
			writeJSONErrorLoc(w, http.StatusInternalServerError, locPrefix("olay okunamadı: ", "event could not be read: ", err))
			return
		}
		e.Time = ts.UTC().Format(time.RFC3339Nano)
		e.OK = !mmFailedValue(succeeded)
		events = append(events, e)
	}
	a.mmAudit(r, m, "events")
	_ = json.NewEncoder(w).Encode(map[string]any{"total": total, "limit": m.limit, "offset": m.offset, "events": events, "display_zone": db.DisplayZone()})
}
