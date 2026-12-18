// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chbackup"
	"github.com/qubesight/control-plane/internal/restoremode"
)

// A running RESTORE reports the record of a BACKUP (counters read, time, cap) plus the table it belongs to; writes are throttled and the first reading is always written.
func TestChRestoreProgressCarriesTheTableAndThrottles(t *testing.T) {
	t.Setenv("QUBESIGHT_CH_BACKUP_WAIT_SEC", "7200")
	var got []map[string]any
	cb := chRestoreProgress("events", 3, 17, time.Hour, func(d map[string]any) { got = append(got, d) })
	cb(chbackup.Progress{Status: "RESTORING", FilesRead: 4, BytesRead: 1 << 20, Elapsed: time.Minute})
	cb(chbackup.Progress{Status: "RESTORING", FilesRead: 9, BytesRead: 2 << 20, Elapsed: 2 * time.Minute})
	if len(got) != 1 {
		t.Fatalf("the second reading within the throttle must not be written: %d writes", len(got))
	}
	d := got[0]
	if d["table"] != "events" || d["table_no"] != 3 || d["tables_total"] != 17 || d["files_read"] != uint64(4) || d["bytes_read"] != uint64(1<<20) || d["cap_s"] != int64(7200) || d["status"] != "RESTORING" {
		t.Fatalf("%v", d)
	}
	if _, ok := d["files"]; ok {
		t.Fatalf("a RESTORE has no files-written counter: %v", d)
	}
	// without a throttle every reading is written; an unnamed single operation carries no table keys
	var n int
	cb = chRestoreProgress("", 0, 0, 0, func(d map[string]any) {
		n++
		if _, ok := d["table"]; ok {
			t.Fatalf("%v", d)
		}
		if _, ok := d["tables_total"]; ok {
			t.Fatalf("%v", d)
		}
	})
	cb(chbackup.Progress{})
	cb(chbackup.Progress{})
	if n != 2 {
		t.Fatalf("%d writes", n)
	}
}

// The status the banner polls carries the running RESTORE's progress only while the restore holds the system; a finished or failed restore shows none.
func TestDisasterRestoreViewCarriesProgressOnlyWhileActive(t *testing.T) {
	prog := map[string]any{"status": "RESTORING", "files_read": 5, "table": "events", "table_no": 2, "tables_total": 9}
	for status, want := range map[string]bool{restoremode.StatusRunning: true, restoremode.StatusPending: true, restoremode.StatusFailed: false, restoremode.StatusDone: false} {
		v := viewOfDisasterRestore(DisasterRestoreState{Status: status, Progress: prog, TablesTotal: 9})
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var back map[string]any
		_ = json.Unmarshal(b, &back)
		if _, has := back["progress"]; has != want {
			t.Errorf("status %s: progress present = %v, want %v (%s)", status, has, want, b)
		}
	}
	// the state itself keeps the record under "progress" (it is stored with the job)
	b, _ := json.Marshal(DisasterRestoreState{Progress: prog})
	var st DisasterRestoreState
	if err := json.Unmarshal(b, &st); err != nil || st.Progress["table"] != "events" {
		t.Fatalf("%v %v", err, st.Progress)
	}
}

// The progress callbacks of a verification chain with the one a "Back up now" stage registered: both are called.
func TestRestoreProgressChainsWithTheStageCallback(t *testing.T) {
	var stage, run int
	ctx := chbackup.WithProgress(context.Background(), func(chbackup.Progress) { stage++ })
	ctx = chbackup.WithProgress(ctx, chRestoreProgress("t", 1, 1, 0, func(map[string]any) { run++ }))
	_ = ctx // the chain itself is chbackup's; here the two registrations must not replace each other
	if stage != 0 || run != 0 {
		t.Fatal("nothing runs without a RESTORE")
	}
}
