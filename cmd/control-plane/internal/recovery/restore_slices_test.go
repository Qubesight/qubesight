// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/chmirror"
)

func TestMergeTreeTableDefAndMemoryLimitErr(t *testing.T) {
	for def, want := range map[string]bool{
		"ATTACH TABLE _ UUID 'x'\n(\n    `k` UInt64\n)\nENGINE = AggregatingMergeTree\nORDER BY k":                 true,
		"CREATE TABLE default.ev (`k` UInt64) ENGINE = ReplicatedReplacingMergeTree('/p', '{replica}') ORDER BY k": true,
		"ATTACH VIEW _ UUID 'x'\n(\n    `session_id` String\n) AS SELECT * FROM ga_gdm_session":                    false,
		"ATTACH MATERIALIZED VIEW _ TO default.dash (`k` UInt64) AS SELECT k FROM ev":                              false,
		"CREATE TABLE default.j (`k` UInt64) ENGINE = Join(ANY, LEFT, k)":                                          false,
	} {
		if got := mergeTreeTableDef(def); got != want {
			t.Errorf("mergeTreeTableDef(%q) = %v, istenen %v", def, got, want)
		}
	}
	if !memoryLimitErr(errors.New("code: 241, message: Memory limit (total) exceeded: would use 2.91 GiB")) || memoryLimitErr(errors.New("code: 60, message: Table x does not exist")) {
		t.Fatal("bellek sınırı hatası tanınmalı, başka hata tanınmamalı")
	}
}

// testCHDB connects to a temporary database on QUBESIGHT_TEST_CLICKHOUSE_ADDR (the test is skipped if absent).
func testCHDB(t *testing.T) (driver.Conn, string) {
	t.Helper()
	addr := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("QUBESIGHT_TEST_CLICKHOUSE_ADDR tanımlı değil")
	}
	pass := os.Getenv("QUBESIGHT_TEST_CLICKHOUSE_PASSWORD")
	ctx := context.Background()
	admin, err := chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Username: "default", Password: pass}})
	if err != nil {
		t.Fatal(err)
	}
	db := fmt.Sprintf("qs_rs_%d", time.Now().UnixNano()%1_000_000_000)
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+db+" SYNC"); admin.Close() })
	conn, err := chmirror.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db, Username: "default", Password: pass}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, db
}

