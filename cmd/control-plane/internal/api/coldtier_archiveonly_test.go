// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 2.0.141 lab build 26 (F-26-1/2/3): pure-logic tests (no database, no ClickHouse).

func TestArchiveOnlyDayClassification(t *testing.T) {
	for _, c := range []struct {
		table, arch uint64
		want        bool
	}{
		{0, 6452814, true}, // the month was dropped by the disk guard: archive only
		{0, 0, false},      // nothing in either: not "archive only"
		{10, 100, false},   // the table holds rows: a real comparison
		{100, 100, false},  // equal counts: a real comparison
		{5, 0, false},      // the table holds more than the archive
		{0, 1, true},
	} {
		if got := archiveOnlyDay(c.table, c.arch); got != c.want {
			t.Errorf("archiveOnlyDay(%d, %d) = %v, want %v", c.table, c.arch, got, c.want)
		}
	}
	tr := archiveOnlyReason(6452814)
	if !strings.Contains(tr, "yalnız arşivde") || !strings.Contains(tr, "arşiv 6452814 satır") {
		t.Fatalf("Turkish reason: %q", tr)
	}
	en := tableProofReasonEN(tr)
	if !strings.Contains(en, "only in the archive") || !strings.Contains(en, "archive 6452814 rows") {
		t.Fatalf("English twin missing or generic: %q", en)
	}
	// the real mismatch wording is untouched
	mm := "tablo özeti arşivle tutmuyor (tablo 5 satır, arşiv 9 satır)"
	if got := tableProofReasonEN(mm); got != "the table digest does not match the archive (table 5 rows, archive 9 rows)" {
		t.Fatalf("mismatch wording changed: %q", got)
	}
}

func TestSelectUnprovenLeavesArchiveOnlyDaysOutAndCountsTruly(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	mm := "tablo özeti arşivle tutmuyor (tablo 5 satır, arşiv 9 satır)"
	old0 := "tablo özeti arşivle tutmuyor (tablo 0 satır, arşiv 70 satır)" // written by a build before this change
	archiveOnly := map[string]bool{"20260907": true, "20260908": true, "20260909": true, "20260910": true}
	recs := []unprovenRec{
		{day: "20260907", reason: archiveOnlyReason(70), at: now, tableRows: 0},                 // archive only (new wording)
		{day: "20260908", reason: old0, at: now, tableRows: 0},                                  // archive only (old wording, table 0 rows)
		{day: "20260909", reason: mm, at: now, tableRows: 5},                                    // below the window but the table HOLDS rows that differ: a real mismatch, stays
		{day: "20261201", reason: old0, at: now, tableRows: 0},                                  // table 0 rows but NOT archive-only (inside the hot window): stays listed
		{day: "20260910", reason: "received_at özeti arşivle tutmuyor", at: now, tableRows: 70}, // real mismatch
	}
	got, total := selectUnproven(recs, archiveOnly, 100)
	if total != 3 || len(got) != 3 {
		t.Fatalf("total %d list %d, want 3 and 3: %+v", total, len(got), got)
	}
	if got[0].Day != "2026-09-09" || got[1].Day != "2026-12-01" || got[2].Day != "2026-09-10" {
		t.Fatalf("days/order: %+v", got)
	}
	if got[0].ReasonEN != "the table digest does not match the archive (table 5 rows, archive 9 rows)" {
		t.Fatalf("real mismatch keeps its wording: %q", got[0].ReasonEN)
	}
}

func TestSelectUnprovenCapKeepsTheTrueTotal(t *testing.T) {
	var recs []unprovenRec
	for i := 0; i < 250; i++ {
		d := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format("20060102")
		recs = append(recs, unprovenRec{day: d, reason: "tablo özeti arşivle tutmuyor (tablo 5 satır, arşiv 9 satır)", at: time.Now(), tableRows: 5})
	}
	got, total := selectUnproven(recs, map[string]bool{}, 100)
	if len(got) != 100 || total != 250 {
		t.Fatalf("list %d total %d, want 100 and 250", len(got), total)
	}
	b, _ := json.Marshal(archiveSummary{UnprovenDays: got, UnprovenTotal: total})
	if !strings.Contains(string(b), `"unproven_total":250`) {
		t.Fatalf("the API carries the true count: %s", b)
	}
	// an empty result marshals as an empty list and 0
	got, total = selectUnproven(nil, nil, 100)
	if got == nil || len(got) != 0 || total != 0 {
		t.Fatalf("empty: %v %d", got, total)
	}
}

func TestProofBackoffDelaysAndOutcome(t *testing.T) {
	want := []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 6 * time.Hour, 6 * time.Hour, 6 * time.Hour}
	for i, w := range want {
		if got := proofBackoffDelay(i + 1); got != w {
			t.Errorf("delay after %d failures = %s, want %s", i+1, got, w)
		}
	}
	if proofBackoffDelay(0) != proofBackoffFirst || proofBackoffDelay(500) != proofBackoffMax {
		t.Error("delay bounds")
	}
	day := "20260907-test"
	now := time.Now()
	mem := errors.New("ClickHouse belleği yetmedi: code: 241, message: Query memory limit exceeded: would use 3.95 GiB")
	if w := recordProofOutcome(day, mem, now); w != 15*time.Minute {
		t.Fatalf("first memory failure waits %s", w)
	}
	if !proofBackedOff(day, now.Add(14*time.Minute)) || proofBackedOff(day, now.Add(16*time.Minute)) {
		t.Fatal("backed off for 15 minutes, then free")
	}
	if w := recordProofOutcome(day, mem, now.Add(16*time.Minute)); w != 30*time.Minute {
		t.Fatalf("second failure waits %s", w)
	}
	// a time overrun backs off too; a cheap retryable error (state not suitable) clears and never backs off
	if w := recordProofOutcome(day, context.DeadlineExceeded, now); w != time.Hour {
		t.Fatalf("deadline waits %s", w)
	}
	if w := recordProofOutcome(day, errors.New("the table state is not suitable: replicas differ"), now); w != 0 || proofBackedOff(day, now) {
		t.Fatalf("a retryable error must not back off (waits %s)", w)
	}
	// success clears
	recordProofOutcome(day, mem, now)
	if w := recordProofOutcome(day, nil, now); w != 0 || proofBackedOff(day, now) {
		t.Fatal("success clears the back-off")
	}
}

