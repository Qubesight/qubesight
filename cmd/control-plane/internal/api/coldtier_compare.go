// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmem"
)

// Comparison of the locked copy with the hot table (2.0.138): "rows that are in the hot table but not in the locked files" (late-appearing / later-added rows).
//
//   - The key is the PAIR (log_id, received_at). The table is ReplacingMergeTree(received_at): restore or enrichment rewrites the same log_id with a newer received_at.
//     Looking only at log_id would take the new version of an id that has an old version in the locked file as "already there" and silently swallow it.
//   - Memory is limited: the comparison is split into P slices by the remainder of the log_id hash (cityHash64(log_id) % P); in each slice the locked side holds only 16-byte
//     UUID + DateTime64 pairs (not a text set). P is derived from the hot row count (slices of coldCompareSliceRows rows). On the chmem connection queries
//     are retried with less memory on a memory error and are limited by max_execution_time.
//   - A full comparison per merge slice is not done anywhere: these jobs run once per round, only for the relevant day/block.

// coldCompareSliceRows: the most hot rows in one comparison slice (tests reduce it).
var coldCompareSliceRows int64 = 4_000_000

const coldCompareMaxSeconds = 1800 // upper time limit (s) for a single comparison query

// coldCompareCtx holds the limits of the comparison queries: execution time and the large-query (many s3() parts) limit.
func coldCompareCtx(ctx context.Context) context.Context {
	set := clickhouse.Settings{"max_execution_time": coldCompareMaxSeconds, "max_query_size": 16 << 20,
		"max_ast_elements": 1000000, "max_expanded_ast_elements": 1000000}
	for k, v := range coldCompareTestSettings {
		set[k] = v
	}
	return chmem.WithSettings(ctx, set)
}

// coldCompareTestSettings: tests add an extra query setting (e.g. max_rows_in_set); nil in production.
var coldCompareTestSettings clickhouse.Settings

// lockedRowsKey: the estimated row count of the LOCKED side of a comparison (carried in ctx). The number of slices is derived not from the rows of the hot scope but from the size of the locked set held in memory:
// when comparing a day of only 10 rows of a block, the locked side is the pairs (millions) in the block's range (third review F6).
type lockedRowsKey struct{}

// withLockedRows declares that the locked side of the comparison can carry at most n rows.
func withLockedRows(ctx context.Context, n uint64) context.Context {
	if n == 0 {
		return ctx
	}
	return context.WithValue(ctx, lockedRowsKey{}, n)
}

// slicesFor is the number of slices for n hot rows and the locked-side estimate in ctx: the larger of the two (at least 1).
func slicesFor(ctx context.Context, n uint64) uint64 {
	if h, ok := ctx.Value(lockedRowsKey{}).(uint64); ok && h > n {
		n = h
	}
	return coldPartsFor(n)
}

// coldPartsFor is the number of slices for n hot rows (at least 1).
func coldPartsFor(n uint64) uint64 {
	sz := uint64(coldCompareSliceRows)
	if sz == 0 {
		sz = 1
	}
	if p := (n + sz - 1) / sz; p > 1 {
		return p
	}
	return 1
}

// coldUnlockedCond is the part to be added to the hot-side condition: rows whose (log_id, received_at) pair is not in the locked source (src); if parts>1 only the p-th slice.
// If src is empty (no locked file) every row is unlocked: only the slice condition returns.
func coldUnlockedCond(src string, parts, p uint64) string {
	var b strings.Builder
	if parts > 1 {
		fmt.Fprintf(&b, " AND cityHash64(toString(log_id)) %% %d = %d", parts, p)
	}
	if src != "" {
		b.WriteString(" AND (toUUID(log_id), received_at) NOT IN (SELECT toUUID(log_id), received_at FROM ")
		b.WriteString(src)
		if parts > 1 {
			fmt.Fprintf(&b, "\nWHERE cityHash64(log_id) %% %d = %d", parts, p)
		}
		b.WriteString("\n)")
	}
	return b.String()
}

