// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
)

func TestMindmapRejectsBadInputBeforeTouchingTheDatabase(t *testing.T) {
	a := &Assurance{GM: &GuardiumManager{}} // no ClickHouse: validation must answer first
	long := strings.Repeat("x", 300)
	cases := []struct {
		name, path string
		h          func(http.ResponseWriter, *http.Request)
	}{
		{"user is required", "/api/v1/analytics/mindmap/user", a.MindmapUserHandler},
		{"user too long", "/api/v1/analytics/mindmap/user?user=" + long, a.MindmapUserHandler},
		{"events need a user", "/api/v1/analytics/mindmap/events?kind=query", a.MindmapEventsHandler},
		{"unknown kind", "/api/v1/analytics/mindmap/events?user=ali&kind=bogus", a.MindmapEventsHandler},
		{"unknown order", "/api/v1/analytics/mindmap/events?user=ali&order=sideways", a.MindmapEventsHandler},
		{"search too long", "/api/v1/analytics/mindmap/events?user=ali&q=" + long, a.MindmapEventsHandler},
		{"session too long", "/api/v1/analytics/mindmap/events?user=ali&session=" + long, a.MindmapEventsHandler},
		{"users search too long", "/api/v1/analytics/mindmap/users?q=" + long, a.MindmapUsersHandler},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		c.h(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", c.name, rec.Code, rec.Body.String())
		}
	}
}

// mmEpoch is the zero time ClickHouse returns for an empty DateTime ("unknown"); mmKnown must reject it.
var mmEpoch = time.Unix(0, 0).UTC()

// The reported session start/end are text in the source's own (unknown) time zone: only their DIFFERENCE is trustworthy.
func TestMindmapDeriveClose(t *testing.T) {
	at := func(s string) time.Time {
		tm, err := time.Parse("2006-01-02 15:04:05", s)
		if err != nil {
			t.Fatal(err)
		}
		return tm.UTC()
	}
	// connect event seen: exact. The source's clock says 13:00 -> 13:05:30 (UTC+3 appliance); the real connect was 10:00:00 UTC.
	c, approx := mmDeriveClose(at("2026-10-01 10:00:00"), at("2026-10-01 10:04:00"), at("2026-10-01 13:00:00"), at("2026-10-01 13:05:30"), true, true)
	if c == nil || !c.Equal(at("2026-10-01 10:05:30")) || approx {
		t.Fatalf("close = %v approx=%v, want 10:05:30 exact", c, approx)
	}
	// no connect event: the opening time is the first logged event, so the result is flagged approximate
	c, approx = mmDeriveClose(at("2026-10-01 10:00:20"), at("2026-10-01 10:04:00"), at("2026-10-01 13:00:00"), at("2026-10-01 13:05:30"), false, true)
	if c == nil || !approx || !c.Equal(at("2026-10-01 10:05:50")) {
		t.Fatalf("close = %v approx=%v, want 10:05:50 approximate", c, approx)
	}
	// a session cannot have ended before its last recorded activity
	c, approx = mmDeriveClose(at("2026-10-01 10:00:00"), at("2026-10-01 10:09:00"), at("2026-10-01 13:00:00"), at("2026-10-01 13:05:30"), true, true)
	if c == nil || !c.Equal(at("2026-10-01 10:09:00")) || !approx {
		t.Fatalf("close = %v approx=%v, want the last activity, approximate", c, approx)
	}
	// end == start and the activity fits in the same second(s): a short session, closed at its last activity (approximate)
	c, approx = mmDeriveClose(at("2026-10-01 10:00:00"), at("2026-10-01 10:00:01"), at("2026-10-01 13:00:00"), at("2026-10-01 13:00:00"), false, true)
	if c == nil || !approx || !c.Equal(at("2026-10-01 10:00:01")) {
		t.Fatalf("same-second session: close = %v approx=%v, want 10:00:01 approximate", c, approx)
	}
	// nothing usable: no end, end == start with longer activity (a bare connect event), implausible length, epoch values
	for name, rep := range map[string][2]time.Time{
		"no end":        {at("2026-10-01 13:00:00"), {}},
		"end == start":  {at("2026-10-01 13:00:00"), at("2026-10-01 13:00:00")},
		"end < start":   {at("2026-10-01 13:00:00"), at("2026-10-01 12:00:00")},
		"month long":    {at("2026-10-01 13:00:00"), at("2026-11-15 13:00:00")},
		"epoch start":   {mmEpoch, at("2026-10-01 13:00:00")},
		"epoch both":    {mmEpoch, mmEpoch},
		"year 1970 end": {at("2026-10-01 13:00:00"), mmEpoch},
	} {
		if c, _ := mmDeriveClose(at("2026-10-01 10:00:00"), at("2026-10-01 10:01:00"), rep[0], rep[1], true, true); c != nil {
			t.Errorf("%s: a close time %v was invented", name, c)
		}
	}
}

