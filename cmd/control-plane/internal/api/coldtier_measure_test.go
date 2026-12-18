// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build coldmeasure

package api

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Measurement tool (NOT a gate test: behind the `coldmeasure` build tag, never compiled/run in the gate; docs/testing/2.0.138/cold-tier-ci.md): the peak memory and time of the block-scoped comparison on a large sealed day
// (system.query_log), "before" (the locked side is ALL the day's daily files: the old lockedSourceFor) and "after" (the locked side filtered to the block's received_at range).
//
// The daily files are written in the statement form mergeDay writes (the same Parquet settings: zstd, 100,000-row row groups, single thread, received_at order), in slices of
// <=2.5 M rows from the hot table, and recorded in cold_days. Usage (docs/testing/2.0.138/cold-tier-runtime-notes.md):
//
//	QUBESIGHT_MEASURE_ROWS=6400000 go test -tags coldmeasure ./internal/api -run TestMeasureBlockScopedCompare -v -timeout 3h
func TestMeasureBlockScopedCompare(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("QUBESIGHT_MEASURE_ROWS"))
	if n <= 0 {
		t.Skip("QUBESIGHT_MEASURE_ROWS yok (ölçüm aracı)")
	}
	day := time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC)
	e := newColdEnv(t, day.Add(72*time.Hour))
	rawConn := e.gm.Repo.Conn
	e.gm.Repo.Conn = chmem.Wrap(rawConn)
	t.Cleanup(func() { coldCompareTestSettings = nil; e.gm.Repo.Conn = rawConn })
	ds := day.Format("20060102")
	dayMs := day.UnixMilli()
	t0 := time.Now()
	chunk := 1_000_000 // rows/INSERT; reduced with QUBESIGHT_MEASURE_CHUNK on a memory-limited ClickHouse (a 1 M-row INSERT needs ~4 GB on a wide table)
	if c, _ := strconv.Atoi(os.Getenv("QUBESIGHT_MEASURE_CHUNK")); c > 0 {
		chunk = c
	}
	for off := 0; off < n; off += chunk {
		m := chunk
		if n-off < m {
			m = n - off
		}
		q := fmt.Sprintf(`INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, server_ip, db_user, sql_query, request_type, source, product)
			SELECT generateUUIDv4(), fromUnixTimestamp64Milli(%d + intDiv((number + %d) * 86400000, %d)), 'x', fromUnixTimestamp64Milli(%d + ((number + %d) * 7919) %% 86400000),
				concat('10.0.', toString(number %% 200), '.1'), '10.0.0.9', concat('user', toString(number %% 500)),
				concat('SELECT col', toString(number %% 977), ' FROM schema', toString(number %% 13), '.table', toString(number %% 313), ' WHERE id = ', toString(number + %d)), 'DB_SQL', 'syslog', 'Oracle'
			FROM numbers(%d)`, dayMs, off, n, dayMs, off, off, m)
		if err := rawConn.Exec(e.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("MEASURE hot rows inserted: %d in %s", n, time.Since(t0).Round(time.Second))
	cols, err := loadColdColumns(e.ctx, e.s)
	if err != nil {
		t.Fatal(err)
	}
	ex, err := newColdExporter(e.ctx, e.s, e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	colsJSON, _ := json.Marshal(cols)
	chunks := (n + 2_499_999) / 2_500_000
	t0 = time.Now()
	var total uint64
	for c := 0; c < chunks; c++ {
		a := dayMs + int64(c)*86400000/int64(chunks)
		b := dayMs + int64(c+1)*86400000/int64(chunks)
		key := coldtier.DailyKey(ds, c+1)
		ins := fmt.Sprintf("INSERT INTO FUNCTION %s SELECT %s FROM %s WHERE received_at >= fromUnixTimestamp64Milli(%d) AND received_at < fromUnixTimestamp64Milli(%d) ORDER BY received_at SETTINGS s3_truncate_on_insert = 1, output_format_parquet_compression_method = 'zstd', output_format_parquet_row_group_size = 100000, max_threads = 1",
			ex.s3Func(key, ""), coldExportSelect(cols), coldActivityTbl, a, b)
		if err := rawConn.Exec(chmem.Idempotent(e.ctx), ins); err != nil {
			t.Fatal(err)
		}
		var rows uint64
		if err := rawConn.QueryRow(e.ctx, fmt.Sprintf("SELECT count() FROM %s", ex.s3Func(key, coldStructure(cols)))).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		total += rows
		if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_days (day, batch, data_key, rows, digest, columns, sources, created_by, retain_until) VALUES ($1, $2, $3, $4, 'measure', $5::jsonb, '[]'::jsonb, 'measure', NOW() + interval '1 day')`,
			ds, c+1, key, int64(rows), string(colsJSON)); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("MEASURE daily files written: %d files, %d rows in %s", chunks, total, time.Since(t0).Round(time.Second))
	if total != uint64(n) {
		t.Fatalf("günlük dosyalar %d satır, sıcak %d", total, n)
	}
	// Fake rows into a block in the middle of the sealed day.
	blk := coldtier.BlockStart(day.Add(12 * time.Hour))
	e.lateTestRows(t, 5, day.Add(13*time.Hour), blk.Add(2*time.Minute+30*time.Second), "FORGED")
	cond, args := coldBlockCond("blk", blk)
	var blockRows uint64
	_ = rawConn.QueryRow(e.ctx, `SELECT count() FROM global_db_activity_logs WHERE `+cond, args...).Scan(&blockRows)
	t.Logf("MEASURE block %s has %d hot rows", blk.Format(time.RFC3339), blockRows)
	files, err := e.s.coldDayFiles(e.ctx, ds, ds, nil)
	if err != nil || len(files) == 0 {
		t.Fatalf("gün dosyaları: %v %v", files, err)
	}
	srcOld := coldUnionSource(e.st, files, cols)
	srcNew, err := e.s.lockedSourceFor(e.ctx, e.st, lateScope{Kind: "blk", Block: blk}, []string{ds}, cols)
	if err != nil {
		t.Fatal(err)
	}
	runID := time.Now().Unix() // system.query_log also keeps the records of earlier runs: the label is specific to the run
	run := func(name string, f func() (uint64, error)) {
		label := fmt.Sprintf("%s-%d", name, runID)
		coldCompareTestSettings = clickhouse.Settings{"log_comment": label}
		start := time.Now()
		got, err := f()
		el := time.Since(start)
		coldCompareTestSettings = nil
		t.Logf("MEASURE %s: result=%d err=%v wall=%s", label, got, err, el.Round(time.Millisecond))
		_ = rawConn.Exec(e.ctx, "SYSTEM FLUSH LOGS")
		rows, qerr := rawConn.Query(e.ctx, `SELECT type, count(), max(memory_usage), sum(query_duration_ms), max(query_duration_ms), sum(read_rows), sum(read_bytes), any(substring(exception, 1, 160))
			FROM system.query_log WHERE log_comment = ? AND type IN ('QueryFinish', 'ExceptionWhileProcessing') AND query LIKE '%NOT IN%' GROUP BY type`, label)
		if qerr != nil {
			t.Fatal(qerr)
		}
		for rows.Next() {
			var typ, exc string
			var cnt, mem, sumMs, maxMs, rr, rb uint64
			if err := rows.Scan(&typ, &cnt, &mem, &sumMs, &maxMs, &rr, &rb, &exc); err != nil {
				t.Fatal(err)
			}
			t.Logf("MEASURE_RESULT label=%s rows=%d type=%s queries=%d peak_memory_mib=%.1f sum_query_ms=%d max_query_ms=%d read_rows=%d read_mib=%.1f exception=%q",
				label, n, typ, cnt, float64(mem)/1048576, sumMs, maxMs, rr, float64(rb)/1048576, exc)
		}
		rows.Close()
	}
	if os.Getenv("QUBESIGHT_MEASURE_SKIP_BEFORE") != "1" { // the "before" path kills the server with out-of-memory at 50 M rows (docs/testing/2.0.138/cold-tier-runtime-notes.md)
		run("before-N2-count", func() (uint64, error) { return e.s.countUnlocked(e.ctx, cond, args, srcOld) })
	}
	run("after-N2-count", func() (uint64, error) { return e.s.countUnlocked(e.ctx, cond, args, srcNew) })
	run("after-N2-digest", func() (uint64, error) {
		st, err := ex.blockUnlockedStats(e.ctx, lateScope{Kind: "blk", Block: blk})
		return st.N, err
	})
	// F7 (third review): verification of a CLEAN block (no unlocked rows). "unstaged": the locked side is the block's family + ALL the day's daily files (the old verifyBlock);
	// "staged": first only the family file (unlockedForBlock); if there are no unlocked rows the daily files are never touched.
	clean := coldtier.BlockStart(day.Add(6 * time.Hour))
	if _, err := ex.exportBlock(e.ctx, coldtier.KindBlock, clean); err != nil {
		t.Fatal(err)
	}
	cleanCond, cleanArgs, cleanN, cleanDays, err := e.s.blockScopeCond(e.ctx, e.st, lateScope{Kind: "blk", Block: clean})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE clean block %s has %d hot rows", clean.Format(time.RFC3339), cleanN)
	cleanOld, err := e.s.lockedSourceFor(e.ctx, e.st, lateScope{Kind: "blk", Block: clean}, cleanDays, cols)
	if err != nil {
		t.Fatal(err)
	}
	run("F7-clean-block-unstaged", func() (uint64, error) { return e.s.countUnlocked(e.ctx, cleanCond, cleanArgs, cleanOld) })
	run("F7-clean-block-staged", func() (uint64, error) {
		us, _, err := e.s.unlockedForBlock(e.ctx, e.st, lateScope{Kind: "blk", Block: clean}, cols, cleanCond, cleanArgs, cleanDays)
		return us.N, err
	})
	if os.Getenv("QUBESIGHT_MEASURE_QUAR") == "1" {
		// Fourth review (lab review 8): a large day with quarantine. The day's transfer boundary is completed; 5 fake rows become a day-scoped decision (pending), sealOneException writes the rows
		// to quarantine and locks them; hotDropQuarantineCheck re-proves ALL the day's hot rows as archive-or-quarantine; verifyBlock (the staged path) while quarantine exists.
		if _, err := ex.exportBlock(e.ctx, coldtier.KindBlock, coldtier.BlockStart(day.Add(23*time.Hour+55*time.Minute))); err != nil {
			t.Fatal(err)
		}
		dcond, dargs, err := e.s.dayScopeCond(e.ctx, ds)
		if err != nil {
			t.Fatal(err)
		}
		us, err := e.s.unlockedStats(e.ctx, dcond, dargs, srcOld)
		if err != nil || us.N != 5 {
			t.Fatalf("hazırlık: gün kapsamının kilitsiz kümesi 5 satır olmalı: %+v %v", us, err)
		}
		if _, err := e.s.db().ExecContext(e.ctx, `INSERT INTO cold_late_exceptions (scope, day, rows, digest, decided_by, note, violation, scope_key, state, days) VALUES ('day', $1::text, 5, $2::text, 'measure', 'measure', '{}'::jsonb, $3::text, 'pending', ARRAY[$1::text])`,
			ds, us.String(), "day|"+ds); err != nil {
			t.Fatal(err)
		}
		run("M-sealOneException", func() (uint64, error) {
			if err := ex.sealPendingExceptions(e.ctx); err != nil {
				return 0, err
			}
			return 1, nil
		})
		if st := e.exceptionState(t, 1); st != exStateSealed {
			t.Fatalf("karar mühürlenmeli: %s", st)
		}
		run("M-hotDropQuarantineCheck", func() (uint64, error) {
			ok, why := e.s.hotDropQuarantineCheck(e.ctx, e.cfg, day.Format("200601"), []string{ds})
			t.Logf("MEASURE hotDropQuarantineCheck ok=%v why=%q", ok, why)
			if !ok {
				return 0, fmt.Errorf("%s", why)
			}
			return 1, nil
		})
		run("M-verifyBlock-staged-with-quarantine", func() (uint64, error) {
			b := coldBlockRow{Block: clean, Kind: coldtier.KindBlock, Cols: cols, Days: []string{ds}}
			st, detail, viol, err := e.s.verifyBlock(e.ctx, e.st, b, "999999")
			t.Logf("MEASURE verifyBlock status=%s detail=%q violation=%v", st, detail, viol != nil)
			return 0, err
		})
	}
	if os.Getenv("QUBESIGHT_MEASURE_DAY") == "1" {
		// Day scope (comparison before sealing and the day approval): ALL the day's hot rows, the locked side the day's files; sliced (coldCompareSliceRows).
		dayCond := "sql_timestamp >= ? AND sql_timestamp < ? AND ((NOT (" + coldLiveCond + ") AND received_at < ?) OR ((" + coldLiveCond + ") AND received_at < ?))"
		far := day.AddDate(0, 0, 3)
		dayArgs := []any{day, day.Add(24 * time.Hour), far, far}
		grp := fmt.Sprintf("concat(toString(toUnixTimestamp(toStartOfInterval(received_at, INTERVAL %d MINUTE, 'UTC'))), '|', toString(%s))", coldtier.BlockMinutes, coldLiveCond)
		run("day-pre-seal-compare", func() (uint64, error) {
			g, err := e.s.groupUnlocked(e.ctx, dayCond, dayArgs, srcOld, grp)
			var tot uint64
			for _, v := range g {
				tot += v
			}
			return tot, err
		})
		run("day-ack-digests", func() (uint64, error) {
			g, err := e.s.groupDigestsUnlocked(e.ctx, dayCond, dayArgs, srcOld, grp)
			var tot uint64
			for _, v := range g {
				tot += v.N
			}
			return tot, err
		})
	}
}
