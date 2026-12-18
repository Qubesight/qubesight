// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.140 (F3): the one-year text search count is a FINAL read; it now starts with a bounded plan (chmem) instead of an out-of-memory retry.
// The result must be exactly what the unbounded statement gives, for every spelling of Turkish letters, with repeated (unmerged) keys in the table.
func TestSearchCountThroughTheBoundedPlanEqualsTheUnboundedCount(t *testing.T) {
	raw := testutil.ClickHouse(t)
	conn := chmem.Wrap(raw)
	ctx := context.Background()
	if err := raw.Exec(ctx, guardiumObjectJoinDDL); err != nil {
		t.Fatal(err)
	}
	if err := raw.Exec(ctx, "SYSTEM STOP MERGES global_db_activity_logs"); err != nil {
		t.Skip("cannot stop merges:", err)
	}
	words := []string{"SELECT * FROM İstanbul", "select from istanbul", "FROM ISTANBUL", "from ıstanbul", "Şişli ŞİŞLİ", "drop table orders", "x"}
	for part := 0; part < 3; part++ { // three parts; part 2 repeats the keys of part 0 with a later version
		q := fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query)
			SELECT toUUID(concat('00000000-0000-0000-0000-', leftPad(toString(n %% %d), 12, '0'))), toDateTime64('2026-12-0%d 10:00:00', 3, 'UTC') , toDateTime64('2026-09-01 00:00:00', 3, 'UTC') + intDiv(n %% %d, 10),
			'DB_SQL', 'u', '192.0.2.1', 'SELECT', arrayElement(%s, n %% %d + 1)
			FROM (SELECT number AS n FROM numbers(%d))`, 4000, part+1, 4000, chArray(words), len(words), 4000)
		if err := raw.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, in := range []string{"istanbul", "İSTANBUL", "ıstanbul", "ISTANBUL", "şişli", "ŞİŞLİ", "drop orders", "zzz"} {
		pred, args := parseReportSearch(in).predicate(false)
		q := "SELECT count() FROM global_db_activity_logs FINAL WHERE " + pred
		var want, got uint64
		if err := raw.QueryRow(ctx, q, args...).Scan(&want); err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		tag := fmt.Sprintf("bounded-%d", time.Now().UnixNano())
		if err := conn.QueryRow(chmem.WithSettings(ctx, clickhouse.Settings{"log_comment": tag}), q, args...).Scan(&got); err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if got != want {
			t.Errorf("%q: bounded %d != unbounded %d", in, got, want)
		}
		if in != "zzz" && got == 0 {
			t.Errorf("%q: seeded data must match", in)
		}
	}
}

// The first page of a one-year search must not read the whole range: candidate paging reads only the key columns in primary-key order and stops at LIMIT.
func TestFirstPageWithALimitDoesNotReadTheWholeRange(t *testing.T) {
	raw := testutil.ClickHouse(t)
	ctx := context.Background()
	const total = 200000
	if err := raw.Exec(ctx, guardiumObjectJoinDDL); err != nil {
		t.Fatal(err)
	}
	if err := raw.Exec(ctx, fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, request_type, db_user, client_ip, verb, sql_query)
		SELECT generateUUIDv4(), now64(3), toDateTime64('2026-01-01 00:00:00', 3, 'UTC') + n, 'DB_SQL', 'u', '192.0.2.1', 'SELECT', concat('select from istanbul ', toString(n))
		FROM (SELECT number AS n FROM numbers(%d))`, total)); err != nil {
		t.Fatal(err)
	}
	pred, args := parseReportSearch("istanbul").predicate(false)
	tag := fmt.Sprintf("firstpage-%d", time.Now().UnixNano())
	q := "SELECT log_id, sql_query FROM global_db_activity_logs FINAL WHERE " + pred +
		" AND (sql_timestamp, log_id) IN (SELECT DISTINCT sql_timestamp, log_id FROM global_db_activity_logs WHERE " + pred + " ORDER BY sql_timestamp DESC, log_id DESC LIMIT 102) ORDER BY sql_timestamp DESC, log_id DESC LIMIT 51"
	rows, err := raw.Query(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"log_comment": tag})), q, append(append([]any{}, args...), args...)...)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		n++
	}
	rows.Close()
	if n != 51 {
		t.Fatalf("page has %d rows, want 51", n)
	}
	_ = raw.Exec(ctx, "SYSTEM FLUSH LOGS")
	var read uint64
	if err := raw.QueryRow(ctx, "SELECT max(read_rows) FROM system.query_log WHERE log_comment = ? AND type = 'QueryFinish'", tag).Scan(&read); err != nil {
		t.Fatal(err)
	}
	if read >= total/2 {
		t.Fatalf("first page read %d of %d rows: the range is being scanned", read, total)
	}
}

func chArray(ss []string) string {
	out := "["
	for i, s := range ss {
		if i > 0 {
			out += ","
		}
		out += "'" + s + "'"
	}
	return out + "]"
}