func TestArchiveBudgetAnswerIs422WithTheArchiveNotice(t *testing.T) {
	mem := errors.New("code: 241, message: Query memory limit exceeded")
	// a request whose statement reads archive files (the cold union replaced the table)
	st := &coldQueryState{sub: "SELECT 1"}
	st.markUsed()
	ctx := context.WithValue(context.Background(), coldQueryKey{}, st)
	rec := httptest.NewRecorder()
	writeReportQueryError(rec, ctx, mem, "Hata: ", "Error: ")
	if rec.Code != 422 {
		t.Fatalf("status %d, want 422: %s", rec.Code, rec.Body.String())
	}
	var b map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	if b["error_code"] != "report_archive_range" || b["status"] != "failed" {
		t.Fatalf("body: %v", b)
	}
	tr, _ := b["error"].(string)
	en, _ := b["error_en"].(string)
	if !strings.Contains(tr, "arşivlenmiş günlere") || !strings.Contains(en, "archived days") || strings.Contains(tr+en, "241") || strings.Contains(strings.ToLower(tr+en), "clickhouse") {
		t.Fatalf("notice must be bilingual, mention archived days and carry no raw ClickHouse text: %q / %q", tr, en)
	}
	// archive files decided by the table-mode decision (no union state yet) count as archive too
	ctx2 := context.WithValue(context.Background(), srcAcctKey{}, &sourceAcct{dec: &tableDecision{archiveFiles: true}})
	rec = httptest.NewRecorder()
	writeReportQueryError(rec, ctx2, context.DeadlineExceeded, "Hata: ", "Error: ")
	if rec.Code != 422 {
		t.Fatalf("deadline with archive files: status %d", rec.Code)
	}
	// no archive in the statement: the 2.0.140 behaviour stays (504, report_timeout); a non-budget error stays 500
	rec = httptest.NewRecorder()
	writeReportQueryError(rec, context.Background(), mem, "Hata: ", "Error: ")
	if rec.Code != 504 {
		t.Fatalf("no archive: status %d, want 504", rec.Code)
	}
	// a table-only union (proven days read from the table) is not an archive read
	tbl := &coldQueryState{sub: "SELECT 1", tableOnly: true}
	tbl.markUsed()
	rec = httptest.NewRecorder()
	writeReportQueryError(rec, context.WithValue(context.Background(), coldQueryKey{}, tbl), mem, "Hata: ", "Error: ")
	if rec.Code != 504 {
		t.Fatalf("table-only union: status %d, want 504", rec.Code)
	}
	rec = httptest.NewRecorder()
	writeReportQueryError(rec, ctx, errors.New("code: 62, message: Syntax error"), "Hata: ", "Error: ")
	if rec.Code != 500 {
		t.Fatalf("other errors: status %d, want 500", rec.Code)
	}
	if l := askBudgetLoc(); l.TR == "" || l.EN == "" || strings.Contains(l.TR+l.EN, "ClickHouse") {
		t.Fatalf("ask notice: %+v", l)
	}
}

// F-26-2 (needs ClickHouse + PostgreSQL: runs on the lab test stack, fails in 0.00 s on a machine without them): after the hot tier dropped the month the proof of each day is recorded as ARCHIVE ONLY
// (table 0 rows, current evaluator version) without reading the archive, and a second proof round writes nothing new (no loop).
func TestTableProofOfDroppedMonthIsRecordedAsArchiveOnly(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	e.proveAll()
	e.exec("ALTER TABLE global_db_activity_logs DROP PARTITION '202608'")
	e.tick()
	for _, d := range e.days {
		if err := e.s.ProveDay(e.ctx, d); err != nil {
			t.Fatalf("ProveDay %s: %v", d, err)
		}
		r, ok := e.proofOf(d)
		if !ok || r.proven || r.rows != 0 || r.ver != unprovenProofVer || !strings.HasPrefix(r.reason, "tabloda bu günün satırı yok; gün yalnız arşivde (tablo 0 satır, arşiv ") {
			t.Fatalf("%s: want an archive-only record, got %+v", d, r)
		}
		if en := tableProofReasonEN(r.reason); !strings.HasPrefix(en, "the table holds no rows of this day; the day is only in the archive") {
			t.Fatalf("%s: English twin: %q", d, en)
		}
	}
	// the record is current: the next sweep finds nothing to queue for these days
	if n := e.s.QueueUnprovenDays(e.ctx); n != 0 {
		t.Fatalf("archive-only days must not be queued again, %d queued", n)
	}
}
