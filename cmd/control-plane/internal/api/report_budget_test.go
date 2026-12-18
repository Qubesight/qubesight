// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"time"
)

// F3 (2.0.140 lab round 2): a report statement over its budget answers 504 with the bilingual notice, never a raw 500.
func TestReportBudgetErrorsAreNotRaw500(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want int
	}{
		{"deadline", context.DeadlineExceeded, 504},
		{"wrapped deadline", errors.New("read: context deadline exceeded"), 504},
		{"clickhouse timeout", errors.New("code: 159, message: Timeout exceeded: elapsed 50.1 seconds"), 504},
		{"clickhouse memory", errors.New("code: 241, message: Memory limit (for query) exceeded"), 504},
		{"other", errors.New("code: 62, message: Syntax error"), 500},
	} {
		rec := httptest.NewRecorder()
		writeReportQueryError(rec, context.Background(), c.err, "Hata: ", "Error: ")
		if rec.Code != c.want {
			t.Errorf("%s: status %d, want %d", c.name, rec.Code, c.want)
		}
		var b map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &b)
		if b["error"] == nil || b["error_en"] == nil && c.want == 504 {
			t.Errorf("%s: no bilingual text: %s", c.name, rec.Body.String())
		}
		if c.want == 504 && b["error_code"] != "report_timeout" {
			t.Errorf("%s: error_code %v", c.name, b["error_code"])
		}
	}
}

// The sessions report with an exhausted deadline (real ClickHouse): 504 + notice, for the page and for the count.
func TestSessionsReportOverBudgetAnswers504(t *testing.T) {
	gm, from, to := sessFixture(t)
	for _, count := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
		rec := httptest.NewRecorder()
		req := GuardiumReportExecuteRequest{ReportName: "Tüm Oturumlar (Kaynak ve Süre)", CountOnly: count}
		time.Sleep(2 * time.Millisecond)
		gm.respondSessionsReport(rec, ctx, req, sessWindow, []interface{}{from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05")}, true,
			from.Format("2006-01-02 15:04:05"), to.Format("2006-01-02 15:04:05"), 50, 1, time.Now())
		cancel()
		if rec.Code != 504 {
			t.Errorf("count=%v: status %d, want 504: %s", count, rec.Code, rec.Body.String())
		}
	}
}
