// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The PostgreSQL carrier of the marks (needs the test PostgreSQL; the decisions themselves are proven without it in offset_marks_test.go): marks are written with
// GREATEST, a reset overwrites, another cluster's mark is not read, the partition lock serialises two sessions and a busy lock is reported, not waited out forever.
func TestPGOffsetMarksCarrier(t *testing.T) {
	pg := testutil.Postgres(t)
	prev := configDB.Load()
	SetConfigDB(func() *sql.DB { return pg })
	t.Cleanup(func() { configDB.Store(prev) })
	ctx := context.Background()
	st := newPGOffsetMarks(nil, nil)
	k0, k1 := partKey{"raw", 0}, partKey{"raw", 1}

	s, err := st.Begin(ctx, "rp-A", []partKey{k0, k1})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Marks()) != 0 {
		t.Fatalf("marks = %v, want none", s.Marks())
	}
	if err := s.Advance(ctx, []markAdvance{{Key: k0, To: 100, TS: 1000}, {Key: k1, To: 50, TS: 500}}); err != nil {
		t.Fatal(err)
	}

	s, err = st.Begin(ctx, "rp-A", []partKey{k0, k1})
	if err != nil {
		t.Fatal(err)
	}
	if m := s.Marks(); m[k0] != (markVal{100, 1000}) || m[k1] != (markVal{50, 500}) {
		t.Fatalf("marks = %v", m)
	}
	// a lower offset does not lower the mark (GREATEST, per column: offset 100 stays, the time rises to 2000); a reset overwrites both
	if err := s.Advance(ctx, []markAdvance{{Key: k0, To: 90, TS: 2000}, {Key: k1, To: 7, TS: 9, Reset: true}}); err != nil {
		t.Fatal(err)
	}
	s, _ = st.Begin(ctx, "rp-A", []partKey{k0, k1})
	if m := s.Marks(); m[k0] != (markVal{100, 2000}) || m[k1] != (markVal{7, 9}) {
		t.Fatalf("after GREATEST / reset: %v", m)
	}
	s.Release()

	// another cluster does not see them
	s, _ = st.Begin(ctx, "rp-B", []partKey{k0})
	if len(s.Marks()) != 0 {
		t.Fatalf("another cluster read %v", s.Marks())
	}
	s.Release()

	// the lock: a second session on the same partition cannot start while the first holds it
	first, err := st.Begin(ctx, "rp-A", []partKey{k0})
	if err != nil {
		t.Fatal(err)
	}
	oldWait := marksLockWait
	marksLockWait = "300ms"
	defer func() { marksLockWait = oldWait }()
	if _, err := st.Begin(ctx, "rp-A", []partKey{k0}); !errors.Is(err, errMarkLockBusy) {
		t.Fatalf("second Begin = %v, want errMarkLockBusy", err)
	}
	first.Release()
	s, err = st.Begin(ctx, "rp-A", []partKey{k0})
	if err != nil {
		t.Fatalf("after the release: %v", err)
	}
	s.Release()
}
