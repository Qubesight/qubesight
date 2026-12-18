// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chmem

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// 2.0.140 (lab full pass F3): a one-year text search is a FINAL read of a wide table; at the default block size it asked for a 2 GiB chunk and died on
// a 3.2 GiB ceiling, then was retried at lower levels (40-82 s). The first attempt must already be bounded.
func TestFinalReadsGetABoundedBlockAtTheNormalLevel(t *testing.T) {
	lab := Budget{ServerCap: 3435973836, Threads: 2} // node 1's ceiling and cores
	c := &Conn{budget: lab, known: true, probed: time.Now()}
	ctx := context.Background()
	const final = "SELECT count() FROM global_db_activity_logs FINAL WHERE positionCaseInsensitiveUTF8(sql_query, 'x') > 0"
	got, ok := c.settingsFor(ctx, 0, final)["max_block_size"].(uint64)
	if !ok || got < 2048 || got > 8192 {
		t.Fatalf("lab node 1: block rows %v, want a few thousand (4096 held a one-year FINAL scan to 468 MiB)", got)
	}
	if _, has := c.settingsFor(ctx, 0, "SELECT count() FROM t WHERE x = 1")["max_block_size"]; has {
		t.Fatal("a statement without FINAL keeps the server's block size")
	}
	if _, has := (&Conn{budget: Budget{Threads: 2}, known: true, probed: time.Now()}).settingsFor(ctx, 0, final)["max_block_size"]; has {
		t.Fatal("without a known ceiling the server's own setting applies")
	}
	// follows the environment: a bigger ceiling or fewer threads allows bigger blocks, never above ClickHouse's own default
	big := Budget{ServerCap: 64 << 30, Threads: 8}.finalBlockRows()
	if big <= got || big > 65409 {
		t.Fatalf("64 GiB / 8 threads: %d rows (small host %d)", big, got)
	}
	// the retry levels stay lower than the bounded first attempt
	if l2, _ := asUint(c.settingsFor(ctx, 2, final)["max_block_size"]); l2 == 0 || l2 > 4096 {
		t.Fatalf("level 2 block = %d", l2)
	}
}

// Callers pass Threads(ctx, 4) as a limit; on a 2-core ClickHouse that would double the memory of every stream (lab node 1).
func TestCallerThreadsNeverExceedWhatClickHouseWouldPick(t *testing.T) {
	c := &Conn{budget: Budget{ServerCap: 3435973836, Threads: 2}, known: true, probed: time.Now()}
	if got := c.settings(Threads(context.Background(), 4), 0)["max_threads"]; got != uint64(2) {
		t.Fatalf("max_threads = %v, want 2 (the server's own)", got)
	}
	c8 := &Conn{budget: Budget{ServerCap: 8 << 30, Threads: 8}, known: true, probed: time.Now()}
	if got := c8.settings(Threads(context.Background(), 4), 0)["max_threads"]; got != uint64(4) {
		t.Fatalf("a limit below the server's threads stays: %v", got)
	}
}

