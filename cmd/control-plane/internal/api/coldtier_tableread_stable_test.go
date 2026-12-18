// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/chmirror"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Proofs of the running month (2.0.139 round 14, coldtier_tableread_track.go): the validity of a proof does not depend on the partition's row total/block range.
// The scenarios run in two environments: (1) two ColdTierServices on a single-server ClickHouse (a "replicated" view, simRepl: different local uuid, same ZooKeeper path), always;
// (2) a real two replicas + Keeper (QUBESIGHT_TEST_CH_REPL_A/_B), skipped if absent. The exported days are 28-30 Aug, "today" is 31 Aug (the same month partition 202608).

type stableEnv struct {
	t      *testing.T
	real   bool
	e      *tblEnv
	conns  []clickhouse.Conn // the nodes whose statements are counted (sim: single)
	sA, sB *ColdTierService
	days   []string
	sync   func() // on a real replica waits for B to catch up
	insert func(q string, args ...any)
	gmA    *GuardiumManager
	gmB    *GuardiumManager
	users  []string // fixture users (deletion scenario)
}

const stableZK = "/clickhouse/tables/01/qs139r14"

func drainQueue(s *ColdTierService) {
	for i := 0; i < 200 && s.proveNext(); i++ {
	}
}

func (se *stableEnv) tickBoth() { se.sA.tableWatchTick(se.e.ctx); se.sB.tableWatchTick(se.e.ctx) }

func (se *stableEnv) writes() int64 { return se.sA.proofWrites.Load() + se.sB.proofWrites.Load() }

func (se *stableEnv) readable(s *ColdTierService) int {
	d, ok := s.tableDaysFor("20260828", "20260830", nil)
	if !ok {
		return -1
	}
	return len(d)
}

func (se *stableEnv) mark() []time.Time {
	out := make([]time.Time, len(se.conns))
	for i, c := range se.conns {
		if err := c.QueryRow(se.e.ctx, "SELECT now64(6)").Scan(&out[i]); err != nil {
			se.t.Fatal(err)
		}
	}
	return out
}

// count: the total of the statements that finished since the mark and contain the pattern (on all nodes).
func (se *stableEnv) count(marks []time.Time, pattern string) uint64 {
	var n uint64
	for i, c := range se.conns {
		n += stmtCountOn(se.t, c, marks[i], pattern)
	}
	return n
}

const (
	pDigest = "sum(ex)"
	pLight  = "AS d, count(), sum(r)"
	pParts  = "toUnixTimestamp(min_time)"
	pMuts   = "FROM system.mutations"
	pRepls  = "log_pointer, log_max_index"
)

