// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auditexport

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEveryDescribedFileIsEmbedded(t *testing.T) {
	l := List()
	if len(l) != len(describe) {
		t.Fatalf("%d described, %d embedded", len(describe), len(l))
	}
	for _, f := range l {
		b, got, ok := Get(f.Engine, f.Name)
		if !ok || got.SHA256 != f.SHA256 || len(b) == 0 || len(f.SHA256) != 64 || f.Size != len(b) {
			t.Fatalf("%+v", f)
		}
	}
}

func TestGetRejectsTraversal(t *testing.T) {
	for _, c := range [][2]string{{"mssql", "../mssql/qs-mssql-audit-export.sh"}, {"..", "x"}, {"mssql/", "qs-mssql-audit-export.sh"}, {"mssql", "nope.sh"}, {"", ""}, {"mssql", `a\b`}} {
		if _, _, ok := Get(c[0], c[1]); ok {
			t.Errorf("%v must not resolve", c)
		}
	}
}

// The embedded copy must equal the source of truth tools/audit-export (run scripts/sync-audit-export.sh after editing a job).
func TestEmbeddedCopyEqualsToolsSource(t *testing.T) {
	src := filepath.Join("..", "..", "..", "..", "tools", "audit-export")
	if _, err := os.Stat(src); err != nil {
		t.Skip("tools/audit-export not in this tree")
	}
	for _, f := range List() {
		want, err := os.ReadFile(filepath.Join(src, f.Engine, f.Name))
		if err != nil {
			t.Fatalf("%s/%s: %v", f.Engine, f.Name, err)
		}
		got, _, _ := Get(f.Engine, f.Name)
		if !bytes.Equal(want, got) {
			t.Fatalf("%s/%s differs from tools/audit-export: run scripts/sync-audit-export.sh", f.Engine, f.Name)
		}
	}
	// and nothing in tools/ is missing from the product
	entries, _ := filepath.Glob(filepath.Join(src, "*", "*"))
	for _, p := range entries {
		rel, _ := filepath.Rel(src, p)
		if _, ok := describe[filepath.ToSlash(rel)]; !ok {
			t.Errorf("tools/audit-export/%s is not shipped by the control plane (add it to auditexport.describe)", rel)
		}
	}
}

// Every job description is shown on the Filebeat setup screen, so it must exist in both languages.
func TestEveryDescriptionIsBilingual(t *testing.T) {
	for _, f := range List() {
		if f.DescriptionTR == "" || f.DescriptionEN == "" || f.DescriptionTR == f.DescriptionEN || f.Description != f.DescriptionEN {
			t.Errorf("%s/%s: description_tr=%q description_en=%q description=%q", f.Engine, f.Name, f.DescriptionTR, f.DescriptionEN, f.Description)
		}
	}
}
