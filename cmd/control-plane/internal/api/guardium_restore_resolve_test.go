// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

func TestEffectiveRestoreVerbMatchesQueryExpression(t *testing.T) {
	cases := []struct {
		name, cid, sentence, stored, sql, want string
	}{
		{"sentence verb wins", "7", "SELECT", "X", "update t", "SELECT"},
		{"sentence ignored without construct id", "", "SELECT", "INSERT", "", "INSERT"},
		{"stored verb used when no sentence", "7", "", "DELETE", "select 1", "DELETE"},
		{"first SQL word as last resort", "7", "", "", "  select * from t", "SELECT"},
		{"nothing known", "", "", "", "", ""},
	}
	for _, tc := range cases {
		if got := effectiveRestoreVerb(tc.cid, tc.sentence, tc.stored, tc.sql); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestApplyRestoredMetadataKeepsArchiveObjectsWhenLookupEmpty(t *testing.T) {
	c := IngestRecordCandidate{ConstructID: "9", Objects: "ARCHIVE_TBL", ObjectType: "TABLE", SQLQuery: "select 1"}
	tables := applyRestoredMetadata(&c, restoredMetadata{verb: "SELECT"}, true)
	if c.Objects != "ARCHIVE_TBL" || c.ObjectType != "TABLE" || len(tables) != 0 {
		t.Fatalf("archive objects must survive an empty lookup: %+v tables=%v", c, tables)
	}
	if c.Verb != "SELECT" {
		t.Fatalf("verb = %q", c.Verb)
	}

	c2 := IngestRecordCandidate{ConstructID: "9", Objects: "OLD"}
	tables = applyRestoredMetadata(&c2, restoredMetadata{objects: "A, B", objectTypes: "TABLE, VIEW", tables: []string{"A", "B"}}, true)
	if c2.Objects != "A, B" || c2.ObjectType != "TABLE, VIEW" || len(tables) != 2 {
		t.Fatalf("lookup objects must win: %+v tables=%v", c2, tables)
	}
}

func TestEffectiveSessionEventTimeFallsBackToCreationTimestamp(t *testing.T) {
	epoch := parseGuardiumTimestamp("1970-01-01 02:00:00")
	tm, mills, parsed := effectiveSessionEventTime("1970-01-01 02:00:00", "", epoch, "2026-01-14 12:24:01")
	if tm != "2026-01-14 12:24:01" || mills == "" || parsed.Year() != 2026 {
		t.Fatalf("epoch session start must fall back to TIMESTAMP: %q %q %v", tm, mills, parsed)
	}
	real := parseGuardiumTimestamp("2026-03-01 10:00:00")
	tm, _, parsed = effectiveSessionEventTime("2026-03-01 10:00:00", "1", real, "2026-01-14 12:24:01")
	if tm != "2026-03-01 10:00:00" || parsed.Month() != 3 {
		t.Fatalf("valid session start must be kept: %q %v", tm, parsed)
	}
	tm, _, parsed = effectiveSessionEventTime("", "", epoch, "")
	if tm != "" || !parsed.Equal(epoch) {
		t.Fatalf("no usable timestamp must keep the original: %q %v", tm, parsed)
	}
}