func (se *stableEnv) ingestToday(n int) {
	for i := 0; i < n; i++ {
		se.insert(fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
			VALUES (generateUUIDv4(), now64(3), '2026-08-31 22:%02d:%02d', 'DB_SQL', 'today', '10.0.0.9', 'SELECT', 'select today', 'live')`, (i/60)%60, i%60))
	}
}

// restart: a new service instance (a process restart): in-memory state empty, the proof rows in PG.
func (se *stableEnv) restart(which string) *ColdTierService {
	gm := se.gmA
	if which == "B" {
		gm = se.gmB
	}
	s := newSecondService(se.e, &GuardiumManager{Repo: gm.Repo})
	if which == "A" {
		s.simRepl = se.sA.simRepl
		se.sA = s
	} else {
		s.simRepl = se.sB.simRepl
		se.sB = s
	}
	return s
}

// settle: the watcher and worker of the two nodes run alternately for a few rounds (each node does its own verification; the queue jobs are shared).
func (se *stableEnv) settle() {
	for i := 0; i < 4; i++ {
		se.tickBoth()
		for _, s := range []*ColdTierService{se.sA, se.sB} {
			runOwnLightVerify(se.t, se.e.ctx, s)
			drainQueue(s)
		}
	}
}

// runOwnLightVerify: runs directly the light verification of the partitions in this service's plan (two services in the same process share a single common queue; in production there is one service per process).
func runOwnLightVerify(t *testing.T, ctx context.Context, s *ColdTierService) {
	s.track.mu.Lock()
	var pids []string
	for pid := range s.track.plan {
		pids = append(pids, pid)
	}
	s.track.mu.Unlock()
	for _, pid := range pids {
		if err := s.lightVerify(ctx, pid); err != nil {
			t.Fatalf("lightVerify %s: %v", pid, err)
		}
	}
}

func (se *stableEnv) mergesOn(on bool) {
	q := "ALTER TABLE global_db_activity_logs MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 1"
	if on {
		q = "ALTER TABLE global_db_activity_logs MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 161061273600"
	}
	for _, c := range se.conns {
		if err := c.Exec(se.e.ctx, q); err != nil {
			se.t.Fatal(err)
		}
	}
}

func newSimStableEnv(t *testing.T) *stableEnv {
	e := newTblEnv(t)
	e.seed()
	se := &stableEnv{t: t, e: e, conns: []clickhouse.Conn{e.conn}, sync: func() {}, insert: e.exec, gmA: e.gm, users: []string{"ua", "ub", "uc"}}
	se.gmB = e.gm
	se.finish(true)
	return se
}

func (se *stableEnv) finish(sim bool) {
	t, e := se.t, se.e
	// 31 Aug becomes "today": it counts as not exported.
	if _, err := e.pg.ExecContext(e.ctx, `DELETE FROM cold_days WHERE day = '20260831'`); err != nil {
		t.Fatal(err)
	}
	e.days = e.days[:3]
	se.days = e.days
	oldDelay, oldPause := dayVerifyStartDelay, dayVerifyPause
	dayVerifyStartDelay, dayVerifyPause = time.Hour, 0 // the background worker does not run by itself: the tests drain the queue by hand (drainQueue)
	t.Cleanup(func() { dayVerifyStartDelay, dayVerifyPause = oldDelay, oldPause; resetProveQueue() })
	resetProveQueue()
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	se.sA = e.s
	if sim {
		se.sB = newSecondService(e, &GuardiumManager{Repo: e.gm.Repo})
		okRow := replicaRow{totalReplicas: 2, activeReplicas: 2, zkPath: stableZK}
		se.sA.simRepl = &simReplica{uuid: "7db3f2f7-94b7-4344-8990-f707296bc48c", host: "node1", row: okRow}
		se.sB.simRepl = &simReplica{uuid: "a698b699-1bbc-4f69-b014-166d44968009", host: "node2", row: okRow}
		e.exec("ALTER TABLE global_db_activity_logs MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 1")
		t.Cleanup(func() {
			_ = e.conn.Exec(context.Background(), "ALTER TABLE global_db_activity_logs MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 161061273600")
		})
	}
	for _, d := range se.days {
		if err := se.sA.ProveDay(e.ctx, d); err != nil {
			t.Fatalf("ProveDay %s: %v", d, err)
		}
	}
	se.settle()
	if se.readable(se.sA) != 3 || se.readable(se.sB) != 3 {
		t.Fatalf("başlangıç: iki düğüm de 3 günü tablodan okumalı: A=%d B=%d", se.readable(se.sA), se.readable(se.sB))
	}
}

func newRealStableEnv(t *testing.T) *stableEnv {
	addrA, addrB := os.Getenv("QUBESIGHT_TEST_CH_REPL_A"), os.Getenv("QUBESIGHT_TEST_CH_REPL_B")
	if addrA == "" || addrB == "" {
		if os.Getenv("QUBESIGHT_REQUIRE_WORM_TESTS") == "1" {
			t.Fatal("QUBESIGHT_TEST_CH_REPL_A / _B are required")
		}
		t.Skip("no two-replica ClickHouse configured")
	}
	ctx := context.Background()
	user := os.Getenv("QUBESIGHT_TEST_CH_REPL_USER")
	if user == "" {
		user = "default"
	}
	open := func(addr, database string) clickhouse.Conn {
		pw := os.Getenv("QUBESIGHT_TEST_CH_REPL_PASSWORD")
		if addr == addrB && os.Getenv("QUBESIGHT_TEST_CH_REPL_PASSWORD_B") != "" {
			pw = os.Getenv("QUBESIGHT_TEST_CH_REPL_PASSWORD_B")
		}
		c, err := chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: database, Username: user, Password: pw}, DialTimeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	adminA, adminB := open(addrA, "default"), open(addrB, "default")
	dbName := "qs139r14_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	for _, c := range []clickhouse.Conn{adminA, adminB} {
		if err := c.Exec(ctx, "CREATE DATABASE "+dbName); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		c2, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, c := range []clickhouse.Conn{adminA, adminB} {

			_ = c.Exec(c2, "SYSTEM START FETCHES "+dbName+".global_db_activity_logs")
			_ = c.Exec(c2, "DROP DATABASE IF EXISTS "+dbName+" SYNC")
		}
	})
	connA, connB := open(addrA, dbName), open(addrB, dbName)
	schema, err := os.ReadFile("../../../../pipeline/clickhouse/init.sql")
	if err != nil {
		t.Fatal(err)
	}
	text := string(schema)
	start := strings.Index(text, "CREATE TABLE IF NOT EXISTS global_db_activity_logs")
	end := strings.Index(text[start:], "TTL toDateTime(received_at)")
	ddl := text[start : start+end]
	const eng = "ENGINE = ReplacingMergeTree(received_at)"
	if !strings.Contains(ddl, eng) {
		t.Fatal("init.sql motoru beklenen biçimde değil")
	}
	ddl = strings.Replace(ddl, eng, "ENGINE = ReplicatedReplacingMergeTree('/clickhouse/tables/{shard}/"+dbName+"', '{replica}', received_at)", 1)
	for _, c := range []clickhouse.Conn{connA, connB} {
		if err := c.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	syncB := func() {
		t.Helper()
		sc, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := connB.Exec(sc, "SYSTEM SYNC REPLICA global_db_activity_logs LIGHTWEIGHT"); err != nil {
			t.Fatal(err)
		}
	}
	mkGM := func(conn clickhouse.Conn) *GuardiumManager {
		gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
		dashTablesDone.Store(false)
		dashStatusVal.Store(dashStatus{})
		if err := gm.ensureFidelityColumns(ctx); err != nil {
			t.Fatal(err)
		}
		return gm
	}
	oldVerb, oldObj := guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr
	guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr = "verb", "objects"
	t.Cleanup(func() { guardiumEffectiveVerbExpr, guardiumEffectiveObjectsExpr = oldVerb, oldObj })
	pg := testutil.Postgres(t)
	resetProveQueue()
	eA := newTblEnvOn(t, mkGM(connA), connA, pg)
	syncB()
	eB := newTblEnvOn(t, mkGM(connB), connB, pg)
	var evs []testEvent
	for di, day := range []string{"2026-08-28", "2026-08-29", "2026-08-30", "2026-08-31", "2026-09-02"} {
		for i := 0; i < 8; i++ {
			evs = append(evs, testEvent{ts: fmt.Sprintf("%s %02d:%02d:%02d", day, 1+i, (i*7)%60, (di*13+i)%60), user: fmt.Sprintf("u%d", i%3), ip: "10.0.0.1",
				verb: "SELECT", sql: fmt.Sprintf("select %d", i), source: "live"})
		}
	}
	eA.seedRows(evs)
	syncB()
	eA.seedArchive(true)
	eB.seedArchive(false)
	var syncBoth func()
	syncBoth = func() {
		t.Helper()
		syncB()
		sc, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		if err := connA.Exec(sc, "SYSTEM SYNC REPLICA global_db_activity_logs LIGHTWEIGHT"); err != nil {
			t.Fatal(err)
		}
	}
	quiet := func() { // waits until the queue and lag of the two replicas are 0 (the proof gate)
		for i := 0; i < 100; i++ {
			ok := true
			for _, c := range []clickhouse.Conn{connA, connB} {
				var q uint32
				var d uint64
				if err := c.QueryRow(ctx, `SELECT queue_size, toUInt64(absolute_delay) FROM system.replicas WHERE database = currentDatabase() AND table = 'global_db_activity_logs'`).Scan(&q, &d); err != nil {
					t.Fatal(err)
				}
				if q != 0 || d != 0 {
					ok = false
				}
			}
			if ok {
				return
			}
			time.Sleep(300 * time.Millisecond)
		}
		for _, c := range []clickhouse.Conn{connA, connB} {
			rows, err := c.Query(ctx, `SELECT type, new_part_name, postpone_reason, last_exception FROM system.replication_queue WHERE database = currentDatabase()`)
			if err == nil {
				for rows.Next() {
					var a, b, c2, d string
					_ = rows.Scan(&a, &b, &c2, &d)
					t.Logf("kuyruk: %s %s | %s | %s", a, b, c2, d)
				}
				rows.Close()
			}
		}
	}
	syncAll := syncBoth
	syncBoth = func() { syncAll(); quiet() }
	// Start: no pending merge record should remain (when merges are stopped B's queue cannot execute that record and SYNC REPLICA hangs).
	eA.exec("OPTIMIZE TABLE global_db_activity_logs FINAL")
	for _, c := range []clickhouse.Conn{connB, connA} { // a full sync (merge records included): the queue must drain before stopping
		sc, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := c.Exec(sc, "SYSTEM SYNC REPLICA global_db_activity_logs"); err != nil {
			cancel()
			t.Fatal(err)
		}
		cancel()
	}
	se := &stableEnv{t: t, real: true, e: eA, conns: []clickhouse.Conn{connA, connB}, sync: syncBoth, insert: eA.exec, gmA: eA.gm, gmB: eB.gm, users: []string{"u0", "u1"}}
	se.sB = eB.s
	// Before stopping merges no pending merge record should remain (a stopped replica cannot execute the record and the gate closes forever).
	pending := func() int {
		n := 0
		for _, c := range []clickhouse.Conn{connA, connB} {
			var q uint64
			if err := c.QueryRow(ctx, `SELECT count() FROM system.replication_queue WHERE database = currentDatabase()`).Scan(&q); err != nil {
				t.Fatal(err)
			}
			n += int(q)
		}
		return n
	}
	for try := 0; ; try++ {
		for _, c := range []clickhouse.Conn{connA, connB} {
			if err := c.Exec(ctx, "ALTER TABLE global_db_activity_logs MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 161061273600"); err != nil {
				t.Fatal(err)
			}
		}
		for i := 0; i < 100 && pending() != 0; i++ {
			time.Sleep(300 * time.Millisecond)
		}
		for _, c := range []clickhouse.Conn{connA, connB} {
			if err := c.Exec(ctx, "ALTER TABLE global_db_activity_logs MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 1"); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Second)
		if pending() == 0 {
			break
		}
		if try >= 10 {
			t.Fatal("replikasyon kuyruğu boşalmıyor")
		}
	}
	syncBoth()
	se.finish(false)
	return se
}

// forEachStableEnv: runs the scenario on the sim (always) and on a real replica pair (if available); each with a clean environment.
func forEachStableEnv(t *testing.T, fn func(t *testing.T, se *stableEnv)) {
	t.Run("sim", func(t *testing.T) { fn(t, newSimStableEnv(t)) })
	t.Run("realpair", func(t *testing.T) { fn(t, newRealStableEnv(t)) })
}

func rowsOf(t *testing.T, se *stableEnv) map[string]proofRowT { return readProofRows(t, se.e.pg) }

// (a) Ordinary intake of today's rows: no proof write, only three system queries per round, no extra ClickHouse query for old days.
func TestStableProofsOrdinaryIngestCostsNothing(t *testing.T) {
	forEachStableEnv(t, func(t *testing.T, se *stableEnv) {
		before := rowsOf(t, se)
		w0 := se.writes()
		m := se.mark()
		for i := 0; i < 10; i++ {
			se.ingestToday(3)
			se.sync()
			se.tickBoth()
			if se.readable(se.sA) != 3 || se.readable(se.sB) != 3 {
				t.Fatalf("tur %d: üç gün de iki düğümde tablodan okunmalı: A=%d B=%d (neden A: %q, B: %q)", i, se.readable(se.sA), se.readable(se.sB),
					se.sA.tableStateUncached(se.e.ctx).why, se.sB.tableStateUncached(se.e.ctx).why)
			}
		}
		drainQueue(se.sA)
		if proveQueueLen() != 0 {
			t.Fatalf("kuyrukta iş var: %d", proveQueueLen())
		}
		if se.writes() != w0 || fmt.Sprint(rowsOf(t, se)) != fmt.Sprint(before) {
			t.Fatalf("sıradan alım kanıt satırı yazdı (%d -> %d)", w0, se.writes())
		}
		// 10 rounds on each node: 10 parts + 10 mutations (+ 10 replicas on a real replica); in the sim the two nodes share the same server: 20.
		if n := se.count(m, pParts); n != 20 {
			t.Errorf("system.parts sorgusu %d, beklenen 20 (2 düğüm x 10 tur)", n)
		}
		if n := se.count(m, pMuts); n != 20 {
			t.Errorf("system.mutations sorgusu %d, beklenen 20", n)
		}
		if se.real {
			if n := se.count(m, pRepls); n != 20 {
				t.Errorf("system.replicas sorgusu %d, beklenen 20", n)
			}
		}
		if n := se.count(m, pDigest) + se.count(m, pLight); n != 0 {
			t.Errorf("içerik özeti / hafif doğrulama sorgusu %d, beklenen 0", n)
		}
		if se.sA.track.lvRuns.Load()+se.sB.track.lvRuns.Load() != 0 {
			t.Error("hafif doğrulama çalıştı")
		}
	})
}

// A late-added row: only that day is re-proven, the rows of the other days are not touched; until the day is re-proven it is not read from the table.
func TestStableProofsLateInsertReprovesOnlyThatDay(t *testing.T) {
	forEachStableEnv(t, func(t *testing.T, se *stableEnv) {
		before := rowsOf(t, se)
		w0 := se.writes()
		se.insert(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
			VALUES (generateUUIDv4(), now64(3), '2026-08-29 12:00:00', 'DB_SQL', 'late', '10.0.0.3', 'SELECT', 'select late', 'live')`)
		se.sync()
		se.tickBoth()
		for name, s := range map[string]*ColdTierService{"A": se.sA, "B": se.sB} {
			d, ok := s.tableDaysFor("20260828", "20260830", nil)
			if !ok || len(d) != 2 || d["20260829"] {
				t.Fatalf("%s: geç satır eklenen gün hemen tablodan çıkmalı, öbürleri kalmalı: %v %v", name, ok, d)
			}
		}
		m := se.mark()
		se.settle() // A: light verification (one partition) + a full re-proof of only the day that does not match; B: accepts the proof row with the hint
		if n := se.count(m, pLight); n < 1 || n > 2 {
			t.Errorf("hafif doğrulama sorgusu %d, beklenen 1-2 (her düğüm en çok bir)", n)
		}
		if n := se.count(m, pDigest); n != 1 {
			t.Errorf("içerik özeti sorgusu %d, beklenen 1 (yalnız 20260829, tek düğümde)", n)
		}
		after := rowsOf(t, se)
		for _, d := range []string{"20260828", "20260830"} {
			if after[d] != before[d] {
				t.Errorf("%s satırı değişti (dokunulmamalıydı): %v -> %v", d, before[d], after[d])
			}
		}
		if after["20260829"].fp == before["20260829"].fp || after["20260829"].proven {
			t.Errorf("20260829 yeniden kanıtlanmış ve (arşivde olmayan satır yüzünden) kanıtsız olmalı: %v", after["20260829"])
		}
		if se.writes() != w0+1 {
			t.Errorf("yazım %d, beklenen %d", se.writes()-w0, 1)
		}
		for name, s := range map[string]*ColdTierService{"A": se.sA, "B": se.sB} {
			d, ok := s.tableDaysFor("20260828", "20260830", nil)
			if !ok || len(d) != 2 || d["20260829"] {
				t.Errorf("%s: 20260829 kanıtsız, öbür iki gün tablodan okunmalı: %v %v", name, ok, d)
			}
		}
		// Stable: no writes and no queries in later rounds.
		w1, m2 := se.writes(), se.mark()
		se.settle()
		if se.writes() != w1 || se.count(m2, pDigest)+se.count(m2, pLight) != 0 {
			t.Errorf("yeniden kanıttan sonra sorgu/yazım sürüyor")
		}
	})
}

