// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/sensitive"
	"github.com/qubesight/control-plane/internal/testutil"
)

// ---- birim ----

func TestSessionTimelineRejectsBadInputBeforeTouchingTheDatabase(t *testing.T) {
	a := &Assurance{GM: &GuardiumManager{}} // no ClickHouse: validation must answer first
	long := strings.Repeat("x", 300)
	analyst := auth.ContextWithUser(context.Background(), &auth.User{Username: "an", Role: auth.RoleAnalyst})
	for name, q := range map[string]string{
		"nothing":               "",
		"bad time":              "at=yesterday&session=1",
		"no session, no client": "at=2026-11-20T10:00:00Z&session=&user=ali",
		"session too long":      "at=2026-11-20T10:00:00Z&session=" + long,
		"from without to":       "from=2026-11-20T10:00:00Z&session=1",
		"span too long":         "from=2026-11-01T00:00:00Z&to=2026-11-20T00:00:00Z&session=1",
		"to before from":        "from=2026-11-20T10:00:00Z&to=2026-11-19T00:00:00Z&session=1",
		"bad include":           "at=2026-11-20T10:00:00Z&session=1&include=all",
		"bad cursor":            "at=2026-11-20T10:00:00Z&session=1&after=abc",
		"both cursors":          "at=2026-11-20T10:00:00Z&session=1&after=1_1_1_" + uuid.NewString() + "&before=1_1_1_" + uuid.NewString(),
		"bad limit":             "at=2026-11-20T10:00:00Z&session=1&limit=0",
	} {
		rec := httptest.NewRecorder()
		a.SessionTimelineHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analysis/session-timeline?"+q, nil).WithContext(analyst))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
}

func TestSessionTimelineRoles(t *testing.T) {
	a := &Assurance{GM: &GuardiumManager{}}
	q := "/api/v1/analysis/session-timeline?at=2026-11-20T10:00:00Z&session=1"
	for _, c := range []struct {
		user *auth.User
		want int
	}{
		{nil, http.StatusUnauthorized},
		{&auth.User{Username: "am", Role: auth.RoleAccessManager}, http.StatusForbidden},
		{&auth.User{Username: "au", Role: auth.RoleAuditor}, http.StatusServiceUnavailable}, // izinli; ClickHouse yok
		{&auth.User{Username: "db", Role: auth.RoleDBA}, http.StatusServiceUnavailable},
	} {
		ctx := context.Background()
		if c.user != nil {
			ctx = auth.ContextWithUser(ctx, c.user)
		}
		for _, h := range []func(http.ResponseWriter, *http.Request){a.SessionTimelineHandler, a.SessionTimelineExportHandler} {
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodGet, q, nil).WithContext(ctx))
			want := c.want
			if c.user != nil && c.user.Role == auth.RoleAuditor && rec.Code == http.StatusForbidden {
				// export: the auditor does not have the reports:export permission -> 403 (it may also come before reaching ClickHouse)
				continue
			}
			if rec.Code != want {
				t.Errorf("%v: %d %s, want %d", c.user, rec.Code, rec.Body.String(), want)
			}
		}
	}
	// Role matrix: reading is open to all reader roles, access_manager is closed; CSV export administrator or reports:export.
	for _, role := range []auth.Role{auth.RoleAdmin, auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor} {
		if d := auth.Decide(role, nil, http.MethodGet, "/api/v1/analysis/session-timeline", auth.SoDPolicy{}); !d.Allowed {
			t.Errorf("%s cannot read the timeline: %+v", role, d)
		}
	}
	if d := auth.Decide(auth.RoleAccessManager, nil, http.MethodGet, "/api/v1/analysis/session-timeline", auth.SoDPolicy{}); d.Allowed {
		t.Error("access_manager must not read the timeline")
	}
	exp := "/api/v1/analysis/session-timeline/export"
	if d := auth.Decide(auth.RoleAnalyst, nil, http.MethodGet, exp, auth.SoDPolicy{}); d.Allowed {
		t.Error("analyst without reports:export must not export")
	}
	if d := auth.Decide(auth.RoleAnalyst, []string{string(auth.ActionExportReports)}, http.MethodGet, exp, auth.SoDPolicy{}); !d.Allowed {
		t.Errorf("analyst with reports:export: %+v", d)
	}
}

func TestSessionTimelineObjectSplitMatchesClickHouseRule(t *testing.T) {
	got := stlSplitObjects(` [DBO].[Customers], "HR"."maas";x ` + "`orders`")
	want := []string{"dbo.customers", "hr.maas", "orders"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("split = %q, want %q", got, want)
	}
	sens := map[string]bool{"customers": true}
	if !stlRowSensitive("[dbo].[Customers]", sens) || stlRowSensitive("orders", sens) {
		t.Fatal("sensitive row match")
	}
}

