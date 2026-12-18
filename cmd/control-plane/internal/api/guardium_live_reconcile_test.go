// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

func ev(id string, ts time.Time, client, cport, server, sport, user, sql string) reconcileEvent {
	return reconcileEvent{ID: id, TS: ts, StoredTS: ts, ClientIP: client, ClientPort: cport, ServerIP: server, ServerPort: sport, User: user, SQL: sql}
}

var t0 = time.Date(2026, 10, 19, 8, 0, 0, 0, time.UTC)

// In the full template the live row carries Guardium's SessionID/ConstructID; it is the same as the session_id/construct_id in the archive (lab 2026-10-22).
func TestMatchUsesGuardiumSessionAndConstructIDs(t *testing.T) {
	withIDs := func(e reconcileEvent, sid, cid string) reconcileEvent {
		e.SessionID, e.ConstructID = sid, cid
		return e
	}
	at := t0.Add(5 * time.Second)
	// same second, same connection, same SQL but different session: NOT the same event
	live := []reconcileEvent{withIDs(ev("l1", at, "10.0.0.1", "5000", "10.0.0.9", "5432", "U", "SELECT 1 FROM dual"), "678216000000003845", "c1")}
	arch := []reconcileEvent{withIDs(ev("a1", at, "10.0.0.1", "5000", "10.0.0.9", "5432", "U", "SELECT 1 FROM dual"), "678216000000003846", "c1")}
	if got := matchLiveToArchive(live, arch, reconcileTolerance); len(got) != 0 {
		t.Fatalf("farklı oturum eşleşti: %+v", got)
	}
	// identities are the same, the text is escaped differently in LEEF (neither a prefix nor 60% shared): matches by identity (tier 2)
	live = []reconcileEvent{withIDs(ev("l2", at, "10.0.0.1", "5000", "10.0.0.9", "5432", "U", `x={"a":"b"}`), "678216000000003845", "c9")}
	arch = []reconcileEvent{withIDs(ev("a2", at, "10.0.0.1", "5000", "10.0.0.9", "5432", "U", `db.coll.find({'a':'b'})`), "678216000000003845", "c9")}
	if got := matchLiveToArchive(live, arch, reconcileTolerance); len(got) != 1 || got[0].Tier != 2 {
		t.Fatalf("aynı kimlikli olay eşleşmedi: %+v", got)
	}
	// no identity on one side (old template / old archive): the old rules apply
	live = []reconcileEvent{ev("l3", at, "10.0.0.1", "5000", "10.0.0.9", "5432", "U", "SELECT 2")}
	arch = []reconcileEvent{withIDs(ev("a3", at, "10.0.0.1", "5000", "10.0.0.9", "5432", "U", "SELECT 2"), "1", "c")}
	if got := matchLiveToArchive(live, arch, reconcileTolerance); len(got) != 1 || got[0].Tier != 1 {
		t.Fatalf("kimliksiz canlı satır eşleşmedi: %+v", got)
	}
}

