// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/chmirror"
)

func TestSettingsScaleWithServerCap(t *testing.T) {
	const gib = uint64(1 << 30)
	for _, c := range []struct {
		cap     uint64
		threads uint64
	}{{4 * gib, 2}, {16 * gib, 8}, {64 * gib, 32}} {
		b := Budget{ServerCap: c.cap, Threads: c.threads}
		prevSpill := ^uint64(0)
		for level := 0; level <= MaxLevel; level++ {
			s := b.Settings(level)
			mem, spill := s["max_memory_usage"].(uint64), s["max_bytes_before_external_group_by"].(uint64)
			if mem == 0 || mem >= c.cap || spill >= mem || spill >= prevSpill {
				t.Fatalf("tavan %d GiB kademe %d: sorgu %d, taşma %d (önceki taşma %d)", c.cap/gib, level, mem, spill, prevSpill)
			}
			prevSpill = spill
		}
		if got := b.Settings(1)["max_threads"]; got != c.threads/2 {
			t.Fatalf("kademe 1 iş parçacığı %v, beklenen %d", got, c.threads/2)
		}
		if got := b.Settings(2)["max_threads"]; got != uint64(1) {
			t.Fatalf("kademe 2 iş parçacığı %v", got)
		}
	}
	// On a 16 GiB server the query ceiling is four times that of a 4 GiB one: no fixed number.
	small, big := Budget{ServerCap: 4 * gib}.Settings(0), Budget{ServerCap: 16 * gib}.Settings(0)
	if r := float64(big["max_memory_usage"].(uint64)) / float64(small["max_memory_usage"].(uint64)); r < 3.99 || r > 4.01 {
		t.Fatalf("sorgu tavanı sunucu tavanıyla orantılı değil: %v / %v", small["max_memory_usage"], big["max_memory_usage"])
	}
	// If the ceiling is unknown, the server's own settings stay in effect at the normal tier.
	if s := (Budget{}).Settings(0); len(s) != 0 {
		t.Fatalf("tavan bilinmezken ayar verilmemeli: %v", s)
	}
}

func TestReadOnly(t *testing.T) {
	for q, want := range map[string]bool{
		"SELECT 1":                         true,
		"  \n with x AS (SELECT 1) SELECT": true,
		"(SELECT 1) UNION ALL (SELECT 2)":  true,
		"-- not\nSELECT 1":                 true,
		"/* c */ SHOW TABLES":              true,
		"INSERT INTO t SELECT 1":           false,
		"ALTER TABLE t DELETE WHERE 1":     false,
		"-- SELECT":                        false,
		"OPTIMIZE TABLE t":                 false,
	} {
		if got := readOnly(q); got != want {
			t.Errorf("readOnly(%q) = %v", q, got)
		}
	}
}

func TestCallerThreadsYieldToLowerLevel(t *testing.T) {
	c := &Conn{budget: Budget{ServerCap: 8 << 30, Threads: 8}, known: true, probed: time.Now()}
	ctx := Threads(context.Background(), 4)
	if got := c.settings(ctx, 0)["max_threads"]; got != uint64(4) {
		t.Fatalf("olağan kademede çağıranın sınırı geçerli olmalı: %v", got)
	}
	if got := c.settings(ctx, MaxLevel)["max_threads"]; got != uint64(1) {
		t.Fatalf("en düşük kademede daha az iş parçacığı geçerli olmalı: %v", got)
	}
}

// liveConn connects to a real ClickHouse (skipped if QUBESIGHT_TEST_CLICKHOUSE_ADDR is unset).
func liveConn(t *testing.T) driver.Conn {
	t.Helper()
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR yok")
	}
	user := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_USER")
	if user == "" {
		user = "default"
	}
	conn, err := chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "default", Username: user, Password: os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")}, DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// The real server ceiling is read and the proportioned settings really are sent with every query.
