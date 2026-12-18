// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package updater

import (
	"os"
	"testing"
)

// If the installed release record (release.json) cannot be read, the backup step stops: previously a read error was treated as an empty record and written to the snapshot, and
// on rollback the snapshot with an empty release deleted the valid record. The record is left untouched.
func TestBackupStopsWhenTheReleaseRecordCannotBeRead(t *testing.T) {
	h := newHarness(t)
	rec := h.stage(h.buildPatch(patchOpts{}))
	corrupt := []byte("{bozuk")
	if err := os.WriteFile(h.store.releaseFile(), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	run := h.waitRun(h.start(rec).ID)
	if run.ErrorStep != "backup" {
		t.Fatalf("yedek adımında durmalı: state=%s step=%s err=%s", run.State, run.ErrorStep, run.Error)
	}
	if got, err := os.ReadFile(h.store.releaseFile()); err != nil || string(got) != string(corrupt) {
		t.Fatalf("sürüm kaydı silinmemeli/değişmemeli: %q %v", got, err)
	}
	for _, svc := range []string{"control-plane", "worker", "ui"} {
		if got := h.d.imageOf(svc); len(got) != 1 || got[0] != h.old[svc] {
			t.Fatalf("%s değişmemeli: %v", svc, got)
		}
	}
}