// Failed statement: DB_SQL in live, an EXCEPTION a few seconds later in the archive (lab 2026-10-19 12:13:34 SET search_path -> 12:13:37 EXCEPTION).
func TestMatchFailedStatementToArchiveException(t *testing.T) {
	exc := func(e reconcileEvent) reconcileEvent { e.Kind = "EXCEPTION"; return e }
	at := t0.Add(34 * time.Second)
	live := []reconcileEvent{ev("l1", at, "192.0.2.10", "60606", "192.0.2.128", "5432", "POSTGRES (SUPER USER)", `SET search_path = "public","$user"`)}
	arch := []reconcileEvent{
		ev("d1", at, "192.0.2.10", "60606", "192.0.2.128", "5432", "POSTGRES (SUPER USER)", "SELECT current_schema(),session_user"),
		exc(ev("e1", at.Add(3*time.Second), "192.0.2.10", "60606", "192.0.2.128", "5432", "POSTGRES (SUPER USER)", `SET search_path = "public","$user"`)),
	}
	got := matchLiveToArchive(live, arch, reconcileTolerance)
	if len(got) != 1 || got[0].Arch != 1 || got[0].Tier != 3 {
		t.Fatalf("başarısız deyim EXCEPTION ile eşleşmedi: %+v", got)
	}
	// if the live row says success, an EXCEPTION cannot be its counterpart
	live[0].Succeeded = "1"
	if got := matchLiveToArchive(live, arch, reconcileTolerance); len(got) != 0 {
		t.Fatalf("başarılı deyim EXCEPTION ile eşleşti: %+v", got)
	}
	// EXCEPTION too late (after 10 s) or two candidates: no match
	live[0].Succeeded = ""
	late := []reconcileEvent{exc(ev("e2", at.Add(12*time.Second), "192.0.2.10", "60606", "192.0.2.128", "5432", "POSTGRES (SUPER USER)", `SET search_path = "public","$user"`))}
	if got := matchLiveToArchive(live, late, reconcileTolerance); len(got) != 0 {
		t.Fatalf("geç EXCEPTION eşleşti: %+v", got)
	}
	two := append([]reconcileEvent{}, arch[1], exc(ev("e3", at.Add(4*time.Second), "192.0.2.10", "60606", "192.0.2.128", "5432", "POSTGRES (SUPER USER)", `SET search_path = "public","$user"`)))
	if got := matchLiveToArchive(live, two, reconcileTolerance); len(got) != 0 {
		t.Fatalf("belirsiz EXCEPTION eşleşti: %+v", got)
	}
	// if the EXCEPTION has no SQL, only with the same session id
	live[0].SessionID = "741384000000169813"
	noSQL := []reconcileEvent{exc(ev("e4", at.Add(2*time.Second), "192.0.2.10", "60606", "192.0.2.128", "5432", "POSTGRES (SUPER USER)", ""))}
	noSQL[0].SessionID = "741384000000169813"
	if got := matchLiveToArchive(live, noSQL, reconcileTolerance); len(got) != 1 || got[0].Tier != 3 {
		t.Fatalf("SQL'siz EXCEPTION aynı oturumla eşleşmedi: %+v", got)
	}
	noSQL[0].SessionID = "741384000000169814"
	if got := matchLiveToArchive(live, noSQL, reconcileTolerance); len(got) != 0 {
		t.Fatalf("SQL'siz EXCEPTION başka oturumla eşleşti: %+v", got)
	}
}

func TestMatchLiveToArchiveBasics(t *testing.T) {
	live := []reconcileEvent{
		ev("l1", t0.Add(10*time.Second), "10.0.0.1", "5000", "10.0.0.9", "27017", "no_auth", "admin.$cmd.hello({'hello':1})"),
		ev("l2", t0.Add(20*time.Second), "10.0.0.1", "5000", "10.0.0.9", "27017", "NO_AUTH", "SELECT   *  FROM t  WHERE id = 1"),
		ev("l3", t0.Add(30*time.Second), "10.0.0.1", "5000", "10.0.0.9", "27017", "NO_AUTH", "SELECT 3"),
	}
	arch := []reconcileEvent{
		ev("a1", t0.Add(10*time.Second), "10.0.0.1", "5000", "10.0.0.9", "27017", "NO_AUTH", "admin.$cmd.hello({'hello':1})"),
		ev("a2", t0.Add(21*time.Second), "10.0.0.1", "5000", "10.0.0.9", "27017", "NO_AUTH", "select * from t where id = 1"), // 1 s deviation + whitespace/case difference
		ev("a3", t0.Add(40*time.Second), "10.0.0.1", "5000", "10.0.0.9", "27017", "NO_AUTH", "SELECT 3"),                     // 10 s difference: NOT the same event
	}
	got := matchLiveToArchive(live, arch, reconcileTolerance)
	want := map[int]int{0: 0, 1: 1}
	if len(got) != len(want) {
		t.Fatalf("eşleşmeler: %+v", got)
	}
	for _, p := range got {
		if want[p.Live] != p.Arch || p.Tier != 1 {
			t.Errorf("çift %+v beklenmiyordu", p)
		}
	}
}