func TestSessionTimelinePhasesFoldAtLongPauses(t *testing.T) {
	t0 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	var b []stlPhase
	add := func(at time.Duration, cls string, n uint64) {
		ts := t0.Add(at)
		b = append(b, stlPhase{Count: n, first: ts, last: ts, ByClass: map[string]uint64{cls: n}})
	}
	add(0, "CONNECT", 1)
	add(time.Second, "SELECT", 100)
	add(2*time.Second, "SELECT", 100)
	add(time.Hour, "DML", 50) // uzun ara -> yeni evre
	add(time.Hour+time.Second, "DDL", 60)
	ph := stlPhases(b, time.Minute, 311, (time.Hour + time.Second).Milliseconds())
	if len(ph) != 2 || ph[0].Kind != "read" || ph[1].Kind != "schema" || ph[1].GapBefore < 3590_000 || ph[0].Count != 201 {
		t.Fatalf("phases = %+v", ph)
	}
	if !containsStr(ph[1].Flags, "schema") {
		t.Fatalf("flags = %v", ph[1].Flags)
	}
	// 40 separate gaps -> at most 24 phases (neighbours with the shortest gap are merged)
	b = nil
	for i := 0; i < 40; i++ {
		add(time.Duration(i)*time.Hour+time.Duration(i)*time.Second, "SELECT", 1)
	}
	if ph := stlPhases(b, time.Minute, 40, (40 * time.Hour).Milliseconds()); len(ph) != stlMaxPhases {
		t.Fatalf("%d phases, want %d", len(ph), stlMaxPhases)
	}
}

// ---- integrated (real ClickHouse + PostgreSQL) ----

type stlRow struct {
	ts, recv                 time.Time
	reqType, server, session string
	user, eff, client, prog  string
	verb, sql, objects, succ string
	addInfo, errText, dbName string
	host                     string // server_hostname (IP'siz kaynak)
}