// Deletion (ALTER DELETE): a new DELETE mutation puts all days into light verification; only the day whose row was deleted is re-proven.
func TestStableProofsDeleteReprovesOnlyAffectedDay(t *testing.T) {
	forEachStableEnv(t, func(t *testing.T, se *stableEnv) {
		before := rowsOf(t, se)
		w0 := se.writes()
		se.mergesOn(true) // mutations run in the merge pool: STOP MERGES stops them too
		se.insert("ALTER TABLE global_db_activity_logs DELETE WHERE toYYYYMMDD(sql_timestamp, 'UTC') = 20260828 AND db_user IN ('" + strings.Join(se.users, "','") + "') SETTINGS mutations_sync = 2")
		se.sync()
		se.mergesOn(false)
		se.tickBoth()
		for name, s := range map[string]*ColdTierService{"A": se.sA, "B": se.sB} {
			if n := se.readable(s); n != 0 {
				t.Fatalf("%s: silmeden sonra hiçbir gün doğrulanmadan okunmamalı: %d", name, n)
			}
		}
		se.settle()
		after := rowsOf(t, se)
		for _, d := range []string{"20260829", "20260830"} {
			if after[d] != before[d] {
				t.Errorf("%s satırı değişti: %v -> %v", d, before[d], after[d])
			}
		}
		if after["20260828"].fp == before["20260828"].fp || after["20260828"].proven {
			t.Errorf("20260828 yeniden kanıtlanmış ve kanıtsız olmalı (satırlar silindi): %v", after["20260828"])
		}
		if se.writes() != w0+1 {
			t.Errorf("yazım %d, beklenen 1", se.writes()-w0)
		}
		for name, s := range map[string]*ColdTierService{"A": se.sA, "B": se.sB} {
			if d, ok := s.tableDaysFor("20260828", "20260830", nil); !ok || len(d) != 2 || d["20260828"] {
				t.Errorf("%s: iki gün tablodan okunmalı: %v %v", name, ok, d)
			}
		}
	})
}