func TestMatchRespectsConnectionUserAndPorts(t *testing.T) {
	base := ev("l", t0, "10.0.0.1", "5000", "10.0.0.9", "27017", "U", "SELECT 1 FROM dual")
	mk := func(mod func(*reconcileEvent)) []reconcileEvent {
		a := ev("a", t0, "10.0.0.1", "5000", "10.0.0.9", "27017", "U", "SELECT 1 FROM dual")
		mod(&a)
		return []reconcileEvent{a}
	}
	for name, mod := range map[string]func(*reconcileEvent){
		"başka istemci":       func(e *reconcileEvent) { e.ClientIP = "10.0.0.2" },
		"başka sunucu":        func(e *reconcileEvent) { e.ServerIP = "10.0.0.8" },
		"başka kullanıcı":     func(e *reconcileEvent) { e.User = "V" },
		"başka istemci portu": func(e *reconcileEvent) { e.ClientPort = "5001" },
		"başka sunucu portu":  func(e *reconcileEvent) { e.ServerPort = "1521" },
	} {
		if p := matchLiveToArchive([]reconcileEvent{base}, mk(mod), reconcileTolerance); len(p) != 0 {
			t.Errorf("%s: eşleşmemeli: %+v", name, p)
		}
	}
	// if one side has no port (or it is 0) it is a wildcard
	for name, mod := range map[string]func(*reconcileEvent){
		"arşivde istemci portu yok": func(e *reconcileEvent) { e.ClientPort = "" },
		"arşivde sunucu portu 0":    func(e *reconcileEvent) { e.ServerPort = "0" },
	} {
		if p := matchLiveToArchive([]reconcileEvent{base}, mk(mod), reconcileTolerance); len(p) != 1 {
			t.Errorf("%s: eşleşmeli: %+v", name, p)
		}
	}
	// IP case and whitespace differences are insignificant
	if p := matchLiveToArchive([]reconcileEvent{base}, mk(func(e *reconcileEvent) { e.ClientIP = " 10.0.0.1 " }), reconcileTolerance); len(p) != 1 {
		t.Error("boşluk farkı eşleşmeyi bozmamalı")
	}
}

func TestMatchTierTwoNeedsAMutuallyUniqueCandidateAndSimilarSQL(t *testing.T) {
	conn := func(id string, ts time.Time, sql string) reconcileEvent {
		return ev(id, ts, "10.0.0.1", "5000", "10.0.0.9", "27017", "U", sql)
	}
	// quote/delimiter conversion already matches in tier 1 (letter/digit-only comparison)
	p := matchLiveToArchive([]reconcileEvent{conn("l", t0, "INSERT INTO t VALUES ('a')")}, []reconcileEvent{conn("a", t0, "INSERT INTO t VALUES ('a|b')")}, reconcileTolerance)
	if len(p) != 1 || p[0].Tier != 1 {
		t.Fatalf("tier 1 bekleniyordu: %+v", p)
	}
	// one character differs in a value: the prefix does not fit but most is shared and there is a mutual single candidate: tier 2
	p = matchLiveToArchive([]reconcileEvent{conn("l", t0, "INSERT INTO orders VALUES (1, 'x')")}, []reconcileEvent{conn("a", t0, "INSERT INTO orders VALUES (1, 'y')")}, reconcileTolerance)
	if len(p) != 1 || p[0].Tier != 2 {
		t.Fatalf("tier 2 bekleniyordu: %+v", p)
	}
	// two events whose SQL is not similar at all do not match even if on the same connection + second
	p = matchLiveToArchive([]reconcileEvent{conn("l", t0, "SELECT * FROM fake_table WHERE a = 1")}, []reconcileEvent{conn("a", t0, "UPDATE c SET x = 1")}, reconcileTolerance)
	if len(p) != 0 {
		t.Fatalf("benzemeyen SQL eşleşmemeli: %+v", p)
	}
	// two similar live + one archive: ambiguous -> no match (the risk of a wrong delete is not taken)
	p = matchLiveToArchive([]reconcileEvent{conn("l1", t0, "INSERT INTO orders VALUES (1, 'x')"), conn("l2", t0, "INSERT INTO orders VALUES (1, 'z')")}, []reconcileEvent{conn("a", t0, "INSERT INTO orders VALUES (1, 'y')")}, reconcileTolerance)
	if len(p) != 0 {
		t.Fatalf("belirsiz durumda eşleşme olmamalı: %+v", p)
	}
	// if one's SQL is compatible, that one matches (tier 1), the other is kept
	p = matchLiveToArchive([]reconcileEvent{conn("l1", t0, "SELECT 1 FROM a"), conn("l2", t0, "SELECT 2 FROM b")}, []reconcileEvent{conn("a", t0, "select 2 from b")}, reconcileTolerance)
	if len(p) != 1 || p[0].Live != 1 || p[0].Tier != 1 {
		t.Fatalf("uyumlu olan eşleşmeli: %+v", p)
	}
}

