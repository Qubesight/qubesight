// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Closed historical range (2.0.100): the home page "Activity summary" and the metric detail select start-end in the Custom range. The window is still "`hours` hours
// back from the end" (<= 1 year, ClampWindowHours); the end is carried by the context, otherwise now(). The query builders use
// nowSQL(ctx) instead of now() and upperSQL for the upper bound; the cache keys include the end with WindowKey.

type windowEndKey struct{}

// windowStartKey: the exact start of the Custom range (2.0.107). Previously the start was rounded to the whole hour and counted as "`hours` hours back from the end":
// when 23:00-now (23:18) was selected the window started at 22:18, "Total events" also counted before 23:00 (190), while the command breakdown from the hourly
// buckets counted only the 23:00 bucket (4). If the start is in the context the window starts exactly from it.
type windowStartKey struct{}

// WithWindowStart puts the exact start of the window in the context (zero time: the context does not change).
func WithWindowStart(ctx context.Context, start time.Time) context.Context {
	if start.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, windowStartKey{}, start.UTC().Truncate(time.Second))
}

// WindowStart: the exact window start in the context (false if none).
func WindowStart(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(windowStartKey{}).(time.Time)
	return t, ok
}

// windowStartBucketSQL: the start for bucket (pre-computed) tables. The exact start is lowered to the start of the bucket (5 min / hour): so that a bucket that opened
// before the start but also carries events after the start is not left out (when 20:41 is selected the 20:40 bucket counts).
// If there is no exact start it is the same as windowStartSQL.
func windowStartBucketSQL(ctx context.Context, hours int, bucket time.Duration) string {
	if t, ok := WindowStart(ctx); ok {
		return fmt.Sprintf("toDateTime(%d)", t.Truncate(bucket).Unix())
	}
	return windowStartSQL(ctx, hours)
}

// windowStartSQL: the start of the window as a ClickHouse expression: the exact start if it is in the context, otherwise `hours` hours before the end.
func windowStartSQL(ctx context.Context, hours int) string {
	if t, ok := WindowStart(ctx); ok {
		return fmt.Sprintf("toDateTime(%d)", t.Unix())
	}
	return fmt.Sprintf("%s - toIntervalHour(%d)", nowSQL(ctx), hours)
}

// WithWindowEnd puts the window end in the context (zero or future time = now; the context does not change).
func WithWindowEnd(ctx context.Context, end time.Time) context.Context {
	if end.IsZero() || !end.Before(time.Now().Add(-time.Minute)) {
		return ctx
	}
	return context.WithValue(ctx, windowEndKey{}, end.UTC().Truncate(time.Second))
}

// WindowEnd: the closed range end in the context (false if none).
func WindowEnd(ctx context.Context) (time.Time, bool) {
	t, ok := ctx.Value(windowEndKey{}).(time.Time)
	return t, ok
}

// nowSQL: the end of the window as a ClickHouse expression ("now()" or a fixed time).
func nowSQL(ctx context.Context) string {
	if t, ok := WindowEnd(ctx); ok {
		return fmt.Sprintf("toDateTime(%d)", t.Unix())
	}
	return "now()"
}

// upperSQL: " AND <col> < end" in a closed range (DateTime column); empty in an open window.
func upperSQL(ctx context.Context, col string) string {
	if t, ok := WindowEnd(ctx); ok {
		return fmt.Sprintf(" AND %s < toDateTime(%d)", col, t.Unix())
	}
	return ""
}

// upperStrSQL: the same bound, for ISO text columns (activity_stats_v2.ts5_sql, activity_stats_dim_v2.hour_sql).
func upperStrSQL(ctx context.Context, col string) string {
	if t, ok := WindowEnd(ctx); ok {
		return fmt.Sprintf(" AND %s < formatDateTime(toDateTime(%d), '%%Y-%%m-%%d %%H:%%i:%%S')", col, t.Unix())
	}
	return ""
}

// WindowKey: the cache key suffix (the end second in a closed range).
func WindowKey(ctx context.Context) string {
	k := ""
	if t, ok := WindowStart(ctx); ok {
		k = fmt.Sprintf("^%d", t.Unix())
	}
	if t, ok := WindowEnd(ctx); ok {
		k += fmt.Sprintf("@%d", t.Unix())
	}
	return k
}

// parseWindowTime: RFC3339, "2006-01-02T15:04[:05]" (UTC) or "2006-01-02" (UTC start of day).
func parseWindowTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// ErrSummaryOnlyWindow: a window longer than 1 year is answered from the summary tables only. When a summary read fails, the raw table
// (global_db_activity_logs) is NOT scanned for such a window (terabytes); the caller gets this error and the widget shows its error state.
var ErrSummaryOnlyWindow = errors.New("windows longer than 1 year are read from summary tables only; the summary read failed")

// windowFloor: the oldest start a custom range can have (the ClickHouse DateTime floor). Anything older is read from here.
var windowFloor = time.Unix(0, 0).UTC()

// LongWindow: the context carries an explicit custom range whose length exceeds 1 year (MaxWindowHours). Such a window must never fall back to a raw-table scan.
func LongWindow(ctx context.Context) bool {
	start, ok := WindowStart(ctx)
	if !ok {
		return false
	}
	end := time.Now().UTC()
	if t, ok := WindowEnd(ctx); ok {
		end = t
	}
	return end.Sub(start) > time.Duration(MaxWindowHours)*time.Hour
}

// ReportedWindowHours is the window length a response reports in its informational window_hours field. For an explicit custom range it is the real span of the range in hours
// (rounded up, at least 1; a 2-year range reports about 17,520), not the 8760 cap that the query helpers use for their relative-window and bucket logic; for a relative window it is
// hours as given (already clamped). Nothing may size a query from it.
func ReportedWindowHours(ctx context.Context, hours int) int {
	start, ok := WindowStart(ctx)
	if !ok {
		return hours
	}
	end := time.Now().UTC()
	if t, ok := WindowEnd(ctx); ok {
		end = t
	}
	if h := int(math.Ceil(end.Sub(start).Hours())); h > 1 {
		return h
	}
	return 1
}

// summaryOnly wraps a failed summary read of a long window; it returns err unchanged for a window up to 1 year (the caller may fall back to the raw path).
func summaryOnly(ctx context.Context, err error) error {
	if err == nil || !LongWindow(ctx) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrSummaryOnlyWindow, err)
}

// WindowFromQuery resolves the window in the request: a closed range if from/to are given (if the end is in the past it is written to the context), otherwise hours
// (ClampWindowHours). An explicit start always travels exactly in the context (2.0.141): a custom range has no age or length limit; the returned hours is
// capped at 1 year only because the helpers below it use `hours` for relative windows and bucket choice (the context start overrides it). A relative hours request
// stays clamped. An invalid from/to is ignored (old behavior).
func WindowFromQuery(ctx context.Context, from, to string, hours int) (context.Context, int) {
	f, okF := parseWindowTime(from)
	t, okT := parseWindowTime(to)
	if !okF && !okT {
		return ctx, ClampWindowHours(hours)
	}
	end := time.Now().UTC()
	if okT && t.Before(end) {
		end = t
	}
	if okF && f.Before(end) {
		if f.Before(windowFloor) {
			f = windowFloor
		}
		h := int(math.Ceil(end.Sub(f).Hours()))
		if h < 1 {
			h = 1
		}
		hours = h
		ctx = WithWindowStart(ctx, f)
	}
	return WithWindowEnd(ctx, end), ClampWindowHours(hours)
}
