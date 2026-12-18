// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/qubesight/control-plane/internal/chmem"
)

// Archive-only days and proof back-off (2.0.141 lab build 26, F-26-2 / F-26-3).
//
// When the hot tier drops a month (retention, or the disk guard at the disk threshold) the days of that month live only in the archive, sealed and verified. That is a normal state, not
// a defect: there is nothing to prove against and the report reads such a day from the archive anyway. Two rules follow:
//  1. ProveDay looks at the table side first; a day with no table rows is recorded as "archive only" (an unproven record with table_rows 0 and the reason below) and the archive is not read.
//  2. A proof that fails on ClickHouse memory/time writes no record (a half-proven day must not be recorded). Without a record the watcher queued it again every round, forever; such a failure
//     now backs the day off (15 min, doubling up to 6 h) in memory. A restart forgets it, a success clears it.

// archiveOnlyDay: the table has no row of the day while the archive has rows for it.
func archiveOnlyDay(tableRows, archiveRows uint64) bool { return tableRows == 0 && archiveRows > 0 }

// archiveOnlyReason: the recorded reason of an archive-only day (Turkish; the English twin is in coldtier_i18n.go).
func archiveOnlyReason(archiveRows uint64) string {
	return fmt.Sprintf("tabloda bu günün satırı yok; gün yalnız arşivde (tablo 0 satır, arşiv %d satır)", archiveRows)
}

// isArchiveOnlyRecord: a stored unproven record of a day whose table rows are gone. Records written by builds before this change carry the "digest does not match" reason with table_rows 0; both
// kinds are archive-only candidates (the summary still checks that the day is below the hot window before it leaves the list).
func isArchiveOnlyRecord(proven bool, tableRows int64) bool { return !proven && tableRows == 0 }

const (
	proofBackoffFirst = 15 * time.Minute
	proofBackoffMax   = 6 * time.Hour
)

type proofBackoffEntry struct {
	fails int
	until time.Time
}

var proofBackoff = struct {
	sync.Mutex
	m map[string]proofBackoffEntry
}{m: map[string]proofBackoffEntry{}}

// proofBackoffDelay: the wait after the n-th consecutive failure (n >= 1): 15 min, 30 min, 1 h, 2 h, 4 h, then 6 h.
func proofBackoffDelay(fails int) time.Duration {
	if fails < 1 {
		fails = 1
	}
	d := proofBackoffFirst
	for i := 1; i < fails && d < proofBackoffMax; i++ {
		d *= 2
	}
	if d > proofBackoffMax {
		d = proofBackoffMax
	}
	return d
}

// proofFailureBacksOff: only a ClickHouse memory/time overrun backs a day off; the other errors (table state not suitable, changed while proving, archive unreachable) are cheap and are meant to be retried.
func proofFailureBacksOff(err error) bool {
	return err != nil && (chmem.IsMemoryErr(err) || errors.Is(err, context.DeadlineExceeded))
}

// recordProofOutcome: called after a proof attempt. A success (or a recorded result) clears the day; a memory/time failure sets the next allowed attempt and returns the wait (0: no back-off).
func recordProofOutcome(day string, err error, now time.Time) time.Duration {
	proofBackoff.Lock()
	defer proofBackoff.Unlock()
	if !proofFailureBacksOff(err) {
		delete(proofBackoff.m, day)
		return 0
	}
	e := proofBackoff.m[day]
	e.fails++
	wait := proofBackoffDelay(e.fails)
	e.until = now.Add(wait)
	proofBackoff.m[day] = e
	return wait
}

// proofBackedOff: the day failed on memory/time recently and may not be queued yet.
func proofBackedOff(day string, now time.Time) bool {
	proofBackoff.Lock()
	defer proofBackoff.Unlock()
	e, ok := proofBackoff.m[day]
	return ok && now.Before(e.until)
}
