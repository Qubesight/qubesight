// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Progressive search: when the first page of a time-ordered report was searched over the whole range with a single query, with a selective filter (few matches,
// long range) the page returned only after the whole range had been scanned; the user saw "Loading data" for 20-60 s. In progressive mode the
// range is searched from the newest backwards (in ascending order from the oldest forwards) with windows that double in size (1 day, 1, 2, 4 ... days, at most 1 year):
// when the page is full it returns immediately; if about 8 s pass before it fills, the rows found so far return as "partial" and the UI continues the search with the remaining range
// (scan_resume) and appends the rows to the page. The windows are adjacent with a millisecond boundary: no row is missed, none comes twice.
// The total count is separate (count_only); if the whole range was scanned and the page did not fill, the count is exact.

var (
	progressiveBudget  = 8 * time.Second  // if rows were found, an intermediate result returns after this time
	progressiveMaxWait = 25 * time.Second // even if there are no rows, progress is reported after this time
)

// The window size equals the distance scanned (at least 1 day, at most 1 year): each window is twice the previous one. The same rule applies on a resume request (the distance
// scanned is measured from the original boundary); no state needs to be carried.
const (
	progressiveMinSpan = 24 * time.Hour
	progressiveMaxSpan = 365 * 24 * time.Hour
)

const reportTimeMs = "2006-01-02 15:04:05.000"

// progressiveEligible: progressive mode only on the first page, in a time-ordered row list (not count mode and not a count request).
// summary: the report is a summary report (User Activity Summary, Session Summary ...). A summary report cannot be split into slices: each slice does its own grouping,
// when rows are appended one after another the same user/session becomes a separate row in each slice (2.0.74 lab: ERP three times in the User Activity Summary).
func progressiveEligible(req GuardiumReportExecuteRequest, reportParams map[string]interface{}, indexFrom int, summary bool) bool {
	if !req.Progressive || summary || indexFrom > 1 || req.CountOnly || strings.TrimSpace(req.GroupBy) != "" {
		return false
	}
	if g, _ := reportParams["group_by"].(string); strings.TrimSpace(g) != "" {
		return false
	}
	sortReq := strings.TrimSpace(req.SortColumn)
	if sortReq == "" {
		if sv, ok := reportParams["sort_column"].(string); ok {
			sortReq = strings.TrimSpace(sv)
		}
	}
	return sortReq == "" || resolveReportSortColumn(sortReq) == "sql_timestamp"
}

// progressiveAsc: whether the order is ascending (the sort direction in the request or in the saved report).
func progressiveAsc(req GuardiumReportExecuteRequest, reportParams map[string]interface{}) bool {
	if o := strings.TrimSpace(req.SortOrder); o != "" {
		return strings.EqualFold(o, "ASC")
	}
	o, _ := reportParams["sort_order"].(string)
	return strings.EqualFold(strings.TrimSpace(o), "ASC")
}

// bufferedResponse writes the sub-search's response to memory.
type bufferedResponse struct {
	header http.Header
	code   int
	buf    bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.buf.Write(p) }
func (b *bufferedResponse) WriteHeader(code int)        { b.code = code }

// executeQubesightProgressive: the first page in progressive mode (the description above). The usual path if the range cannot be read.
// anchorStr: the boundary where the search originally started (the original end in descending order, the original start in ascending); the window size is measured from it.
func (gm *GuardiumManager) executeQubesightProgressive(w http.ResponseWriter, r *http.Request, req GuardiumReportExecuteRequest, fromStr, toStr, anchorStr string,
	reportParams map[string]interface{}, fetchSize int) {
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil || !to.After(from) {
		gm.executeQubesightReport(w, r, req, fromStr, toStr, reportParams, fetchSize, 1)
		return
	}
	asc := progressiveAsc(req, reportParams)
	anchor, err := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(anchorStr))
	if err != nil {
		anchor = to
		if asc {
			anchor = from
		}
	}
	start := time.Now()
	var rows []interface{}
	var cols interface{}
	var last map[string]interface{}
	lo, hi := from, to // unscanned range
	partial, hasMore := false, false
	for {
		need := fetchSize + 1 - len(rows) // one more: is there a next page
		scanned := anchor.Sub(hi)
		if asc {
			scanned = lo.Sub(anchor)
		}
		span := min(max(scanned, progressiveMinSpan), progressiveMaxSpan)
		wLo, wHi := lo, hi
		if asc {
			if x := lo.Add(span); x.Before(hi) {
				wHi = x
			}
		} else if x := hi.Add(-span); x.After(lo) {
			wLo = x
		}
		sub := &bufferedResponse{header: http.Header{}, code: http.StatusOK}
		gm.executeQubesightReport(sub, r, req, wLo.Format(reportTimeMs), wHi.Format(reportTimeMs), reportParams, need, 1)
		var resp map[string]interface{}
		if sub.code != http.StatusOK || json.Unmarshal(sub.buf.Bytes(), &resp) != nil {
			w.WriteHeader(sub.code)
			_, _ = w.Write(sub.buf.Bytes())
			return
		}
		last = resp
		if d, ok := resp["data"].([]interface{}); ok {
			rows = append(rows, d...)
		}
		if c, ok := resp["columns"].([]interface{}); ok && len(c) > 0 && cols == nil {
			cols = c
		}
		if hm, _ := resp["has_more"].(bool); hm || len(rows) > fetchSize {
			hasMore = true
			if len(rows) > fetchSize {
				rows = rows[:fetchSize]
			}
			break
		}
		// The scanned window is subtracted; the boundary shifts 1 ms further (ends inclusive, rows are millisecond).
		if asc {
			lo = wHi.Add(time.Millisecond)
		} else {
			hi = wLo.Add(-time.Millisecond)
		}
		if !hi.After(lo) && !hi.Equal(lo) {
			break // the whole range was scanned
		}
		if el := time.Since(start); el >= progressiveBudget && (len(rows) > 0 || el >= progressiveMaxWait) {
			partial = true
			break
		}
		if r.Context().Err() != nil {
			return // the client gave up
		}
	}
	if rows == nil {
		rows = []interface{}{}
	}
	if cols == nil {
		cols = last["columns"]
	}
	out := last
	out["data"], out["columns"], out["has_more"] = rows, cols, hasMore
	out["duration_ms"] = time.Since(start).Milliseconds()
	out["total_count"], out["total_count_exact"] = len(rows), !partial && !hasMore
	out["index_from"], out["fetch_size"] = 1, fetchSize
	if partial {
		resume, scanned := hi, hi
		if asc {
			resume, scanned = lo, lo
		}
		out["partial"] = true
		out["scan_resume"] = resume.Format(reportTimeMs)
		out["scanned_to"] = scanned.UTC().Format(time.RFC3339)
		out["total_count_exact"] = false
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		writeJSONErrorLoc(w, http.StatusInternalServerError, L(fmt.Sprintf("yanıt yazılamadı: %v", err), fmt.Sprintf("the response could not be written: %v", err)))
	}
}