func stlInsert(t *testing.T, conn clickhouse.Conn, rows []stlRow) {
	t.Helper()
	b, err := conn.PrepareBatch(context.Background(), `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, source, request_type, server_ip,
		session_id, db_user, current_db_user, client_ip, client_hostname, source_program, verb, sql_query, objects, succeeded, additional_info, error, db_name, server_type, server_hostname)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.reqType == "" {
			r.reqType = "DB_SQL"
		}
		if r.succ == "" {
			r.succ = "TRUE"
		}
		if r.recv.IsZero() {
			r.recv = r.ts.Add(time.Second)
		}
		if err := b.Append(uuid.New(), r.recv, r.ts, "test", r.reqType, r.server, r.session, r.user, r.eff, r.client, "ws-"+r.user, r.prog, r.verb, r.sql, r.objects,
			r.succ, r.addInfo, r.errText, r.dbName, "MSSQL", r.host); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Send(); err != nil {
		t.Fatal(err)
	}
}

var stlT0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

func ms(d time.Duration) time.Time { return stlT0.Add(d) }

type stlFixture struct {
	a    *Assurance
	conn clickhouse.Conn
}

func newSessionTimelineFixture(t *testing.T) *stlFixture {
	t.Helper()
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	if _, err := pg.Exec(`INSERT INTO sensitive_catalog (db_name, obj, level, labels) VALUES ('crm', 'customers', 'high', '["PII"]'::jsonb) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	A, B := "10.1.1.1", "10.2.2.2"
	recv := stlT0.Add(time.Hour)
	rows := []stlRow{
		// Server A, session 55, first lifecycle
		{ts: ms(0), reqType: "SESSION_CONNECT", server: A, session: "55", user: "ALI", client: "10.9.9.9", prog: "SSMS"},
		{ts: ms(time.Second), server: A, session: "55", user: "ALI", client: "10.9.9.9", prog: "SSMS", verb: "SELECT",
			sql: "SELECT * FROM customers WHERE tckn = '10000000146' AND mail = 'ali@example.com'", objects: "[dbo].[customers]", dbName: "crm"},
		// three events in the same millisecond: ingest order and type order
		{ts: ms(2500 * time.Millisecond), recv: recv.Add(2 * time.Second), server: A, session: "55", user: "ALI", client: "10.9.9.9", verb: "UPDATE", sql: "UPDATE customers SET x = 1", objects: "customers"},
		{ts: ms(2500 * time.Millisecond), recv: recv.Add(time.Second), reqType: "EXCEPTION", server: A, session: "55", user: "ALI", client: "10.9.9.9", errText: "deadlock victim ali@example.com", succ: "FALSE"},
		{ts: ms(2500 * time.Millisecond), recv: recv.Add(time.Second), server: A, session: "55", user: "ALI", client: "10.9.9.9", verb: "SELECT", sql: "SELECT 2"},
		{ts: ms(3 * time.Second), server: A, session: "55", user: "ALI", client: "10.9.9.9", verb: "SET", sql: "SET ROLE admin", addInfo: `{"qs_identity_switch":"admin"}`},
		{ts: ms(4 * time.Second), server: A, session: "55", user: "ALI", eff: "admin", client: "10.9.9.9", verb: "GRANT", sql: "GRANT SELECT ON t TO bob", objects: "t"},
		{ts: ms(5 * time.Minute), server: A, session: "55", user: "ALI", eff: "admin", client: "10.9.9.9", verb: "DELETE", sql: "DELETE FROM orders WHERE id = ?", objects: "orders", addInfo: `{"qs_masked":"1"}`},
		{ts: ms(5 * time.Minute), reqType: "SESSION_DISCONNECT", server: A, session: "55", user: "ALI", client: "10.9.9.9"},
		// Server A, the same id reused (another person)
		{ts: ms(2 * time.Hour), reqType: "SESSION_CONNECT", server: A, session: "55", user: "VELI", client: "10.9.9.8"},
		{ts: ms(2*time.Hour + time.Second), server: A, session: "55", user: "VELI", client: "10.9.9.8", verb: "SELECT", sql: "SELECT 1"},
		{ts: ms(2*time.Hour + 2*time.Second), reqType: "SESSION_DISCONNECT", server: A, session: "55", user: "VELI", client: "10.9.9.8"},
		// Server B, the same session id (another source)
		{ts: ms(time.Second), server: B, session: "55", user: "ZED", client: "10.7.7.7", verb: "SELECT", sql: "SELECT 'other server'"},
		// Server C: no connect record, the id in two users
		{ts: ms(-time.Hour), server: "10.3.3.3", session: "77", user: "U1", client: "10.6.6.6", verb: "SELECT", sql: "SELECT 'u1 a'"},
		{ts: ms(-time.Hour + time.Minute), server: "10.3.3.3", session: "77", user: "U1", client: "10.6.6.6", verb: "SELECT", sql: "SELECT 'u1 b'"},
		{ts: ms(-time.Hour + 2*time.Minute), server: "10.3.3.3", session: "77", user: "U2", client: "10.6.6.5", verb: "SELECT", sql: "SELECT 'u2'"},
		// Server D: no session id, two activity runs (2-hour gap)
		{ts: ms(-2 * time.Hour), server: "10.4.4.4", user: "DERV", client: "10.8.8.8", prog: "app", verb: "SELECT", sql: "SELECT 'd1'"},
		{ts: ms(-2*time.Hour + 10*time.Minute), server: "10.4.4.4", user: "DERV", client: "10.8.8.8", prog: "app", verb: "SELECT", sql: "SELECT 'd2'"},
		{ts: ms(-2*time.Hour + 20*time.Minute), server: "10.4.4.4", user: "DERV", client: "10.8.8.8", prog: "app", verb: "SELECT", sql: "SELECT 'd3'"},
		{ts: ms(time.Hour), server: "10.4.4.4", user: "DERV", client: "10.8.8.8", prog: "app", verb: "SELECT", sql: "SELECT 'd4'"},
		{ts: ms(time.Hour + 5*time.Minute), server: "10.4.4.4", user: "DERV", client: "10.8.8.8", prog: "app", verb: "SELECT", sql: "SELECT 'd5'"},
		{ts: ms(time.Hour + 5*time.Minute), server: "10.4.4.4", user: "OTHER", client: "10.8.8.8", prog: "app", verb: "SELECT", sql: "SELECT 'not mine'"},
		// Server E: a session spanning midnight and the month boundary (two partitions)
		{ts: time.Date(2026, 11, 30, 23, 59, 30, 0, time.UTC), reqType: "SESSION_CONNECT", server: "10.5.5.5", session: "m1", user: "GECE", client: "10.5.0.1"},
		{ts: time.Date(2026, 11, 30, 23, 59, 59, 999e6, time.UTC), server: "10.5.5.5", session: "m1", user: "GECE", client: "10.5.0.1", verb: "SELECT", sql: "SELECT 'before midnight'"},
		{ts: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), server: "10.5.5.5", session: "m1", user: "GECE", client: "10.5.0.1", verb: "SELECT", sql: "SELECT 'after midnight'"},
		{ts: time.Date(2026, 12, 1, 0, 0, 30, 0, time.UTC), reqType: "SESSION_DISCONNECT", server: "10.5.5.5", session: "m1", user: "GECE", client: "10.5.0.1"},
	}
	stlInsert(t, conn, rows)
	a := &Assurance{GM: gm}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	return &stlFixture{a: a, conn: conn}
}

type stlAnswer struct {
	Key     stlKey     `json:"key"`
	Summary stlSummary `json:"summary"`
	Phases  []stlPhase `json:"phases"`
	Folded  bool       `json:"folded"`
	Events  []stlEvent `json:"events"`
	Page    stlPage    `json:"page"`
	Sens    []stlSensObj
	Notes   []Loc `json:"notes"`
}