func TestMatchPairsRepeatedStatementsOneToOne(t *testing.T) {
	// 3 identical live, 2 identical archive in the same second (a trap was lost): 2 pairs; the extra live row does not match (is not deleted)
	var live, arch []reconcileEvent
	for i := 0; i < 3; i++ {
		live = append(live, ev("l"+string(rune('0'+i)), t0, "10.0.0.1", "5000", "10.0.0.9", "27017", "U", "SELECT now()"))
	}
	for i := 0; i < 2; i++ {
		arch = append(arch, ev("a"+string(rune('0'+i)), t0, "10.0.0.1", "5000", "10.0.0.9", "27017", "U", "SELECT now()"))
	}
	p := matchLiveToArchive(live, arch, reconcileTolerance)
	if len(p) != 2 {
		t.Fatalf("2 çift bekleniyordu: %+v", p)
	}
	seenA := map[int]bool{}
	for _, x := range p {
		if seenA[x.Arch] {
			t.Fatalf("bir arşiv satırı iki kez eşleşti: %+v", p)
		}
		seenA[x.Arch] = true
	}
	// fewer live: the remaining archive rows do not match
	if p := matchLiveToArchive(live[:1], arch, reconcileTolerance); len(p) != 1 {
		t.Fatalf("tek çift bekleniyordu: %+v", p)
	}
	// the nearest in time is chosen
	l := []reconcileEvent{ev("l", t0.Add(500*time.Millisecond), "c", "1", "s", "2", "U", "SELECT 1 FROM x")}
	a := []reconcileEvent{ev("far", t0.Add(1500*time.Millisecond), "c", "1", "s", "2", "U", "SELECT 1 FROM x"), ev("near", t0.Add(600*time.Millisecond), "c", "1", "s", "2", "U", "SELECT 1 FROM x")}
	if p := matchLiveToArchive(l, a, reconcileTolerance); len(p) != 1 || a[p[0].Arch].ID != "near" {
		t.Fatalf("en yakın aday seçilmeli: %+v", p)
	}
}

func TestSQLCompatible(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"SELECT 1", "select 1", true},
		{"SELECT *\n  FROM t", "select * from t", true},
		{"SELECT * FROM very_long_table WHERE a = 1 AND b = 2", "SELECT * FROM very_long_table WHERE a = 1", true}, // LEEF truncation: one is a prefix of the other
		{"INSERT INTO t VALUES ('a')", "INSERT INTO t VALUES (a)", true},                                           // quote conversion: letter/digit-only comparison
		{"SELECT 1", "SELECT 2", false},
		{"ab", "abc", false}, // very short: equality only
		{"", "SELECT 1", false},
		{"", "", true},
	} {
		if got := sqlCompatible(c.a, c.b); got != c.want {
			t.Errorf("%q ~ %q: %v, beklenen %v", c.a, c.b, got, c.want)
		}
	}
}

