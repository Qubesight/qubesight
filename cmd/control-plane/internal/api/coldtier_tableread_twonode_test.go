// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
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

// Table proof in a replicated (two-node) cluster (2.0.139 round 13): the proof is stored once under the "replicated" node key and must be valid on both replicas.
// The old fingerprint contained the local table uuid (different across replicas): the two nodes treated each other's proof as stale and kept rewriting it.
//
// Two tests: (1) TestTwoNodeSimulatedReplicatedProofsDoNotFlipFlop: always runs; two ColdTierService instances on a single-server ClickHouse, with different local uuids
// and the same ZooKeeper path (the "replicated" view, simRepl) and the same PG; (2) TestTwoReplicaProofsOnRealReplicatedClickHouse: two real replicas + Keeper
// (QUBESIGHT_TEST_CH_REPL_A/_B, docs/testing/2.0.138/cold-tier-ci.md section 4).

func newSecondService(e *tblEnv, gm *GuardiumManager) *ColdTierService {
	gm.SetDB(e.pg)
	return &ColdTierService{a: &Assurance{GM: gm}, now: time.Now}
}

type proofRowT struct {
	fp, ver, verified string
	proven            bool
}

func readProofRows(t *testing.T, pg *sql.DB) map[string]proofRowT {
	t.Helper()
	rows, err := pg.Query(`SELECT day, tbl_fp, proof_ver, proven, verified_at::text FROM cold_day_table_proof WHERE node = 'replicated' ORDER BY day`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]proofRowT{}
	for rows.Next() {
		var d string
		var r proofRowT
		if err := rows.Scan(&d, &r.fp, &r.ver, &r.proven, &r.verified); err != nil {
			t.Fatal(err)
		}
		out[strings.TrimSpace(d)] = r
	}
	return out
}

