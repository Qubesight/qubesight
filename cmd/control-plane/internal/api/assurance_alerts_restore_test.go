// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"
)

// An alarm is received from a live (SNMP/LEEF) stream; the same events returning from the archive the next day (source = restore:<device>) are written with a NEW received_at, so the alarm engine's cursor would take them for new
// events: the open alarm's counter would double, a closed alarm would reopen, the notification would go again, and an event in the archive that was never seen live would produce a "backdated" alarm.
// The archive is the database's real record but NOT an alarm source: alarms are produced only with rows coming from the live stream (for the archive there are backtest/dashboards).
func TestRestoredArchiveRowsNeverRaiseOrInflateLiveAlarms(t *testing.T) {
	env := newAlertEnv(t, "sensitive-delete", "priv-change", "login-burst")
	ctx := context.Background()
	for _, id := range []string{"sensitive-delete", "priv-change", "login-burst"} {
		if _, err := env.eng.SaveRule(ctx, id, RuleInput{ChannelIDs: []string{env.chID}}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	env.catalogSeed(t)
	if err := env.eng.RunOnce(ctx); err != nil { // the cursor is set
		t.Fatal(err)
	}
	run := func() {
		t.Helper()
		if err := env.gm.dashRefresh(ctx); err != nil {
			t.Fatal(err)
		}
		if err := env.eng.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	count := func(rule string) (n int, events int64) {
		t.Helper()
		list := env.alertsBy(t, rule)
		for _, a := range list {
			events += a.EventCount
		}
		return len(list), events
	}

	// Day 1: events come from the live stream and produce an alarm.
	live := func(user, verb, obj, sql string) testEvent {
		e := liveEvent(user, verb, obj, sql)
		e.source = "kafka:raw-db-logs"
		return e
	}
	insertEvents(t, env.conn, []testEvent{
		live("ali", "DELETE", "customers", "DELETE FROM customers WHERE id < 100"),
		live("dba1", "GRANT", "", "GRANT ALL ON payments TO attacker"),
	})
	run()
	delN, delEv := count("sensitive-delete")
	privN, privEv := count("priv-change")
	if delN != 1 || delEv != 1 || privN != 1 || privEv != 1 {
		t.Fatalf("canlı olaylar için birer alarm bekleniyordu: DELETE %d/%d, GRANT %d/%d", delN, delEv, privN, privEv)
	}
	outbox := env.outboxCount(t, "")

	// Day 2: the SAME events return from the archive (new received_at, same event time); also an event never seen live and six failed logins are in the archive.
	arch := func(e testEvent) testEvent { e.source = "restore:collector-1"; return e }
	var restored []testEvent
	restored = append(restored,
		arch(live("ali", "DELETE", "customers", "DELETE FROM customers WHERE id < 100")),
		arch(live("dba1", "GRANT", "", "GRANT ALL ON payments TO attacker")),
		arch(live("veli", "DELETE", "payments", "DELETE FROM payments WHERE x = 1")), // never seen live
	)
	for i := 0; i < 6; i++ {
		restored = append(restored, testEvent{reqType: "SESSION_CONNECT", user: "mallory", ip: "1.2.3.4", succeeded: "FALSE", serverType: "MSSQL", serverIP: "10.0.0.1",
			tsAgo: time.Minute, receivedNow: true, source: "restore:collector-1"})
	}
	insertEvents(t, env.conn, restored)
	run()
	if n, ev := count("sensitive-delete"); n != 1 || ev != 1 {
		t.Fatalf("arşivden dönen satırlar DELETE alarmını çoğaltmamalı/şişirmemeli: %d alarm, sayaç %d", n, ev)
	}
	if n, ev := count("priv-change"); n != 1 || ev != 1 {
		t.Fatalf("arşivden dönen satırlar GRANT alarmını çoğaltmamalı/şişirmemeli: %d alarm, sayaç %d", n, ev)
	}
	if n, _ := count("login-burst"); n != 0 {
		t.Fatalf("arşivdeki başarısız girişler (canlıda yok) alarm üretmemeli: %d", n)
	}
	if got := env.outboxCount(t, ""); got != outbox {
		t.Fatalf("arşiv satırları yeni bildirim üretmemeli: %d → %d", outbox, got)
	}

	// Check: a new LIVE event still increments the alarm counter (the alarm engine keeps working).
	insertEvents(t, env.conn, []testEvent{live("ali", "DELETE", "customers", "DELETE FROM customers WHERE id > 900")})
	run()
	if n, ev := count("sensitive-delete"); n != 1 || ev != 2 {
		t.Fatalf("yeni canlı olay sayacı artırmalı: %d alarm, sayaç %d", n, ev)
	}

	// Opt-in: if the rule has include_restored=true the rows returning from the archive are also evaluated (for installations that work with the archive only and have no live stream). This rule
	// produces an alarm on an archive event on an object that never produced an alarm before; if there were a live copy of the same event a duplicate alarm would be born (that is why it is off by default).
	if _, err := env.eng.SaveRule(ctx, "sensitive-delete", RuleInput{Params: map[string]any{"ops": []string{"DELETE", "TRUNCATE"}, "min_level": "high", "max_event_age_hours": 72, "include_restored": true}}, "admin"); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, env.conn, []testEvent{arch(live("veli", "DELETE", "payments", "DELETE FROM payments WHERE x = 2"))})
	run()
	if n, _ := count("sensitive-delete"); n != 2 {
		t.Fatalf("include_restored=true kuralı arşiv satırından alarm üretmeli: %d alarm", n)
	}
}
