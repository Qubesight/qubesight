// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

func TestSignatureOrdinal(t *testing.T) {
	base := GuardiumSignature{SessionID: "s1", Time: "2026-09-07 15:52:43", FullSQL: "SELECT random()", RequestType: "DB_SQL"}
	h0, id0 := computeGuardiumLogSignature(base)

	// A zero ordinal must not change the existing identities.
	base.Ordinal = 0
	if h, id := computeGuardiumLogSignature(base); h != h0 || id != id0 {
		t.Fatal("ordinal 0 must not change signature")
	}

	// Exact repeats in the same second must get distinct identities; recomputation must give the same identity.
	seen := map[string]bool{id0: true}
	for n := 1; n <= 5; n++ {
		base.Ordinal = n
		_, id := computeGuardiumLogSignature(base)
		if seen[id] {
			t.Fatalf("ordinal %d collides", n)
		}
		seen[id] = true
		if _, again := computeGuardiumLogSignature(base); again != id {
			t.Fatal("not deterministic")
		}
	}

	// The same query at a different time already has a distinct identity.
	other := base
	other.Ordinal = 0
	other.Time = "2026-09-07 15:52:44"
	if _, id := computeGuardiumLogSignature(other); seen[id] {
		t.Fatal("different time must differ")
	}
}

func TestLogIDSetOccurrence(t *testing.T) {
	s := newLogIDSet()
	id := "a6cb99dd-d255-7a99-0eb1-be2fe45451ee"
	for want := 0; want < 3; want++ {
		if got := s.occurrence(id); got != want {
			t.Fatalf("occurrence = %d, want %d", got, want)
		}
	}
}