func waitTwoNode(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	for dl := time.Now().Add(d); time.Now().Before(dl); time.Sleep(150 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("zaman aşımı: %s", what)
}

// stmtCountOn: the number of queries that finished since `since` and touched the given table on one ClickHouse node (that node's system.query_log).
func stmtCountOn(t *testing.T, conn clickhouse.Conn, since time.Time, pattern string) uint64 {
	t.Helper()
	ctx := context.Background()
	if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	var n uint64
	q := "SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND event_time_microseconds > fromUnixTimestamp64Micro(toInt64(?)) AND current_database = currentDatabase() AND query LIKE '%" + pattern + "%' AND query NOT LIKE '%system.query_log%'"
	if err := conn.QueryRow(ctx, q, since.UnixMicro()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTwoNodeSimulatedReplicatedProofsDoNotFlipFlop(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	oldDelay, oldPause := dayVerifyStartDelay, dayVerifyPause
	dayVerifyStartDelay, dayVerifyPause = 0, 0
	t.Cleanup(func() { dayVerifyStartDelay, dayVerifyPause = oldDelay, oldPause; resetProveQueue() })
	resetProveQueue()
	_ = e.s.SetTableReadEnabled(e.ctx, true)

	const zk = "/clickhouse/tables/01/qs139r13sim"
	okRow := replicaRow{totalReplicas: 2, activeReplicas: 2}
	sA, sB := e.s, newSecondService(e, &GuardiumManager{Repo: e.gm.Repo})
	sA.simRepl = &simReplica{uuid: "7db3f2f7-94b7-4344-8990-f707296bc48c", host: "node1", row: okRow}
	sB.simRepl = &simReplica{uuid: "a698b699-1bbc-4f69-b014-166d44968009", host: "node2", row: okRow}
	sA.simRepl.row.zkPath, sB.simRepl.row.zkPath = zk, zk

	// Component 1: the fingerprint is the same on both "replicas"; it does not contain the local uuid, it contains the replicated path.
	stA, stB := sA.tableStateUncached(e.ctx), sB.tableStateUncached(e.ctx)
	if !stA.ok || !stB.ok {
		t.Fatalf("durum uygun değil: %q / %q", stA.why, stB.why)
	}
	for p, fp := range stA.fps {
		if fp != stB.fps[p] {
			t.Errorf("bölüm %s: parmak izi replikalar arasında farklı:\n A %s\n B %s", p, fp, stB.fps[p])
		}
		if strings.Contains(fp, sA.simRepl.uuid) || strings.Contains(fp, sB.simRepl.uuid) || !strings.Contains(fp, "zk:"+zk) {
			t.Errorf("bölüm %s: parmak izi yerel uuid taşımamalı, ZooKeeper yolunu taşımalı: %s", p, fp)
		}
	}
	if stA.node != "replicated" || stB.node != "replicated" {
		t.Fatalf("düğüm anahtarı 'replicated' olmalı: %s %s", stA.node, stB.node)
	}

	// A proves; both nodes read the days from the table.
	for _, d := range e.days {
		if err := sA.ProveDay(e.ctx, d); err != nil {
			t.Fatalf("A ProveDay %s: %v", d, err)
		}
	}
	sA.tableWatchTick(e.ctx)
	sB.tableWatchTick(e.ctx)
	for name, s := range map[string]*ColdTierService{"A": sA, "B": sB} {
		days, ok := s.tableDaysFor("20260828", "20260831", nil)
		if !ok || len(days) != len(e.days) {
			t.Fatalf("%s: günler tablodan okunmalı: ok=%v %v", name, ok, days)
		}
	}
	// B proves the same days too: same content, nothing is written to the row (verified_at does not move).
	before := readProofRows(t, e.pg)
	for _, d := range e.days {
		if err := sB.ProveDay(e.ctx, d); err != nil {
			t.Fatalf("B ProveDay %s: %v", d, err)
		}
	}
	if sA.proofWrites.Load() != int64(len(e.days)) || sB.proofWrites.Load() != 0 {
		t.Fatalf("yazımlar: A=%d (beklenen %d) B=%d (beklenen 0)", sA.proofWrites.Load(), len(e.days), sB.proofWrites.Load())
	}
	if got := readProofRows(t, e.pg); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("B'nin aynı kanıtı satırı değiştirdi:\n önce %v\n sonra %v", before, got)
	}

	// 5 alternating watcher rounds: no writes, stays proven, per-round limit on state queries.
	t0 := e.chNow()
	for i := 0; i < 5; i++ {
		sA.tableWatchTick(e.ctx)
		sB.tableWatchTick(e.ctx)
		for name, s := range map[string]*ColdTierService{"A": sA, "B": sB} {
			if days, ok := s.tableDaysFor("20260828", "20260831", nil); !ok || len(days) != len(e.days) {
				t.Fatalf("tur %d %s: günler tablodan okunmalı: ok=%v %v", i, name, ok, days)
			}
		}
	}
	if n := e.sysStmtCount(t0, "toUnixTimestamp(min_time)"); n > 10 {
		t.Errorf("10 turda system.parts %d sorgu (en çok 10)", n)
	}
	if n := e.sysStmtCount(t0, "FROM system.mutations"); n > 10 {
		t.Errorf("10 turda system.mutations %d sorgu (en çok 10)", n)
	}
	if sA.proofWrites.Load() != int64(len(e.days)) || sB.proofWrites.Load() != 0 {
		t.Fatalf("dönüşümlü turlardan sonra yazımlar: A=%d B=%d", sA.proofWrites.Load(), sB.proofWrites.Load())
	}
	if got := readProofRows(t, e.pg); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("dönüşümlü turlar satırları değiştirdi:\n önce %v\n sonra %v", before, got)
	}
	if n := sB.QueueUnprovenDays(e.ctx); n != 0 {
		t.Fatalf("hepsi kanıtlıyken B taraması %d gün yazdı", n)
	}

	// Replica lag (B inconsistent): B closes table mode, does not touch the records, does not prove; A is not affected.
	sB.simRepl.row.queue = 3
	sB.tableWatchTick(e.ctx)
	if _, ok := sB.tableDaysFor("20260828", "20260831", nil); ok {
		t.Fatal("uyumsuz replikada tablo kipi kapalı olmalı")
	}
	if err := sB.ProveDay(e.ctx, e.days[0]); err == nil {
		t.Fatal("uyumsuz replika kanıtlamamalı")
	}
	if got := readProofRows(t, e.pg); fmt.Sprint(got) != fmt.Sprint(before) {
		t.Fatalf("uyumsuz replika kayıtları değiştirdi:\n önce %v\n sonra %v", before, got)
	}
	sA.tableWatchTick(e.ctx)
	if days, ok := sA.tableDaysFor("20260828", "20260831", nil); !ok || len(days) != len(e.days) {
		t.Fatalf("A etkilenmemeli: %v %v", ok, days)
	}
	sB.simRepl.row.queue = 0
	sB.tableWatchTick(e.ctx)
	if days, ok := sB.tableDaysFor("20260828", "20260831", nil); !ok || len(days) != len(e.days) {
		t.Fatalf("B uyumlanınca tablodan okumalı: %v %v", ok, days)
	}

	// A real change (the same on both replicas): only the affected day (20260830) fails the light verification and is re-proven once; the rows of the other days are not touched.
	e.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
		VALUES (generateUUIDv4(), now64(3), '2026-08-30 12:00:00', 'DB_SQL', 'late', '10.0.0.3', 'SELECT', 'select late', 'live')`)
	bumpTableGen() // like the product path: the old snapshot is not used
	sA.tableWatchTick(e.ctx)
	sB.tableWatchTick(e.ctx)
	if days, ok := sA.tableDaysFor("20260828", "20260831", nil); !ok || len(days) != 3 || days["20260830"] {
		t.Fatalf("geç satır eklenen gün tablodan okunmamalı, öbürleri okunmalı: %v %v", ok, days)
	}
	waitTwoNode(t, "yeniden kanıt", 60*time.Second, func() bool {
		r := readProofRows(t, e.pg)
		return strings.Contains(r["20260830"].fp, "zk:"+zk) && r["20260830"].fp != before["20260830"].fp
	})
	for proveQueueLen() > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	w := sA.proofWrites.Load() + sB.proofWrites.Load()
	if w != int64(len(e.days)+1) {
		t.Fatalf("toplam yazım %d, beklenen %d (başlangıç + etkilenen tek gün)", w, len(e.days)+1)
	}
	after := readProofRows(t, e.pg)
	for _, d := range []string{"20260828", "20260829", "20260831"} {
		if after[d] != before[d] {
			t.Errorf("%s satırı değişti (dokunulmamalıydı): %v -> %v", d, before[d], after[d])
		}
	}
	for i := 0; i < 5; i++ {
		sA.tableWatchTick(e.ctx)
		sB.tableWatchTick(e.ctx)
	}
	if sA.proofWrites.Load()+sB.proofWrites.Load() != w || fmt.Sprint(readProofRows(t, e.pg)) != fmt.Sprint(after) {
		t.Fatal("yeniden kanıttan sonra dönüşümlü turlar kayıt yazmamalı")
	}
	// The inserted row is not in the archive: 20260830 is unproven; the other 3 days are read from the table on both nodes.
	for name, s := range map[string]*ColdTierService{"A": sA, "B": sB} {
		if days, ok := s.tableDaysFor("20260828", "20260831", nil); !ok || len(days) != 3 || days["20260830"] {
			t.Fatalf("%s: 3 kanıtlı gün (20260830 hariç) beklenir: %v %v", name, ok, days)
		}
	}

	// tp-v1 records: re-proven once to tp-v2, the archive side is not read again, then stable.
	hookCalls := 0
	oldHook := proofArchiveRKeyHook
	proofArchiveRKeyHook = func(ctx context.Context, s *ColdTierService, day string) (string, error) {
		hookCalls++
		return oldHook(ctx, s, day)
	}
	t.Cleanup(func() { proofArchiveRKeyHook = oldHook })
	if _, err := e.pg.Exec(`UPDATE cold_day_table_proof SET proof_ver = 'tp-v1', tbl_fp = '7db3f2f7-94b7-4344-8990-f707296bc48c:1.1.1.m0/0.0/0' WHERE node = 'replicated'`); err != nil {
		t.Fatal(err)
	}
	w0 := sA.proofWrites.Load() + sB.proofWrites.Load()
	sA.tableWatchTick(e.ctx)
	sB.tableWatchTick(e.ctx)
	waitTwoNode(t, "tp-v1 -> tp-v2", 60*time.Second, func() bool {
		for _, r := range readProofRows(t, e.pg) {
			// A proven record carries tableProofVersion; the unproven day (20260830) carries unprovenProofVer since the lab5 re-evaluation revision.
			if !proofVerCurrent(tableProofRow{ver: r.ver, proven: r.proven}) {
				return false
			}
		}
		return true
	})
	for proveQueueLen() > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	if hookCalls != 0 {
		t.Errorf("tp-v1 yeniden kanıtı arşiv dosyalarını okudu (%d çağrı)", hookCalls)
	}
	w1 := sA.proofWrites.Load() + sB.proofWrites.Load()
	if w1-w0 != int64(len(e.days)) {
		t.Errorf("tp-v1 yeniden kanıtı %d yazım yaptı, beklenen %d (bir kez, gün başına)", w1-w0, len(e.days))
	}
	for i := 0; i < 5; i++ {
		sA.tableWatchTick(e.ctx)
		sB.tableWatchTick(e.ctx)
	}
	if sA.proofWrites.Load()+sB.proofWrites.Load() != w1 {
		t.Error("tp-v2'ye geçişten sonra yazım sürmemeli")
	}
}

// TestWatcherRateGuardAndProofsDoNotKick: only a generation increase wakes the watcher, and whatever happens the gap between two rounds is at least tableKickMin.
func TestWatcherRateGuardAndProofsDoNotKick(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	e.tick()
	// Writing a proof does not increase the generation (does not wake the watcher).
	g0 := tableStateEpoch.Load()
	if err := e.s.ProveDay(e.ctx, e.days[0]); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if tableStateEpoch.Load() != g0 {
		t.Fatal("kanıt/gözcü turu kuşağı artırmamalı")
	}
	t0 := e.chNow()
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	e.s.StartTableWatcher(ctx)
	end := time.Now().Add(17 * time.Second)
	for time.Now().Before(end) {
		bumpTableGen() // continuous waking
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	n := e.sysStmtCount(t0, "FROM system.mutations")
	// 5 s initial wait + 10 s interval: at most 2 rounds in 17 s (with a 3 s interval there would be 5+ rounds).
	if n < 1 || n > 2 {
		t.Errorf("17 sn sürekli uyandırmada %d gözcü turu, beklenen 1-2", n)
	}
}

// TestHotDayCountsServedFromWatcherSnapshot: while the watcher snapshot is fresh, hotDayCounts does not ask system.parts; the result is the same as the querying path; with the switch off the query is made.
func TestHotDayCountsServedFromWatcherSnapshot(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	e.tick()
	from, to := time.Date(2026, 8, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 4, 0, 0, 0, 0, time.UTC)
	hotMonthCache.Lock()
	hotMonthCache.m = map[string]hotMonthCounts{}
	hotMonthCache.Unlock()
	want, err := hotDayCounts(e.ctx, e.conn, from, to) // sorgulayan yol
	if err != nil {
		t.Fatal(err)
	}
	sigs := e.s.hotSigsFromSnapshot(from, to)
	if sigs == nil {
		t.Fatal("taze görüntüyle imzalar görüntüden gelmeli")
	}
	t0 := e.chNow()
	got, err := hotDayCountsSnap(e.ctx, e.conn, from, to, sigs)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("görüntüden imzayla sayım farklı:\n %v\n %v", got, want)
	}
	if n := e.sysStmtCount(t0, "FROM system.parts AS p"); n != 0 {
		t.Errorf("görüntüden hizmet: system.parts sorgusu %d, beklenen 0", n)
	}
	// When the data changes the signature changes and the count is refreshed (one round later).
	e.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
		VALUES (generateUUIDv4(), now64(3), '2026-09-02 12:00:00', 'DB_SQL', 'snap', '10.0.0.3', 'SELECT', 'select snap', 'live')`)
	bumpTableGen()
	if e.s.hotSigsFromSnapshot(from, to) != nil {
		t.Fatal("kuşak değişince görüntü kullanılmamalı (sorgu yolu)")
	}
	e.tick()
	got2, err := hotDayCountsSnap(e.ctx, e.conn, from, to, e.s.hotSigsFromSnapshot(from, to))
	if err != nil {
		t.Fatal(err)
	}
	if got2["20260902"] != want["20260902"]+1 {
		t.Fatalf("ekleme sonraki turda sayıma yansımalı: %d -> %d", want["20260902"], got2["20260902"])
	}
	// Kill switch: the snapshot is dropped, the signatures come from the query.
	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	e.tick()
	if e.s.hotSigsFromSnapshot(from, to) != nil {
		t.Fatal("anahtar kapalıyken görüntüden imza verilmemeli")
	}
	_ = e.s.SetTableReadEnabled(e.ctx, true)
}