// Part drop: the days in that part are not read until verified; days whose count does not match are re-proven.
func TestStableProofsDropPartInvalidatesItsDays(t *testing.T) {
	forEachStableEnv(t, func(t *testing.T, se *stableEnv) {
		se.ingestToday(2)
		se.sync()
		se.tickBoth()
		var part string
		if err := se.e.conn.QueryRow(se.e.ctx, `SELECT name FROM system.parts WHERE active AND database = currentDatabase() AND table = 'global_db_activity_logs' AND partition_id = '202608'
			ORDER BY rows DESC LIMIT 1`).Scan(&part); err != nil {
			t.Fatal(err)
		}
		before := rowsOf(t, se)
		w0 := se.writes()
		se.insert("ALTER TABLE global_db_activity_logs DROP PART '" + part + "'")
		se.sync()
		se.tickBoth()
		for name, s := range map[string]*ColdTierService{"A": se.sA, "B": se.sB} {
			if n := se.readable(s); n != 0 {
				t.Fatalf("%s: parça düşünce günler doğrulanmadan okunmamalı: %d", name, n)
			}
		}
		se.settle()
		after := rowsOf(t, se)
		for _, d := range se.days {
			if after[d].fp == before[d].fp || after[d].proven {
				t.Errorf("%s: düşen parçadaki gün yeniden kanıtlanmış ve kanıtsız olmalı: %v", d, after[d])
			}
		}
		if se.writes() != w0+int64(len(se.days)) {
			t.Errorf("yazım %d, beklenen %d", se.writes()-w0, len(se.days))
		}
		for name, s := range map[string]*ColdTierService{"A": se.sA, "B": se.sB} {
			if n := se.readable(s); n > 0 { // -1: no proven day left, the view says "no proven day"
				t.Errorf("%s: günler tabloda yok, kanıtsız kalmalı: %d", name, n)
			}
		}
	})
}