func TestLiveSettingsFollowServerCap(t *testing.T) {
	c := Wrap(liveConn(t)).(*Conn)
	ctx := context.Background()
	b := c.Budget(ctx)
	if b.ServerCap == 0 || b.Threads == 0 {
		t.Fatalf("sunucu tavanı okunamadı: %+v", b)
	}
	for level := 0; level <= MaxLevel; level++ {
		want := b.Settings(level)
		var mem, spill, threads uint64
		if err := c.QueryRow(WithLevel(ctx, level), "SELECT toUInt64(getSetting('max_memory_usage')), toUInt64(getSetting('max_bytes_before_external_group_by')), toUInt64(getSetting('max_threads'))").Scan(&mem, &spill, &threads); err != nil {
			t.Fatal(err)
		}
		if mem != want["max_memory_usage"] || spill != want["max_bytes_before_external_group_by"] {
			t.Fatalf("kademe %d: sunucuda sorgu %d taşma %d, beklenen %v / %v", level, mem, spill, want["max_memory_usage"], want["max_bytes_before_external_group_by"])
		}
		if w, ok := want["max_threads"]; ok && threads != w {
			t.Fatalf("kademe %d: iş parçacığı %d, beklenen %v", level, threads, w)
		}
	}
}

// Real memory error: at the normal and first low tier the query ceiling is 1 MB (for the test), and ClickHouse aborts the query with MEMORY_LIMIT_EXCEEDED.
// The wrapper retries with a lower tier and the query completes; the caller never sees the error. A non-repeatable write is not retried.
func TestLiveMemoryErrorFallsBackAndCompletes(t *testing.T) {
	raw := liveConn(t)
	prevSettings, prevWaits, prevHook := levelSettings, retryWaits, onRetry
	t.Cleanup(func() { levelSettings, retryWaits, onRetry = prevSettings, prevWaits, prevHook })
	levelSettings = func(b Budget, level int) clickhouse.Settings {
		s := b.Settings(level)
		if level < MaxLevel {
			s["max_memory_usage"] = uint64(1 << 20)
		}
		return s
	}
	retryWaits = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	var retries []int
	onRetry = func(level int) { retries = append(retries, level) }
	c := Wrap(raw)
	ctx := context.Background()
	const heavy = "SELECT toUInt64(number % 200000) AS k, count() AS n FROM numbers(2000000) GROUP BY k ORDER BY k"

	// It is shown that the same setting used directly (without the wrapper) really does produce a memory error.
	if err := raw.Exec(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_memory_usage": 1 << 20})), "SELECT count() FROM ("+heavy+")"); !IsMemoryErr(err) {
		t.Fatalf("test sorgusu 1 MB sınırda bellek hatası vermeli, hata: %v", err)
	}

	// Query: the error arrives during streaming, before the first row.
	rows, err := c.Query(ctx, heavy)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("akış: %v", err)
	}
	rows.Close()
	if count != 200000 || len(retries) != 2 || retries[1] != MaxLevel {
		t.Fatalf("Query: %d satır, yeniden denemeler %v", count, retries)
	}

	// QueryRow: the error is seen during Scan.
	retries = nil
	var n uint64
	if err := c.QueryRow(ctx, "SELECT count() FROM ("+heavy+")").Scan(&n); err != nil || n != 200000 || len(retries) != 2 {
		t.Fatalf("QueryRow: n=%d err=%v yeniden denemeler %v", n, err, retries)
	}

	// Select: the partial result of the previous attempt is discarded.
	retries = nil
	var out []struct {
		K uint64 `ch:"k"`
		N uint64 `ch:"n"`
	}
	if err := c.Select(ctx, &out, heavy); err != nil || len(out) != 200000 || len(retries) != 2 {
		t.Fatalf("Select: %d satır err=%v yeniden denemeler %v", len(out), err, retries)
	}

	// Non-repeatable write: not retried, the error is returned with an explanation.
	retries = nil
	tbl := "qs_chmem_test_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := raw.Exec(ctx, "CREATE TABLE default."+tbl+" (k UInt64, n UInt64) ENGINE = MergeTree ORDER BY k"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Exec(context.Background(), "DROP TABLE IF EXISTS default."+tbl) })
	err = c.Exec(ctx, "INSERT INTO default."+tbl+" "+heavy)
	if !IsMemoryErr(err) || len(retries) != 0 || !strings.Contains(err.Error(), "en düşük bellek kademesinde") {
		t.Fatalf("tekrarlanamayan yazma yeniden denenmemeli: err=%v yeniden denemeler %v", err, retries)
	}
	// If the caller declared it repeatable, the write also completes with less memory.
	if err := raw.Exec(ctx, "TRUNCATE TABLE default."+tbl); err != nil {
		t.Fatal(err)
	}
	if err := c.Exec(Idempotent(ctx), "INSERT INTO default."+tbl+" "+heavy); err != nil || len(retries) != 2 {
		t.Fatalf("tekrarlanabilir yazma: err=%v yeniden denemeler %v", err, retries)
	}
	if err := raw.QueryRow(ctx, "SELECT count() FROM default."+tbl).Scan(&n); err != nil || n != 200000 {
		t.Fatalf("yazılan satır %d err=%v", n, err)
	}
}

