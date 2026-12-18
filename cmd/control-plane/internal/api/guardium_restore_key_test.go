// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"testing"
)

var uuidShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func TestRestoreKeyLogID(t *testing.T) {
	a, ok := restoreKeyLogID(restoreKindSQL, 741384000000168561, 1789566262, 7)
	if !ok || !uuidShape.MatchString(a) {
		t.Fatalf("bad id %q ok=%v", a, ok)
	}
	if b, _ := restoreKeyLogID(restoreKindSQL, 741384000000168561, 1789566262, 7); b != a {
		t.Fatal("not deterministic")
	}
	// Every component of the key must change the identity.
	seen := map[string]string{a: "base"}
	cases := map[string][4]int64{
		"id+1":      {restoreKindSQL, 741384000000168562, 1789566262, 7},
		"ts+1":      {restoreKindSQL, 741384000000168561, 1789566263, 7},
		"collector": {restoreKindSQL, 741384000000168561, 1789566262, 8},
		"session":   {restoreKindSession, 741384000000168561, 1789566262, 7},
		"coll -1":   {restoreKindSQL, 741384000000168561, 1789566262, -1},
	}
	for name, c := range cases {
		id, ok := restoreKeyLogID(byte(c[0]), c[1], c[2], c[3])
		if !ok {
			t.Fatalf("%s: not ok", name)
		}
		if prev, dup := seen[id]; dup {
			t.Fatalf("%s collides with %s", name, prev)
		}
		seen[id] = name
	}
	// Invalid inputs must fall back to the signature.
	for _, bad := range [][3]int64{{0, 1, 1}, {-5, 1, 1}, {restoreIDLimit, 1, 1}, {5, -1, 1}, {5, 1 << 33, 1}} {
		if _, ok := restoreKeyLogID(restoreKindSQL, bad[0], bad[1], bad[2]); ok {
			t.Fatalf("expected !ok for %v", bad)
		}
	}
}
