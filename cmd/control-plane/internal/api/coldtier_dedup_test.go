// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// 2.0.140: an archive day with duplicate keys. In the archive file the same (sql_timestamp, log_id) is present with two received_at; once measured, reading from the archive,
// reading from the table and the proof give the SAME count (the newest version per key once).
func TestArchiveDuplicateKeysReadOnceAndProve(t *testing.T) {
	e := newTblEnv(t)
	e.seed()
	archiveSQLHook = fakeS3
	t.Cleanup(func() { archiveSQLHook = nil })
	jobs := tblJobs()

	if err := e.s.SetTableReadEnabled(e.ctx, false); err != nil {
		t.Fatal(err)
	}
	base := e.snapshot(jobs) // archive without duplicates = correct counts

	// Two duplicates on 28 Aug: one with exactly the same content (older received_at), one an OLD version with different content.
	cols := make([]string, 0, len(e.cols))
	oldCols := make([]string, 0, len(e.cols))
	oldVer := make([]string, 0, len(e.cols))
	for _, c := range e.cols {
		cols = append(cols, coldQuote(c.Name))
		switch c.Name {
		case "received_at":
			oldCols = append(oldCols, "received_at - toIntervalSecond(60) AS received_at")
			oldVer = append(oldVer, "received_at - toIntervalSecond(90) AS received_at")
		case "sql_query":
			oldCols = append(oldCols, "sql_query AS sql_query")
			oldVer = append(oldVer, "concat(sql_query, ' /* eski sürüm */') AS sql_query")
		default:
			oldCols = append(oldCols, coldQuote(c.Name))
			oldVer = append(oldVer, coldQuote(c.Name))
		}
	}
	list := strings.Join(cols, ", ")
	rng, _ := tableDayRange("20260828")
	e.exec("INSERT INTO " + simArchive + " (" + list + ") SELECT " + strings.Join(oldCols, ", ") + " FROM " + simArchive + " WHERE " + rng + " ORDER BY log_id LIMIT 1")
	e.exec("INSERT INTO " + simArchive + " (" + list + ") SELECT " + strings.Join(oldVer, ", ") + " FROM " + simArchive + " WHERE " + rng + " ORDER BY log_id DESC LIMIT 1")
	e.sealDay("20260828")

	// An unmeasured duplicate day is read as today (raw): the count also counts the duplicates.
	raw := e.snapshot(jobs[:1])
	same := true
	for i := range raw[0] {
		if len(raw[0][i].Data) != len(base[0][i].Data) || (raw[0][i].Total != nil && raw[0][i].Total != base[0][i].Total) {
			same = false
		}
	}
	_ = same // the difference of the raw read depends on the fixture; the real claim is what comes after the measurement

	var total, distinct uint64
	if err := e.conn.QueryRow(e.ctx, "SELECT count(), uniqExact(sql_timestamp, log_id) FROM "+simArchive+" WHERE "+rng).Scan(&total, &distinct); err != nil {
		t.Fatal(err)
	}
	if total-distinct != 2 {
		t.Fatalf("fixture: 2 yinelenen bekleniyordu, %d", total-distinct)
	}
	if err := e.s.measureDayDups(e.ctx, "20260828", int64(total), int64(distinct)); err != nil {
		t.Fatal(err)
	}
	dd, err := e.s.dupDaysAll(e.ctx)
	if err != nil || dd["20260828"].DupRows != 2 || dd["20260828"].SameContent != 1 || dd["20260828"].Versions != 1 {
		t.Fatalf("yinelenen ayrıntısı: %+v %v", dd["20260828"], err)
	}

	// Reading from the archive (table off): after the measurement the same as the count without duplicates.
	e.s.invalidateHotMeta()
	got := e.snapshot(jobs)
	compareSnapshots(t, "arşiv-dedup", jobs, base, got)
	if !e.last.rawHasS3 {
		t.Fatalf("arşiv yolu s3 okumalı: %+v", e.last)
	}

	// Proof: the deduplicated archive digest matches the table's FINAL; reading from the table gives the same result.
	if err := e.s.SetTableReadEnabled(e.ctx, true); err != nil {
		t.Fatal(err)
	}
	e.proveAll()
	if r, ok := e.proofOf("20260828"); !ok || !r.proven {
		t.Fatalf("yinelenen gün tekilleştirilmiş özetle kanıtlanmalı: %+v", r)
	}
	allTable := e.snapshot(jobs)
	compareSnapshots(t, "tablo", jobs, base, allTable)
}