func TestInsertSelectRE(t *testing.T) {
	yes := []string{
		"INSERT INTO dash_facts_hourly SELECT 1",
		"  insert into dash_objects_daily\n\tSELECT toDate(x) FROM t",
		"INSERT INTO `default`.dash_tuple_hourly (a, b) SELECT a, b FROM t",
		"INSERT INTO t (a) WITH x AS (SELECT 1) SELECT * FROM x",
		"INSERT INTO TABLE db.t SETTINGS max_threads = 2 SELECT 1",
		"INSERT INTO t (SELECT 1)",
	}
	no := []string{
		"INSERT INTO dash_checkpoint (k, watermark) VALUES (1, ?)",
		"INSERT INTO t (a, b) VALUES ('SELECT', 'x')",
		"INSERT INTO t FORMAT Parquet",
		"SELECT * FROM t",
		"ALTER TABLE t DELETE WHERE 1",
		"CREATE TABLE t AS SELECT 1",
	}
	for _, q := range yes {
		if !insertSelectRE.MatchString(q) {
			t.Errorf("INSERT … SELECT sayılmalı: %q", q)
		}
	}
	for _, q := range no {
		if insertSelectRE.MatchString(q) {
			t.Errorf("INSERT … SELECT sayılmamalı: %q", q)
		}
	}
}

