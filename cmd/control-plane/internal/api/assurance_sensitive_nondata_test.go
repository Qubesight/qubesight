// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// N3/N4: index names (customers_pkey) and server parameter names (pgaudit.role) are removed from the inventory; tables stay.
func TestDropNonDataRemovesIndexAndParameter(t *testing.T) {
	inv := []inventoryItem{
		{db: "wldb", obj: "customers"},
		{db: "wldb", obj: "customers_pkey"},
		{db: "wldb", obj: "customers_email_idx"},
		{db: "", obj: "pgaudit.role"},
	}
	deny := map[string]bool{"wldb\x00customers_pkey": true, "wldb\x00customers_email_idx": true, "\x00pgaudit.role": true}
	got := dropNonData(inv, deny)
	if len(got) != 1 || got[0].obj != "customers" {
		t.Fatalf("got %+v", got)
	}
	if len(dropNonData(inv, nil)) != 4 {
		t.Fatalf("empty deny must keep all")
	}
}

// Only names seen as holding no data are banned: if a name is also seen with a table (min(nd) = 0) it stays.
func TestNonDataObjectsSQLShape(t *testing.T) {
	q := nonDataObjectsSQL()
	for _, want := range []string{"'INDEX'", "'PARAMETER'", "upper(verb) = 'SET'", "HAVING min(nd) = 1", "sql_timestamp >= now() - INTERVAL 30 DAY", "global_db_activity_logs"} {
		if !strings.Contains(q, want) {
			t.Fatalf("query lacks %q:\n%s", want, q)
		}
	}
}

// Cache: not reloaded within the TTL, loaded when the period expires; a failed read is not written to the cache.
func TestNonDataCacheTTL(t *testing.T) {
	clock := time.Unix(1000, 0)
	calls, fail := 0, false
	c := &nonDataCache{now: func() time.Time { return clock }, load: func(context.Context) (map[string]bool, error) {
		calls++
		if fail {
			return nil, errors.New("down")
		}
		return map[string]bool{"d\x00x": true}, nil
	}}
	ctx := context.Background()
	if !c.get(ctx)["d\x00x"] || calls != 1 {
		t.Fatalf("first load, calls=%d", calls)
	}
	clock = clock.Add(5 * time.Hour)
	c.get(ctx)
	if calls != 1 {
		t.Fatalf("cached within TTL, calls=%d", calls)
	}
	clock = clock.Add(2 * time.Hour)
	fail = true
	if !c.get(ctx)["d\x00x"] || calls != 2 {
		t.Fatalf("expired + failed read: stale set kept, calls=%d", calls)
	}
	c.get(ctx) // the error was not written to the cache: retried
	if calls != 3 {
		t.Fatalf("failure must not be cached, calls=%d", calls)
	}
	fail = false
	c.get(ctx)
	if calls != 4 {
		t.Fatalf("calls=%d", calls)
	}
	c.get(ctx)
	if calls != 4 {
		t.Fatalf("cached after success, calls=%d", calls)
	}
}

// F1 (2.0.112): a new name is eliminated within one round; the full scan stays rare; an empty first result is not pinned for 6 hours; a failed incremental round does not corrupt the cache.
func TestNonDataCacheIncremental(t *testing.T) {
	clock := time.Unix(1_000_000, 0)
	fullCalls, incCalls := 0, 0
	var fullSet map[string]bool
	incSet := map[string]bool{}
	incFail := false
	var gotSince []time.Time
	c := &nonDataCache{now: func() time.Time { return clock },
		load: func(context.Context) (map[string]bool, error) { fullCalls++; return fullSet, nil },
		loadSince: func(_ context.Context, since time.Time) (map[string]bool, error) {
			incCalls++
			gotSince = append(gotSince, since)
			if incFail {
				return nil, errors.New("down")
			}
			return incSet, nil
		}}
	ctx := context.Background()
	fullSet = map[string]bool{} // new installation: empty
	if len(c.get(ctx)) != 0 || fullCalls != 1 || incCalls != 0 {
		t.Fatalf("first: full=%d inc=%d", fullCalls, incCalls)
	}
	// One round later the new index is seen: the incremental query adds, no full scan is done.
	clock = clock.Add(10 * time.Minute)
	incSet = map[string]bool{"d\x00a_pkey": true}
	if !c.get(ctx)["d\x00a_pkey"] || fullCalls != 1 || incCalls != 1 {
		t.Fatalf("incremental add: full=%d inc=%d", fullCalls, incCalls)
	}
	if want := time.Unix(1_000_000, 0).Add(-nonDataOverlap); !gotSince[0].Equal(want) {
		t.Fatalf("since=%v want %v", gotSince[0], want)
	}
	// The added name stays in the next round (even if the incremental returns empty).
	clock = clock.Add(10 * time.Minute)
	incSet = map[string]bool{}
	if !c.get(ctx)["d\x00a_pkey"] || fullCalls != 1 {
		t.Fatalf("kept: full=%d", fullCalls)
	}
	// Failed incremental round: the old set returns, the window does not advance.
	clock = clock.Add(10 * time.Minute)
	incFail = true
	before := c.scannedAt
	if !c.get(ctx)["d\x00a_pkey"] || !c.scannedAt.Equal(before) {
		t.Fatalf("failed incremental must keep set and not advance")
	}
	incFail = false
	// An empty full result is fully scanned again after 30 min (it does not wait 6 hours).
	if fullCalls != 1 {
		t.Fatalf("full=%d", fullCalls)
	}
	c2 := &nonDataCache{now: func() time.Time { return clock }, load: func(context.Context) (map[string]bool, error) { fullCalls++; return map[string]bool{}, nil }}
	c2.get(ctx)
	n := fullCalls
	clock = clock.Add(nonDataEmptyTTL - time.Minute)
	c2.get(ctx)
	if fullCalls != n {
		t.Fatalf("empty set rescanned too early")
	}
	clock = clock.Add(2 * time.Minute)
	c2.get(ctx)
	if fullCalls != n+1 {
		t.Fatalf("empty set must be rescanned after nonDataEmptyTTL")
	}
	// A full set: the full scan is refreshed in 6 hours and those added wrongly drop.
	fullSet = map[string]bool{"d\x00z": true}
	clock = clock.Add(nonDataCacheTTL)
	got := c.get(ctx)
	if got["d\x00a_pkey"] || !got["d\x00z"] {
		t.Fatalf("full rescan replaces the set: %v", got)
	}
}

func TestNonDataObjectsSinceSQLShape(t *testing.T) {
	q := nonDataObjectsSinceSQL(time.Unix(1700000000, 0))
	for _, want := range []string{"sql_timestamp >= toDateTime(1700000000)", "HAVING min(nd) = 1"} {
		if !strings.Contains(q, want) {
			t.Fatalf("query lacks %q:\n%s", want, q)
		}
	}
}