// TestCountResponsesAlwaysCarrySource: the "source" object of a count response is never omitted on any path; archive days coming from the digest set archive_read correctly.
func TestCountResponsesAlwaysCarrySource(t *testing.T) {
	// Muhasebe yok: kaynak bilinemez -> partial.
	m := withCountSource(context.Background(), map[string]interface{}{"status": "success"}, true)
	si, ok := m["source"].(map[string]interface{})
	if !ok || si["partial"] != true || si["archive_read"] != true {
		t.Fatalf("muhasebesiz sayım: source = %v", m["source"])
	}
	// Accounting exists, the archive contribution is from the digest (no file was read): archive_read is true; the live/archive days come from the same decision as the page.
	acct := &sourceAcct{from: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), to: time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC),
		dec: &tableDecision{days: map[string]bool{}, archiveDays: 4, cutoff: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)}}
	ctx := context.WithValue(context.Background(), srcAcctKey{}, acct)
	base := sourceInfo(ctx, true)
	if base["archive_read"] != false || base["archive_days"] != 4 {
		t.Fatalf("taban karar: %v", base)
	}
	m = withCountSource(ctx, map[string]interface{}{}, true)
	si = m["source"].(map[string]interface{})
	if si["archive_read"] != true || si["live_days"] != base["live_days"] || si["archive_days"] != base["archive_days"] || si["partial"] != nil {
		t.Fatalf("özetten arşiv katkılı sayım: %v (taban %v)", si, base)
	}
	m = withCountSource(ctx, map[string]interface{}{}, false)
	if m["source"].(map[string]interface{})["archive_read"] != false {
		t.Fatalf("arşiv katkısı yoksa archive_read false: %v", m["source"])
	}
}