// Merges (including ones that eliminate a duplicate key) change nothing: neither a query nor a write.
func TestStableProofsMergesAreInvisible(t *testing.T) {
	forEachStableEnv(t, func(t *testing.T, se *stableEnv) {
		before := rowsOf(t, se)
		w0 := se.writes()
		se.ingestToday(4)
		se.sync()
		se.tickBoth() // today's parts were seen
		// An exactly duplicate row (28 Aug): the new part falls on the old day -> one light verification (matches), no write.
		se.insert(`INSERT INTO global_db_activity_logs SELECT * FROM global_db_activity_logs FINAL WHERE toYYYYMMDD(sql_timestamp, 'UTC') = 20260828 LIMIT 1 SETTINGS insert_deduplicate = 0`)
		se.sync()
		se.tickBoth()
		m := se.mark()
		se.settle()
		if n := se.count(m, pDigest); n != 0 {
			t.Errorf("yinelenen satır: içerik özeti %d, beklenen 0", n)
		}
		if n := se.count(m, pLight); n < 1 || n > 2 {
			t.Errorf("yinelenen satır: hafif doğrulama %d, beklenen 1-2 (her düğüm en çok bir)", n)
		}
		if se.readable(se.sA) != 3 || se.readable(se.sB) != 3 {
			t.Fatalf("aynen yinelenen satır hafif doğrulamada tutmalı: A=%d B=%d", se.readable(se.sA), se.readable(se.sB))
		}
		// Now everything has been seen: merge all the parts (the duplicate key is eliminated, the row count drops).
		for _, c := range se.conns {
			if err := c.Exec(se.e.ctx, "ALTER TABLE global_db_activity_logs MODIFY SETTING max_bytes_to_merge_at_max_space_in_pool = 161061273600"); err != nil {
				t.Fatal(err)
			}
		}
		se.insert("OPTIMIZE TABLE global_db_activity_logs FINAL")
		se.sync()
		m = se.mark()
		se.settle()
		if n := se.count(m, pDigest) + se.count(m, pLight); n != 0 {
			t.Errorf("saf birleştirme sonrası sorgu %d, beklenen 0", n)
		}
		if se.readable(se.sA) != 3 || se.readable(se.sB) != 3 {
			t.Errorf("birleştirme sonrası günler okunmalı: A=%d B=%d", se.readable(se.sA), se.readable(se.sB))
		}
		after := rowsOf(t, se)
		for _, d := range se.days {
			if after[d] != before[d] {
				t.Errorf("%s satırı değişti: %v -> %v", d, before[d], after[d])
			}
		}
		if se.writes() != w0 {
			t.Errorf("yazım %d, beklenen 0", se.writes()-w0)
		}
	})
}

