// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The definition comes from one place: the summary table and raw table expressions cover both records (session row + Guardium exception).
func TestLoginFailedDefinitionCoversSessionRowsAndGuardiumExceptions(t *testing.T) {
	for name, expr := range map[string]string{"dashLoginFailed": dashLoginFailed, "loginFailedRow": loginFailedRow, "loginFailedRaw": loginFailedRaw("1"), "loginFailedAgg": loginFailedAgg()} {
		if !strings.Contains(expr, "SESSION_CONNECT") {
			t.Errorf("%s oturum satırlarını kapsamıyor: %s", name, expr)
		}
		if name == "dashLoginFailed" {
			if !strings.Contains(expr, "'"+dashLoginFailedType+"'") {
				t.Errorf("%s türetilmiş LOGIN_FAILED türünü kapsamıyor: %s", name, expr)
			}
			continue
		}
		if !strings.Contains(expr, "startsWith(error, 'LOGIN_FAILED')") {
			t.Errorf("%s Guardium giriş hatası istisnasını kapsamıyor: %s", name, expr)
		}
	}
	// the partner search is limited to the rows of the condition (the whole raw table is not scanned)
	if q := loginFailedRaw("COND_X"); strings.Count(q, "COND_X") != 2 {
		t.Errorf("eş araması koşulla sınırlanmalı: %s", q)
	}
	if got := loginUserKey("db_user"); got != "if(db_user IN ('', '?'), '', db_user)" {
		t.Errorf("bilinmeyen kullanıcı anahtarı: %s", got)
	}
}