// A derived write (INSERT ... SELECT) is not caught by the replicated table's block deduplication. Without the wrapper the second identical block is dropped (the protection
// really works), with the wrapper both are written. Lab, Oct 27: in the cluster, slices of dashboard summaries with identical content were silently dropped with error 389.
// Skipped on a ClickHouse without Keeper (on a single server the deduplication protection does not honor this setting).
func TestLiveInsertSelectIsNotDeduplicated(t *testing.T) {
	raw := liveConn(t)
	ctx := context.Background()
	var zk uint64
	if err := raw.QueryRow(ctx, "SELECT count() FROM system.zookeeper WHERE path = '/'").Scan(&zk); err != nil {
		t.Skipf("Keeper yok (çoğaltılan tablo kurulamaz): %v", err)
	}
	tbl := fmt.Sprintf("qs_chmem_dedup_%d", time.Now().UnixNano())
	if err := raw.Exec(ctx, "CREATE TABLE "+tbl+" (k UInt8, n UInt64) ENGINE = ReplicatedSummingMergeTree('/clickhouse/tables/qs_chmem_test/"+tbl+"', 'r1') ORDER BY k"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Exec(context.Background(), "DROP TABLE IF EXISTS "+tbl+" SYNC") })
	count := func() uint64 {
		var n uint64
		if err := raw.QueryRow(ctx, "SELECT count() FROM "+tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ins := "INSERT INTO " + tbl + " SELECT 1, 200"
	for i := 0; i < 2; i++ {
		if err := raw.Exec(ctx, ins); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 1 {
		t.Fatalf("koruma çalışmıyor, test geçersiz: %d blok", n)
	}
	w := Wrap(raw)
	for i := 0; i < 2; i++ {
		if err := w.Exec(ctx, ins); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 3 {
		t.Fatalf("sarmalayıcıyla iki yazım da kalmalı: %d blok (beklenen 3)", n)
	}
	// If the caller explicitly asks for the protection, that applies.
	if err := w.Exec(WithSettings(ctx, clickhouse.Settings{"insert_deduplicate": 1}), ins); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 3 {
		t.Fatalf("açık ayar geçerli olmalı: %d blok", n)
	}
	// A write with VALUES preserves the protection (so that a client retry does not write twice).
	vals := "INSERT INTO " + tbl + " (k, n) VALUES (2, 5)"
	for i := 0; i < 2; i++ {
		if err := w.Exec(ctx, vals); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != 4 {
		t.Fatalf("VALUES yazımında koruma kalmalı: %d blok (beklenen 4)", n)
	}
}

func TestArchiveReadRE(t *testing.T) {
	for q, want := range map[string]bool{
		"SELECT count() FROM s3('http://minio:9000/b/x.parquet','a','b','Parquet','x String')": true,
		"select * from (select 1) union all select * from S3 ('http://x/y','a','b','Parquet')": true,
		"SELECT count() FROM global_db_activity_logs":                                          false,
		"SELECT sum(rows) FROM system.parts":                                                   false,
		"BACKUP DATABASE d TO S3('http://minio:9000/b/p','a','b')":                             false,
		"SELECT hits3(1)": false,
	} {
		if got := ArchiveRead(q); got != want {
			t.Errorf("ArchiveRead(%q) = %v, beklenen %v", q, got, want)
		}
	}
}

// TestLiveArchiveReadIsKilledOnTheServerWhenContextEnds: an s3() statement going to an unreachable archive store (ClickHouse 24.3 waits indefinitely in its own retry loop)
// is also terminated ON THE SERVER when the request context ends; the statement does not outlive the request by more than a few seconds. Three call forms (Query, QueryRow, Select).
func TestLiveArchiveReadIsKilledOnTheServerWhenContextEnds(t *testing.T) {
	raw := liveConn(t)
	c := Wrap(raw)
	const sq = "SELECT count() FROM s3('http://localhost:1/qubesight-worm/d=1/x.parquet','a','b','Parquet','x String')"
	running := func() uint64 {
		var n uint64
		if err := raw.QueryRow(context.Background(), "SELECT count() FROM system.processes WHERE query_id LIKE 'qs-arch-%' AND query LIKE '%localhost:1/qubesight-worm%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	procDump := func() string {
		rows, err := raw.Query(context.Background(), "SELECT query_id, elapsed FROM system.processes WHERE query_id LIKE 'qs-arch-%' AND query LIKE '%localhost:1/qubesight-worm%'")
		if err != nil {
			return err.Error()
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			var el float64
			if rows.Scan(&id, &el) == nil {
				out = append(out, fmt.Sprintf("%s elapsed=%.1fs", id, el))
			}
		}
		return strings.Join(out, "; ")
	}
	for name, run := range map[string]func(ctx context.Context) error{
		"Query": func(ctx context.Context) error {
			rows, err := c.Query(ctx, sq)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
			}
			return rows.Err()
		},
		"QueryRow": func(ctx context.Context) error { var n uint64; return c.QueryRow(ctx, sq).Scan(&n) },
		"Select":   func(ctx context.Context) error { var n []uint64; return c.Select(ctx, &n, sq) },
	} {
		t.Run(name, func(t *testing.T) {
			// Start from a clean server: a statement left over from the previous form (its KILL is asynchronous) must neither satisfy "seen" below nor be blamed on this form.
			for dl := time.Now().Add(15 * time.Second); running() > 0 && time.Now().Before(dl); time.Sleep(200 * time.Millisecond) {
			}
			if n := running(); n != 0 {
				t.Fatalf("başlangıçta sunucuda %d arşiv ifadesi var (önceki alt testten kalan?): %s", n, procDump())
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			start := time.Now()
			errc := make(chan error, 1)
			go func() { errc <- run(ctx) }()
			// While the statement is running on the server it carries the archive guard's query ID.
			seen := false
			for dl := time.Now().Add(2 * time.Second); time.Now().Before(dl) && !seen; time.Sleep(100 * time.Millisecond) {
				seen = running() > 0
			}
			if !seen {
				t.Error("çalışan arşiv ifadesi 'qs-arch-' sorgu kimliğini taşımıyor (koruyucu devrede değil)")
			}
			err := <-errc
			if err == nil {
				t.Fatal("ulaşılamayan depoya giden ifade hata vermeli")
			}
			if d := time.Since(start); d > 15*time.Second {
				t.Fatalf("istemci %s sonra döndü", d)
			}
			dl := time.Now().Add(10 * time.Second)
			for running() > 0 && time.Now().Before(dl) {
				time.Sleep(200 * time.Millisecond)
			}
			if n := running(); n != 0 {
				t.Fatalf("istek bitti ama sunucuda %d arşiv ifadesi hâlâ çalışıyor (10 sn beklendi; elapsed >> 3 sn ise KILL hiç gönderilmemiştir): %s", n, procDump())
			}
		})
	}
	// No KILL is sent for a completed statement: normal completion finishes with that query ID without error.
	var one uint8
	if err := c.QueryRow(context.WithValue(context.Background(), keyLevel, 0), "SELECT 1 FROM (SELECT 1) WHERE 1 = 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("sıradan ifade: %v %d", err, one)
	}
}

// fakeServer stands in for ClickHouse in the budget tests: it answers the two statements Budget runs and counts them.
type fakeServer struct {
	driver.Conn
	mu          sync.Mutex
	cap, thr    uint64
	uptime      uint64
	down        bool
	full, check int
}

type fakeRow struct {
	vals []uint64
	err  error
}

func (r fakeRow) Err() error { return r.err }
func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, d := range dest {
		*(d.(*uint64)) = r.vals[i]
	}
	return nil
}
func (r fakeRow) ScanStruct(any) error { return nil }

func (f *fakeServer) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return fakeRow{err: errors.New("connection refused")}
	}
	if strings.Contains(q, "max_server_memory_usage") {
		f.full++
		return fakeRow{vals: []uint64{f.cap, f.thr, f.uptime}}
	}
	f.check++
	return fakeRow{vals: []uint64{f.uptime}}
}

func (c *Conn) ageCheck() {
	c.mu.Lock()
	c.checked = time.Now().Add(-restartCheckEvery - time.Second)
	c.mu.Unlock()
}

// R10-3: after ClickHouse is recreated with other limits the budget must follow within the restart check interval, not after budgetRefresh.
func TestBudgetFollowsServerRestartWithoutWaitingForTheTimer(t *testing.T) {
	srv := &fakeServer{cap: 3435973836, thr: 2, uptime: 5000}
	c := &Conn{Conn: srv}
	ctx := context.Background()
	if b := c.Budget(ctx); b.ServerCap != 3435973836 || b.Threads != 2 {
		t.Fatalf("first read: %+v", b)
	}
	c.Budget(ctx) // inside the interval: no query at all
	if srv.full != 1 || srv.check != 0 {
		t.Fatalf("queries inside the interval: full %d check %d", srv.full, srv.check)
	}
	// recreated with 7G / 6 cores: the uptime starts again, only seconds of the 5 minute timer have passed
	srv.mu.Lock()
	srv.cap, srv.thr, srv.uptime = 6012954214, 6, 40
	srv.mu.Unlock()
	c.ageCheck()
	if b := c.Budget(ctx); b.ServerCap != 6012954214 || b.Threads != 6 {
		t.Fatalf("budget after the restart: %+v", b)
	}
	if srv.full != 2 || srv.check != 1 {
		t.Fatalf("full %d check %d", srv.full, srv.check)
	}
	// unchanged server (uptime grows with the clock): the cheap check runs, the full read does not
	c.ageCheck()
	srv.mu.Lock()
	srv.uptime = 40
	srv.mu.Unlock()
	c.Budget(ctx)
	if srv.full != 2 || srv.check != 2 {
		t.Fatalf("steady state: full %d check %d", srv.full, srv.check)
	}
}

// A connection that was lost and came back may be a different server: the next successful check re-reads even though the uptime looks consistent.
func TestBudgetRereadsAfterConnectionLoss(t *testing.T) {
	srv := &fakeServer{cap: 4 << 30, thr: 2, uptime: 100}
	c := &Conn{Conn: srv}
	ctx := context.Background()
	c.Budget(ctx)
	srv.mu.Lock()
	srv.down = true
	srv.mu.Unlock()
	c.ageCheck()
	if b := c.Budget(ctx); b.ServerCap != 4<<30 {
		t.Fatalf("while unreachable the last budget stays: %+v", b)
	}
	srv.mu.Lock()
	srv.down, srv.cap, srv.thr = false, 8<<30, 4
	srv.mu.Unlock()
	c.ageCheck()
	if b := c.Budget(ctx); b.ServerCap != 8<<30 || b.Threads != 4 {
		t.Fatalf("after the connection came back: %+v", b)
	}
}