// Restart: in-memory state empty; days where the hint does not match (the running month has grown) are read with a single light verification; no content digest, no row write.
// tp-v2 rows (old fingerprint with block range) stay valid.
func TestStableProofsRestartVerifiesOnceWithoutDigest(t *testing.T) {
	forEachStableEnv(t, func(t *testing.T, se *stableEnv) {
		se.ingestToday(5) // the running month grew: the block hint in the rows no longer matches
		se.sync()
		se.tickBoth()
		before := rowsOf(t, se)
		// tp-v2 form: the stable part is the same, the block part differs (from an old moment).
		fpLegacy := func(fp string) string { return fpBlocksRe.ReplaceAllString(fp, ":1.0.1.m") }
		for d, r := range before {
			if _, err := se.e.pg.Exec(`UPDATE cold_day_table_proof SET tbl_fp = $1 WHERE day = $2 AND node = 'replicated'`, fpLegacy(r.fp), d); err != nil {
				t.Fatal(err)
			}
		}
		legacy := rowsOf(t, se)
		for _, who := range []string{"A", "B"} {
			ns := se.restart(who)
			m := se.mark()
			ns.tableWatchTick(se.e.ctx)
			if se.readable(ns) != 0 {
				t.Fatalf("%s: yeniden başlatmadan hemen sonra doğrulanmadan hiçbir gün okunmamalı: %d", who, se.readable(ns))
			}
			drainQueue(ns)
			ns.tableWatchTick(se.e.ctx)
			if se.readable(ns) != 3 {
				t.Fatalf("%s: hafif doğrulamadan sonra 3 gün okunmalı: %d", who, se.readable(ns))
			}
			if n := se.count(m, pLight); n != 1 {
				t.Errorf("%s: hafif doğrulama sorgusu %d, beklenen 1", who, n)
			}
			if n := se.count(m, pDigest); n != 0 {
				t.Errorf("%s: içerik özeti %d, beklenen 0", who, n)
			}
			// Bir tur daha: yine sorgu yok.
			m = se.mark()
			ns.tableWatchTick(se.e.ctx)
			if n := se.count(m, pLight) + se.count(m, pDigest); n != 0 {
				t.Errorf("%s: kararlı turda sorgu %d", who, n)
			}
		}
		if fmt.Sprint(rowsOf(t, se)) != fmt.Sprint(legacy) {
			t.Fatalf("yeniden başlatma kanıt satırı yazdı")
		}
		// If nothing changed (like a closed month) there is not even a query at startup: rewrite the rows with the current facts, restart.
		st := se.sA.tableStateUncached(se.e.ctx)
		for _, d := range se.days {
			if _, err := se.e.pg.Exec(`UPDATE cold_day_table_proof SET tbl_fp = $1 WHERE day = $2 AND node = 'replicated'`, dayFingerprint(st.fps, partitionIDsOfDay(d, se.sA.serverLoc(se.e.ctx))), d); err != nil {
				t.Fatal(err)
			}
		}
		ns := se.restart("A")
		m := se.mark()
		ns.tableWatchTick(se.e.ctx)
		if se.readable(ns) != 3 || se.count(m, pLight)+se.count(m, pDigest) != 0 {
			t.Errorf("bölüm kanıttan beri değişmediyse açılışta sorgusuz okunmalı: %d gün, %d sorgu", se.readable(ns), se.count(m, pLight)+se.count(m, pDigest))
		}
	})
}