func TestLiveTrueTime(t *testing.T) {
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC)
	for _, c := range []struct {
		name   string
		stored time.Time
		want   time.Time
	}{
		{"düzeltme sonrası satır (UTC): olduğu gibi", recv.Add(-8 * time.Second), recv.Add(-8 * time.Second)},
		{"gecikmeli ama küçük fark: olduğu gibi", recv.Add(-10 * time.Minute), recv.Add(-10 * time.Minute)},
		{"eski satır, yerel saat UTC+3", recv.Add(3 * time.Hour).Add(12 * time.Second), recv.Add(12 * time.Second)},
		{"eski satır, UTC+3, 90 sn gecikmiş trap", recv.Add(3*time.Hour - 90*time.Second), recv.Add(-90 * time.Second)},
		{"eski satır, UTC-5", recv.Add(-5*time.Hour + 2*time.Second), recv.Add(2 * time.Second)},
		{"eski satır, UTC+5:30", recv.Add(5*time.Hour + 30*time.Minute + time.Second), recv.Add(time.Second)},
		{"güvenilmez fark (2 sa 40 dk): saklanan olduğu gibi (eşleşmez, korunur)", recv.Add(2*time.Hour + 40*time.Minute), recv.Add(2*time.Hour + 40*time.Minute)},
		{"gerçekçi olmayan fark (30 sa)", recv.Add(30 * time.Hour), recv.Add(30 * time.Hour)},
	} {
		if got := liveTrueTime(c.stored, recv); !got.Equal(c.want) {
			t.Errorf("%s: %s, beklenen %s", c.name, got, c.want)
		}
	}
}

// ---- end to end in ClickHouse (disposable database, production schema) ----

type reconRow struct {
	id, source, product, reqType, file, client, cport, server, sport, user, sql, violation, raw string
	ts, recv                                                                                    time.Time
	sender                                                                                      string
}

func insertReconRows(t *testing.T, gm *GuardiumManager, rows []reconRow) {
	t.Helper()
	ctx := context.Background()
	for _, r := range rows {
		if err := gm.Repo.Conn.Exec(ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, client_port, server_ip, server_port, db_user, sql_query, request_type,
			source, source_file, product, violation_id, raw_payload, sender_ip) VALUES (?, ?, 'x', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.id, r.recv, r.ts, r.client, r.cport, r.server, r.sport, r.user, r.sql, r.reqType, r.source, r.file, r.product, r.violation, r.raw, r.sender); err != nil {
			t.Fatal(err)
		}
	}
}

