// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 2.0.98 (user decision): there is no "All" (all time) window; the largest ready window is the last 1 year, anything older only with an explicit start-end.

func TestDashRangeHasNoAllTimeWindow(t *testing.T) {
	now := time.Now().UTC()
	for _, h := range []string{"0", "all", "8760", "1y"} {
		rg := parseDashRange(httptest.NewRequest("GET", "/api/v1/analytics/dash?type=audit&hours="+h, nil))
		if rg.Hours != 8760 {
			t.Fatalf("hours=%s → %d, want 8760", h, rg.Hours)
		}
		if span := rg.To.Sub(rg.From); span > 8762*time.Hour || span < 8759*time.Hour {
			t.Fatalf("hours=%s span %s, want ~1 year", h, span)
		}
		if rg.From.Year() <= 1970 {
			t.Fatalf("hours=%s still starts at the Unix epoch", h)
		}
	}
	// An explicit start-end (older than 1 year) stays as it is.
	rg := parseDashRange(httptest.NewRequest("GET", "/api/v1/analytics/dash?type=audit&from=2021-03-01T00:00:00Z&to=2021-04-01T00:00:00Z", nil))
	if !rg.Custom || rg.From.Year() != 2021 || rg.To.After(now) {
		t.Fatalf("explicit old range changed: %+v", rg)
	}
}

func TestReportTimeRangesHaveNoAll(t *testing.T) {
	if validReportTimeRanges["all"] {
		t.Fatal(`"all" must not be a valid report time range`)
	}
	if !validReportTimeRanges["1y"] {
		t.Fatal(`"1y" must stay the largest report preset`)
	}
	if got := normalizeReportTimeRange("all"); got != "1y" {
		t.Fatalf(`stored "all" → %q, want "1y"`, got)
	}
	if got := normalizeReportTimeRange("7d"); got != "7d" {
		t.Fatalf("7d → %q", got)
	}
	if _, err := (&ReportManager{}).buildCreate(context.Background(), reportCreateInput{Name: "x", BaseReport: "y", TimeRange: "all"}); err == nil || !strings.Contains(err.Error(), "time range") && !strings.Contains(err.Error(), "zaman aralığı") {
		t.Fatal(`creating a report with time_range "all" must be rejected`)
	}
}

func TestMCPToolSchemasHaveNoAllTime(t *testing.T) {
	if strings.Contains(mcpRangeProps, `"maximum":9600`) || !strings.Contains(mcpRangeProps, `"maximum":8760`) {
		t.Fatalf("MCP hours maximum must be 8760: %s", mcpRangeProps)
	}
}

func TestAskDefaultWindowIsOneYear(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, loc)
	user := askFilter{Key: "user", Kind: "user", cond: "db_user IN ?", args: []any{[]string{"A"}}}

	// A question with no time: the last 1 year is added.
	p := askPlan{Filters: []askFilter{user}}
	ign := askEnsureWindow(&p, map[string]bool{}, now)
	if len(ign) != 0 || len(p.Filters) != 2 || p.Filters[1].Key != "time" {
		t.Fatalf("default window not added: %+v", p.Filters)
	}
	// Start is the first UTC day start after 1 year ago: the window does not exceed 1 year, the dashboard summaries count without splitting the boundary.
	if got := p.Filters[1].to.Sub(p.Filters[1].from); got > 365*24*time.Hour || got <= 364*24*time.Hour || !p.Filters[1].auto ||
		!p.Filters[1].from.Equal(time.Date(2025, 11, 17, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("default window %s – %s (%s)", p.Filters[1].from, p.Filters[1].to, got)
	}
	if f := askDefaultFrom(time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)); !f.Equal(time.Date(2025, 11, 16, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("aligned now: %s", f)
	}

	// An explicit time (2 years ago) stays as it is.
	old := askFilter{Key: "time", Kind: "time", from: now.AddDate(-2, 0, 0), to: now.AddDate(-2, 1, 0)}
	p = askPlan{Filters: []askFilter{user, old}}
	askEnsureWindow(&p, map[string]bool{}, now)
	if len(p.Filters) != 2 || !p.Filters[1].from.Equal(old.from) {
		t.Fatalf("explicit window changed: %+v", p.Filters)
	}

	// When the user removes the time filter the last 1 year is searched, not the whole history.
	p = askPlan{Filters: []askFilter{user, old}}
	ign = askEnsureWindow(&p, map[string]bool{"time": true}, now)
	if ign["time"] || len(p.Filters) != 2 || p.Filters[1].from.Equal(old.from) || p.Filters[1].to.Sub(p.Filters[1].from) > 365*24*time.Hour {
		t.Fatalf("removed time filter must fall back to 1 year: ign=%v filters=%+v", ign, p.Filters)
	}
	if got := askReportAllFrom(); time.Since(got) > 366*24*time.Hour {
		t.Fatalf("report fallback start %s is older than 1 year", got)
	}
}

func TestGroupsHistoryAndGuardiumHealthHaveNoAllTime(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	year := 8760 * time.Hour

	// Groups -> History: a request without a start is the last 1 year; an explicit start (2 years ago) stays as it is.
	if got := boundedFrom(time.Time{}, now); !got.Equal(now.Add(-year)) {
		t.Fatalf("history without from starts at %s", got)
	}
	old := now.AddDate(-2, 0, 0)
	if got := boundedFrom(old, now); !got.Equal(old) {
		t.Fatalf("explicit from changed to %s", got)
	}

	// SNMP: "all"/empty is now 1 year (even if the first sample is 3 years ago); "1y" is valid; if the first sample is newer, from that.
	first := now.AddDate(-3, 0, 0)
	for _, rng := range []string{"", "all", "1y"} {
		got, ok := snmpRangeStart(rng, first, now)
		if !ok || !got.Equal(now.Add(-year)) {
			t.Fatalf("snmp range %q → %s ok=%v, want 1 year", rng, got, ok)
		}
	}
	recent := now.AddDate(0, -1, 0)
	if got, _ := snmpRangeStart("1y", recent, now); !got.Equal(recent) {
		t.Fatalf("snmp 1y with a recent first sample → %s", got)
	}
	if _, ok := snmpRangeStart("bogus", first, now); ok {
		t.Fatal("unknown snmp range accepted")
	}

	// Buff Usage: "all" is now 1 year; "1y" is valid.
	for _, rng := range []string{"all", "1y"} {
		got, ok := buffRangeFrom(rng, first, now)
		if !ok || !got.Equal(now.Add(-year)) {
			t.Fatalf("buffer range %q → %s ok=%v, want 1 year", rng, got, ok)
		}
	}
}
