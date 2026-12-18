// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// 2.0.141: a custom range on Dashboards has no age and no length limit. The start travels exactly in the context; a relative hours request stays clamped.
func TestWindowFromQueryLongCustomRange(t *testing.T) {
	ctx := context.Background()
	// Older than 1 year and longer than 1 year, closed range.
	c, h := WindowFromQuery(ctx, "2022-03-01T00:00:00Z", "2024-09-01T00:00:00Z", 24)
	st, ok := WindowStart(c)
	if !ok || !st.Equal(time.Date(2022, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("başlangıç tam taşınmalı: ok=%v st=%v", ok, st)
	}
	if en, ok := WindowEnd(c); !ok || !en.Equal(time.Date(2024, 9, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("bitiş taşınmalı: %v %v", en, ok)
	}
	if h != MaxWindowHours || !LongWindow(c) {
		t.Fatalf("uzun pencere: h=%d long=%v", h, LongWindow(c))
	}
	if got := windowStartSQL(c, h); got != fmt.Sprintf("toDateTime(%d)", st.Unix()) {
		t.Fatalf("başlangıç SQL'i kesin olmalı: %q", got)
	}
	// Older than 1 year but not longer than 1 year (the whole range is in the past): exact start, not a long window.
	c2, _ := WindowFromQuery(ctx, "2022-03-01T00:00:00Z", "2022-06-01T00:00:00Z", 24)
	if _, ok := WindowStart(c2); !ok || LongWindow(c2) {
		t.Fatalf("eski ama kısa aralık: long=%v", LongWindow(c2))
	}
	// Open end (to = now) and 3 years long.
	c3, _ := WindowFromQuery(ctx, time.Now().UTC().AddDate(-3, 0, 0).Format(time.RFC3339), "", 24)
	if _, ok := WindowStart(c3); !ok || !LongWindow(c3) {
		t.Fatal("açık uçlu 3 yıllık pencere uzun sayılmalı")
	}
	// The cache key separates two long ranges.
	c4, _ := WindowFromQuery(ctx, "2021-03-01T00:00:00Z", "2024-09-01T00:00:00Z", 24)
	if WindowKey(c) == WindowKey(c4) || !strings.Contains(WindowKey(c), "^") {
		t.Fatalf("önbellek anahtarı başlangıcı içermeli: %q %q", WindowKey(c), WindowKey(c4))
	}
	// A start before the ClickHouse DateTime floor is read from 1970-01-01.
	c5, _ := WindowFromQuery(ctx, "1900-01-01", "2020-01-01", 24)
	if s5, ok := WindowStart(c5); !ok || s5.Unix() != 0 {
		t.Fatalf("taban 1970: %v %v", s5, ok)
	}
}

// A relative window stays clamped to 1 year; it is never a long window and carries no start (old links, MCP-like callers).
func TestRelativeWindowStaysClamped(t *testing.T) {
	ctx := context.Background()
	for _, in := range []int{9999, 20000, -1, 8761} {
		c, h := WindowFromQuery(ctx, "", "", in)
		if h != MaxWindowHours || LongWindow(c) {
			t.Fatalf("hours=%d: h=%d long=%v", in, h, LongWindow(c))
		}
		if _, ok := WindowStart(c); ok {
			t.Fatalf("hours=%d: göreli pencere başlangıç taşımamalı", in)
		}
	}
	// A reversed or future start is ignored (the old rule): the relative hours apply.
	c, h := WindowFromQuery(ctx, time.Now().UTC().Add(48*time.Hour).Format(time.RFC3339), "", 168)
	if _, ok := WindowStart(c); ok || h != 168 {
		t.Fatalf("gelecekteki başlangıç yok sayılmalı: h=%d", h)
	}
}

func TestSummaryOnlyWrapsLongWindowsOnly(t *testing.T) {
	long, _ := WindowFromQuery(context.Background(), "2020-01-01", "2023-01-01", 24)
	short, _ := WindowFromQuery(context.Background(), "", "", 720)
	base := errors.New("boom")
	if err := summaryOnly(long, base); !errors.Is(err, ErrSummaryOnlyWindow) {
		t.Fatalf("uzun pencere hatası sarılmalı: %v", err)
	}
	if err := summaryOnly(short, base); err != base {
		t.Fatalf("kısa pencere hatası değişmemeli: %v", err)
	}
	if summaryOnly(long, nil) != nil {
		t.Fatal("nil hata nil kalmalı")
	}
}

// fakeConn counts the statements sent to ClickHouse and fails every one of them; any other driver method panics (nil embedded interface).
type fakeConn struct {
	driver.Conn
	mu      sync.Mutex
	queries []string
}

func (f *fakeConn) record(q string) { f.mu.Lock(); f.queries = append(f.queries, q); f.mu.Unlock() }
func (f *fakeConn) Query(_ context.Context, q string, _ ...any) (driver.Rows, error) {
	f.record(q)
	return nil, errors.New("summary read failed")
}
func (f *fakeConn) QueryRow(_ context.Context, q string, _ ...any) driver.Row {
	f.record(q)
	return fakeRow{}
}

type fakeRow struct{}

func (fakeRow) Err() error           { return errors.New("summary read failed") }
func (fakeRow) Scan(...any) error    { return errors.New("summary read failed") }
func (fakeRow) ScanStruct(any) error { return errors.New("summary read failed") }

func rawTableReads(f *fakeConn) (n int) {
	for _, q := range f.queries {
		if strings.Contains(q, "FROM global_db_activity_logs") && !strings.Contains(q, "activity_stats") {
			n++
		}
	}
	return n
}

// 2.0.141 scale guard: when the summary read of a window longer than 1 year fails, the raw table is not scanned; the error is returned.
func TestLongWindowNeverFallsBackToRawTable(t *testing.T) {
	long, hLong := WindowFromQuery(context.Background(), "2020-01-01T00:00:00Z", "2023-06-01T00:00:00Z", 24)
	year, hYear := WindowFromQuery(context.Background(), "2025-01-01T00:00:00Z", "2025-06-01T00:00:00Z", 24)

	f := &fakeConn{}
	r := &ClickHouseRepo{Conn: f}
	if _, err := r.GetHeatmap(long, hLong); !errors.Is(err, ErrSummaryOnlyWindow) {
		t.Fatalf("ısı haritası: %v", err)
	}
	if len(f.queries) != 1 || rawTableReads(f) != 0 {
		t.Fatalf("ısı haritası uzun pencere: %d sorgu, %d ham okuma", len(f.queries), rawTableReads(f))
	}
	// The same failure in a window up to 1 year still tries the raw path (old behavior): a second statement on the raw table.
	f2 := &fakeConn{}
	if _, err := (&ClickHouseRepo{Conn: f2}).GetHeatmap(year, hYear); err == nil || errors.Is(err, ErrSummaryOnlyWindow) {
		t.Fatalf("kısa pencere eski yolu izlemeli: %v", err)
	}
	if len(f2.queries) != 2 || rawTableReads(f2) != 1 {
		t.Fatalf("kısa pencere ham yedeği: %d sorgu, %d ham okuma", len(f2.queries), rawTableReads(f2))
	}

	f3 := &fakeConn{}
	if _, err := (&ClickHouseRepo{Conn: f3}).GetDashboardOverview(long, hLong); !errors.Is(err, ErrSummaryOnlyWindow) {
		t.Fatalf("özet: %v", err)
	}
	if rawTableReads(f3) != 0 {
		t.Fatalf("özet uzun pencere ham tabloyu okudu: %v", f3.queries)
	}
	f4 := &fakeConn{}
	if _, err := (&ClickHouseRepo{Conn: f4}).GetDashboardOverview(year, hYear); err == nil || errors.Is(err, ErrSummaryOnlyWindow) {
		t.Fatalf("kısa pencere özet: %v", err)
	}
	if rawTableReads(f4) == 0 {
		t.Fatal("1 yıla kadar pencerede ham yedek korunmalı")
	}

	f5 := &fakeConn{}
	if _, err := (&ClickHouseRepo{Conn: f5}).GetDashboardDimension(long, "users", hLong, 1, 20, "", true); !errors.Is(err, ErrSummaryOnlyWindow) {
		t.Fatalf("boyut: %v", err)
	}
	if len(f5.queries) != 1 || strings.Contains(f5.queries[0], "FROM global_db_activity_logs WHERE sql_timestamp") {
		t.Fatalf("boyut uzun pencere ham okudu: %v", f5.queries)
	}
}

// The heatmap of a window longer than 1 year is daily; up to 1 year it stays hourly.
func TestHeatmapBucketForLongWindow(t *testing.T) {
	long, hLong := WindowFromQuery(context.Background(), "2020-01-01T00:00:00Z", "2023-06-01T00:00:00Z", 24)
	year, hYear := WindowFromQuery(context.Background(), "2023-01-01T00:00:00Z", "2023-06-01T00:00:00Z", 24)
	f := &fakeConn{}
	r := &ClickHouseRepo{Conn: f}
	_, _ = r.getHeatmapFromStats(long, hLong)
	_, _ = r.getHeatmapFromStats(year, hYear)
	if len(f.queries) != 2 || !strings.Contains(f.queries[0], "toStartOfDay(") || !strings.Contains(f.queries[1], "toStartOfHour(") {
		t.Fatalf("kova: %v", f.queries)
	}
	if !strings.Contains(f.queries[0], "FROM activity_stats_v2") {
		t.Fatalf("özet tablosu okunmalı: %s", f.queries[0])
	}
}

// The raw part of a long window's dimension list is only the two edges that do not fit a bucket (at most one hour / 5 minutes each).
func TestDimensionSummaryQueryRawPartIsEdgeOnly(t *testing.T) {
	w := HomeWindow{Start: time.Date(2021, 3, 1, 10, 17, 0, 0, time.UTC).Unix(), End: time.Date(2024, 9, 1, 8, 41, 0, 0, time.UTC).Unix()}
	b5, e5 := w.BucketCond("ts5_sql", 300, true), w.EdgeCond(300)
	bH, eH := w.BucketCond("hour_sql", 3600, true), w.EdgeCond(3600)
	for _, field := range []string{"db_user", "db_name", "client_ip", "source"} {
		q := dimensionSummaryQuery(field, b5, e5, bH, eH)
		if strings.Contains(q, "global_db_activity_logs WHERE sql_timestamp") {
			t.Fatalf("%s: ham tablo koşulsuz okunmamalı: %s", field, q)
		}
		if !strings.Contains(q, "activity_stats") || strings.Count(q, "FROM global_db_activity_logs WHERE (") != 1 {
			t.Fatalf("%s: özet + yalnız kenar bekleniyordu: %s", field, q)
		}
	}
	if !strings.Contains(eH, fmt.Sprintf("sql_timestamp >= toDateTime(%d) AND sql_timestamp < toDateTime(%d)", w.Start, ceilTo(w.Start, 3600))) {
		t.Fatalf("baştaki kenar bir saati geçmemeli: %s", eH)
	}
}

// Lab build 22: window_hours read 8760 for a 2-year custom window (the cap of the query helpers). The reported field is the real span; the helpers' hours stay capped.
func TestReportedWindowHoursIsTheRealSpan(t *testing.T) {
	ctx := context.Background()
	c, h := WindowFromQuery(ctx, "2022-03-01T00:00:00Z", "2024-03-01T00:00:00Z", 24) // 731 days (2024 is a leap year)
	if h != MaxWindowHours {
		t.Fatalf("the helpers' hours stay capped: %d", h)
	}
	if got := ReportedWindowHours(c, h); got != 731*24 {
		t.Fatalf("2-year window: reported %d, want %d", got, 731*24)
	}
	c2, h2 := WindowFromQuery(ctx, "2026-03-01T00:00:00Z", "2026-03-04T00:00:00Z", 24)
	if got := ReportedWindowHours(c2, h2); got != 72 {
		t.Fatalf("3-day window: reported %d", got)
	}
	// A relative window reports the hours as given; a custom range shorter than an hour reports 1.
	for _, hrs := range []int{24, 168, 720, MaxWindowHours} {
		c3, h3 := WindowFromQuery(ctx, "", "", hrs)
		if got := ReportedWindowHours(c3, h3); got != hrs {
			t.Fatalf("relative %d: reported %d", hrs, got)
		}
	}
	c4, h4 := WindowFromQuery(ctx, "2026-03-01T00:00:00Z", "2026-03-01T00:20:00Z", 24)
	if got := ReportedWindowHours(c4, h4); got != 1 {
		t.Fatalf("20 minutes: reported %d", got)
	}
}