type mmFixture struct {
	a *Assurance
}

func newMindmapFixture(t *testing.T) *mmFixture {
	t.Helper()
	gm, conn := testGM(t)
	// connect events and their naive session times as a collector in UTC+3 reports them
	const start = "2026-10-01 13:00:00"
	insertEvents(t, conn, []testEvent{
		// session A: login at 10:00:00Z, three statements, one failure, one policy violation; the source says it ended 5m30s after it began
		{ts: "2026-10-01 10:00:00", reqType: "SESSION_CONNECT", user: "ali", ip: "10.0.0.5", sessionID: "sA", sessionStart: start, sessionEnd: start, program: "SSMS", clientHost: "ws-ali", db: "crm"},
		{ts: "2026-10-01 10:00:30", user: "ali", ip: "10.0.0.5", verb: "SELECT", sql: "SELECT * FROM customers WHERE id = 1", objects: "customers", db: "crm", sessionID: "sA", sessionStart: start, sessionEnd: "2026-10-01 13:05:30", program: "SSMS", clientHost: "ws-ali", responseTime: "12", recordsAffected: "1"},
		{ts: "2026-10-01 10:01:00", user: "ali", ip: "10.0.0.5", verb: "UPDATE", sql: "UPDATE customers SET tier = 'gold'", objects: "customers", db: "crm", sessionID: "sA", sessionStart: start, sessionEnd: "2026-10-01 13:05:30", program: "SSMS", risk: 80},
		{ts: "2026-10-01 10:01:30", reqType: "POLICY_VIOLATION", user: "ali", ip: "10.0.0.5", sql: "UPDATE customers SET tier = 'gold'", db: "crm", sessionID: "sA", rule: "Mass update", policy: "no-mass-dml", severity: "HIGH", sessionStart: start, sessionEnd: "2026-10-01 13:05:30"},
		{ts: "2026-10-01 10:02:10", user: "ali", ip: "10.0.0.5", verb: "SELECT", sql: "SELECT * FROM salaries", objects: "salaries", db: "hr", succeeded: "FALSE", errText: "permission denied", sessionID: "sA", sessionStart: start, sessionEnd: "2026-10-01 13:05:30", program: "SSMS"},
		// session B: a failed login only
		{ts: "2026-10-01 11:00:00", reqType: "SESSION_CONNECT", user: "ali", ip: "10.0.0.9", succeeded: "FALSE", sessionID: "sB", sessionStart: "2026-10-01 14:00:00", sessionEnd: "2026-10-01 14:00:00", program: "psql"},
		// session C: no login event, no reported end
		{ts: "2026-10-01 12:00:00", user: "ali", ip: "10.0.0.7", verb: "DELETE", sql: "DELETE FROM logs WHERE ts < '2020-01-01'", objects: "logs", db: "ops", sessionID: "sC", sessionStart: "2026-10-01 15:00:00", program: "dbeaver"},
		{ts: "2026-10-01 12:00:20", user: "ali", ip: "10.0.0.7", verb: "select", sql: "select count(*) from logs", objects: "logs", db: "ops", sessionID: "sC", sessionStart: "2026-10-01 15:00:00", program: "dbeaver"},
		// session D: no login event but the source reported an end -> closed, approximate
		{ts: "2026-10-01 13:00:10", user: "ali", ip: "10.0.0.5", verb: "SELECT", sql: "SELECT 1", db: "crm", sessionID: "sD", sessionStart: "2026-10-01 16:00:00", sessionEnd: "2026-10-01 16:02:00"},
		// somebody else: must never show up in ali's tree
		{ts: "2026-10-01 10:00:40", user: "veli", ip: "10.0.0.6", verb: "SELECT", sql: "SELECT secret FROM vault", objects: "vault", db: "sec", sessionID: "sV", sessionStart: start, sessionEnd: "2026-10-01 13:01:00"},
		// a person whose second statement carries no session information at all
		{ts: "2026-10-01 14:00:00", user: "zed", ip: "10.0.0.8", verb: "SELECT", sql: "SELECT 'with session'", db: "crm", sessionID: "sZ", sessionStart: "2026-10-01 17:00:00", sessionEnd: "2026-10-01 17:01:00"},
		{ts: "2026-10-01 14:05:00", user: "zed", ip: "10.0.0.8", verb: "SELECT", sql: "SELECT 'no session id'", db: "crm", sessionID: "-"},
		// the same user outside the window
		{ts: "2026-09-01 10:00:00", user: "ali", ip: "10.0.0.5", verb: "SELECT", sql: "SELECT 'old'", db: "crm", sessionID: "sOld"},
	})
	if err := gm.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: gm}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	return &mmFixture{a: a}
}

