// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"reflect"
	"testing"
	"time"
)

func chTestFolders(names ...string) map[string]*chFolder {
	out := map[string]*chFolder{}
	for _, n := range names {
		f := &chFolder{name: n, complete: true}
		if len(n) > 15+len(chIncMark) && n[15:15+len(chIncMark)] == chIncMark {
			f.base = n[15+len(chIncMark):]
		}
		out[n] = f
	}
	return out
}

// A differential backup depends only on a completed, recent enough FULL backup; never on a differential backup or an incomplete backup.
func TestCHDiffBaseChoosesNewestCompleteFullWithinWindow(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	f := chTestFolders("20261015-020000", "20261018-020000", "20261019-020000-inc-20261018-020000")
	if got := chDiffBase(f, now, 7); got != "20261018-020000" {
		t.Fatalf("en yeni tam yedek beklenir: %q", got)
	}
	f["20261020-020000"] = &chFolder{name: "20261020-020000", complete: false} // incomplete
	if got := chDiffBase(f, now, 7); got != "20261018-020000" {
		t.Fatalf("yarım yedek taban olamaz: %q", got)
	}
	if got := chDiffBase(f, now, 2); got != "" {
		t.Fatalf("tam yedek aralığı dolunca yeni tam yedek alınmalı: %q", got)
	}
	if got := chDiffBase(chTestFolders("20261019-020000-inc-20261018-020000"), now, 7); got != "" {
		t.Fatalf("tam yedek yokken fark yedeği alınamaz: %q", got)
	}
}

// Retention does not split a chain: differential backups whose full backup is kept stay, a differential backup whose base was deleted or never existed is deleted; the backup
// just taken and its base always stay. When incremental mode is off (full backups only) the old "last N backups" behaviour is the same.
func TestCHRetentionKeepsWholeChains(t *testing.T) {
	f := chTestFolders(
		"20261001-020000", "20261002-020000-inc-20261001-020000",
		"20261008-020000", "20261009-020000-inc-20261008-020000", "20261010-020000-inc-20261008-020000",
		"20261015-020000", "20261016-020000-inc-20261015-020000",
		"20261012-020000-inc-20260901-000000", // no base
	)
	got := chRetentionDelete(f, 2, "20261016-020000-inc-20261015-020000", time.Time{})
	want := []string{"20261001-020000", "20261002-020000-inc-20261001-020000", "20261012-020000-inc-20260901-000000"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("silinecekler:\n got %v\nwant %v", got, want)
	}
	// Even if retention is 1, the chain (base) of the differential backup just taken is kept.
	got = chRetentionDelete(chTestFolders("20261008-020000", "20261015-020000", "20261009-020000-inc-20261008-020000"), 1, "20261009-020000-inc-20261008-020000", time.Time{})
	if !reflect.DeepEqual(got, []string(nil)) {
		t.Fatalf("az önce alınan yedeğin zinciri silinmemeli: %v", got)
	}
	// Full backups only: the last N stay.
	got = chRetentionDelete(chTestFolders("20261001-020000", "20261002-020000", "20261003-020000"), 2, "20261003-020000", time.Time{})
	if !reflect.DeepEqual(got, []string{"20261001-020000"}) {
		t.Fatalf("tam yedeklerde son 2 kalmalı: %v", got)
	}
}

// The day limit is applied too (the "last N backups / M days" on screen): if the chain's NEWEST member is older than the limit the chain is deleted; an old full backup
// that has a differential backup inside the limit stays (the chain is not split); the chain of the backup just taken always stays.
func TestCHRetentionAppliesDays(t *testing.T) {
	f := chTestFolders(
		"20260801-020000", "20260802-020000-inc-20260801-020000", // all older than the limit
		"20260915-020000", "20261001-020000-inc-20260915-020000", // the full backup is old, the last differential backup is inside the limit
		"20261015-020000", "20261016-020000-inc-20261015-020000",
	)
	cutoff := time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)
	got := chRetentionDelete(f, 14, "20261016-020000-inc-20261015-020000", cutoff)
	want := []string{"20260801-020000", "20260802-020000-inc-20260801-020000"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("silinecekler:\n got %v\nwant %v", got, want)
	}
	// Even if all chains are older than the limit the chain of the backup just taken stays.
	got = chRetentionDelete(chTestFolders("20260801-020000", "20260802-020000-inc-20260801-020000"), 14, "20260802-020000-inc-20260801-020000", cutoff)
	if !reflect.DeepEqual(got, []string(nil)) {
		t.Fatalf("son yedeğin zinciri silinmemeli: %v", got)
	}
}
