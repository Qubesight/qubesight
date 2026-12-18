// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"
)

func legacyLoginFailedUnpairedExc(cond string) string {
	return fmt.Sprintf(`(%s AND NOT (session_id != '' AND session_id IN (SELECT session_id FROM global_db_activity_logs
		WHERE %s AND session_id != '' AND sql_timestamp >= %s AND sql_timestamp <= %s)))`,
		loginFailedExc, loginFailedSession, loginTSBound("min", cond, loginFailedExc), loginTSBound("max", cond, loginFailedExc))
}

// TestLoginAttemptCondEqualsLegacy: login_attempt (failed / success / all) and the exception condition with no partner, with the single-scan bounds and the redundant
// branch dropped, select the same rows as the old expressions. Fixture: paired and unpaired exceptions, a session row outside the window, an empty window, a '?' user.
func TestLoginAttemptCondEqualsLegacy(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	at := func(m int) string { return now.Add(-time.Duration(m) * time.Minute).Format("2006-01-02 15:04:05.000") }
	insertEvents(t, conn, []testEvent{
		{ts: at(300), reqType: "SESSION_CONNECT", user: "outside", verb: "CONNECT", succeeded: "FALSE", sessionID: "P1"}, // session row outside the window
		{ts: at(100), reqType: "EXCEPTION", user: "?", errText: "LOGIN_FAILED: TNS-12505", sessionID: "P1"},              // its partner is outside the window but not within 1 hour
		{ts: at(90), reqType: "SESSION_CONNECT", user: "p2", verb: "CONNECT", succeeded: "FALSE", sessionID: "P2"},
		{ts: at(89), reqType: "EXCEPTION", user: "p2", errText: "LOGIN_FAILED: bad", sessionID: "P2"}, // paired
		{ts: at(80), reqType: "EXCEPTION", user: "?", errText: "LOGIN_FAILED: TNS", sessionID: "P3"},  // unpaired
		{ts: at(70), reqType: "EXCEPTION", user: "x", errText: "ORA-00001", sessionID: "P4"},          // not a login failure
		{ts: at(60), reqType: "DB_SQL", user: "s1", verb: "SELECT", sql: "select 1", sessionID: "S1"},
		{ts: at(59), reqType: "DB_SQL", user: "s1", verb: "SELECT", sql: "select 2", sessionID: "S1"},
		{ts: at(50), reqType: "SESSION_CONNECT", user: "ok", verb: "CONNECT", succeeded: "TRUE", sessionID: "S2"},
		{ts: at(49), reqType: "DB_SQL", user: "ok", verb: "SELECT", sql: "select 3", sessionID: "S2"},
		{ts: at(40), reqType: "DB_ACCESS", user: "acc", verb: "SELECT", objects: "t", sessionID: "S3"},
		{ts: at(30), reqType: "EXCEPTION", user: "z", errText: "LOGIN_FAILED: x", sessionID: ""},
	})
	windows := [][2]time.Duration{{200 * time.Minute, 0}, {95 * time.Minute, 20 * time.Minute}, {75 * time.Minute, 65 * time.Minute}, {10 * time.Minute, 0}}
	ids := func(cond string) []string {
		rows, err := conn.Query(ctx, "SELECT toString(log_id) FROM global_db_activity_logs FINAL WHERE "+cond+" ORDER BY sql_timestamp, log_id")
		if err != nil {
			t.Fatalf("%.300v", err)
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	nonEmpty := 0
	for _, w := range windows {
		from, to := now.Add(-w[0]).Format("2006-01-02 15:04:05"), now.Add(-w[1]).Format("2006-01-02 15:04:05")
		window := "sql_timestamp >= toDateTime64('" + from + "', 3) AND sql_timestamp <= toDateTime64('" + to + "', 3)"
		_ = gm
		// exception with no partner
		oldU, newU := ids(window+" AND "+legacyLoginFailedUnpairedExc(window)), ids(window+" AND "+loginFailedUnpairedExc(window))
		if !reflect.DeepEqual(oldU, newU) {
			t.Errorf("pencere %v eşsiz istisna: eski %v yeni %v", w, oldU, newU)
		}
		// all: old expression (three branches) with the new (redundant branch dropped)
		first := reportLoginAttemptCond("all", from, to)
		legacyAll := "(request_type = 'SESSION_CONNECT' OR " + first[len("(request_type = 'SESSION_CONNECT' OR "):len(first)-len(" OR "+loginFailedUnpairedExc(window)+")")] + " OR (" + loginFailedSession + " OR " + legacyLoginFailedUnpairedExc(window) + "))"
		o, n := ids(window+" AND "+legacyAll), ids(window+" AND "+first)
		if !reflect.DeepEqual(o, n) {
			t.Errorf("pencere %v all: eski %v yeni %v", w, o, n)
		}
		if len(n) > 0 {
			nonEmpty++
		}
		// failed
		of, nf := ids(window+" AND ("+loginFailedSession+" OR "+legacyLoginFailedUnpairedExc(window)+")"), ids(window+" AND "+reportLoginAttemptCond("failed", from, to))
		if !reflect.DeepEqual(of, nf) {
			t.Errorf("pencere %v failed: eski %v yeni %v", w, of, nf)
		}
	}
	if nonEmpty < 2 {
		t.Fatal("fixture yetersiz")
	}
}

// TestLoginAttemptBench: does NOT RUN in CI (QS_REPORT_BENCH=1). login_attempt=all count: the old and new condition time.
func TestLoginAttemptBench(t *testing.T) {
	if os.Getenv("QS_REPORT_BENCH") != "1" {
		t.Skip("QS_REPORT_BENCH=1 ile çalışır")
	}
	_, conn := testGM(t)
	ctx := context.Background()
	n := 1000000
	if err := conn.Exec(ctx, fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, verb, sql_query, succeeded, error, source, db_user, session_id)
		SELECT generateUUIDv4(), now64(3), now64(3) - toIntervalSecond(intDiv(number, 10)) - toIntervalHour(1),
		  multiIf(number %% 50 = 0, 'SESSION_CONNECT', number %% 97 = 0, 'EXCEPTION', 'DB_SQL'), 'SELECT', concat('SELECT ', toString(rand()), repeat('x', 400)),
		  if(number %% 100 = 0, 'FALSE', 'TRUE'), if(number %% 97 = 0, 'LOGIN_FAILED: x', ''), 'live', concat('u', toString(number %% 50)), concat('S', toString(intDiv(number, 7)))
		FROM numbers(%d)`, n)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	from, to := now.Add(-48*time.Hour).Format("2006-01-02 15:04:05"), now.Format("2006-01-02 15:04:05")
	window := "sql_timestamp >= toDateTime64('" + from + "', 3) AND sql_timestamp <= toDateTime64('" + to + "', 3)"
	newCond := reportLoginAttemptCond("all", from, to)
	oldCond := "(request_type = 'SESSION_CONNECT' OR " + newCond[len("(request_type = 'SESSION_CONNECT' OR "):len(newCond)-len(" OR "+loginFailedUnpairedExc(window)+")")] + " OR (" + loginFailedSession + " OR " + legacyLoginFailedUnpairedExc(window) + "))"
	for _, c := range []struct{ name, cond string }{{"eski", oldCond}, {"yeni", newCond}} {
		best, cnt := time.Hour, uint64(0)
		for i := 0; i < 3; i++ {
			s := time.Now()
			if err := conn.QueryRow(ctx, "SELECT count() FROM global_db_activity_logs FINAL WHERE "+window+" AND "+c.cond).Scan(&cnt); err != nil {
				t.Fatalf("%.300v", err)
			}
			if d := time.Since(s); d < best {
				best = d
			}
		}
		t.Logf("%d satır login_attempt=all %s: %v (%d satır)", n, c.name, best.Round(time.Millisecond), cnt)
	}
}
