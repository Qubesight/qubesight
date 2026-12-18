// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"strings"
	"testing"
)

// A step that only records a generation the node already runs restarts nothing: it asks for none of the service's confirmations and its row says what it does
// (2.0.141 lab cluster, defect F13: the preview demanded clickhouse:downtime and clickhouse:no_rollback for a record-only plan).
func TestRecordOnlyStepNeedsNoConfirmations(t *testing.T) {
	real := State{ID: SvcClickHouse, Present: true, Known: true, Running: "26.8", Target: "26.8", Behind: true}
	rec := real
	rec.RecordOnly = true

	ovReal := BuildOverview("cluster", []State{real})
	if got := ovReal.Rows[0].Confirm; len(got) != 2 {
		t.Fatalf("a real ClickHouse update lost its confirmations: %v", got)
	}
	if miss := MissingConfirmFor(ovReal, ovReal.Order, nil); len(miss) != 2 {
		t.Fatalf("a real update must still need both confirmations: %v", miss)
	}

	ov := BuildOverview("cluster", []State{rec})
	r := ov.Rows[0]
	if !r.Runnable || !r.RecordOnly || r.State != "behind" {
		t.Fatalf("the record-only row is not runnable as such: %+v", r)
	}
	if len(r.Confirm) != 0 || len(ov.Confirm) != 0 {
		t.Fatalf("a record-only step asks for confirmations: row %v, overview %v", r.Confirm, ov.Confirm)
	}
	if miss := MissingConfirmFor(ov, ov.Order, nil); len(miss) != 0 {
		t.Fatalf("the start would still refuse for: %v", miss)
	}
	// the text says plainly that nothing is restarted (Turkish and English), not the downtime of the real update
	chDef, _ := DefOf(SvcClickHouse)
	for lang, txt := range map[string]string{"tr": r.DownTR, "en": r.DownEN} {
		if txt == "" || txt == chDef.Cost.Down.TR || txt == chDef.Cost.Down.EN {
			t.Errorf("%s: no record-only text: %q", lang, txt)
		}
	}
	if !strings.Contains(r.DownEN, "Nothing is restarted") || !strings.Contains(r.DownTR, "yeniden başlatılmaz") {
		t.Errorf("the row does not say that nothing is restarted: %q / %q", r.DownEN, r.DownTR)
	}
	if r.DownEN == ovReal.Rows[0].DownEN || r.Reversible != ReversalYes {
		t.Errorf("the row still carries the cost of the real update: %q (%s)", r.DownEN, r.Reversible)
	}
	if ov.Hash == ovReal.Hash {
		t.Error("the hash of the preview does not tell a record-only step from a real update")
	}
	// the standing-notice, run and selection are those of any other behind row
	if order, refused := Select(ov, nil); len(order) != 1 || len(refused) != 0 {
		t.Errorf("select: %v %v", order, refused)
	}
}