func (f *stlFixture) get(t *testing.T, u *auth.User, q url.Values) stlAnswer {
	t.Helper()
	if u == nil {
		u = &auth.User{Username: "an", Role: auth.RoleAnalyst}
	}
	rec := httptest.NewRecorder()
	f.a.SessionTimelineHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analysis/session-timeline?"+q.Encode(), nil).WithContext(auth.ContextWithUser(context.Background(), u)))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %v: %d %s", q, rec.Code, rec.Body.String())
	}
	var out stlAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	_ = json.Unmarshal(raw["sensitive_objects"], &out.Sens)
	for _, n := range out.Notes {
		for _, txt := range []string{n.EN, n.TR} {
			if r, _ := utf8.DecodeRuneInString(txt); txt == "" || !unicode.IsUpper(r) {
				t.Errorf("note must start with a capital letter (FA3): %q", txt)
			}
		}
	}
	return out
}

func (f *stlFixture) export(t *testing.T, u *auth.User, q url.Values) (int, [][]string) {
	t.Helper()
	rec := httptest.NewRecorder()
	f.a.SessionTimelineExportHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analysis/session-timeline/export?"+q.Encode(), nil).WithContext(auth.ContextWithUser(context.Background(), u)))
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	recs, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(rec.Body.Bytes(), []byte("\xef\xbb\xbf")))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rec.Code, recs
}

func kinds(evs []stlEvent) string {
	var s []string
	for _, e := range evs {
		s = append(s, e.Kind+":"+e.Verb)
	}
	return strings.Join(s, ",")
}

