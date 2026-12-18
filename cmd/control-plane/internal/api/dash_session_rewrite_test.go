// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"testing"
	"time"
)

// In restored Guardium days the session-open rows are first written without a user, then rewritten with the SAME log_id when the session fields are enriched
// (lab 2026-11-19: ADMINISTRATOR 55, @PROJECTOR 16, @INDEX 11 named in the raw table, empty user in the summary; user list 254 instead of 199). The incremental round adds a session
// only with its first version; the summary must hold with the newest version (raw FINAL).
func (e *integrityEnv) sessionConnect(t *testing.T, id int, ts, recv time.Time, user, ip, dbName string) {
	t.Helper()
	if err := e.raw.Exec(e.ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, db_user, db_name, request_type, source, succeeded, session_id)
		VALUES (?, ?, 'guardium:collector5', ?, ?, ?, ?, 'SESSION_CONNECT', 'restore:collector5', '1', ?)`,
		fmt.Sprintf("00000000-0000-0000-0000-%012d", 700+id), recv, ts, ip, user, dbName, fmt.Sprintf("sess%d", id)); err != nil {
		t.Fatal(err)
	}
}

// sessionUsers: the number of session openings per user according to the raw table's newest version (FINAL) and according to the summary.
func (e *integrityEnv) sessionUsers(t *testing.T) (raw, rollup map[string]uint64) {
	t.Helper()
	read := func(q string) map[string]uint64 {
		rows, err := e.raw.Query(e.ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		m := map[string]uint64{}
		for rows.Next() {
			var u string
			var n uint64
			if err := rows.Scan(&u, &n); err != nil {
				t.Fatal(err)
			}
			m[u] = n
		}
		return m
	}
	return read(`SELECT toString(db_user), toUInt64(count()) FROM global_db_activity_logs FINAL WHERE request_type = 'SESSION_CONNECT' GROUP BY 1`),
		read(`SELECT toString(db_user), toUInt64(sum(events)) FROM dash_facts_hourly WHERE request_type = 'SESSION_CONNECT' GROUP BY 1`)
}

func (e *integrityEnv) requireSessionUsersEqual(t *testing.T, what string) {
	t.Helper()
	raw, roll := e.sessionUsers(t)
	if len(raw) != len(roll) {
		t.Fatalf("%s: özet kullanıcıları ham FINAL ile tutmuyor: ham %v özet %v", what, raw, roll)
	}
	for u, n := range raw {
		if roll[u] != n {
			t.Fatalf("%s: kullanıcı %q ham %d özet %d (ham %v özet %v)", what, u, n, roll[u], raw, roll)
		}
	}
}

// Incremental path: the enriched new version is seen in the next round, writes the day to repair; the repair builds with the newest version (if the old version were counted the user would stay empty).
func TestSessionConnectEnrichedRewriteIsRebuiltWithTheNewestVersion(t *testing.T) {
	e := newIntegrityEnv(t)
	day := e.now.Add(-30 * time.Hour).Truncate(time.Hour) // restore: the event time is much older than the write time
	for i := 1; i <= 4; i++ {
		e.sessionConnect(t, i, day.Add(time.Duration(i)*time.Minute), e.now.Add(-3*time.Hour), "", "", "")
	}
	e.refresh(t)
	if raw, roll := e.sessionUsers(t); roll[""] != 4 || raw[""] != 4 {
		t.Fatalf("ilk tur: dört kullanıcısız oturum bekleniyordu: ham %v özet %v", raw, roll)
	}
	// Enrichment: the same events are rewritten with the same id (3 named, 1 named with the client address filled in too).
	recv := time.UnixMilli(e.gm.chNowMs(e.ctx) - 21_000).UTC()
	users := []string{"ADMINISTRATOR", "ADMINISTRATOR", "@PROJECTOR", "@INDEX"}
	for i := 1; i <= 4; i++ {
		e.sessionConnect(t, i, day.Add(time.Duration(i)*time.Minute), recv.Add(time.Duration(i)*time.Millisecond), users[i-1], "10.1.1.5", "MASTER")
	}
	e.refresh(t) // the new versions are seen (the summary keeps the old version, the count is the same) and the day is written to repair
	if q := e.queueReasons(t); q["rewrite"] == 0 {
		t.Fatalf("boyutları değişen oturum yeniden yazımı günü onarıma yazmalı: %v", q)
	}
	e.refresh(t) // repair
	e.requireSessionUsersEqual(t, "onarımdan sonra")
	if _, roll := e.sessionUsers(t); roll["ADMINISTRATOR"] != 2 || roll[""] != 0 {
		t.Fatalf("özet kullanıcıları: %v", roll)
	}
	e.requireExact(t, "onarımdan sonra toplamlar")
	// Repairing the same event again does not change it (the lab incident where it was "repaired" twice but the count did not move).
	e.refresh(t)
	e.requireSessionUsersEqual(t, "ikinci tur")
	// A rewrite whose dimensions stay the same (e.g. session end) leaves no marker.
	before := e.count(t, "SELECT count() FROM dash_repair_queue")
	recv2 := time.UnixMilli(e.gm.chNowMs(e.ctx) - 21_000).UTC().Add(time.Second)
	e.sessionConnect(t, 1, day.Add(time.Minute), recv2, "ADMINISTRATOR", "10.1.1.5", "MASTER")
	e.refresh(t)
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != before {
		t.Fatalf("boyutları aynı yeniden yazım işaret bırakmamalı: %d -> %d", before, n)
	}
	e.requireSessionUsersEqual(t, "boyutsuz yeniden yazımdan sonra")
}

// If the old version (before the update) left the summary with sessions without a user and the old version was merged and disappeared in the raw table (a single row remains), a one-time scan
// compares the summary with the raw FINAL and writes the day to repair.
func TestSessionDimsBackfillFindsDaysWhoseRollupKeptTheOldVersion(t *testing.T) {
	e := newIntegrityEnv(t)
	day := e.now.Add(-30 * time.Hour).Truncate(time.Hour)
	for i := 1; i <= 3; i++ {
		e.sessionConnect(t, i, day.Add(time.Duration(i)*time.Minute), e.now.Add(-3*time.Hour), "", "", "")
	}
	e.refresh(t)
	// The new version stays with a received_at behind the cursor and the old version deleted from the raw table (the summary in the old state).
	if err := e.raw.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DELETE WHERE db_user = '' SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		e.sessionConnect(t, i, day.Add(time.Duration(i)*time.Minute), e.now.Add(-2*time.Hour), "ADMINISTRATOR", "10.1.1.5", "MASTER")
	}
	if err := e.raw.Exec(e.ctx, "INSERT INTO dash_meta (k, v) VALUES ('session_dims_v1', '0')"); err != nil {
		t.Fatal(err)
	}
	if _, roll := e.sessionUsers(t); roll[""] != 3 {
		t.Fatalf("başlangıç: özet kullanıcısız olmalı: %v", roll)
	}
	e.refresh(t) // the one-time scan marks the day, the same round's repair builds it
	e.requireSessionUsersEqual(t, "tarama + onarımdan sonra")
	if n := e.count(t, "SELECT count() FROM dash_repair_queue"); n != 0 {
		t.Fatalf("onarımdan sonra kuyruk boş olmalı: %d", n)
	}
	// The scan runs once.
	if v := e.count(t, "SELECT toUInt64(v = '1') FROM dash_meta FINAL WHERE k = 'session_dims_v1'"); v != 1 {
		t.Fatalf("tarama tamamlandı işaretlenmeli: %d", v)
	}
}
