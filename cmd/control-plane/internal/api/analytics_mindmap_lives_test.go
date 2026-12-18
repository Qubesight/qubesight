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
)

// FB9 (2.0.139): SQL Server reuses SPIDs, so grouping by session id merged hundreds of logins into one 26-hour "no end record" node.
// A session is one connect..disconnect of the id on one server; a new connect starts a new session, also when the previous disconnect
// carries the same millisecond. Each node's events are read within its own life.
func TestMindmapReusedSessionIDSplitsIntoLives(t *testing.T) {
	gm, conn := testGM(t)
	ev := func(ts, typ, srv, sqlText string) testEvent {
		e := testEvent{ts: ts, reqType: typ, user: "telem", ip: "10.0.0.5", serverHost: srv, db: "master", sessionID: "92"}
		if typ == "" {
			e.verb, e.sql = strings.Fields(sqlText)[0], sqlText
		}
		return e
	}
	insertEvents(t, conn, []testEvent{
		ev("2026-10-01 10:00:00", "SESSION_CONNECT", "SQLNODE01", ""),
		ev("2026-10-01 10:00:01", "", "SQLNODE01", "SELECT 'life 1'"),
		ev("2026-10-01 10:04:00", "SESSION_DISCONNECT", "SQLNODE01", ""),
		ev("2026-10-01 10:04:00", "SESSION_CONNECT", "SQLNODE01", ""), // reused in the same millisecond
		ev("2026-10-01 10:04:02", "", "SQLNODE01", "SELECT 'life 2a'"),
		ev("2026-10-01 10:04:03", "", "SQLNODE01", "UPDATE t SET x = 1"),
		ev("2026-10-01 10:09:00", "SESSION_DISCONNECT", "SQLNODE01", ""),
		ev("2026-10-01 11:00:00", "SESSION_CONNECT", "SQLNODE01", ""),
		ev("2026-10-01 11:00:05", "", "SQLNODE01", "SELECT 'life 3, still open'"),
		ev("2026-10-01 10:05:00", "SESSION_CONNECT", "SQLNODE02", ""), // the same id on the other replica
		ev("2026-10-01 10:05:01", "", "SQLNODE02", "SELECT 'other server'"),
		ev("2026-10-01 10:06:00", "SESSION_DISCONNECT", "SQLNODE02", ""),
	})
	if err := gm.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: gm}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	f := &mmFixture{a: a}

	var raw map[string]json.RawMessage
	f.get(t, a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?user=telem&"+mmWindow, &raw)
	var sessions []mmSession
	var total uint64
	_ = json.Unmarshal(raw["sessions"], &sessions)
	_ = json.Unmarshal(raw["sessions_total"], &total)
	if len(sessions) != 4 || total != 4 {
		t.Fatalf("want 4 sessions (3 lives on SQLNODE01, 1 on SQLNODE02), got %d (total %d): %+v", len(sessions), total, sessions)
	}
	// The person picker, the sources of the person and the totals count the same sessions (one per connect), not the one distinct id.
	var picker struct {
		Users []mmUserRow `json:"users"`
	}
	f.get(t, a.MindmapUsersHandler, "/api/v1/analytics/mindmap/users?"+mmWindow, &picker)
	if len(picker.Users) != 1 || picker.Users[0].User != "telem" || picker.Users[0].Sessions != 4 {
		t.Fatalf("person picker sessions: want telem 4, got %+v", picker.Users)
	}
	var srcs []mmSource
	_ = json.Unmarshal(raw["sources"], &srcs)
	if len(srcs) != 1 || srcs[0].Sessions != 4 {
		t.Fatalf("sources sessions: want 4, got %+v", srcs)
	}
	keys := map[string]bool{}
	byOpen := map[string]mmSession{}
	for _, s := range sessions {
		if s.ID != "92" || keys[s.Key] {
			t.Fatalf("id / unique key: %+v", s)
		}
		keys[s.Key] = true
		byOpen[s.OpenedAt+"@"+s.EventsServer] = s
	}
	l1, l2, l3, other := byOpen["2026-10-01T10:00:00Z@SQLNODE01"], byOpen["2026-10-01T10:04:00Z@SQLNODE01"], byOpen["2026-10-01T11:00:00Z@SQLNODE01"], byOpen["2026-10-01T10:05:00Z@SQLNODE02"]
	if l1.Queries != 1 || l1.Status != "closed" || l1.ClosedAt == nil || *l1.ClosedAt != "2026-10-01T10:04:00Z" || l1.ClosedApprox || !l1.LoginSeen {
		t.Fatalf("life 1: %+v", l1)
	}
	if l2.Queries != 2 || l2.Status != "closed" || *l2.ClosedAt != "2026-10-01T10:09:00Z" || l2.DurationSec != 300 || len(l2.Ops) != 2 || l2.EventsFrom != "2026-10-01T10:04:00.000Z" {
		t.Fatalf("life 2 (connect in the previous disconnect's millisecond): %+v", l2)
	}
	if l3.Queries != 1 || l3.Status != "no_end" || other.Queries != 1 || other.Status != "closed" {
		t.Fatalf("life 3 / other server: %+v / %+v", l3, other)
	}

	// The node's events: only its own life on its own server.
	var ans mmEventsAnswer
	q := url.Values{"user": {"telem"}, "session": {"92"}, "session_from": {l2.EventsFrom}, "session_to": {l2.EventsTo}, "session_server": {l2.EventsServer}}
	f.get(t, a.MindmapEventsHandler, "/api/v1/analytics/mindmap/events?"+q.Encode()+"&"+mmWindow, &ans)
	if ans.Total != 2 || !strings.Contains(ans.Events[0].SQL, "life 2a") {
		t.Fatalf("life 2 events: %+v", ans)
	}
	rec := httptest.NewRecorder()
	a.MindmapEventsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/analytics/mindmap/events?user=telem&session=92&session_from=x&session_to=y&"+mmWindow, nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "session_from and session_to") {
		t.Fatalf("bad bounds: %d %s", rec.Code, rec.Body)
	}
}