func TestSessionTimelineIntegration(t *testing.T) {
	f := newSessionTimelineFixture(t)
	admin := &auth.User{Username: "root", Role: auth.RoleAdmin}

	t.Run("ordering, reuse across servers and boundaries, masking", func(t *testing.T) {
		ans := f.get(t, nil, url.Values{"at": {stlTime(ms(3 * time.Second))}, "session": {"55"}})
		s := ans.Summary
		if ans.Key.Server != "10.1.1.1" || ans.Key.KeyedBy != "session" || s.Total != 9 || s.Errors != 1 || s.Switches != 1 || s.Statements != 6 {
			t.Fatalf("key %+v summary %+v", ans.Key, s)
		}
		if !s.Reused || len(s.Alternatives) != 1 || s.Alternatives[0].Server != "10.2.2.2" {
			t.Fatalf("reuse across servers: %+v", s)
		}
		if s.ApproxStart || s.ApproxEnd || s.DurationMs != 300000 || s.Start != stlTime(stlT0) {
			t.Fatalf("bounds: %+v", s)
		}
		want := "connect:,statement:SELECT,statement:SELECT,statement:UPDATE,error:,switch:SET,statement:GRANT,statement:DELETE,disconnect:"
		if got := kinds(ans.Events); got != want {
			t.Fatalf("order\n got %s\nwant %s", got, want)
		}
		if ans.Events[0].GapMs != -1 || ans.Events[1].GapMs != 1000 || ans.Events[2].GapMs != 1500 || ans.Events[3].GapMs != 0 || ans.Events[8].GapMs != 0 {
			t.Fatalf("gaps: %v %v %v %v", ans.Events[0].GapMs, ans.Events[1].GapMs, ans.Events[2].GapMs, ans.Events[3].GapMs)
		}
		if s.MaxGapMs != 296000 {
			t.Fatalf("max gap %d", s.MaxGapMs)
		}
		sel := ans.Events[1]
		if strings.Contains(sel.SQL, "10000000146") || strings.Contains(sel.SQL, "ali@example.com") || !strings.Contains(sel.SQL, "<TCKN>") || !strings.Contains(sel.SQL, "<EMAIL>") {
			t.Fatalf("masking: %q", sel.SQL)
		}
		if !sensitive.TCKN("10000000146") {
			t.Fatal("fixture TCKN must be valid")
		}
		if strings.Contains(ans.Events[4].Error, "ali@example.com") || ans.Events[4].OK {
			t.Fatalf("error row: %+v", ans.Events[4])
		}
		if !ans.Events[7].MaskedAtIngest || ans.Events[6].EffectiveUser != "admin" {
			t.Fatalf("ingest mask / effective user: %+v %+v", ans.Events[7], ans.Events[6])
		}
		if !sel.Sensitive || !ans.Events[3].Sensitive || ans.Events[2].Sensitive || s.Sensitive != 2 || len(ans.Sens) != 1 {
			t.Fatalf("sensitive: summary %d, objects %+v, rows %v %v", s.Sensitive, ans.Sens, sel.Sensitive, ans.Events[3].Sensitive)
		}
		if ans.Folded || len(ans.Phases) != 2 || ans.Phases[1].GapBefore < 290000 {
			t.Fatalf("phases: folded=%v %+v", ans.Folded, ans.Phases)
		}
		// The second lifecycle of the reused id (another person).
		later := f.get(t, nil, url.Values{"at": {stlTime(ms(2*time.Hour + time.Second))}, "session": {"55"}, "server": {"10.1.1.1"}})
		if later.Summary.Total != 3 || strings.Join(later.Summary.Users, ",") != "VELI" || !later.Summary.Reused {
			t.Fatalf("second incarnation: %+v", later.Summary)
		}
	})

	t.Run("reused id without connect records is split by login user", func(t *testing.T) {
		ans := f.get(t, nil, url.Values{"at": {stlTime(ms(-time.Hour + 2*time.Minute))}, "session": {"77"}})
		if ans.Key.Split != "U2" || ans.Summary.Total != 1 || !ans.Summary.ApproxStart {
			t.Fatalf("split: key %+v summary %+v", ans.Key, ans.Summary)
		}
		ans = f.get(t, nil, url.Values{"at": {stlTime(ms(-time.Hour))}, "session": {"77"}, "user": {"U1"}})
		if ans.Key.Split != "U1" || ans.Summary.Total != 2 {
			t.Fatalf("split U1: key %+v summary %+v", ans.Key, ans.Summary)
		}
	})

	t.Run("empty session id is derived from user and client activity", func(t *testing.T) {
		q := url.Values{"at": {stlTime(ms(-2*time.Hour + 10*time.Minute))}, "session": {""}, "user": {"DERV"}, "client": {"10.8.8.8"}, "server": {"10.4.4.4"}}
		ans := f.get(t, nil, q)
		if ans.Key.KeyedBy != "derived" || ans.Summary.Total != 3 {
			t.Fatalf("derived run 1: %+v %+v", ans.Key, ans.Summary)
		}
		q.Set("at", stlTime(ms(time.Hour+5*time.Minute)))
		if ans := f.get(t, nil, q); ans.Summary.Total != 2 || strings.Join(ans.Summary.Users, ",") != "DERV" {
			t.Fatalf("derived run 2: %+v", ans.Summary)
		}
	})

	t.Run("session spanning midnight and a month partition", func(t *testing.T) {
		ans := f.get(t, nil, url.Values{"at": {"2026-12-01T00:00:10Z"}, "session": {"m1"}})
		if ans.Summary.Total != 4 || ans.Summary.DurationMs != 60000 || len(ans.Events) != 4 || ans.Events[2].GapMs != 1 {
			t.Fatalf("midnight: %+v %s", ans.Summary, kinds(ans.Events))
		}
	})

	t.Run("export equals the screen and needs the permission", func(t *testing.T) {
		q := url.Values{"at": {stlTime(ms(3 * time.Second))}, "session": {"55"}}
		screen := f.get(t, nil, q)
		if code, _ := f.export(t, &auth.User{Username: "an", Role: auth.RoleAnalyst}, q); code != http.StatusForbidden {
			t.Fatalf("analyst without permission: %d", code)
		}
		code, recs := f.export(t, &auth.User{Username: "an", Role: auth.RoleAnalyst, Permissions: []string{string(auth.ActionExportReports)}}, q)
		if code != http.StatusOK || uint64(len(recs)-1) != screen.Summary.Total {
			t.Fatalf("export %d rows %d, screen total %d", code, len(recs)-1, screen.Summary.Total)
		}
		body := fmt.Sprint(recs)
		if strings.Contains(body, "10000000146") || strings.Contains(body, "ali@example.com") || !strings.Contains(body, "<TCKN>") {
			t.Fatal("export must carry the same masking as the screen")
		}
		for i, e := range screen.Events {
			r := recs[i+1]
			if r[1] != e.Time || r[3] != e.Kind || r[len(r)-1] != e.SQL || r[8] != map[bool]string{true: "1", false: "0"}[e.Sensitive] {
				t.Fatalf("row %d differs: csv %v screen %+v", i, r, e)
			}
		}
		if code, recs := f.export(t, admin, q); code != http.StatusOK || len(recs) != 10 {
			t.Fatalf("admin export %d %d", code, len(recs))
		}
	})
}

