// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"

	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// 2.0.98: the common date filter of the MCP read tools (from/to/hours), the 1-year limit and honesty of truncated results.

func TestMCPWindowArgs(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	ist, _ := time.LoadLocation("Europe/Istanbul")
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	year := 8760 * time.Hour

	// Default window.
	w, ok, err := mcpWindow(map[string]any{}, ist, now, 24)
	if err != nil || !ok || w.Source != "default" || !w.From.Equal(now.Add(-24*time.Hour)) || !w.To.Equal(now) {
		t.Fatalf("default: %+v ok=%v err=%v", w, ok, err)
	}
	// A tool without a default (catalog): no window without arguments.
	if _, ok, _ := mcpWindow(map[string]any{}, ist, now, 0); ok {
		t.Fatal("catalog tool without args must have no window")
	}
	// hours above 1 year is reduced to 1 year and marked; there is no "all time".
	w, _, _ = mcpWindow(map[string]any{"hours": float64(20000)}, ist, now, 24)
	if !w.Clamped || w.To.Sub(w.From) != year || w.Source != "relative" {
		t.Fatalf("hours clamp: %+v", w)
	}
	if info := w.info(); info["clamped_to_max_hours"] != 8760 {
		t.Fatalf("clamp not reported: %v", info)
	}
	// An explicit from-to may be longer than 1 year; a date without a zone is in the display zone, a "to" given as a date only covers that day.
	w, _, err = mcpWindow(map[string]any{"from": "2023-01-01", "to": "2023-12-31"}, ist, now, 24)
	if err != nil || w.Source != "explicit" {
		t.Fatalf("explicit: %+v %v", w, err)
	}
	if !w.From.Equal(time.Date(2022, 12, 31, 21, 0, 0, 0, time.UTC)) || !w.To.Equal(time.Date(2023, 12, 31, 21, 0, 0, 0, time.UTC)) {
		t.Fatalf("display-zone dates: from %s to %s", w.From, w.To)
	}
	// The RFC 3339 zone is preserved.
	w, _, _ = mcpWindow(map[string]any{"from": "2026-11-01T00:00:00Z"}, ist, now, 24)
	if !w.From.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) || !w.To.Equal(now) {
		t.Fatalf("rfc3339: %+v", w)
	}
	// Only "to": the default window back from that moment.
	w, _, _ = mcpWindow(map[string]any{"to": "2026-11-10T00:00:00Z", "hours": float64(48)}, ist, now, 24)
	if !w.To.Equal(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)) || w.To.Sub(w.From) != 48*time.Hour {
		t.Fatalf("to only: %+v", w)
	}
	// A "to" in the future is pulled to now; a reversed range and a malformed format are errors.
	if w, _, _ = mcpWindow(map[string]any{"from": "2026-11-15T00:00:00Z", "to": "2030-01-01T00:00:00Z"}, ist, now, 24); !w.To.Equal(now) {
		t.Fatalf("future to: %+v", w)
	}
	if _, _, err := mcpWindow(map[string]any{"from": "2026-11-15T00:00:00Z", "to": "2026-11-14T00:00:00Z"}, ist, now, 24); err == nil {
		t.Fatal("from after to accepted")
	}
	if _, _, err := mcpWindow(map[string]any{"from": "last tuesday"}, ist, now, 24); err == nil {
		t.Fatal("bad from accepted")
	}
}

func TestMCPListResultFlagsTruncation(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	w := mcpWin{From: time.Unix(0, 0), To: time.Unix(3600, 0), Source: "default"}
	out := mcpListResult(map[string]any{"alerts": []any{1, 2, 3}, "total": float64(10)}, "alerts", "total", 0, 3, &w)
	if out["truncated"] != true || out["returned"] != 3 || out["total"] != int64(10) || out["next_offset"] != 3 || out["window"] == nil {
		t.Fatalf("truncated page: %v", out)
	}
	out = mcpListResult(map[string]any{"alerts": []any{1, 2}, "total": float64(9)}, "alerts", "total", 7, 3, nil)
	if out["truncated"] != false || out["next_offset"] != nil {
		t.Fatalf("last page: %v", out)
	}
	// If the server gives no total: it counts as truncated if the limit was filled.
	out = mcpListResult(map[string]any{"data": []any{1, 2, 3}}, "data", "total_count", 0, 3, nil)
	if out["truncated"] != true || out["total_estimate"] == nil {
		t.Fatalf("unknown total: %v", out)
	}
}

