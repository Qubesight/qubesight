// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package buildinfo

import "testing"

func TestDefaultIsSourceAndLabelNormalises(t *testing.T) {
	if Type != "source" || Official() || Label() != "source" {
		t.Fatalf("default build must be source: %q", Type)
	}
	old := Type
	t.Cleanup(func() { Type = old })
	Type = "official"
	if !Official() || Label() != "official" {
		t.Fatal("official stamp")
	}
	Type = "whatever"
	if Official() || Label() != "source" {
		t.Fatal("unknown value must count as source")
	}
}

func TestCodeEditionFollowsTheBuildTag(t *testing.T) {
	want := "community"
	if EnterpriseCode {
		want = "enterprise"
	}
	if CodeEdition() != want {
		t.Fatalf("CodeEdition()=%q, want %q", CodeEdition(), want)
	}
}