// A 50-thousand-statement session: folded, the pages give all the events without gaps/repeats, the export gives the same count as the screen.
func TestSessionTimelineLargeSessionIsFoldedAndPaged(t *testing.T) {
	f := newSessionTimelineFixture(t)
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	const half = 25000
	rows := []stlRow{{ts: start, reqType: "SESSION_CONNECT", server: "10.6.6.6", session: "big", user: "BATCH", client: "10.6.0.1"}}
	for i := 0; i < half; i++ {
		ts := start.Add(time.Second + time.Duration(i)*10*time.Millisecond)
		rows = append(rows, stlRow{ts: ts, recv: ts, server: "10.6.6.6", session: "big", user: "BATCH", client: "10.6.0.1", verb: "SELECT", sql: fmt.Sprintf("SELECT %d", i), objects: "customers"})
		// a second event in the same millisecond on every 1000th row
		if i%1000 == 0 {
			rows = append(rows, stlRow{ts: ts, recv: ts.Add(time.Millisecond), server: "10.6.6.6", session: "big", user: "BATCH", client: "10.6.0.1", verb: "SELECT", sql: "SELECT twin"})
		}
	}
	second := start.Add(time.Hour)
	for i := 0; i < half; i++ {
		ts := second.Add(time.Duration(i) * 10 * time.Millisecond)
		rows = append(rows, stlRow{ts: ts, recv: ts, server: "10.6.6.6", session: "big", user: "BATCH", client: "10.6.0.1", verb: "UPDATE", sql: fmt.Sprintf("UPDATE t SET v = %d", i), objects: "t"})
	}
	end := second.Add(half*10*time.Millisecond + time.Second)
	rows = append(rows, stlRow{ts: end, reqType: "SESSION_DISCONNECT", server: "10.6.6.6", session: "big", user: "BATCH", client: "10.6.0.1"})
	stlInsert(t, f.conn, rows)
	total := uint64(len(rows))

	ans := f.get(t, nil, url.Values{"at": {stlTime(second.Add(time.Minute))}, "session": {"big"}, "limit": {"500"}})
	if ans.Summary.Total != total || !ans.Folded || len(ans.Phases) != 2 || ans.Phases[0].Kind != "read" || ans.Phases[1].Kind != "change" || ans.Summary.Sensitive != half {
		t.Fatalf("summary %+v folded %v phases %+v", ans.Summary, ans.Folded, ans.Phases)
	}
	if len(ans.Events) != 500 || !ans.Page.HasNewer || ans.Page.HasOlder {
		t.Fatalf("first page: %d events, page %+v", len(ans.Events), ans.Page)
	}
	// All pages: the order strictly ascending, no repeats, total = summary.
	key := ans.Key
	base := url.Values{"include": {"events"}, "session": {key.Session}, "server": {key.Server}, "from": {stlTime(key.From)}, "to": {stlTime(key.To)}, "limit": {"500"}}
	seen := map[string]bool{}
	var last *stlCursor
	page := ans
	pages := 0
	for {
		pages++
		for _, e := range page.Events {
			if seen[e.ID] {
				t.Fatalf("duplicate %s on page %d", e.ID, pages)
			}
			seen[e.ID] = true
			c, _ := stlParseCursor(e.Cursor)
			if last != nil && !stlLess(*last, *c) {
				t.Fatalf("order broken on page %d: %v !< %v", pages, last, c)
			}
			last = c
		}
		if !page.Page.HasNewer {
			break
		}
		q := url.Values{}
		for k, v := range base {
			q[k] = v
		}
		q.Set("after", page.Page.Newer)
		page = f.get(t, nil, q)
	}
	if uint64(len(seen)) != total {
		t.Fatalf("paged %d events in %d pages, total %d", len(seen), pages, total)
	}
	// Opening a phase: a page from the start of the second phase; one comes back with "older" and the gap of the first row is known.
	q := url.Values{}
	for k, v := range base {
		q[k] = v
	}
	q.Set("start", ans.Phases[1].From)
	q.Set("limit", "200")
	ph := f.get(t, nil, q)
	if len(ph.Events) != 200 || ph.Events[0].Verb != "UPDATE" || !ph.Page.HasOlder || ph.Events[0].GapMs < 3_000_000 {
		t.Fatalf("phase page: %d %s older=%v gap=%d", len(ph.Events), ph.Events[0].Verb, ph.Page.HasOlder, ph.Events[0].GapMs)
	}
	q.Del("start")
	q.Set("before", ph.Page.Older)
	back := f.get(t, nil, q)
	if len(back.Events) != 200 || back.Events[len(back.Events)-1].Verb != "SELECT" || !back.Page.HasNewer {
		t.Fatalf("older page: %d %+v", len(back.Events), back.Page)
	}
	// The export gives the screen's count.
	code, recs := f.export(t, &auth.User{Username: "root", Role: auth.RoleAdmin}, url.Values{"session": {key.Session}, "server": {key.Server}, "from": {stlTime(key.From)}, "to": {stlTime(key.To)}})
	if code != http.StatusOK || uint64(len(recs)-1) != total {
		t.Fatalf("export %d: %d rows, want %d", code, len(recs)-1, total)
	}
}

func stlLess(a, b stlCursor) bool {
	if !a.ts.Equal(b.ts) {
		return a.ts.Before(b.ts)
	}
	if a.rank != b.rank {
		return a.rank < b.rank
	}
	if !a.recv.Equal(b.recv) {
		return a.recv.Before(b.recv)
	}
	return a.id < b.id
}

