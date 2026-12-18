// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import (
	"context"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"reflect"
	"testing"
	"time"
)

type warmConn struct{ driver.Conn }
type warmRow struct{ ctx context.Context }

func (r warmRow) Scan(dest ...any) error {
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-time.After(10 * time.Millisecond):
	}
	for _, v := range dest {
		p := reflect.ValueOf(v).Elem()
		p.Set(reflect.Zero(p.Type()))
	}
	return nil
}
func (r warmRow) ScanStruct(any) error                                         { return nil }
func (r warmRow) Err() error                                                   { return nil }
func (w warmConn) QueryRow(ctx context.Context, _ string, _ ...any) driver.Row { return warmRow{ctx} }

type warmRows struct{ driver.Rows }

func (w warmRows) Next() bool   { return false }
func (w warmRows) Close() error { return nil }
func (w warmRows) Err() error   { return nil }
func (w warmConn) Query(ctx context.Context, _ string, _ ...any) (driver.Rows, error) {
	return warmRows{}, ctx.Err()
}

func TestWarmerFinishesQueriesAndPublishesBothCaches(t *testing.T) {
	r := &ClickHouseRepo{Conn: warmConn{}}
	r.StartDashWarmer([]int{24})
	defer close(r.dashStopWarm)
	deadline := time.After(time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline:
			t.Fatal("warmer failed to populate caches before its query context was cancelled")
		case <-tick.C:
			if r.dashCacheGet("ov:24") != nil && r.dashCacheGet("hm:24") != nil {
				return
			}
		}
	}
}

func TestDashWarmerOnlyRefreshesWatchedWindows(t *testing.T) {
	r := &ClickHouseRepo{dashCacheTTL: 90 * time.Second, dashWarming: true,
		dashDemand: map[int]time.Time{}, dashWarmed: map[int]bool{24: true, 720: true}}
	if !r.dashNeedsWarm(24) {
		t.Fatal("window without a snapshot must be warmed")
	}
	old := time.Now().Add(-5 * time.Minute)
	r.dashCache = map[string]dashCacheEntry{
		"ov:24": {payload: "ov", at: old}, "hm:24": {payload: "hm", at: old},
		"ov:720": {payload: "ov", at: old}, "hm:720": {payload: "hm", at: old},
	}
	if r.dashNeedsWarm(24) || r.dashNeedsWarm(720) {
		t.Fatal("unwatched windows younger than the idle refresh must not be recomputed every tick")
	}
	// The old (past TTL) view of an unwatched window is not "servable as it is" at the first read (2.0.111: the view computed at startup with
	// 0 events was shown on the first visit after data arrived); it returns only as a fallback and makes the window watched.
	if c, usable := r.dashCacheGetStale("ov:24", 24); c != "ov" || usable {
		t.Fatalf("stale snapshot of an unwatched window: got %v usable=%v, want fallback only", c, usable)
	}
	// The window is now watched (the refresher refreshes it every round): later reads serve the old view immediately.
	if c, usable := r.dashCacheGetStale("ov:24", 24); c != "ov" || !usable {
		t.Fatalf("stale snapshot of a watched window: got %v usable=%v", c, usable)
	}
	if !r.dashNeedsWarm(24) || r.dashNeedsWarm(720) {
		t.Fatal("only the watched window must be refreshed on the next tick")
	}
	r.dashCache["ov:720"] = dashCacheEntry{payload: "ov", at: time.Now().Add(-11 * time.Minute)}
	if !r.dashNeedsWarm(720) {
		t.Fatal("idle window older than the idle refresh must be refreshed")
	}
	// If a window the refresher does not refresh is older than the TTL it is recomputed (the old view is not returned).
	r.dashCache["ov:48"] = dashCacheEntry{payload: "ov", at: old}
	if c, _ := r.dashCacheGetStale("ov:48", 48); c != nil {
		t.Fatalf("window outside the warmer must honour the TTL, got %v", c)
	}
	if _, ok := r.dashDemand[48]; ok {
		t.Fatal("demand must only be recorded for warmed windows")
	}
}

// TestDashOverviewFirstVisitAfterIdleIsFresh: the view computed at startup (when there was no data) is not served at the first visit after data arrived while the window
// is not watched; if the fresh computation fails (no ClickHouse) the old view returns as a fallback (2.0.111 #F5).
func TestDashOverviewFirstVisitAfterIdleIsFresh(t *testing.T) {
	zero := &DashboardOverview{WindowHours: 24}
	r := &ClickHouseRepo{dashCacheTTL: 90 * time.Second, dashWarming: true,
		dashDemand: map[int]time.Time{}, dashWarmed: map[int]bool{24: true}}
	r.dashCache = map[string]dashCacheEntry{"ov:24": {payload: zero, at: time.Now().Add(-4 * time.Minute)}}
	// Fresh snapshot within the TTL is served as is.
	fresh := &DashboardOverview{WindowHours: 24, TotalEventsWindow: 804}
	r.dashCache["ov:24"] = dashCacheEntry{payload: fresh, at: time.Now()}
	if c, usable := r.dashCacheGetStale("ov:24", 24); c != fresh || !usable {
		t.Fatalf("fresh snapshot: got %v usable=%v", c, usable)
	}
	// Unwatched window, 4-minute-old zero snapshot -> caller must recompute; with no ClickHouse the recompute fails and the stale one is
	// the fallback (never an error page).
	r2 := &ClickHouseRepo{dashCacheTTL: 90 * time.Second, dashWarming: true,
		dashDemand: map[int]time.Time{24: time.Now().Add(-30 * time.Minute)}, dashWarmed: map[int]bool{24: true}}
	r2.dashCache = map[string]dashCacheEntry{"ov:24": {payload: zero, at: time.Now().Add(-4 * time.Minute)}}
	if _, usable := r2.dashCacheGetStale("ov:24", 24); usable {
		t.Fatal("a stale snapshot of a window nobody watched for 30 min must not be served without recomputing")
	}
}
