// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestWindowFromQuery(t *testing.T) {
	ctx := context.Background()
	if c, h := WindowFromQuery(ctx, "", "", 168); h != 168 || WindowKey(c) != "" {
		t.Fatalf("aralıksız: %d %q", h, WindowKey(c))
	}
	c, h := WindowFromQuery(ctx, "2026-10-01", "2026-10-08", 24)
	end, ok := WindowEnd(c)
	if !ok || h != 168 || !end.Equal(time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("kapalı aralık: h=%d end=%v ok=%v", h, end, ok)
	}
	if !strings.Contains(nowSQL(c), "toDateTime(") || !strings.Contains(upperSQL(c, "sql_timestamp"), "< toDateTime(") ||
		!strings.Contains(upperStrSQL(c, "ts5_sql"), "formatDateTime") || WindowKey(c) == "" {
		t.Fatal("bitiş SQL'e ve önbellek anahtarına girmeli")
	}
	// The returned hours stay capped at 1 year (relative helpers); the exact start in the context is what bounds a custom range.
	if _, h := WindowFromQuery(ctx, "2020-01-01", "2026-10-08", 24); h != MaxWindowHours {
		t.Fatalf("dönen saat 1 yılla sınırlı kalmalı: %d", h)
	}
	// End in the future/now: open window (now()), the duration from the start.
	c2, h2 := WindowFromQuery(ctx, time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339), 24)
	if _, ok := WindowEnd(c2); ok || h2 < 48 || h2 > 49 {
		t.Fatalf("gelecekteki bitiş açık pencere olmalı: h=%d", h2)
	}
	if nowSQL(c2) != "now()" || upperSQL(c2, "x") != "" {
		t.Fatal("açık pencerede üst sınır olmamalı")
	}
}

// 2.0.107: in the Custom range the start is carried exactly (23:00-now: the window starts from 23:00, not from 22:18); hours remains only for the hourly buckets
// and the limit. In a request without a range the old "hours hours back from the end" behavior does not change.
func TestWindowFromQueryKeepsExactStart(t *testing.T) {
	ctx := context.Background()
	from := time.Now().UTC().Add(-78 * time.Minute).Truncate(time.Second)
	c, h := WindowFromQuery(ctx, from.Format(time.RFC3339), "", 24)
	st, ok := WindowStart(c)
	if !ok || !st.Equal(from) || h != 2 {
		t.Fatalf("başlangıç: ok=%v st=%v from=%v h=%d", ok, st, from, h)
	}
	if got, want := windowStartSQL(c, h), "toDateTime("; !strings.HasPrefix(got, want) || strings.Contains(got, "toIntervalHour") {
		t.Fatalf("başlangıç SQL'i kesin olmalı: %q", got)
	}
	// For bucket tables the start goes down to the start of the bucket (20:41 -> 20:40 / 20:00); the exact start is for the raw table.
	if got := windowStartBucketSQL(c, h, 5*time.Minute); got != fmt.Sprintf("toDateTime(%d)", from.Truncate(5*time.Minute).Unix()) {
		t.Fatalf("5 dk kova başlangıcı: %q", got)
	}
	if got := windowStartBucketSQL(c, h, time.Hour); got != fmt.Sprintf("toDateTime(%d)", from.Truncate(time.Hour).Unix()) {
		t.Fatalf("saat kova başlangıcı: %q", got)
	}
	if !strings.Contains(WindowKey(c), "^") {
		t.Fatalf("önbellek anahtarı başlangıcı içermeli: %q", WindowKey(c))
	}
	c0, h0 := WindowFromQuery(ctx, "", "", 24)
	if _, ok := WindowStart(c0); ok || windowStartSQL(c0, h0) != "now() - toIntervalHour(24)" {
		t.Fatalf("aralıksız pencere değişmemeli: %q", windowStartSQL(c0, h0))
	}
	// A range longer than 1 year (2.0.141): the start IS carried exactly (no age or length limit), see TestWindowFromQueryLongCustomRange.
	if c1, _ := WindowFromQuery(ctx, "2020-01-01", "2026-10-08", 24); func() bool { _, ok := WindowStart(c1); return !ok }() {
		t.Fatal("1 yıldan uzun aralıkta başlangıç taşınmalı")
	}
}