// Performance protection: the event page and count queries use partition/primary key pruning with the time window and the session_id skip index.
func TestSessionTimelineQueriesUsePartitionAndIndex(t *testing.T) {
	_, conn := testGM(t)
	var rows []stlRow
	for _, m := range []time.Month{time.September, time.October, time.November} {
		for i := 0; i < 50; i++ {
			ts := time.Date(2026, m, 10, 10, 0, i, 0, time.UTC)
			rows = append(rows, stlRow{ts: ts, server: "10.1.1.1", session: "55", user: "ALI", client: "10.9.9.9", verb: "SELECT", sql: "SELECT 1"},
				stlRow{ts: ts, server: "10.1.1.1", session: fmt.Sprintf("other-%d", i), user: "X", client: "10.9.9.1", verb: "SELECT", sql: "SELECT 1"})
		}
	}
	stlInsert(t, conn, rows)
	k := stlKey{Session: "55", Server: "10.1.1.1", KeyedBy: "session", From: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC), To: time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC)}
	frag, args := k.where(k.From, k.To, "")
	evq, evArgs := stlFetchSQL(k, k.From, k.To, nil, false, 200)
	for name, q := range map[string]struct {
		sql  string
		args []any
	}{"events": {evq, evArgs}, "count": {`SELECT count()` + frag, args}} {
		if !strings.Contains(q.sql, "PREWHERE sql_timestamp >=") {
			t.Fatalf("%s: no time PREWHERE: %s", name, q.sql)
		}
		r, err := conn.Query(context.Background(), "EXPLAIN indexes = 1 "+strings.TrimSuffix(q.sql, stlSettings), q.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for r.Next() {
			var line string
			if err := r.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, strings.TrimSpace(line))
		}
		r.Close()
		text := strings.Join(plan, "\n")
		section := func(name string) string {
			i := strings.Index(text, "\n"+name+"\n")
			if i < 0 {
				return ""
			}
			rest := text[i+len(name)+2:]
			for _, next := range []string{"\nMinMax\n", "\nPartition\n", "\nPrimaryKey\n", "\nSkip\n"} {
				if j := strings.Index(rest, next); j >= 0 {
					rest = rest[:j]
				}
			}
			return rest
		}
		part := section("Partition")
		if !strings.Contains(part, "Parts: 1/") || strings.Contains(part, "Parts: 3/3") {
			t.Errorf("%s: the month partitions are not pruned:\n%s", name, text)
		}
		if pk := section("PrimaryKey"); !strings.Contains(pk, "sql_timestamp") {
			t.Errorf("%s: the primary key (sql_timestamp) is not used:\n%s", name, text)
		}
		if !strings.Contains(text, "idx_session_id") {
			t.Errorf("%s: the session id skip index is not applied:\n%s", name, text)
		}
	}
}

// Lab finding T1 (2.0.139): the timeline of a session whose server is known only by name (server_ip empty) must not come out empty; the server value the screens give
// is the asset (assetExpr), not the IP.
func TestSessionTimelineServerKnownOnlyByHostname(t *testing.T) {
	f := newSessionTimelineFixture(t)
	t0 := stlT0.Add(48 * time.Hour)
	var rows []stlRow
	for i, host := range []string{"SQLNODE01", "SQLNODE02"} {
		rows = append(rows,
			stlRow{ts: t0, reqType: "SESSION_CONNECT", host: host, session: "9001", user: "VELI", client: "10.9.9.9"},
			stlRow{ts: t0.Add(time.Second), host: host, session: "9001", user: "VELI", client: "10.9.9.9", verb: "SELECT", sql: "SELECT 1"},
			stlRow{ts: t0.Add(time.Duration(2+i) * time.Second), host: host, session: "9001", user: "VELI", client: "10.9.9.9", verb: "SELECT", sql: "SELECT 2"})
	}
	stlInsert(t, f.conn, rows)
	for _, q := range []url.Values{
		{"at": {stlTime(t0.Add(time.Second))}, "session": {"9001"}, "server": {"SQLNODE02"}},
		{"at": {stlTime(t0.Add(time.Second))}, "session": {"9001"}},
	} {
		ans := f.get(t, nil, q)
		want := "SQLNODE02"
		if q.Get("server") == "" {
			want = "SQLNODE01" // equidistant: first by name
		}
		if ans.Key.Server != want || ans.Summary.Total != 3 || len(ans.Events) != 3 || !ans.Summary.Reused || len(ans.Summary.Alternatives) != 1 {
			t.Fatalf("q %v: key %+v summary %+v events %d", q, ans.Key, ans.Summary, len(ans.Events))
		}
	}
}

