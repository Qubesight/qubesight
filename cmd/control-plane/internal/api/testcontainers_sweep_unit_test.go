// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
	"time"
)

// The stale sweep only removes `qs140w-*` containers older than the age limit and understands docker's CreatedAt layout (incl. the "+03" zone form).
func TestStaleTestContainerSweepPicksOnlyOldQs140wNames(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	listing := "qs140w-src-aaaa\t2026-12-10 08:00:00 +0000 UTC\n" + // 4 h old: stale
		"qs140w-dst-aaaa\t2026-12-10 14:00:00 +0300 +03\n" + // 11:00 UTC, 1 h old: stale
		"qs140w-src-bbbb\t2026-12-10 11:30:00 +0000 UTC\n" + // 30 min: kept
		"qs140v2-pg\t2026-12-01 08:00:00 +0000 UTC\n" + // not ours by prefix: kept
		"qs140w-src-cccc\tnot a date\n" + // unreadable: kept
		"qs140w-src-dddd\t2026-12-10 11:59:00 +0000 UTC\t4242\n" + // young but its owner process is gone: removed at once
		"qs140w-src-eeee\t2026-12-09 01:00:00 +0000 UTC\t4343\n" // old but its owner process still runs: kept
	alive := func(pid int) bool { return pid == 4343 }
	got := staleContainerNames(listing, now, time.Hour, alive)
	if len(got) != 3 || got[0] != "qs140w-src-aaaa" || got[1] != "qs140w-dst-aaaa" || got[2] != "qs140w-src-dddd" {
		t.Fatalf("stale names: %v", got)
	}
}