func TestMCPCompactMarksTruncation(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	rows := make([]any, 400)
	for i := range rows {
		rows[i] = map[string]any{"i": i}
	}
	out := mcpCompact(map[string]any{"rows": rows}).(map[string]any)
	if out["truncated"] != true || out["truncated_reason"] == nil {
		t.Fatalf("compacted result not marked: keys %v", out)
	}
	small := mcpCompact(map[string]any{"rows": []any{1}}).(map[string]any)
	if _, ok := small["truncated"]; ok {
		t.Fatal("small result must not be marked")
	}
}

func TestMCPTimeToolsAdvertiseTheWindow(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	a := &Assurance{}
	byName := map[string]mcpTool{}
	for _, tl := range a.mcpTools() {
		byName[tl.Name] = tl
	}
	for _, n := range []string{"ask_activity", "run_report", "security_overview", "security_events", "threat_signals", "list_alerts", "sensitive_data"} {
		s := string(byName[n].Schema)
		for _, p := range []string{`"from"`, `"to"`, `"hours"`, `"maximum":8760`} {
			if !strings.Contains(s, p) {
				t.Errorf("%s schema lacks %s", n, p)
			}
		}
		var js map[string]any
		if err := json.Unmarshal(byName[n].Schema, &js); err != nil {
			t.Errorf("%s schema is not JSON: %v", n, err)
		}
	}
	for _, n := range []string{"run_report", "security_events", "threat_signals", "list_alerts", "sensitive_data"} {
		if !strings.Contains(string(byName[n].Schema), `"offset"`) || !strings.Contains(byName[n].Description, "truncated") {
			t.Errorf("%s must page and explain truncation", n)
		}
	}
	if strings.Contains(string(byName["list_reports"].Schema), `"from"`) || !strings.Contains(byName["list_reports"].Description, "not time-based") {
		t.Error("list_reports is a catalog: no window, documented")
	}
	if strings.Contains(string(byName["investigate_activity"].Schema), `"from"`) || !strings.Contains(byName["investigate_activity"].Description, "window_minutes") {
		t.Error("investigate_activity is bounded around the event and documents it")
	}
}

func TestSignalsAndAskWindowHaveNoAllTime(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	for in, want := range map[int]int{0: 365, 30: 30, 365: 365, 3650: 365} {
		if got := signalLookbackDays(in); got != want {
			t.Errorf("signalLookbackDays(%d) = %d, want %d", in, got, want)
		}
	}
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	q := askTimeFilter(now.AddDate(0, -2, 0), now, "Q", "Q") // sorudaki zaman: son 2 ay
	user := askFilter{Key: "user", Kind: "user"}

	// The window narrows the question's time (intersection).
	p := askPlan{Filters: []askFilter{user, q}}
	if _, err := askApplyWindow(&p, map[string]bool{}, askWindow{From: now.AddDate(0, -1, 0), To: now.AddDate(0, 0, -1)}); err != nil {
		t.Fatal(err)
	}
	tf := p.Filters[len(p.Filters)-1]
	if tf.Key != "time" || !tf.from.Equal(now.AddDate(0, -1, 0)) || !tf.to.Equal(now.AddDate(0, 0, -1)) || len(p.Filters) != 2 {
		t.Fatalf("intersection: %+v", p.Filters)
	}
	// No intersection: error.
	p = askPlan{Filters: []askFilter{user, q}}
	if _, err := askApplyWindow(&p, map[string]bool{}, askWindow{From: now.AddDate(-2, 0, 0), To: now.AddDate(-1, 0, 0)}); err == nil {
		t.Fatal("non-overlapping window accepted")
	}
	// If the question has no time (or it was removed) the window itself; an explicit window older than 1 year as it is.
	p = askPlan{Filters: []askFilter{user, q}}
	ign, err := askApplyWindow(&p, map[string]bool{"time": true}, askWindow{From: now.AddDate(-3, 0, 0), To: now.AddDate(-2, 0, 0)})
	if err != nil || ign["time"] || !p.Filters[1].from.Equal(now.AddDate(-3, 0, 0)) {
		t.Fatalf("window replaces removed time: %v %v %+v", err, ign, p.Filters)
	}
	// The window counts as a time filter: the default 1 year is not added.
	askEnsureWindow(&p, ign, now)
	if len(p.Filters) != 2 || !p.Filters[1].from.Equal(now.AddDate(-3, 0, 0)) {
		t.Fatalf("default year overrode the window: %+v", p.Filters)
	}
}