// Lab (2026-10-23): failed logins were 0 everywhere on the dashboards; Guardium failed logins arrive as EXCEPTION / 'LOGIN_FAILED: ...' / user "?"
// and only SESSION_CONNECT was counted. Guardium mostly writes an attempt as two rows (failed session + exception of the same session): it must be counted once.
func TestFailedLoginsCountGuardiumLoginFailedExceptionsOnce(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	evs := []testEvent{
		// Guardium: the same attempt as two records (session + exception) -> 1
		{ts: "2026-10-01 10:00:00", reqType: "SESSION_CONNECT", user: "?", ip: "10.0.0.9", succeeded: "FALSE", sessionID: "g1"},
		{ts: "2026-10-01 10:00:01", reqType: "EXCEPTION", user: "?", ip: "10.0.0.9", succeeded: "FALSE", sessionID: "g1", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: ORA-01017"},
		// Guardium: exception with no session and an empty user -> 1
		{ts: "2026-10-01 10:30:00", reqType: "EXCEPTION", user: "", ip: "10.0.0.6", succeeded: "FALSE", sessionID: "-", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: 1129"},
		// Filebeat/RDS form: failed session row -> 1
		{ts: "2026-10-01 11:00:00", reqType: "SESSION_CONNECT", user: "bob", ip: "10.0.0.7", succeeded: "0", sessionID: "b1"},
		// successful login and a non-login error: not a failed login
		{ts: "2026-10-01 11:05:00", reqType: "SESSION_CONNECT", user: "ali", ip: "10.0.0.8", sessionID: "a1"},
		{ts: "2026-10-01 11:06:00", reqType: "EXCEPTION", user: "ali", ip: "10.0.0.8", succeeded: "FALSE", sessionID: "a1", rule: "SQL_ERROR", errText: "SQL_ERROR: ORA-00942"},
	}
	// TNS-12505 shower: user "?", same IP, 6 attempts in 10 minutes (each a separate session, unpaired) -> 6 and brute force
	for i, sid := range []string{"e1", "e2", "e3", "e4", "e5", "e6"} {
		evs = append(evs, testEvent{ts: "2026-10-01 12:59:5" + string(rune('0'+i)), reqType: "EXCEPTION", user: "?", ip: "10.0.0.5", succeeded: "FALSE", sessionID: sid,
			rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: TNS-12505"})
	}
	insertEvents(t, conn, evs)
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rg := dashRange{From: parseTS(t, "2026-10-01 00:00:00"), To: parseTS(t, "2026-10-02 00:00:00")}

	// Denetim panosu
	d, err := gm.buildAuditDash(ctx, rg)
	if err != nil {
		t.Fatal(err)
	}
	if d["logins_failed"].(uint64) != 9 || d["logins_ok"].(uint64) != 1 {
		t.Fatalf("giriş sayıları: başarılı %v başarısız %v (beklenen 1 / 9)", d["logins_ok"], d["logins_failed"])
	}
	failedBy := map[string]uint64{}
	for _, r := range d["failed_logins_by_user"].([]dashNameCount) {
		failedBy[r.Name] = r.Count
	}
	if len(failedBy) != 2 || failedBy["(bilinmeyen)"] != 8 || failedBy["bob"] != 1 {
		t.Fatalf("kullanıcı bazında başarısız girişler: %v (beklenen (bilinmeyen) 8, bob 1)", failedBy)
	}
	loginsBy := map[string]uint64{}
	for _, r := range d["logins_by_user"].([]dashNameCount) {
		loginsBy[r.Name] = r.Count
	}
	if loginsBy["(bilinmeyen)"] != 8 || loginsBy["ali"] != 1 || loginsBy["?"] != 0 || loginsBy[""] != 0 {
		t.Fatalf("kullanıcı bazında girişler: %v", loginsBy)
	}

	// Security dashboard: KPI, brute force (user "?" -> per IP) and threat actor
	s, err := gm.buildSecurityDash(ctx, rg, false)
	if err != nil {
		t.Fatal(err)
	}
	if s["failed_logins"].(uint64) != 9 {
		t.Fatalf("güvenlik panosu başarısız giriş: %v (beklenen 9)", s["failed_logins"])
	}
	for _, c := range s["categories"].([]map[string]interface{}) {
		if c["key"] == "brute_force" && c["count"].(int) != 6 {
			t.Fatalf("kaba kuvvet: %v (beklenen 6: 10.0.0.5'ten 10 dakikada 6 deneme)", c["count"])
		}
	}
	var unknown *secActor
	for _, a := range s["threat_actors"].([]*secActor) {
		if a.User == "(bilinmeyen)" {
			unknown = a
		}
	}
	if unknown == nil || unknown.FailedLogins != 8 || unknown.Categories["brute_force"] != 6 {
		t.Fatalf("tehdit aktörü (bilinmeyen): %+v", unknown)
	}

	// The "Investigate events" list is the same as the count on the dashboard
	for key, want := range map[string]uint64{"failed_logins": 9, "brute_force": 6} {
		rec := httptest.NewRecorder()
		gm.SecurityEventsHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/events?key="+key+"&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z", nil))
		var body struct {
			Total uint64 `json:"total"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Total != want {
			t.Fatalf("%s olay listesi: %d %s (beklenen %d)", key, rec.Code, rec.Body.String(), want)
		}
	}
	// Grouped view: the same 6 attempts apart from time (and session) as a single row x6; their times separately, paged. The source_file column is added on open.
	ensureRestoreColumnsForTest(t, conn)
	rec := httptest.NewRecorder()
	gm.SecurityEventsHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/events?key=brute_force&group=1&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z", nil))
	var grouped struct {
		Total       uint64        `json:"total"`
		GroupsTotal uint64        `json:"groups_total"`
		Groups      []secGroupRow `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &grouped); err != nil || grouped.Total != 6 || grouped.GroupsTotal != 1 || len(grouped.Groups) != 1 {
		t.Fatalf("gruplu kaba kuvvet: %d %s", rec.Code, rec.Body.String())
	}
	g := grouped.Groups[0]
	if g.Count != 6 || g.Sessions != 6 || g.IP != "10.0.0.5" || g.First != "2026-10-01 12:59:50" || g.Last != "2026-10-01 12:59:55" || g.Time != g.Last || g.Group == "" {
		t.Fatalf("grup: %+v", g)
	}
	rec = httptest.NewRecorder()
	gm.SecurityEventsHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/events?key=brute_force&gk="+g.Group+"&limit=4&offset=0&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z", nil))
	var times struct {
		Total uint64   `json:"total"`
		Times []string `json:"times"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &times); err != nil || times.Total != 6 || len(times.Times) != 4 || times.Times[0] != "2026-10-01 12:59:55" || times.Times[3] != "2026-10-01 12:59:52" {
		t.Fatalf("grup zamanları: %d %s", rec.Code, rec.Body.String())
	}
	// Different contents are separate groups: all failed logins (9 events) form 4 groups (6-attempt TNS shower + 3 different attempts).
	rec = httptest.NewRecorder()
	gm.SecurityEventsHandler(rec, httptest.NewRequest("GET", "/api/v1/analytics/dash/events?key=failed_logins&group=1&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &grouped); err != nil || grouped.Total != 9 || grouped.GroupsTotal != 4 {
		t.Fatalf("gruplu başarısız girişler: %d %s", rec.Code, rec.Body.String())
	}
	var sum uint64
	for _, g := range grouped.Groups {
		sum += g.Count
	}
	if sum != 9 {
		t.Fatalf("grup sayılarının toplamı %d, beklenen 9", sum)
	}
}

// Guardium writes the two records a few seconds apart and in undetermined order. If the exception was processed in a summary round before the session row it is counted
// as "unpaired" at that moment; when the session row arrives the day is repaired and the attempt is still counted once.
func TestFailedLoginPairSplitAcrossRollupSlicesIsCountedOnce(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{{ts: "2026-10-01 10:00:01", reqType: "EXCEPTION", user: "?", ip: "10.0.0.9", succeeded: "FALSE", sessionID: "g1",
		rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: ORA-01017", receivedAgo: 10 * time.Minute}})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	rg := dashRange{From: parseTS(t, "2026-10-01 00:00:00"), To: parseTS(t, "2026-10-02 00:00:00")}
	failed := func() uint64 {
		d, err := gm.buildAuditDash(ctx, rg)
		if err != nil {
			t.Fatal(err)
		}
		return d["logins_failed"].(uint64)
	}
	if n := failed(); n != 1 {
		t.Fatalf("yalnız istisna: %d (beklenen 1)", n)
	}
	insertEvents(t, conn, []testEvent{{ts: "2026-10-01 10:00:00", reqType: "SESSION_CONNECT", user: "?", ip: "10.0.0.9", succeeded: "FALSE", sessionID: "g1",
		receivedAgo: time.Minute}})
	if err := gm.dashRefresh(ctx); err != nil { // inserts the session row, writes the exception's day to the repair queue
		t.Fatal(err)
	}
	if err := gm.dashRefresh(ctx); err != nil { // rebuilds the day from the raw table
		t.Fatal(err)
	}
	if n := failed(); n != 1 {
		t.Fatalf("eşli deneme %d kez sayıldı (beklenen 1)", n)
	}
	var queued, hits uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM dash_repair_queue").Scan(&queued)
	_ = conn.QueryRow(ctx, "SELECT count() FROM dash_sec_hits WHERE detector = 'failed_login'").Scan(&hits)
	if queued != 0 || hits != 1 {
		t.Fatalf("onarım kuyruğu %d (beklenen 0), başarısız giriş isabeti %d (beklenen 1)", queued, hits)
	}
}

// Days summarized before installation (old definition: exceptions were not counted) are rebuilt once; the windows of the last 30 days show the correct count.
func TestFailedLoginBackfillRebuildsRecentDaysOnce(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{tsAgo: 2 * time.Hour, reqType: "EXCEPTION", user: "?", ip: "10.0.0.5", succeeded: "FALSE", sessionID: "e1", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: TNS-12505"},
		{tsAgo: 3 * time.Hour, reqType: "SESSION_CONNECT", user: "bob", ip: "10.0.0.7", succeeded: "FALSE", sessionID: "b1"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	// State left by the old version: the exception is not a failed login in the summaries, no backfill marker.
	for _, q := range []string{
		"ALTER TABLE dash_facts_hourly DELETE WHERE request_type = 'LOGIN_FAILED' SETTINGS mutations_sync = 2",
		"ALTER TABLE dash_sec_hits DELETE WHERE detector = 'failed_login' AND db_user = '?' SETTINGS mutations_sync = 2",
		"ALTER TABLE dash_meta DELETE WHERE k = 'login_failed_v1' SETTINGS mutations_sync = 2",
	} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rg := dashRange{From: time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Hour), To: time.Now().UTC().Truncate(time.Hour).Add(time.Hour)}
	counts := func() (uint64, uint64) {
		d, err := gm.buildAuditDash(ctx, rg)
		if err != nil {
			t.Fatal(err)
		}
		s, err := gm.buildSecurityDash(ctx, rg, false)
		if err != nil {
			t.Fatal(err)
		}
		return d["logins_failed"].(uint64), s["failed_logins"].(uint64)
	}
	if a, s := counts(); a != 1 || s != 1 {
		t.Fatalf("ön koşul: eski özetler yalnız oturum satırını sayar (denetim %d, güvenlik %d)", a, s)
	}
	if err := gm.dashRefresh(ctx); err != nil { // marks and repairs
		t.Fatal(err)
	}
	if a, s := counts(); a != 2 || s != 2 {
		t.Fatalf("geri doldurmadan sonra denetim %d, güvenlik %d (beklenen 2 / 2)", a, s)
	}
	// does not run again: the marker is persistent
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	var queued uint64
	_ = conn.QueryRow(ctx, "SELECT count() FROM dash_repair_queue").Scan(&queued)
	if a, s := counts(); a != 2 || s != 2 || queued != 0 {
		t.Fatalf("ikinci turdan sonra denetim %d, güvenlik %d, kuyruk %d", a, s, queued)
	}
}

// Person map: a user's failed logins are counted with paired records deduplicated; a session that has an exception is marked "login failed".
func TestMindmapCountsGuardiumLoginFailedExceptions(t *testing.T) {
	gm, conn := testGM(t)
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", reqType: "SESSION_CONNECT", user: "scott", ip: "10.1.1.1", succeeded: "FALSE", sessionID: "s1"},
		{ts: "2026-10-01 10:00:02", reqType: "EXCEPTION", user: "scott", ip: "10.1.1.1", succeeded: "FALSE", sessionID: "s1", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: ORA-01017"},
		{ts: "2026-10-01 10:05:00", reqType: "EXCEPTION", user: "scott", ip: "10.1.1.1", succeeded: "FALSE", sessionID: "s2", rule: "LOGIN_FAILED", errText: "LOGIN_FAILED: ORA-28000"},
		{ts: "2026-10-01 10:10:00", reqType: "SESSION_CONNECT", user: "scott", ip: "10.1.1.1", sessionID: "s3"},
	})
	if err := gm.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: gm}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	f := &mmFixture{a: a}
	var raw map[string]json.RawMessage
	f.get(t, f.a.MindmapUserHandler, "/api/v1/analytics/mindmap/user?user=scott&"+mmWindow, &raw)
	var profile map[string]any
	_ = json.Unmarshal(raw["profile"], &profile)
	if profile["failed_logins"].(float64) != 2 {
		t.Fatalf("başarısız giriş (s1 oturum+istisna bir kez, s2 yalnız istisna): %v", profile)
	}
	var sessions []mmSession
	_ = json.Unmarshal(raw["sessions"], &sessions)
	failed := map[string]bool{}
	for _, s := range sessions {
		failed[s.ID] = s.LoginFailed
	}
	if !failed["s1"] || !failed["s2"] || failed["s3"] {
		t.Fatalf("oturumların giriş başarısız işareti: %v", failed)
	}
	var users struct {
		Users []mmUserRow `json:"users"`
	}
	f.get(t, f.a.MindmapUsersHandler, "/api/v1/analytics/mindmap/users?"+mmWindow, &users)
	if len(users.Users) != 1 || users.Users[0].Violations != 2 {
		t.Fatalf("kişi listesinde istisnalar (eşli + eşsiz) ihlal/istisna sayısında kalmalı: %+v", users.Users)
	}
}
