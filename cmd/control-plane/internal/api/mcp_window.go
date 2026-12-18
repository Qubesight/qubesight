// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/db"
)

// Common time filter of the MCP read tools (2.0.98). The rule is the same as the UI:
//   - from / to: RFC 3339 or YYYY-MM-DD[THH:MM[:SS]]; if no time zone is written it is interpreted in the display time zone in Settings.
//     A "to" given as a date only covers that day (until 00:00 of the next day). An explicit start-end may be longer than 1 year.
//   - hours: a relative window back from now (or from the given "to"); at most db.MaxWindowHours (1 year), anything more is reduced to 1 year.
//   - If none is given, the tool's current default window; there is no "all time".

// mcpWin: the effective window the tool ran in. It returns to the model in the "window" field.
type mcpWin struct {
	From, To time.Time
	// Source: explicit (from was given) | relative (hours was given) | default (the tool's default).
	Source string
	// Clamped: the requested relative window was longer than 1 year and was reduced to 1 year.
	Clamped bool
}

func (w mcpWin) info() map[string]any {
	out := map[string]any{"from": w.From.UTC().Format(time.RFC3339), "to": w.To.UTC().Format(time.RFC3339), "source": w.Source}
	if w.Clamped {
		out["clamped_to_max_hours"] = db.MaxWindowHours
	}
	return out
}

// mcpLoc: the display time zone (Settings); the default zone if it cannot be read.
func (c *mcpCall) loc(ctx context.Context) *time.Location {
	zone := ""
	if c != nil && c.a != nil && c.a.GM != nil {
		zone, _ = c.a.GM.displayTimeZone(ctx)
	}
	if zone == "" {
		zone = defaultDisplayTimeZone
	}
	if l, err := time.LoadLocation(zone); err == nil {
		return l
	}
	return time.UTC
}

// mcpParseTime: RFC 3339 (with zone) or a date/time without a zone (in loc). dateOnly: only YYYY-MM-DD was given.
func mcpParseTime(s string, loc *time.Location) (t time.Time, dateOnly bool, err error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), false, nil
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.UTC(), layout == "2006-01-02", nil
		}
	}
	return time.Time{}, false, fmt.Errorf("invalid time %q: use RFC 3339 (2026-11-01T00:00:00Z) or YYYY-MM-DD", s)
}

// mcpWindow converts the tool's from/to/hours arguments to the effective window. defHours: the tool's default window (hours); if 0, when there is no argument
// there is no window either (ok=false: the tool applies no time filter; only catalog-like tools).
func mcpWindow(args map[string]any, loc *time.Location, now time.Time, defHours int) (w mcpWin, ok bool, err error) {
	now = now.UTC()
	fromS, toS := argStr(args, "from"), argStr(args, "to")
	_, hasHours := args["hours"]
	var to time.Time
	if toS != "" {
		t, dateOnly, e := mcpParseTime(toS, loc)
		if e != nil {
			return w, false, &mcpToolError{msg: "to: " + e.Error()}
		}
		if dateOnly {
			t = t.Add(24 * time.Hour) // an end given as a day covers that day
		}
		to = t
	}
	if to.IsZero() || to.After(now) {
		to = now
	}
	if fromS != "" {
		f, _, e := mcpParseTime(fromS, loc)
		if e != nil {
			return w, false, &mcpToolError{msg: "from: " + e.Error()}
		}
		if !to.After(f) {
			return w, false, &mcpToolError{msg: "from must be before to"}
		}
		return mcpWin{From: f, To: to, Source: "explicit"}, true, nil
	}
	hours, src := defHours, "default"
	if hasHours {
		hours, src = argInt(args, "hours", defHours, 1, 1<<30), "relative"
	}
	if hours <= 0 {
		if toS == "" {
			return w, false, nil
		}
		hours, src = db.MaxWindowHours, "relative"
	}
	w = mcpWin{Source: src}
	if hours > db.MaxWindowHours {
		hours, w.Clamped = db.MaxWindowHours, true
	}
	w.From, w.To = to.Add(-time.Duration(hours)*time.Hour), to
	return w, true, nil
}

// mcpRangeQuery writes the window into the from/to query of the dashboards/signals (always open-ended: it is not caught by the server's list of ready windows,
// e.g. hours=48 no longer falls to 24).
func mcpRangeQuery(q map[string][]string, w mcpWin) {
	q["from"] = []string{w.From.UTC().Format(time.RFC3339)}
	q["to"] = []string{w.To.UTC().Format(time.RFC3339)}
}

// mcpListResult adds the honesty fields to the result of a tool that returns a list: total, returned, truncated, next_offset and the effective window.
// listKey: the key of the rows; totalKey: the server's total field (if absent returned is used and truncated is true only if the limit was filled).
func mcpListResult(out map[string]any, listKey, totalKey string, offset, limit int, w *mcpWin) map[string]any {
	if out == nil {
		out = map[string]any{}
	}
	returned := 0
	if l, ok := out[listKey].([]any); ok {
		returned = len(l)
	}
	total, known := mcpNum(out[totalKey])
	truncated := false
	if known {
		truncated = int64(offset+returned) < total
		out["total"] = total
	} else {
		truncated = limit > 0 && returned >= limit
		out["total_estimate"] = fmt.Sprintf("at least %d", offset+returned)
	}
	out["returned"] = returned
	out["offset"] = offset
	out["truncated"] = truncated
	if truncated {
		out["next_offset"] = offset + returned
		out["note"] = "Result is incomplete: narrow the window (from/to/hours) or filters, or call again with offset=next_offset."
	}
	if w != nil {
		out["window"] = w.info()
	}
	return out
}

func mcpNum(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), true
	case int:
		return int64(x), true
	case int64:
		return x, true
	case uint64:
		return int64(x), true
	}
	return 0, false
}

// mcpWindowProps: common schema fields of time-based tools. def: the description of the tool's default window.
func mcpWindowProps(def string) string {
	return `"from":{"type":"string","description":"Window start: RFC 3339 (2026-11-01T00:00:00Z) or YYYY-MM-DD; without an offset it is read in QubeSight's display time zone. May be older than 1 year."},` +
		`"to":{"type":"string","description":"Window end (same formats; a date alone includes that day). Default now."},` +
		`"hours":{"type":"integer","minimum":1,"maximum":8760,"description":"Relative window: this many hours back from to/now (at most 8760 = 1 year; for older data give from/to). Ignored when from is set. Default: ` + def + `."}`
}

// mcpPageProps: common fields of paged tools.
const mcpPageProps = `"offset":{"type":"integer","minimum":0,"description":"Skip this many rows (paging). When a result says truncated=true, call again with offset=next_offset."}`

// mcpTruncationHint: the common sentence of the tool descriptions.
const mcpTruncationHint = " The result reports total, returned, truncated and the effective window (from, to); when truncated is true the list is incomplete — narrow the window or filters, or page with offset=next_offset."