// Real ClickHouse: three interleaved parts of a wide ReplacingMergeTree table (merges stopped, 3,450-style repeated keys). The same FINAL count through the
// wrapper must give the same number with less memory than the unbounded statement, in one attempt.
func TestLiveFinalCountIsBoundedAndEqual(t *testing.T) {
	raw := liveConn(t)
	ctx := context.Background()
	db := "chmem_final_bound"
	for _, q := range []string{"DROP TABLE IF EXISTS " + db + "_t",
		"CREATE TABLE " + db + "_t (ts DateTime64(3,'UTC'), id UInt64, received_at DateTime64(3,'UTC'), txt String) ENGINE = ReplacingMergeTree(received_at) PARTITION BY toYYYYMM(ts) ORDER BY (ts, id)",
		"SYSTEM STOP MERGES " + db + "_t"} {
		if err := raw.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = raw.Exec(context.Background(), "DROP TABLE IF EXISTS "+db+"_t SYNC") })
	ins := func(parity, recv string) {
		q := fmt.Sprintf(`INSERT INTO %s_t SELECT toDateTime64('2026-09-07 00:00:00',3,'UTC') + n/100, n, toDateTime64('%s',3,'UTC'),
			concat(arrayElement(['INSERT INTO orders VALUES (','SELECT * FROM customers WHERE city = ''Istanbul'' AND id > ','UPDATE stock SET qty = qty - 1 WHERE sku = '], n %% 3 + 1), toString(n %% 977), repeat(' /* padding comment for a realistic length */ ', 25))
			FROM (SELECT number AS n FROM numbers(300000)) WHERE %s SETTINGS max_insert_threads = 1, min_insert_block_size_rows = 150000, max_block_size = 50000`, db, recv, parity)
		if err := raw.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	ins("n % 2 = 0", "2026-12-02 14:08:00")
	ins("n % 2 = 1 OR n < 3450", "2026-12-02 14:40:00") // the odd rows plus 3,450 repeated keys with a later version
	where := "positionCaseInsensitiveUTF8(txt, 'istanbul') > 0"
	run := func(ctx context.Context, q string) (uint64, string) {
		tag := fmt.Sprintf("chmem-final-%d", time.Now().UnixNano())
		var n uint64
		if err := (&Conn{Conn: raw, budget: Budget{ServerCap: 1 << 30, Threads: 2}, known: true, probed: time.Now()}).QueryRow(
			WithSettings(ctx, clickhouse.Settings{"log_comment": tag}), q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n, tag
	}
	mem := func(tag string) uint64 {
		_ = raw.Exec(ctx, "SYSTEM FLUSH LOGS")
		var m uint64
		if err := raw.QueryRow(ctx, "SELECT max(memory_usage) FROM system.query_log WHERE log_comment = ? AND type = 'QueryFinish'", tag).Scan(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	q := "SELECT count() FROM " + db + "_t FINAL WHERE " + where + " SETTINGS do_not_merge_across_partitions_select_final = 1"
	// A single run's peak memory is not a stable number: with two threads the peak depends on how the streams interleave (measured on one fixed data
	// set: unbounded 325-480 MiB, bounded 188-263 MiB), so one pair of runs can land at 0.72 of each other while the typical ratio is 0.5. What a plan
	// can reach is the highest peak over a few runs, so both plans are measured three times and compared by their highest peak. The two thirds
	// requirement stays as it was.
	const rounds = 3
	var base uint64
	var baseTags, boundTags []string
	for i := 0; i < rounds; i++ {
		// unbounded: the raw connection with ClickHouse's default block size
		tagBase := fmt.Sprintf("chmem-final-base-%d-%d", i, time.Now().UnixNano())
		var n uint64
		if err := raw.QueryRow(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"log_comment": tagBase, "max_threads": 2})), q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			base = n
		}
		got, tag := run(ctx, q)
		if got != base || n != base || got == 0 {
			t.Fatalf("bounded FINAL count %d, unbounded %d (first %d)", got, n, base)
		}
		baseTags, boundTags = append(baseTags, tagBase), append(boundTags, tag)
	}
	// "bounded" is asserted twice: the wrapper's block size really reached the server (query_log keeps the settings of the statement, so this does not
	// depend on memory measurement at all) and the memory is clearly below.
	wantBlock := fmt.Sprint(Budget{ServerCap: 1 << 30, Threads: 2}.finalBlockRows())
	for _, tag := range boundTags {
		if got := settingOf(t, raw, tag, "max_block_size"); got != wantBlock {
			t.Fatalf("bounded statement ran with max_block_size %q, want %s", got, wantBlock)
		}
	}
	for _, tag := range baseTags {
		if got := settingOf(t, raw, tag, "max_block_size"); got != "" {
			t.Fatalf("the unbounded control ran with max_block_size %q", got)
		}
	}
	var mb, mu uint64
	for i := 0; i < rounds; i++ {
		mb, mu = max(mb, mem(boundTags[i])), max(mu, mem(baseTags[i]))
	}
	if !(mb*3 < mu*2) {
		t.Fatalf("bounded memory %d MiB is not clearly below the unbounded (two thirds) %d MiB", mb>>20, mu>>20)
	}
	t.Logf("FINAL count %d: unbounded %d MiB, bounded %d MiB (highest of %d runs each)", base, mu>>20, mb>>20, rounds)
	if strings.Contains(q, "max_block_size") {
		t.Fatal("the bound must come from the wrapper, not from the statement text")
	}
}

// settingOf reads one setting of a finished statement from system.query_log ("" when the statement did not change it).
func settingOf(t *testing.T, raw driver.Conn, tag, name string) string {
	t.Helper()
	_ = raw.Exec(context.Background(), "SYSTEM FLUSH LOGS")
	var v string
	if err := raw.QueryRow(context.Background(), "SELECT any(Settings[?]) FROM system.query_log WHERE log_comment = ? AND type = 'QueryFinish'", name, tag).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