// ---- two real replicas ----

func TestTwoReplicaProofsOnRealReplicatedClickHouse(t *testing.T) {
	addrA, addrB := os.Getenv("QUBESIGHT_TEST_CH_REPL_A"), os.Getenv("QUBESIGHT_TEST_CH_REPL_B")
	if addrA == "" || addrB == "" {
		if os.Getenv("QUBESIGHT_REQUIRE_WORM_TESTS") == "1" {
			t.Fatal("QUBESIGHT_TEST_CH_REPL_A / _B (two-replica ClickHouse with Keeper) are required: see docs/testing/2.0.138/cold-tier-ci.md")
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
	dbName := "qs139r13_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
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
		if err := connB.Exec(sc, "SYSTEM SYNC REPLICA global_db_activity_logs"); err != nil {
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
	oldDelay, oldPause := dayVerifyStartDelay, dayVerifyPause
	dayVerifyStartDelay, dayVerifyPause = 0, 0
	t.Cleanup(func() { dayVerifyStartDelay, dayVerifyPause = oldDelay, oldPause; resetProveQueue() })
	_ = eA.s.SetTableReadEnabled(ctx, true)
	sA, sB := eA.s, eB.s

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
	days := eA.days

	tick := func() { sA.tableWatchTick(ctx); sB.tableWatchTick(ctx) }
	totalWrites := func() int64 { return sA.proofWrites.Load() + sB.proofWrites.Load() }
	readable := func(s *ColdTierService) int {
		d, ok := s.tableDaysFor("20260828", "20260831", nil)
		if !ok {
			return -1
		}
		return len(d)
	}

	// Components on real replicas: the local uuids differ, the fingerprint is the same.
	stA, stB := sA.tableStateUncached(ctx), sB.tableStateUncached(ctx)
	if !stA.ok || !stB.ok {
		t.Fatalf("durum uygun değil: %q / %q", stA.why, stB.why)
	}
	if stA.luuid == stB.luuid {
		t.Fatalf("iki replikanın yerel uuid'si aynı çıktı (%s): bu test farkı yakalayamaz", stA.luuid)
	}
	for p, fp := range stA.fps {
		t.Logf("bölüm %s: A=%s | B=%s", p, fp, stB.fps[p])
		if fp != stB.fps[p] {
			t.Errorf("bölüm %s: parmak izi replikalar arasında farklı", p)
		}
		if strings.Contains(fp, stA.luuid) || strings.Contains(fp, stB.luuid) {
			t.Errorf("bölüm %s: parmak izi yerel uuid taşıyor: %s", p, fp)
		}
	}
	t.Logf("yerel uuid A=%s B=%s", stA.luuid, stB.luuid)

	// A proves, B accepts the proof as is.
	for _, d := range days {
		if err := sA.ProveDay(ctx, d); err != nil {
			t.Fatalf("A ProveDay %s: %v", d, err)
		}
	}
	tick()
	if readable(sA) != len(days) || readable(sB) != len(days) {
		t.Fatalf("iki replika da günleri tablodan okumalı: A=%d B=%d", readable(sA), readable(sB))
	}
	for _, d := range days {
		if err := sB.ProveDay(ctx, d); err != nil {
			t.Fatalf("B ProveDay %s: %v", d, err)
		}
	}
	before := readProofRows(t, pg)
	if totalWrites() != int64(len(days)) {
		t.Fatalf("başlangıçta %d yazım, beklenen %d", totalWrites(), len(days))
	}

	// 5 alternating rounds: no writes, stays proven, at most 1 parts/mutations/replicas query per round (on each node).
	var tA, tB time.Time
	if err := connA.QueryRow(ctx, "SELECT now64(6)").Scan(&tA); err != nil {
		t.Fatal(err)
	}
	if err := connB.QueryRow(ctx, "SELECT now64(6)").Scan(&tB); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		tick()
		if readable(sA) != len(days) || readable(sB) != len(days) {
			t.Fatalf("tur %d: A=%d B=%d gün tablodan okunuyor", i, readable(sA), readable(sB))
		}
	}
	for name, c := range map[string]struct {
		conn clickhouse.Conn
		at   time.Time
	}{"A": {connA, tA}, "B": {connB, tB}} {
		for _, pat := range []string{"toUnixTimestamp(min_time)", "FROM system.mutations", "FROM system.replicas"} {
			if n := stmtCountOn(t, c.conn, c.at, pat); n != 5 {
				t.Errorf("%s: 5 turda %q sorgusu %d, beklenen tam 5 (tur başına 1)", name, pat, n)
			}
		}
	}
	if totalWrites() != int64(len(days)) || fmt.Sprint(readProofRows(t, pg)) != fmt.Sprint(before) {
		t.Fatalf("dönüşümlü turlar kayıt yazdı: yazım %d", totalWrites())
	}

	// B is behind (fetches stopped): A adds a row to 202608. B is inconsistent: it does not touch the record, does not read from the table, does not prove; A re-proves once.
	if err := connB.Exec(ctx, "SYSTEM STOP FETCHES global_db_activity_logs"); err != nil {
		t.Fatal(err)
	}
	eA.exec(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query, source)
		VALUES (generateUUIDv4(), now64(3), '2026-08-30 12:00:00', 'DB_SQL', 'late', '10.0.0.3', 'SELECT', 'select late', 'live')`)
	bumpTableGen()
	// A's insert is written to the Keeper log and A returns, but B's queue pulls the log ASYNCHRONOUSLY (Keeper watcher, a few ms to hundreds of ms): if a round is run on B right after the insert
	// finishes, B has not yet seen the entry (queue empty, log_pointer = log_max+1) and is counted as "consistent". This is not a product bug but test timing
	// (2.0.140 measurement: line 578 in 4 of 8 runs; once B's query was interleaved it passed 6/6). Wait until B's queue sees the entry.
	waitTwoNode(t, "B'nin kuyruğunda bekleyen girdi", 20*time.Second, func() bool {
		var q uint32
		return connB.QueryRow(ctx, "SELECT queue_size FROM system.replicas WHERE database = currentDatabase() AND table = 'global_db_activity_logs'").Scan(&q) == nil && q > 0
	})
	sB.tableWatchTick(ctx)
	if readable(sB) != -1 {
		t.Fatalf("geride kalan replika tabloyu kapatmalı (neden: %v)", sB.tblSnap.Load().why)
	}
	t.Logf("B geride: %s", sB.tblSnap.Load().why)
	if err := sB.ProveDay(ctx, days[0]); err == nil {
		t.Fatal("geride kalan replika kanıtlamamalı")
	}
	if fmt.Sprint(readProofRows(t, pg)) != fmt.Sprint(before) {
		t.Fatal("geride kalan replika kayıtlara dokundu")
	}
	sA.tableWatchTick(ctx)
	sA.tableWatchTick(ctx)
	sB.tableWatchTick(ctx)
	// Round 14: only the day that received a late row (20260830) fails the light verification and is re-proven; the rows of the other days are not touched.
	waitTwoNode(t, "A'nın yeniden kanıtı", 90*time.Second, func() bool {
		return readProofRows(t, pg)["20260830"].fp != before["20260830"].fp
	})
	time.Sleep(time.Second)
	if totalWrites() != int64(len(days)+1) {
		t.Fatalf("yazım %d, beklenen %d", totalWrites(), len(days)+1)
	}
	if readable(sB) != -1 {
		t.Fatal("B hâlâ geride: tablo kapalı kalmalı")
	}
	afterA := readProofRows(t, pg)

	// B catches up: it sees A's proof as is (without writing), both nodes read the same days from the table.
	if err := connB.Exec(ctx, "SYSTEM START FETCHES global_db_activity_logs"); err != nil {
		t.Fatal(err)
	}
	syncB()
	for i := 0; i < 5; i++ {
		tick()
	}
	if readable(sA) != 3 || readable(sB) != 3 {
		t.Fatalf("yetişince iki replika 3 kanıtlı günü (20260830 hariç) tablodan okumalı: A=%d B=%d (B: %v)", readable(sA), readable(sB), sB.tblSnap.Load().why)
	}
	if totalWrites() != int64(len(days)+1) || fmt.Sprint(readProofRows(t, pg)) != fmt.Sprint(afterA) {
		t.Fatalf("yetişme sonrası kayıt yazıldı: yazım %d", totalWrites())
	}

	// Mutation (the same mutation ids on both replicas, finished on both): the fingerprints are still the same; then stable.
	if err := connA.Exec(ctx, "ALTER TABLE global_db_activity_logs UPDATE db_user = 'mutuser' WHERE db_user = 'u1' AND sql_timestamp < '2026-08-29 00:00:00' SETTINGS mutations_sync = 2"); err != nil {
		t.Fatal(err)
	}
	syncB()
	mA, mB := sA.tableStateUncached(ctx), sB.tableStateUncached(ctx)
	if !mA.ok || !mB.ok {
		t.Fatalf("mutasyon sonrası durum: %q / %q", mA.why, mB.why)
	}
	for p, fp := range mA.fps {
		if fp != mB.fps[p] {
			t.Errorf("mutasyon sonrası bölüm %s farklı:\n A %s\n B %s", p, fp, mB.fps[p])
		}
	}
	for i := 0; i < 3; i++ {
		tick()
	}
	waitTwoNode(t, "mutasyon sonrası yeniden kanıt", 90*time.Second, func() bool {
		r := readProofRows(t, pg)
		for _, d := range days {
			if r[d].fp == afterA[d].fp {
				return false
			}
		}
		return true
	})
	for proveQueueLen() > 0 {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)
	w := totalWrites()
	settled := readProofRows(t, pg)
	for i := 0; i < 5; i++ {
		tick()
	}
	if totalWrites() != w || fmt.Sprint(readProofRows(t, pg)) != fmt.Sprint(settled) {
		t.Fatalf("mutasyon sonrası dönüşümlü turlar kayıt yazdı (%d -> %d)", w, totalWrites())
	}
}
