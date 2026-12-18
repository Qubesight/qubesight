// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// The 5-minute event counts of activity_stats_v2 are uniqCombined64 states (the same log_id re-sent must count once). The function is exact while a state holds
// fewer than 4096 distinct ids (a set) and approximate above (HyperLogLog, about +-0.3 %). A bucket of a bulk load (restore, a burst of one source) has many
// more ids than that, so the sum of such buckets drifted from the real count: lab 2.0.140, 30 days: 754,722 against 754,774 (52 events; the three days with
// buckets of 6,067 / 21,245 / 19,097 events were off by 32 + 10 + 10; 24 hours and 7 days contain no such bucket and were exact).
//
// bigBucketCorrection counts exactly (uniqExact on the raw rows) the few buckets whose state may be approximate and returns, per source, how much to add to the
// summed counts. A window without such buckets costs one small read of the summary; a window with very many of them keeps the approximate figure (the answer
// is already marked approximate for windows over 24 hours).
const (
	// stateExactBelow: states below this many distinct ids are exact (the switch to HyperLogLog is at 4096); a margin keeps the boundary out of the question.
	stateExactBelow = 4000
	// bigBucketMaxGroups / bigBucketMaxEvents bound the raw read of the correction.
	bigBucketMaxGroups = 2000
	bigBucketMaxEvents = 4_000_000
)

type bigBucket struct {
	ts5, source, logSource string
	approx                 uint64
}

// chLit quotes a string as a ClickHouse literal.
func chLit(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'"
}

// bigBucketCorrection: delta per source (exact - summed state) for the full buckets of the window; nil when there is nothing to correct or it is too large.
func (r *ClickHouseRepo) bigBucketCorrection(ctx context.Context, b5 string) (map[string]int64, error) {
	if b5 == "1 = 0" {
		return nil, nil
	}
	rows, err := r.Conn.Query(ctx, fmt.Sprintf(`SELECT ts5_sql, source, log_source, cnt FROM activity_stats_v2 WHERE (%s) AND cnt >= %d ORDER BY ts5_sql LIMIT %d`, b5, stateExactBelow, bigBucketMaxGroups+1))
	if err != nil {
		return nil, err
	}
	var big []bigBucket
	var total uint64
	for rows.Next() {
		var b bigBucket
		if err := rows.Scan(&b.ts5, &b.source, &b.logSource, &b.approx); err != nil {
			rows.Close()
			return nil, err
		}
		big = append(big, b)
		total += b.approx
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(big) == 0 || len(big) > bigBucketMaxGroups || total > bigBucketMaxEvents {
		return nil, nil
	}
	lo, hi := big[0].ts5, big[len(big)-1].ts5
	loT, err1 := time.Parse("2006-01-02 15:04:05", lo)
	hiT, err2 := time.Parse("2006-01-02 15:04:05", hi)
	if err1 != nil || err2 != nil {
		return nil, nil
	}
	keys := make([]string, len(big))
	for i, b := range big {
		keys[i] = "(" + chLit(b.ts5) + "," + chLit(b.source) + "," + chLit(b.logSource) + ")"
	}
	// The bucket key is the one the summary's materialized view writes: toStartOfFiveMinute of sql_timestamp in the server time zone, as text.
	q := fmt.Sprintf(`SELECT formatDateTime(toStartOfFiveMinute(sql_timestamp), '%%Y-%%m-%%d %%H:%%i:%%S') AS k, source, log_source, uniqExact(log_id)
		FROM global_db_activity_logs
		PREWHERE sql_timestamp >= parseDateTimeBestEffort(%s) AND sql_timestamp < parseDateTimeBestEffort(%s)
		WHERE (k, source, log_source) IN (%s) GROUP BY k, source, log_source`,
		chLit(loT.Format("2006-01-02 15:04:05")), chLit(hiT.Add(5*time.Minute).Format("2006-01-02 15:04:05")), strings.Join(keys, ","))
	ex, err := r.Conn.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer ex.Close()
	exact := map[[3]string]uint64{}
	for ex.Next() {
		var k, s, ls string
		var c uint64
		if err := ex.Scan(&k, &s, &ls, &c); err != nil {
			return nil, err
		}
		exact[[3]string{k, s, ls}] = c
	}
	if err := ex.Err(); err != nil {
		return nil, err
	}
	delta := map[string]int64{}
	for _, b := range big {
		if c, ok := exact[[3]string{b.ts5, b.source, b.logSource}]; ok {
			delta[b.source] += int64(c) - int64(b.approx)
		}
	}
	return delta, nil
}

func addDelta(v uint64, d int64) uint64 {
	n := int64(v) + d
	if n < 0 {
		return 0
	}
	return uint64(n)
}