func mustExec(t *testing.T, conn driver.Conn, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if err := conn.Exec(context.Background(), q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
}

func countSum(t *testing.T, conn driver.Conn, q string) (uint64, uint64) {
	t.Helper()
	var n, s uint64
	if err := conn.QueryRow(context.Background(), q).Scan(&n, &s); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return n, s
}

// In the lab (Oct 24) one month of the event table exceeded ClickHouse's 2.4 GB total memory limit and was copied only halfway. On a memory error the partition is deleted from the
// target and copied again from the temporary table part by part, in small slices: the result is identical to the backup, other partitions are not touched, the attached
// materialized view sees each row once.
func TestCopyPartitionSlicedReplacesAHalfWrittenPartition(t *testing.T) {
	conn, db := testCHDB(t)
	old := sliceRows
	sliceRows = 7
	defer func() { sliceRows = old }()
	mustExec(t, conn,
		"CREATE TABLE ev (p UInt8, k UInt64) ENGINE = MergeTree PARTITION BY p ORDER BY k",
		"CREATE TABLE __qsr_ev AS ev",
		"CREATE TABLE seen (k UInt64) ENGINE = MergeTree ORDER BY k",
		"CREATE MATERIALIZED VIEW ev_mv TO seen AS SELECT k FROM ev",
		"SYSTEM STOP MERGES __qsr_ev",
		// Temporary table opened from the backup: partition 1 has three parts (slice boundaries fall in the middle of parts), partition 2 has one part.
		"INSERT INTO __qsr_ev SELECT 1, number FROM numbers(0, 23)",
		"INSERT INTO __qsr_ev SELECT 1, number FROM numbers(100, 5)",
		"INSERT INTO __qsr_ev SELECT 1, number FROM numbers(200, 16)",
		"INSERT INTO __qsr_ev SELECT 2, number FROM numbers(1000, 10)",
		// Target: partition 2 complete, partition 1 left half-done by a memory error (the first block was written).
		"INSERT INTO ev SELECT 2, number FROM numbers(1000, 10)",
		"INSERT INTO ev SELECT 1, number FROM numbers(0, 9)",
		"TRUNCATE TABLE seen",
	)
	var parts uint64
	_ = conn.QueryRow(context.Background(), "SELECT count() FROM system.parts WHERE database = currentDatabase() AND table = '__qsr_ev' AND partition_id = '1' AND active").Scan(&parts)
	if parts != 3 {
		t.Fatalf("deney dayanağı: bölüm 1 üç parça olmalı, %d", parts)
	}
	if err := copyPartitionSliced(context.Background(), conn, db, "ev", "__qsr_ev", "p, k", "1"); err != nil {
		t.Fatal(err)
	}
	gotN, gotS := countSum(t, conn, "SELECT count(), sum(k) FROM ev WHERE p = 1")
	wantN, wantS := countSum(t, conn, "SELECT count(), sum(k) FROM __qsr_ev WHERE p = 1")
	if gotN != wantN || gotS != wantS || wantN != 44 {
		t.Fatalf("bölüm 1: %d satır (toplam %d), yedekte %d (toplam %d)", gotN, gotS, wantN, wantS)
	}
	if n, _ := countSum(t, conn, "SELECT count(), sum(k) FROM ev WHERE p = 2"); n != 10 {
		t.Fatalf("bölüm 2'ye dokunulmamalı: %d satır", n)
	}
	if n, dup := countSum(t, conn, "SELECT count(), toUInt64(count() - uniqExact(k)) FROM seen"); n != 44 || dup != 0 {
		t.Fatalf("materialized view her satırı bir kez görmeli: %d satır, %d tekrar", n, dup)
	}
}

// The summary tables have TTL ("TTL hour + 120 days"): in the temporary table opened from the backup expired rows stay until a merge, and are dropped
// on write to the target. In the lab dash_tuple_hourly was counted as failed with "12492 in backup, 12450 restored"; the comparison must be made after TTL has been
// applied. A real shortfall in rows that have not expired is still caught.
func TestCopyAndVerifyComparesTTLTablesAfterApplyingTTL(t *testing.T) {
	conn, db := testCHDB(t)
	mustExec(t, conn,
		"CREATE TABLE agg (d Date, k UInt64) ENGINE = MergeTree PARTITION BY toYYYYMM(d) ORDER BY k TTL d + INTERVAL 120 DAY",
		// The temporary table is built without TTL and expired rows are written, TTL is applied afterwards (like RESTORE inserting without applying it).
		"CREATE TABLE __qsr_agg (d Date, k UInt64) ENGINE = MergeTree PARTITION BY toYYYYMM(d) ORDER BY k",
		"INSERT INTO __qsr_agg SELECT today() - 200, number FROM numbers(42)",
		"INSERT INTO __qsr_agg SELECT today() - 1, number FROM numbers(100, 30)",
		"ALTER TABLE __qsr_agg MODIFY TTL d + INTERVAL 120 DAY SETTINGS materialize_ttl_after_modify = 0",
	)
	var before uint64
	_ = conn.QueryRow(context.Background(), "SELECT count() FROM __qsr_agg").Scan(&before)
	if before != 72 {
		t.Fatalf("deney dayanağı: geçici tabloda süresi dolmuş satırlar durmalı (72), %d", before)
	}
	rows, err := copyAndVerify(context.Background(), conn, db, "agg", "__qsr_agg", "MergeTree")
	if err != nil {
		t.Fatalf("TTL'li tablo başarısız sayılmamalı: %v", err)
	}
	// ClickHouse does not always drop expired rows at write time (once 72 remained in a full run, 30 on its own): if it did not drop them the two
	// counts (72 = 72) match and the copy is counted correct; the rows are dropped at the next TTL merge.
	if rows != 30 && rows != 72 {
		t.Fatalf("hedefte 30 (TTL yazarken uygulandı) ya da 72 (birleştirmede uygulanacak) satır olmalı, %d", rows)
	}
	mustExec(t, conn, "OPTIMIZE TABLE agg FINAL")
	if n, _ := countSum(t, conn, "SELECT count(), sum(k) FROM agg"); n != 30 {
		t.Fatalf("TTL uygulanınca hedefte süresi dolmamış 30 satır kalmalı, %d", n)
	}

	// A real shortfall: the target is (by mistake) merging rows; if the count does not match even after TTL is applied an error remains.
	mustExec(t, conn,
		"CREATE TABLE agg2 (d Date, k UInt64) ENGINE = ReplacingMergeTree PARTITION BY toYYYYMM(d) ORDER BY d TTL d + INTERVAL 120 DAY",
		"CREATE TABLE __qsr_agg2 (d Date, k UInt64) ENGINE = MergeTree PARTITION BY toYYYYMM(d) ORDER BY k",
		"INSERT INTO __qsr_agg2 SELECT today() - 1, number FROM numbers(30)",
	)
	if _, err := copyAndVerify(context.Background(), conn, db, "agg2", "__qsr_agg2", "MergeTree"); err == nil {
		t.Fatal("hedefe yazılamayan süresi dolmamış satırlar fark edilmeli")
	}
}

// #26: the cluster schema (qs_cluster_schema) is derived data and is not restored: when it came back from the backup as a local table (with the replication part dropped) the first
// node's publish wrote into the local table and the joining node did not see the schema. For a skipped table the backup is never visited (even if the address is unreachable there is no
// error) and the reason is written to the report.
func TestRestoreClickHouseSkipsTheClusterSchemaTable(t *testing.T) {
	conn, db := testCHDB(t)
	src := S3Source{Endpoint: "http://127.0.0.1:1", Bucket: "yok", AccessKey: "a", SecretKey: "b"}
	rep, err := RestoreClickHouseWith(context.Background(), conn, src, CHBackup{Folder: "qubesight/clickhouse/20261027-120000/"}, db, []string{"qs_cluster_schema"}, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Tables) != 1 || rep.Tables[0].Skipped != "cluster_schema" || rep.Tables[0].Error != "" || rep.Tables[0].Created {
		t.Fatalf("küme şeması atlanmalı: %+v", rep.Tables)
	}
	var n uint64
	if err := conn.QueryRow(context.Background(), "SELECT count() FROM system.tables WHERE database = ? AND name = 'qs_cluster_schema'", db).Scan(&n); err != nil || n != 0 {
		t.Fatalf("şema tablosu kurulmamalı: %d %v", n, err)
	}
	if restoreSkipReason("global_db_activity_logs") != "" {
		t.Fatal("veri tabloları geri yüklenir")
	}
}