// Lab finding T2 (2.0.139): an anchor truncated to the second opens the session that connected in the same second; not the PREVIOUS session carrying the same id.
func TestSessionTimelineSecondPrecisionAnchorPicksTheSessionOfThatSecond(t *testing.T) {
	f := newSessionTimelineFixture(t)
	t0 := stlT0.Add(72 * time.Hour)
	S := "10.7.7.7"
	msec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }
	stlInsert(t, f.conn, []stlRow{
		{ts: msec(-60000), reqType: "SESSION_CONNECT", server: S, session: "77", user: "ESKI", client: "10.9.9.1"},
		{ts: msec(-30000), server: S, session: "77", user: "ESKI", client: "10.9.9.1", verb: "SELECT", sql: "SELECT 'old'"},
		{ts: msec(2), reqType: "SESSION_DISCONNECT", server: S, session: "77", user: "ESKI", client: "10.9.9.1"},
		{ts: msec(5), reqType: "SESSION_CONNECT", server: S, session: "77", user: "YENI", client: "10.9.9.2"},
		{ts: msec(13), server: S, session: "77", user: "YENI", client: "10.9.9.2", verb: "SELECT", sql: "SELECT 'new'"},
	})
	ans := f.get(t, nil, url.Values{"at": {stlTime(t0)}, "session": {"77"}, "server": {S}})
	if ans.Summary.Total != 2 || len(ans.Events) != 2 || !ans.Key.From.Equal(msec(5)) {
		t.Fatalf("key %+v summary %+v events %s", ans.Key, ans.Summary, kinds(ans.Events))
	}
	// An anchor with millisecond precision is used as it is: the moment 1 ms earlier is the old session.
	ans = f.get(t, nil, url.Values{"at": {stlTime(msec(1))}, "session": {"77"}, "server": {S}})
	if !ans.Key.From.Equal(msec(-60000)) {
		t.Fatalf("ms anchor: key %+v", ans.Key)
	}
}

// FB8 (2.0.139): SQL Server reuses the SPID at once, so the previous session's disconnect carries the same millisecond as the next
// session's connect. The session keeps its own connect (2 events = ClickHouse), the previous disconnect is left out, and paging with the
// returned key (from/to/prev_disc_at) reads the same rows. A SPID reused hundreds of times around the anchor still finds its session.
func TestSessionTimelineSameMillisecondReuseKeepsTheConnect(t *testing.T) {
	f := newSessionTimelineFixture(t)
	t0 := stlT0.Add(96 * time.Hour)
	H := "SQLNODE01"
	var rows []stlRow
	// 1200 earlier logins of SPID 92 in the 24 h before the anchor (more than one boundary page), each ending where the next starts.
	cur := t0.Add(-20 * time.Hour)
	for i := 0; i < 1200; i++ {
		next := cur.Add(time.Minute)
		rows = append(rows, stlRow{ts: cur, reqType: "SESSION_CONNECT", host: H, session: "92", user: "SQLTELEMETRY", client: "10.0.0.5"},
			stlRow{ts: next, reqType: "SESSION_DISCONNECT", host: H, session: "92", user: "SQLTELEMETRY", client: "10.0.0.5"})
		cur = next
	}
	conn := t0.Add(668 * time.Millisecond)
	disc := t0.Add(4*time.Minute + 45572*time.Millisecond)
	rows = append(rows,
		stlRow{ts: conn, reqType: "SESSION_DISCONNECT", host: H, session: "92", user: "SQLTELEMETRY", client: "10.0.0.5"}, // previous session
		stlRow{ts: conn, reqType: "SESSION_CONNECT", host: H, session: "92", user: "SQLTELEMETRY", client: "10.0.0.5"},
		stlRow{ts: disc, reqType: "SESSION_DISCONNECT", host: H, session: "92", user: "SQLTELEMETRY", client: "10.0.0.5"},
		stlRow{ts: disc, reqType: "SESSION_CONNECT", host: H, session: "92", user: "SQLTELEMETRY", client: "10.0.0.5"}, // next session
	)
	stlInsert(t, f.conn, rows)
	for _, at := range []time.Time{t0, conn} { // second-precision anchor (the mind map) and the exact connect time
		ans := f.get(t, nil, url.Values{"at": {stlTime(at)}, "session": {"92"}, "server": {H}})
		if ans.Summary.Total != 2 || kinds(ans.Events) != "connect:,disconnect:" || !ans.Key.From.Equal(conn) || !ans.Key.To.Equal(disc) ||
			ans.Key.PrevDiscAt == nil || !ans.Key.PrevDiscAt.Equal(conn) || ans.Key.NextConnAt == nil || !ans.Key.NextConnAt.Equal(disc) {
			t.Fatalf("at %v: key %+v summary %+v events %s", at, ans.Key, ans.Summary, kinds(ans.Events))
		}
		// The returned key pages the same session.
		again := f.get(t, nil, url.Values{"session": {"92"}, "server": {H}, "from": {stlTime(ans.Key.From)}, "to": {stlTime(ans.Key.To)},
			"prev_disc_at": {stlTime(*ans.Key.PrevDiscAt)}, "next_conn_at": {stlTime(*ans.Key.NextConnAt)}})
		if again.Summary.Total != 2 || len(again.Events) != 2 {
			t.Fatalf("paged: %+v %s", again.Summary, kinds(again.Events))
		}
	}
}