func liveIDs(t *testing.T, gm *GuardiumManager) map[string]bool {
	t.Helper()
	rows, err := gm.Repo.Conn.Query(context.Background(), `SELECT toString(log_id) FROM global_db_activity_logs WHERE source = 'kafka:raw-db-logs'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		out[id] = true
	}
	return out
}

func countRows(t *testing.T, gm *GuardiumManager, q string) uint64 {
	t.Helper()
	var n uint64
	if err := gm.Repo.Conn.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReconcileLiveRowsAgainstRestoredRowsOnClickHouse(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	ensureRestoreColumnsForTest(t, conn)

	const (
		L1, L2, L3, L4, L5, L6 = "00000000-0000-0000-0000-0000000000a1", "00000000-0000-0000-0000-0000000000a2", "00000000-0000-0000-0000-0000000000a3", "00000000-0000-0000-0000-0000000000a4", "00000000-0000-0000-0000-0000000000a5", "00000000-0000-0000-0000-0000000000a6"
		A1, A2, A4, A5, A7, A8 = "00000000-0000-0000-0000-0000000000b1", "00000000-0000-0000-0000-0000000000b2", "00000000-0000-0000-0000-0000000000b4", "00000000-0000-0000-0000-0000000000b5", "00000000-0000-0000-0000-0000000000b7", "00000000-0000-0000-0000-0000000000b8"
	)
	live := func(id string, ts, recv time.Time, reqType, sql, violation string) reconRow {
		return reconRow{id: id, source: "kafka:raw-db-logs", product: "Guardium", reqType: reqType, client: "10.0.0.1", cport: "5000", server: "10.0.0.9", sport: "27017", user: "NO_AUTH", sql: sql,
			violation: violation, raw: "LEEF:1.0|IBM|Guardium|11.0|x|sql=" + sql, ts: ts, recv: recv}
	}
	arch := func(id, file string, ts time.Time, sql string) reconRow {
		return reconRow{id: id, source: "restore:collectorX", product: "", reqType: "DB_SQL", file: file, client: "10.0.0.1", cport: "5000", server: "10.0.0.9", sport: "27017", user: "NO_AUTH", sql: sql,
			ts: ts, recv: t0.Add(24 * time.Hour)}
	}
	insertReconRows(t, gm, []reconRow{
		live(L1, t0.Add(10*time.Second), t0.Add(12*time.Second), "DB_SQL", "admin.$cmd.hello({'hello':1})", ""),      // new format (UTC)
		live(L2, t0.Add(3*time.Hour+20*time.Second), t0.Add(22*time.Second), "SQL_LANG", "db.orders.find({})", ""),   // old format: local time stored as UTC
		live(L3, t0.Add(30*time.Second), t0.Add(31*time.Second), "DB_SQL", "SELECT 3 FROM nowhere_in_archive", ""),   // no counterpart in the archive
		live(L4, t0.Add(40*time.Second), t0.Add(41*time.Second), "DB_SQL", "DROP TABLE secret", "12345"),             // carries violation info: kept
		live(L5, t0.Add(50*time.Second), t0.Add(51*time.Second), "DB_SQL", "INSERT INTO orders VALUES (1, 'x')", ""), // SQL differs in the archive: tier 2
		live(L6, t0.Add(2*time.Hour), t0.Add(2*time.Hour+time.Second), "DB_SQL", "SELECT outside_range", ""),         // outside the archive range
		arch(A1, "F1", t0.Add(10*time.Second), "admin.$cmd.hello({'hello':1})"),
		arch(A2, "F1", t0.Add(20*time.Second), "db.orders.find({})"),
		arch(A4, "F1", t0.Add(40*time.Second), "DROP TABLE secret"),
		arch(A5, "F1", t0.Add(50*time.Second), "INSERT INTO orders VALUES (1, 'y')"),
		arch(A7, "F1", t0.Add(60*time.Second), "SELECT no_live_for_this"),
		arch(A8, "F2", t0.Add(30*time.Second), "SELECT 3 FROM nowhere_in_archive"), // another file: not used in the F1 round
	})
	if got := countRows(t, gm, "SELECT count() FROM global_db_activity_logs"); got != 12 {
		t.Fatalf("hazırlık: %d satır", got)
	}

	// 1) dry run: the counts are right, nothing changes
	dry, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "manual", Device: "collectorX", SourceFile: "F1", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if dry.LiveCandidates != 5 || dry.ArchiveCandidates != 5 || dry.Matched != 4 || dry.MatchedTier2 != 1 || dry.KeptViolation != 1 || dry.Deleted != 3 || dry.UnmatchedLive != 1 || dry.UnmatchedArchive != 1 || !dry.DryRun {
		t.Fatalf("kuru çalışma: %+v", dry)
	}
	if got := countRows(t, gm, "SELECT count() FROM global_db_activity_logs"); got != 12 {
		t.Fatalf("kuru çalışma satır değiştirmemeli: %d", got)
	}
	if n := countRows(t, gm, "SELECT count() FROM guardium_live_reconcile_pairs"); n != 0 {
		t.Fatalf("kuru çalışma iz yazmamalı: %d", n)
	}

	// 2) real round
	run, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "collectorX", SourceFile: "F1"})
	if err != nil {
		t.Fatal(err)
	}
	if run.Deleted != 3 || run.Matched != 4 || run.KeptViolation != 1 || run.DryRun {
		t.Fatalf("gerçek tur: %+v", run)
	}
	ids := liveIDs(t, gm)
	if ids[L1] || ids[L2] || ids[L5] {
		t.Fatalf("eşleşen canlı satırlar silinmeliydi: %v", ids)
	}
	if !ids[L3] || !ids[L4] || !ids[L6] || len(ids) != 3 {
		t.Fatalf("eşleşmeyen / ihlal bilgili / aralık dışı canlı satırlar korunmalı: %v", ids)
	}
	if n := countRows(t, gm, "SELECT count() FROM global_db_activity_logs WHERE source LIKE 'restore:%'"); n != 6 {
		t.Fatalf("arşiv satırlarına dokunulmamalı: %d", n)
	}
	// trace: the essence of every deleted live row (including raw LEEF) was kept
	if n := countRows(t, gm, "SELECT count() FROM guardium_live_reconcile_pairs WHERE run_id = toUUID('"+run.RunID+"') AND live_raw_payload = '' AND archive_log_id != toUUID('00000000-0000-0000-0000-000000000000')"); n != 3 {
		t.Fatalf("iz satırları: %d", n)
	}
	if n := countRows(t, gm, "SELECT count() FROM guardium_live_reconcile_pairs WHERE run_id = toUUID('"+run.RunID+"') AND deleted = 1"); n != 3 {
		t.Fatalf("trace rows marked deleted = %d, want 3 (the flag stayed 0 after a successful delete before 2026-10-22)", n)
	}
	if n := countRows(t, gm, "SELECT count() FROM guardium_live_reconcile_pairs WHERE tier = 2"); n != 1 {
		t.Fatalf("tier 2 izi: %d", n)
	}
	// the true time of the pre-fix (local-time) row is correct in the trace
	var trueTS, storedTS time.Time
	if err := conn.QueryRow(ctx, "SELECT live_true_ts, live_sql_timestamp FROM guardium_live_reconcile_pairs WHERE live_log_id = toUUID('"+L2+"')").Scan(&trueTS, &storedTS); err != nil {
		t.Fatal(err)
	}
	if !trueTS.UTC().Equal(t0.Add(20*time.Second)) || !storedTS.UTC().Equal(t0.Add(3*time.Hour+20*time.Second)) {
		t.Fatalf("iz zamanları: true=%s stored=%s", trueTS, storedTS)
	}
	if n := countRows(t, gm, "SELECT count() FROM guardium_live_reconcile_log"); n != 2 {
		t.Fatalf("özet kayıtları (kuru + gerçek): %d", n)
	}

	// 3) rerunning is safe: nothing is left to delete; the row with violation info is still kept
	again, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "manual", Device: "collectorX", SourceFile: "F1"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Deleted != 0 || again.KeptViolation != 1 {
		t.Fatalf("ikinci tur: %+v", again)
	}
	if len(liveIDs(t, gm)) != 3 {
		t.Fatal("ikinci tur satır silmemeli")
	}

	// 4) F2 round: L3 now matches A8 in that file and is deleted
	f2, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "collectorX", SourceFile: "F2"})
	if err != nil {
		t.Fatal(err)
	}
	if f2.Deleted != 1 || liveIDs(t, gm)[L3] {
		t.Fatalf("F2 turu: %+v %v", f2, liveIDs(t, gm))
	}
}

// Prepared statements are RAW_STATEMENT + BIND_DATA in live and two DB_SQL rows in the archive (lab 2026-10-19, 18:32:27 pg_settings). Previously only DB_SQL/SQL_LANG were
// candidates, so these live rows stayed even after the archive arrived and the same event was counted twice. The alert row (GUARDIUM_ALERT) is not merged with the archive.
func TestReconcilePreparedStatementTrapsAreSupersededByTheArchive(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	ensureRestoreColumnsForTest(t, conn)
	row := func(id, source, reqType, file, sql string) reconRow {
		return reconRow{id: id, source: source, product: map[bool]string{true: "Guardium"}[source == "kafka:raw-db-logs"], reqType: reqType, file: file, client: "192.0.2.10", cport: "61374",
			server: "192.0.2.128", sport: "5432", user: "POSTGRES (SUPER USER)", sql: sql, raw: "LEEF:1.0|IBM|Guardium|11.0|x", ts: t0.Add(27 * time.Second), recv: t0.Add(28 * time.Second)}
	}
	const raw, bound = "select * from pg_catalog.pg_settings where name=$1", "select * from pg_catalog.pg_settings where name='standard_conforming_strings'"
	insertReconRows(t, gm, []reconRow{
		row("00000000-0000-0000-0000-0000000000d1", "kafka:raw-db-logs", "RAW_STATEMENT", "", raw),
		row("00000000-0000-0000-0000-0000000000d2", "kafka:raw-db-logs", "BIND_DATA", "", bound),
		row("00000000-0000-0000-0000-0000000000d3", "kafka:raw-db-logs", "GUARDIUM_ALERT", "", bound),
		row("00000000-0000-0000-0000-0000000000e1", "restore:collectorP", "DB_SQL", "FP", bound),
		row("00000000-0000-0000-0000-0000000000e2", "restore:collectorP", "DB_SQL", "FP", raw),
	})
	res, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "collectorP", SourceFile: "FP"})
	if err != nil || res.LiveCandidates != 2 || res.Matched != 2 || res.Deleted != 2 || res.UnmatchedArchive != 0 || res.MatchedTier2 != 0 {
		t.Fatalf("hazırlanmış ifade: %+v %v", res, err)
	}
	left := liveIDs(t, gm)
	if left["00000000-0000-0000-0000-0000000000d1"] || left["00000000-0000-0000-0000-0000000000d2"] || !left["00000000-0000-0000-0000-0000000000d3"] {
		t.Fatalf("kalan canlı satırlar: %v", left)
	}
	// each live row must have matched the archive row of its own text (the one with $1, not the one with values)
	if n := countRows(t, gm, "SELECT count() FROM guardium_live_reconcile_pairs WHERE (live_log_id = toUUID('00000000-0000-0000-0000-0000000000d1') AND archive_log_id = toUUID('00000000-0000-0000-0000-0000000000e2')) OR (live_log_id = toUUID('00000000-0000-0000-0000-0000000000d2') AND archive_log_id = toUUID('00000000-0000-0000-0000-0000000000e1'))"); n != 2 {
		t.Fatalf("yanlış eşleşme: %d/2 doğru çift", n)
	}
}

func TestReconcileDoesNothingWithoutArchiveRowsOrLiveRows(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx := context.Background()
	gm := NewGuardiumManager(&db.ClickHouseRepo{Conn: conn})
	ensureRestoreColumnsForTest(t, conn)
	res, err := gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "none", SourceFile: "nofile"})
	if err != nil || res.Matched != 0 || res.Deleted != 0 || res.LiveCandidates != 0 {
		t.Fatalf("arşiv satırı yokken: %+v %v", res, err)
	}
	// archive present, live absent: nothing is deleted, the counts are consistent
	insertReconRows(t, gm, []reconRow{{id: "00000000-0000-0000-0000-0000000000c1", source: "restore:d", reqType: "DB_SQL", file: "F", client: "c", server: "s", user: "U", sql: "SELECT 1 FROM x", ts: t0, recv: t0}})
	res, err = gm.reconcileLive(ctx, ReconcileOptions{Trigger: "restore", Device: "d", SourceFile: "F"})
	if err != nil || res.Deleted != 0 || res.ArchiveCandidates != 1 || res.UnmatchedArchive != 1 {
		t.Fatalf("canlı satır yokken: %+v %v", res, err)
	}
}
