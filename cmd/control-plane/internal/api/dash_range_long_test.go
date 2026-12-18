// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// 2.0.141: the dashboards endpoint takes any custom range (older than 1 year, longer than 1 year); relative windows keep their fixed set.
func TestParseDashRangeCustomHasNoLimit(t *testing.T) {
	rg := parseDashRange(httptest.NewRequest("GET", "/api/v1/analytics/dash?type=audit&hours=24&from=2021-03-01T10:17:00Z&to=2024-09-01T08:41:00Z", nil))
	if !rg.Custom || !rg.From.Equal(time.Date(2021, 3, 1, 10, 0, 0, 0, time.UTC)) || !rg.To.Equal(time.Date(2024, 9, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("özel aralık olduğu gibi kalmalı: %+v", rg)
	}
	if rg.To.Sub(rg.From) < 3*365*24*time.Hour {
		t.Fatal("3 yıllık aralık kırpılmamalı")
	}
	// A start before the ClickHouse DateTime floor is read from 1970-01-01.
	if rg := parseDashRange(httptest.NewRequest("GET", "/x?from=1900-01-01&to=2020-01-01", nil)); !rg.From.Equal(time.Unix(0, 0).UTC()) {
		t.Fatalf("taban 1970: %v", rg.From)
	}
	// Relative: 1 year is the largest; the old all-time values count as 1 year; anything else is 24 hours.
	for q, want := range map[string]int{"hours=8760": 8760, "hours=0": 8760, "hours=all": 8760, "hours=99999": 24, "": 24, "hours=168": 168} {
		if rg := parseDashRange(httptest.NewRequest("GET", "/x?"+q, nil)); rg.Custom || rg.Hours != want {
			t.Fatalf("%q: custom=%v hours=%d want %d", q, rg.Custom, rg.Hours, want)
		}
	}
}

// The error / object lists of a long window come from the daily summary, never from the raw table (the raw read is only for windows up to 50 hours).
func TestDashListsOfLongWindowAreSummaryOnly(t *testing.T) {
	gm := &GuardiumManager{}
	long := parseDashRange(httptest.NewRequest("GET", "/x?from=2020-01-01T00:00:00Z&to=2023-06-01T00:00:00Z", nil))
	if gm.dashListsExact(context.Background(), long) {
		t.Fatal("uzun pencere listeleri ham tablodan okunmamalı")
	}
}