// coldCompareTail is the setting that, when there is a locked source, makes columns absent in old files be read with their default.
func coldCompareTail(src string) string {
	if src == "" {
		return ""
	}
	return " SETTINGS " + coldParquetLoose
}

// hotCount is the number of hot rows matching the cond condition.
func (s *ColdTierService) hotCount(ctx context.Context, cond string, args []any) (uint64, error) {
	var n uint64
	err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT count() FROM `+coldActivityTbl+` WHERE `+cond, args...).Scan(&n)
	return n, err
}

// countUnlocked is the number of hot rows matching cond that are not in the locked source (sliced, memory-limited).
func (s *ColdTierService) countUnlocked(ctx context.Context, cond string, args []any, src string) (uint64, error) {
	ctx = coldCompareCtx(ctx)
	parts := uint64(1)
	if src != "" {
		n, err := s.hotCount(ctx, cond, args)
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, nil
		}
		parts = slicesFor(ctx, n)
	}
	return s.countUnlockedParts(ctx, cond, args, src, parts)
}

func (s *ColdTierService) countUnlockedParts(ctx context.Context, cond string, args []any, src string, parts uint64) (uint64, error) {
	conn := s.a.GM.Repo.Conn
	var total uint64
	for p := uint64(0); p < parts; p++ {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var n uint64
		q := `SELECT count() FROM ` + coldActivityTbl + ` WHERE ` + cond + coldUnlockedCond(src, parts, p) + coldCompareTail(src)
		if err := conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// groupUnlocked counts the unlocked rows by the value of groupExpr (a ClickHouse expression returning text).
func (s *ColdTierService) groupUnlocked(ctx context.Context, cond string, args []any, src, groupExpr string) (map[string]uint64, error) {
	ctx = coldCompareCtx(ctx)
	conn := s.a.GM.Repo.Conn
	parts := uint64(1)
	if src != "" {
		n, err := s.hotCount(ctx, cond, args)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return map[string]uint64{}, nil
		}
		parts = slicesFor(ctx, n)
	}
	out := map[string]uint64{}
	for p := uint64(0); p < parts; p++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := `SELECT ` + groupExpr + ` AS g, count() FROM ` + coldActivityTbl + ` WHERE ` + cond + coldUnlockedCond(src, parts, p) + ` GROUP BY g` + coldCompareTail(src)
		rows, err := conn.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var g string
			var n uint64
			if err := rows.Scan(&g, &n); err != nil {
				rows.Close()
				return nil, err
			}
			out[g] += n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ---- digest of the unlocked set (what the approval pins) ----

// coldTupleHashFor is a row's 64-bit digest: the (log_id, received_at) IDENTITY + the CONTENT of all data columns (coldRowHash). UUID in the hot table, text in the Parquet file: both are
// converted to canonical text; the two sides must be computed with the SAME column set (cols). The content enters the digest (third review F2): a row with the same identity but altered content changes the digest.
func coldTupleHashFor(cols []coldCol) string {
	return "cityHash64(toString(toUUID(log_id)), toString(toUnixTimestamp64Nano(received_at)), " + coldRowHash(cols) + ")"
}

// tupleDigest is the digest of a set of rows: the row count, the sum of the digests (modulo 2^64) and their XOR. It is independent of order and slicing; removal from the set (partly locked)
// is done with the inverse of the sum/XOR.
type tupleDigest struct{ N, Sum, Xor uint64 }

func (d tupleDigest) String() string { return fmt.Sprintf("%d:%016x:%016x", d.N, d.Sum, d.Xor) }

func (d tupleDigest) add(o tupleDigest) tupleDigest {
	return tupleDigest{d.N + o.N, d.Sum + o.Sum, d.Xor ^ o.Xor}
}

func (d tupleDigest) sub(o tupleDigest) tupleDigest {
	return tupleDigest{d.N - o.N, d.Sum - o.Sum, d.Xor ^ o.Xor}
}

// parseTupleDigest reads the output of String().
func parseTupleDigest(s string) (tupleDigest, bool) {
	p := strings.Split(strings.TrimSpace(s), ":")
	if len(p) != 3 {
		return tupleDigest{}, false
	}
	n, e1 := strconv.ParseUint(p[0], 10, 64)
	sum, e2 := strconv.ParseUint(p[1], 16, 64)
	x, e3 := strconv.ParseUint(p[2], 16, 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return tupleDigest{}, false
	}
	return tupleDigest{n, sum, x}, true
}

const coldMaxDigestDays = 31

// setStats are the digest and event days of the unlocked set.
type setStats struct {
	tupleDigest
	Days []string
}

func unionDays(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range append(append([]string{}, a...), b...) {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// unlockedStats are the digest and event days of the hot rows matching cond that are not in the locked source (src) (sliced, memory-limited).
func (s *ColdTierService) unlockedStats(ctx context.Context, cond string, args []any, src string) (setStats, error) {
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return setStats{}, err
	}
	hash := coldTupleHashFor(cols)
	ctx = coldCompareCtx(ctx)
	parts := uint64(1)
	if src != "" {
		n, err := s.hotCount(ctx, cond, args)
		if err != nil {
			return setStats{}, err
		}
		if n == 0 {
			return setStats{}, nil
		}
		parts = slicesFor(ctx, n)
	}
	var out setStats
	for p := uint64(0); p < parts; p++ {
		if err := ctx.Err(); err != nil {
			return setStats{}, err
		}
		var n, sum, x uint64
		var days []string
		q := `SELECT count(), sum(h), groupBitXor(h), arraySort(groupUniqArray(` + fmt.Sprint(coldMaxDigestDays) + `)(d)) FROM (SELECT ` + hash + ` AS h, toString(toYYYYMMDD(sql_timestamp, 'UTC')) AS d FROM ` +
			coldActivityTbl + ` WHERE ` + cond + coldUnlockedCond(src, parts, p) + `)` + coldCompareTail(src)
		if err := s.a.GM.Repo.Conn.QueryRow(ctx, q, args...).Scan(&n, &sum, &x, &days); err != nil {
			return setStats{}, err
		}
		out.tupleDigest = out.tupleDigest.add(tupleDigest{n, sum, x})
		if out.Days = unionDays(out.Days, days); len(out.Days) > coldMaxDigestDays {
			out.Days = out.Days[:coldMaxDigestDays]
		}
	}
	return out, nil
}

// groupDigestsUnlocked gives the digest of the unlocked rows by the groupExpr value (for the remaining digest per block in the day approval).
func (s *ColdTierService) groupDigestsUnlocked(ctx context.Context, cond string, args []any, src, groupExpr string) (map[string]tupleDigest, error) {
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return nil, err
	}
	hash := coldTupleHashFor(cols)
	ctx = coldCompareCtx(ctx)
	parts := uint64(1)
	if src != "" {
		n, err := s.hotCount(ctx, cond, args)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return map[string]tupleDigest{}, nil
		}
		parts = slicesFor(ctx, n)
	}
	out := map[string]tupleDigest{}
	for p := uint64(0); p < parts; p++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := `SELECT g, count(), sum(h), groupBitXor(h) FROM (SELECT ` + groupExpr + ` AS g, ` + hash + ` AS h FROM ` + coldActivityTbl + ` WHERE ` + cond + coldUnlockedCond(src, parts, p) +
			`) GROUP BY g` + coldCompareTail(src)
		rows, err := s.a.GM.Repo.Conn.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var g string
			var n, sum, x uint64
			if err := rows.Scan(&g, &n, &sum, &x); err != nil {
				rows.Close()
				return nil, err
			}
			out[g] = out[g].add(tupleDigest{n, sum, x})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