const mmWindow = "from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z"

func (f *mmFixture) get(t *testing.T, h func(http.ResponseWriter, *http.Request), path string, out any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("GET %s: %v\n%s", path, err, rec.Body.String())
	}
}

func TestMindmapUsersComeFromTheRollup(t *testing.T) {
	f := newMindmapFixture(t)
	var res struct {
		Users []mmUserRow `json:"users"`
		Zone  string      `json:"display_zone"`
	}
	f.get(t, f.a.MindmapUsersHandler, "/api/v1/analytics/mindmap/users?"+mmWindow, &res)
	byUser := map[string]mmUserRow{}
	for _, u := range res.Users {
		byUser[u.User] = u
	}
	ali, veli := byUser["ali"], byUser["veli"]
	if ali.Queries != 6 || ali.Sessions != 4 || ali.Failed != 1 || ali.Violations != 1 {
		t.Fatalf("ali: %+v (want 6 queries, 4 sessions, 1 failed, 1 violation)", ali)
	}
	if veli.Queries != 1 || veli.Sessions != 1 {
		t.Fatalf("veli: %+v", veli)
	}
	if res.Zone == "" {
		t.Fatal("the display zone must accompany every answer so the page formats times like the rest of the product")
	}
	// the window is honoured: the September row is outside it
	if ali.LastSeen == "" || strings.HasPrefix(ali.LastSeen, "2026-09") {
		t.Fatalf("last seen %q", ali.LastSeen)
	}
	// search narrows the list
	f.get(t, f.a.MindmapUsersHandler, "/api/v1/analytics/mindmap/users?"+mmWindow+"&q=VEL", &res)
	if len(res.Users) != 1 || res.Users[0].User != "veli" {
		t.Fatalf("search: %+v", res.Users)
	}
}

type mmUserAnswer struct {
	User     string `json:"user"`
	Profile  map[string]any
	Sessions []mmSession `json:"sessions"`
	Total    uint64      `json:"sessions_total"`
	Trunc    bool        `json:"sessions_truncated"`
	Sources  []mmSource  `json:"sources"`
	DBs      []mmDatabase
	Viol     []mmViolation
}