// Another node proved: this node does not re-prove (computes no content digest, writes no row).
func TestStableProofsOtherNodeProvesOnce(t *testing.T) {
	forEachStableEnv(t, func(t *testing.T, se *stableEnv) {
		se.insert(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
			VALUES (generateUUIDv4(), now64(3), '2026-08-30 12:00:00', 'DB_SQL', 'late', '10.0.0.3', 'SELECT', 'select late', 'live')`)
		se.sync()
		// Order 1: B light-verifies first (the record is still old): it does not match, B's plan asks for a re-proof.
		se.sB.tableWatchTick(se.e.ctx)
		m := se.mark()
		// B's worker drains the queue: first a light verification (does not match) and the day is queued; but A proves in the meantime.
		if !se.sB.proveNext() { // lv:202608
			t.Fatal("B'nin kuyruğunda hafif doğrulama olmalı")
		}
		if n := se.count(m, pLight); n != 1 {
			t.Fatalf("hafif doğrulama %d", n)
		}
		if err := se.sA.ProveDay(se.e.ctx, "20260830"); err != nil { // A proves (a content digest)
			t.Fatal(err)
		}
		w := se.writes()
		m = se.mark()
		drainQueue(se.sB) // B's day job: the record matches A's -> no digest, no write
		if n := se.count(m, pDigest); n != 0 {
			t.Errorf("B yeniden kanıtladı (içerik özeti %d)", n)
		}
		if se.writes() != w {
			t.Errorf("B satıra yazdı")
		}
		se.settle()
		for name, s := range map[string]*ColdTierService{"A": se.sA, "B": se.sB} {
			if d, ok := s.tableDaysFor("20260828", "20260830", nil); !ok || len(d) != 2 || d["20260830"] {
				t.Errorf("%s: 20260830 kanıtsız, öbür iki gün okunmalı: %v %v", name, ok, d)
			}
		}
		if se.count(m, pDigest) != 0 {
			t.Errorf("sonraki turlarda içerik özeti çalıştı")
		}
	})
}

func TestClassifyParts(t *testing.T) {
	day := func(d int) int64 { return time.Date(2026, 8, d, 12, 0, 0, 0, time.UTC).Unix() }
	p := func(name string, mn, mx int64, rows uint64, t1, t2 int64) partInfo {
		return partInfo{name: name, minB: mn, maxB: mx, rows: rows, minT: t1, maxT: t2}
	}
	big := p("202608_0_7_1", 0, 7, 100, day(28), day(30))
	newToday := p("202608_8_8_0", 8, 8, 1, day(31), day(31))
	cases := []struct {
		name      string
		prev, cur []partInfo
		want      [][2]int64
	}{
		{"değişiklik yok", []partInfo{big}, []partInfo{big}, nil},
		{"bugünün yeni parçası", []partInfo{big}, []partInfo{big, newToday}, [][2]int64{{day(31), day(31)}}},
		{"saf birleştirme", []partInfo{big, newToday}, []partInfo{p("202608_0_8_2", 0, 8, 101, day(28), day(31))}, nil},
		{"yinelenen anahtarı eleyen birleştirme", []partInfo{big, newToday}, []partInfo{p("202608_0_8_2", 0, 8, 90, day(28), day(31))}, nil},
		{"yeni blokla karışmış birleştirme", []partInfo{big}, []partInfo{p("202608_0_8_2", 0, 8, 101, day(28), day(31))}, [][2]int64{{day(28), day(31)}}},
		{"parça düştü", []partInfo{big, newToday}, []partInfo{newToday}, [][2]int64{{day(28), day(30)}}},
		{"bölüm düştü", []partInfo{big}, nil, [][2]int64{{day(28), day(30)}}},
		{"mutasyonla yeniden yazılmış (aynı aralık, satır eşit)", []partInfo{big}, []partInfo{p("202608_0_7_1_9", 0, 7, 100, day(28), day(30))}, nil},
		{"boşluk dolduran geç parça", []partInfo{p("202608_0_3_1", 0, 3, 10, day(28), day(28)), p("202608_5_7_1", 5, 7, 10, day(29), day(29))},
			[]partInfo{p("202608_0_3_1", 0, 3, 10, day(28), day(28)), p("202608_4_4_0", 4, 4, 1, day(28), day(28)), p("202608_5_7_1", 5, 7, 10, day(29), day(29))}, [][2]int64{{day(28), day(28)}}},
		{"zaman aralığı bilinmiyor", []partInfo{big}, []partInfo{big, p("202608_8_8_0", 8, 8, 1, 0, 0)}, [][2]int64{{0, 0}}},
	}
	for _, c := range cases {
		got := classifyParts(c.prev, c.cur)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: %v, beklenen %v", c.name, got, c.want)
		}
	}
}

func TestFpStableAndBlocks(t *testing.T) {
	// The real form of tp-v2 rows (lab): "202612=zk:<path>:87781.0.7745.m<hash>/<n>.<hash>/<n>;"
	a := "202612=zk:/clickhouse/tables/01/default/global_db_activity_logs:87781.0.7745.m1f3a/2.0/0;"
	b := "202612=zk:/clickhouse/tables/01/default/global_db_activity_logs:87787.0.7746.m1f3a/2.0/0;"
	if fpStable(a) != fpStable(b) || fpBlocks(a) == fpBlocks(b) {
		t.Fatalf("kararlı kısım aynı, blok kısmı farklı olmalı:\n %s | %s\n %s | %s", fpStable(a), fpBlocks(a), fpStable(b), fpBlocks(b))
	}
	if fpBlocks(a) != "87781.0.7745" {
		t.Errorf("fpBlocks = %q", fpBlocks(a))
	}
	c := "202612=zk:/clickhouse/tables/01/default/global_db_activity_logs:87781.0.7745.m9999/3.0/0;" // mutation trace differs
	if fpStable(a) == fpStable(c) {
		t.Error("mutasyon izi farkı kararlı kısımda görünmeli")
	}
	u := "202609=7db3f2f7-94b7-4344-8990-f707296bc48c:5.0.3.m0/0.0/0;202610=-;"
	if fpStable(u) != "202609=7db3f2f7-94b7-4344-8990-f707296bc48c:m0/0.0/0;202610=-;" || fpBlocks(u) != "5.0.3" {
		t.Errorf("yerel uuid biçimi: %q %q", fpStable(u), fpBlocks(u))
	}
}