func (f *mmFixture) user(t *testing.T, extra string) (mmUserAnswer, map[string]json.RawMessage) {
	t.Helper()
	var raw map[string]json.RawMessage
	f.get(t, f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?user=ali&"+mmWindow+extra, &raw)
	var ans mmUserAnswer
	_ = json.Unmarshal(raw["user"], &ans.User)
	_ = json.Unmarshal(raw["profile"], &ans.Profile)
	_ = json.Unmarshal(raw["sessions"], &ans.Sessions)
	_ = json.Unmarshal(raw["sessions_total"], &ans.Total)
	_ = json.Unmarshal(raw["sessions_truncated"], &ans.Trunc)
	_ = json.Unmarshal(raw["sources"], &ans.Sources)
	_ = json.Unmarshal(raw["databases"], &ans.DBs)
	_ = json.Unmarshal(raw["violations"], &ans.Viol)
	return ans, raw
}

func TestMindmapUserSessionsShowWhenTheyOpenedAndClosed(t *testing.T) {
	f := newMindmapFixture(t)
	ans, _ := f.user(t, "")
	if ans.User != "ali" || ans.Total != 4 || len(ans.Sessions) != 4 || ans.Trunc {
		t.Fatalf("sessions: total=%d len=%d trunc=%v", ans.Total, len(ans.Sessions), ans.Trunc)
	}
	// newest first
	order := []string{}
	for _, s := range ans.Sessions {
		order = append(order, s.ID)
	}
	if strings.Join(order, ",") != "sD,sC,sB,sA" {
		t.Fatalf("order %v, want newest first (sD,sC,sB,sA)", order)
	}
	by := map[string]mmSession{}
	for _, s := range ans.Sessions {
		by[s.ID] = s
	}

	a := by["sA"]
	if a.OpenedAt != "2026-10-01T10:00:00Z" || a.ClosedAt == nil || *a.ClosedAt != "2026-10-01T10:05:30Z" || a.ClosedApprox || a.Status != "closed" || a.DurationSec != 330 {
		t.Fatalf("session A: opened %s closed %v approx=%v status=%s dur=%d — the 13:00→13:05:30 device clock must become 10:00:00Z→10:05:30Z", a.OpenedAt, a.ClosedAt, a.ClosedApprox, a.Status, a.DurationSec)
	}
	if !a.LoginSeen || a.LoginFailed || a.ClientIP != "10.0.0.5" || a.ClientHost != "ws-ali" || a.Program != "SSMS" || a.Database != "crm" {
		t.Fatalf("session A source: %+v", a)
	}
	if a.Queries != 3 || a.Failed != 1 || a.Violations != 1 || a.MaxRisk != 80 {
		t.Fatalf("session A counts: queries=%d failed=%d violations=%d risk=%d", a.Queries, a.Failed, a.Violations, a.MaxRisk)
	}
	ops := map[string]uint64{}
	for _, o := range a.Ops {
		ops[o.Verb+"/"+o.Class] = o.N
	}
	if ops["SELECT/SELECT"] != 2 || ops["UPDATE/UPDATE"] != 1 || len(a.Ops) != 2 {
		t.Fatalf("session A operations: %+v", a.Ops)
	}

	b := by["sB"]
	if !b.LoginSeen || !b.LoginFailed || b.Queries != 0 || b.ClosedAt != nil || b.Status != "no_end" {
		t.Fatalf("session B (failed login only): %+v", b)
	}

	c := by["sC"]
	if c.OpenedAt != "2026-10-01T12:00:00Z" || c.LoginSeen || c.ClosedAt != nil || c.Status != "no_end" || c.LastActivity != "2026-10-01T12:00:20Z" || c.Queries != 2 {
		t.Fatalf("session C (no login, no end): %+v", c)
	}
	cops := map[string]uint64{}
	for _, o := range c.Ops {
		cops[o.Verb+"/"+o.Class] = o.N
	}
	if cops["DELETE/DELETE"] != 1 || cops["SELECT/SELECT"] != 1 {
		t.Fatalf("session C operations (verbs are normalised): %+v", c.Ops)
	}

	d := by["sD"]
	if d.ClosedAt == nil || *d.ClosedAt != "2026-10-01T13:02:10Z" || !d.ClosedApprox || d.Status != "closed" {
		t.Fatalf("session D (no login event, reported end): closed %v approx=%v — opened from the first record, so the close is approximate", d.ClosedAt, d.ClosedApprox)
	}

	// profile
	p := ans.Profile
	if p["sessions"].(float64) != 4 || p["queries"].(float64) != 6 || p["failed"].(float64) != 1 || p["violations"].(float64) != 1 || p["failed_logins"].(float64) != 1 {
		t.Fatalf("profile: %+v", p)
	}
	if p["first_seen"] != "2026-10-01T10:00:00Z" || p["last_seen"] != "2026-10-01T13:00:10Z" {
		t.Fatalf("profile times: %+v (the September row is outside the window)", p)
	}
}

func TestMindmapUserBranches(t *testing.T) {
	f := newMindmapFixture(t)
	ans, _ := f.user(t, "")
	ips := map[string]mmSource{}
	for _, s := range ans.Sources {
		ips[s.IP] = s
	}
	if s := ips["10.0.0.5"]; s.Queries != 4 || s.Sessions != 2 || s.Host != "ws-ali" || s.Program != "SSMS" {
		t.Fatalf("source 10.0.0.5: %+v", s)
	}
	if ips["10.0.0.9"].Sessions != 1 || ips["10.0.0.9"].Queries != 0 {
		t.Fatalf("source 10.0.0.9 (failed login): %+v", ips["10.0.0.9"])
	}
	dbs := map[string]mmDatabase{}
	for _, d := range ans.DBs {
		dbs[d.Name] = d
	}
	if dbs["crm"].Queries != 3 || dbs["hr"].Queries != 1 || dbs["ops"].Queries != 2 {
		t.Fatalf("databases: %+v", ans.DBs)
	}
	objs := map[string]uint64{}
	for _, o := range dbs["crm"].Objects {
		objs[o.Name] = o.N
	}
	if objs["customers"] != 2 {
		t.Fatalf("objects of crm: %+v", dbs["crm"].Objects)
	}
	if len(ans.Viol) != 1 || ans.Viol[0].Label != "Mass update" || ans.Viol[0].Kind != "POLICY_VIOLATION" || ans.Viol[0].N != 1 || ans.Viol[0].Policy != "no-mass-dml" {
		t.Fatalf("violations: %+v", ans.Viol)
	}

	// narrowing to one source or database narrows every branch
	byIP, _ := f.user(t, "&source=10.0.0.7")
	if byIP.Total != 1 || len(byIP.Sessions) != 1 || byIP.Sessions[0].ID != "sC" {
		t.Fatalf("source filter: %+v", byIP.Sessions)
	}
	byDB, _ := f.user(t, "&db=hr")
	if byDB.Total != 1 || byDB.Sessions[0].ID != "sA" || byDB.Sessions[0].Queries != 1 {
		t.Fatalf("db filter: %+v", byDB.Sessions)
	}

	// the cap on sessions is reported, not silent
	capped, _ := f.user(t, "&limit=2")
	if len(capped.Sessions) != 2 || !capped.Trunc || capped.Total != 4 {
		t.Fatalf("limit: len=%d trunc=%v total=%d", len(capped.Sessions), capped.Trunc, capped.Total)
	}
}

type mmEventsAnswer struct {
	Total  uint64    `json:"total"`
	Events []mmEvent `json:"events"`
}

func (f *mmFixture) events(t *testing.T, query string) mmEventsAnswer {
	t.Helper()
	var ans mmEventsAnswer
	f.get(t, f.a.MindmapEventsHandler, "/api/v1/analytics/mindmap/events?user=ali&"+mmWindow+"&"+query, &ans)
	return ans
}

func TestMindmapEventsOfASession(t *testing.T) {
	f := newMindmapFixture(t)
	all := f.events(t, "session=sA")
	if all.Total != 3 || len(all.Events) != 3 {
		t.Fatalf("session A queries: total=%d len=%d", all.Total, len(all.Events))
	}
	if all.Events[0].Time >= all.Events[1].Time || all.Events[1].Time >= all.Events[2].Time {
		t.Fatalf("within a session the statements read in the order they ran: %v", []string{all.Events[0].Time, all.Events[1].Time, all.Events[2].Time})
	}
	first := all.Events[0]
	if first.Verb != "SELECT" || first.Class != "SELECT" || !strings.Contains(first.SQL, "customers WHERE id = 1") || !first.OK || first.Rows != "1" || first.ResponseMs != "12" || first.Database != "crm" {
		t.Fatalf("first event: %+v", first)
	}
	last := all.Events[2]
	if last.OK || last.Error != "permission denied" {
		t.Fatalf("failed statement: %+v", last)
	}

	// filter by verb, search the SQL text, page, reverse the order
	if got := f.events(t, "session=sA&verb=UPDATE"); got.Total != 1 || got.Events[0].Verb != "UPDATE" || got.Events[0].Risk != 80 {
		t.Fatalf("verb filter: %+v", got)
	}
	if got := f.events(t, "session=sA&"+url.Values{"q": {"SALARIES"}}.Encode()); got.Total != 1 || !strings.Contains(got.Events[0].SQL, "salaries") {
		t.Fatalf("search is case-insensitive: %+v", got)
	}
	if got := f.events(t, "session=sA&limit=1&offset=1"); len(got.Events) != 1 || got.Total != 3 || got.Events[0].Verb != "UPDATE" {
		t.Fatalf("paging: %+v", got)
	}
	if got := f.events(t, "session=sA&order=desc"); got.Events[0].Verb != "SELECT" || !strings.Contains(got.Events[0].SQL, "salaries") {
		t.Fatalf("newest first: %+v", got.Events[0])
	}
	// class filter (across sessions)
	if got := f.events(t, "class=DELETE"); got.Total != 1 || !strings.Contains(got.Events[0].SQL, "DELETE FROM logs") {
		t.Fatalf("class filter: %+v", got)
	}
	if got := f.events(t, "class=SELECT"); got.Total != 4 {
		t.Fatalf("class filter SELECT (3 selects + 1 lower-case select; the violation row is not a query): %+v", got)
	}
	// kinds
	if got := f.events(t, "kind=violation"); got.Total != 1 || got.Events[0].Rule != "Mass update" || got.Events[0].Policy != "no-mass-dml" || got.Events[0].Severity != "HIGH" {
		t.Fatalf("violations: %+v", got)
	}
	if got := f.events(t, "kind=violation&rule="+url.QueryEscape("Mass update")); got.Total != 1 {
		t.Fatalf("violation by rule: %+v", got)
	}
	if got := f.events(t, "kind=violation&rule=nothing"); got.Total != 0 {
		t.Fatalf("violation by unknown rule: %+v", got)
	}
	if got := f.events(t, "kind=connect"); got.Total != 2 {
		t.Fatalf("connect events: %+v", got)
	}
	// somebody else's session id never leaks through this user's lens
	if got := f.events(t, "session=sV"); got.Total != 0 {
		t.Fatalf("another user's session must not be reachable: %+v", got)
	}
	// the window is honoured
	if got := f.events(t, "session=sOld"); got.Total != 0 {
		t.Fatalf("outside the window: %+v", got)
	}
}

// Looking at one person's session and query history is an investigation of an individual: who looked, at whom, in which
// window must be answerable from the self-audit trail (the user list is a plain dashboard read and is not recorded).
func TestMindmapPersonViewsAreRecordedInTheSelfAudit(t *testing.T) {
	f := newMindmapFixture(t)
	audit, _ := newTestAudit(t)
	f.a.Audit = audit
	ctx := context.Background()
	call := func(h func(http.ResponseWriter, *http.Request), path string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Request-ID", "req-"+strings.ReplaceAll(path[len(path)-12:], "/", "-"))
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice", Role: auth.RoleAnalyst}))
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	call(f.a.MindmapUsersHandler, "/api/v1/analytics/mindmap/users?"+mmWindow)
	call(f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?user=ali&"+mmWindow)
	call(f.a.MindmapEventsHandler, "/api/v1/analytics/mindmap/events?user=ali&session=sA&verb=UPDATE&"+mmWindow)

	evs, total, err := audit.List(ctx, AuditFilter{Categories: []string{AuditCatAccess}, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]AuditEvent{}
	for _, e := range evs {
		got[e.Action] = e
	}
	if total != 2 || got["mindmap_view_user"].Actor == "" || got["mindmap_view_events"].Actor == "" {
		t.Fatalf("expected exactly the two person-level views to be recorded, got %d: %+v", total, got)
	}
	for action, e := range got {
		if e.Actor != "alice" || e.ActorRole != "analyst" || e.TargetType != "db_user" || e.TargetID != "ali" || e.Outcome != "success" {
			t.Errorf("%s: %+v", action, e)
		}
	}
	d := got["mindmap_view_events"].Details
	if d["session"] != "sA" || d["verb"] != "UPDATE" || d["from"] != "2026-10-01T00:00:00Z" {
		t.Fatalf("details must say what was looked at: %+v", d)
	}
	for k, v := range d { // the audit trail records the query, never its content
		if s, ok := v.(string); ok && strings.Contains(s, "UPDATE customers") {
			t.Fatalf("SQL text leaked into the audit details (%s)", k)
		}
	}
}

// Records that carry no session id are one bucket of their own: opening it must list exactly those records, not everything the person did.
func TestMindmapRecordsWithoutASessionIDFormTheirOwnBucket(t *testing.T) {
	f := newMindmapFixture(t)
	var raw map[string]json.RawMessage
	f.get(t, f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?user=zed&"+mmWindow, &raw)
	var sessions []mmSession
	_ = json.Unmarshal(raw["sessions"], &sessions)
	ids := map[string]mmSession{}
	for _, s := range sessions {
		ids[s.ID] = s
	}
	if len(sessions) != 2 || ids["sZ"].Queries != 1 || ids[""].Queries != 1 {
		t.Fatalf("expected the session sZ and the no-id bucket, got %+v", sessions)
	}
	var ans mmEventsAnswer
	f.get(t, f.a.MindmapEventsHandler, "/api/v1/analytics/mindmap/events?user=zed&session=&"+mmWindow, &ans)
	if ans.Total != 1 || !strings.Contains(ans.Events[0].SQL, "no session id") {
		t.Fatalf("session= (empty) must select the no-id bucket only: %+v", ans)
	}
	f.get(t, f.a.MindmapEventsHandler, "/api/v1/analytics/mindmap/events?user=zed&"+mmWindow, &ans)
	if ans.Total != 2 {
		t.Fatalf("without a session parameter every record of the person is listed: %+v", ans)
	}
}

// Sources write failure differently: Guardium "FALSE", Filebeat/Event Hub/Kinesis paths "0" or "false". The failed query/login
// counts on the map must follow the same rule as the Security dashboard (secFailed).
func TestMindmapCountsFailuresWhateverFormatTheSourceWrites(t *testing.T) {
	gm, conn := testGM(t)
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", reqType: "SESSION_CONNECT", user: "fx", ip: "10.1.1.1", succeeded: "0", sessionID: "s1"},
		{ts: "2026-10-01 10:01:00", reqType: "SESSION_CONNECT", user: "fx", ip: "10.1.1.1", succeeded: "false", sessionID: "s2"},
		{ts: "2026-10-01 10:02:00", reqType: "SESSION_CONNECT", user: "fx", ip: "10.1.1.1", succeeded: "TRUE", sessionID: "s3"},
		{ts: "2026-10-01 10:03:00", user: "fx", ip: "10.1.1.1", verb: "SELECT", sql: "SELECT 1", succeeded: "0", sessionID: "s3", db: "d"},
		{ts: "2026-10-01 10:04:00", user: "fx", ip: "10.1.1.1", verb: "SELECT", sql: "SELECT 2", succeeded: "FALSE", sessionID: "s3", db: "d"},
		{ts: "2026-10-01 10:05:00", user: "fx", ip: "10.1.1.1", verb: "SELECT", sql: "SELECT 3", succeeded: "TRUE", sessionID: "s3", db: "d"},
	})
	if err := gm.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: gm}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	f := &mmFixture{a: a}

	var raw map[string]json.RawMessage
	f.get(t, f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?user=fx&"+mmWindow, &raw)
	var profile map[string]any
	_ = json.Unmarshal(raw["profile"], &profile)
	if profile["failed"].(float64) != 2 || profile["failed_logins"].(float64) != 2 {
		t.Fatalf("başarısız sorgu/giriş (0, false, FALSE hepsi başarısızlık): %v", profile)
	}
	var sessions []mmSession
	_ = json.Unmarshal(raw["sessions"], &sessions)
	failedLogin := map[string]bool{}
	for _, s := range sessions {
		failedLogin[s.ID] = s.LoginFailed
	}
	if !failedLogin["s1"] || !failedLogin["s2"] || failedLogin["s3"] {
		t.Errorf("oturumlardaki başarısız giriş işareti: %v", failedLogin)
	}
	var ans mmEventsAnswer
	f.get(t, f.a.MindmapEventsHandler, "/api/v1/analytics/mindmap/events?user=fx&session=s3&"+mmWindow, &ans)
	ok := map[string]bool{}
	for _, e := range ans.Events {
		ok[e.SQL] = e.OK
	}
	if ok["SELECT 1"] || ok["SELECT 2"] || !ok["SELECT 3"] {
		t.Errorf("olay başarı işareti: %v", ok)
	}
	var users struct {
		Users []mmUserRow `json:"users"`
	}
	f.get(t, f.a.MindmapUsersHandler, "/api/v1/analytics/mindmap/users?"+mmWindow, &users)
	if len(users.Users) != 1 || users.Users[0].Failed != 2 {
		t.Errorf("kişi listesindeki başarısız sayısı: %+v", users.Users)
	}
}

// Database map (2.0.81): the centre is the database; sessions may belong to different people (each session carries its person), the "people" branch
// gives those who access the database, the person can be used as a filter; the list is by database name.
func TestMindmapDatabaseSubject(t *testing.T) {
	f := newMindmapFixture(t)
	var raw map[string]json.RawMessage
	f.get(t, f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?subject=db&database=crm&"+mmWindow, &raw)
	var sessions []mmSession
	var people []mmPerson
	var total uint64
	var name, subject string
	_ = json.Unmarshal(raw["sessions"], &sessions)
	_ = json.Unmarshal(raw["people"], &people)
	_ = json.Unmarshal(raw["sessions_total"], &total)
	_ = json.Unmarshal(raw["user"], &name)
	_ = json.Unmarshal(raw["subject"], &subject)
	if name != "crm" || subject != "db" {
		t.Fatalf("konu: %q %q", name, subject)
	}
	byUser := map[string]int{}
	for _, s := range sessions {
		byUser[s.User]++
	}
	if total != 4 || byUser["ali"] != 2 || byUser["zed"] != 2 {
		t.Fatalf("crm oturumları: toplam %d, kişiye göre %v", total, byUser)
	}
	if len(people) != 2 || people[0].User != "ali" || people[0].Queries != 3 || people[1].User != "zed" {
		t.Fatalf("kişiler: %+v", people)
	}
	var zedOnly map[string]json.RawMessage
	f.get(t, f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?subject=db&database=crm&user=zed&"+mmWindow, &zedOnly)
	_ = json.Unmarshal(zedOnly["sessions_total"], &total)
	if total != 2 {
		t.Fatalf("kişi süzgeci: %d", total)
	}
	var ev mmEventsAnswer
	f.get(t, f.a.MindmapEventsHandler, "/api/v1/analytics/mindmap/events?subject=db&database=crm&kind=query&"+mmWindow, &ev)
	if ev.Total != 5 {
		t.Fatalf("crm sorguları: %d", ev.Total)
	}
	var list struct {
		Users []mmUserRow `json:"users"`
	}
	f.get(t, f.a.MindmapUsersHandler, "/api/v1/analytics/mindmap/users?subject=db&"+mmWindow, &list)
	names := map[string]bool{}
	for _, u := range list.Users {
		names[u.User] = true
	}
	if !names["crm"] || !names["hr"] || !names["ops"] || !names["sec"] || names["ali"] {
		t.Fatalf("veritabanı listesi: %+v", list.Users)
	}
	// The subject name is required, the subject type is validated.
	for _, q := range []string{"subject=db", "subject=table&user=ali"} {
		rec := httptest.NewRecorder()
		f.a.MindmapUserHandler(rec, httptest.NewRequest("GET", "/x?"+q+"&"+mmWindow, nil))
		if rec.Code != 400 {
			t.Fatalf("%s: %d", q, rec.Code)
		}
	}
}

// Closing event (2.0.101): the PostgreSQL "disconnection" / Azure SQL LGO row carries the session's start and end; Mindmap closes the session with this event
// precisely (not approximately). Previously the closing event was not read and the session appeared with "no end".
func TestMindmapClosesSessionsFromTheDisconnectEvent(t *testing.T) {
	f := newMindmapFixture(t)
	insertEvents(t, f.a.GM.Repo.Conn, []testEvent{
		{ts: "2026-10-01 15:00:00", reqType: "SESSION_CONNECT", user: "nur", ip: "10.0.0.11", sessionID: "sN", db: "sales"},
		{ts: "2026-10-01 15:00:10", user: "nur", ip: "10.0.0.11", verb: "SELECT", sql: "SELECT 1", db: "sales", sessionID: "sN"},
		{ts: "2026-10-01 15:03:00", reqType: "SESSION_DISCONNECT", user: "nur", ip: "10.0.0.11", sessionID: "sN", db: "sales",
			sessionStart: "2026-10-01 15:00:00.000", sessionEnd: "2026-10-01 15:03:00.000"},
	})
	if err := f.a.GM.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	f.get(t, f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?user=nur&"+mmWindow, &raw)
	var sessions []mmSession
	_ = json.Unmarshal(raw["sessions"], &sessions)
	if len(sessions) != 1 {
		t.Fatalf("oturum %d", len(sessions))
	}
	s := sessions[0]
	if s.Status != "closed" || s.ClosedAt == nil || *s.ClosedAt != "2026-10-01T15:03:00Z" || s.ClosedApprox || s.DurationSec != 180 || s.Queries != 1 {
		t.Fatalf("kapanış olayından kesin kapanış: %+v closed=%v", s, s.ClosedAt)
	}
}
