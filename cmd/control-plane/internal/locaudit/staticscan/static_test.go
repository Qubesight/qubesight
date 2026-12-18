// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package staticscan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStaticSingleLanguageStrings(t *testing.T) {
	hits, paired, allowed, scanned := staticScan("../../..")
	if scanned < 100 {
		t.Fatalf("the scan walked only %d files; the root is wrong", scanned)
	}
	perPkg := map[string]int{}
	var lines []string
	for _, h := range hits {
		perPkg[filepath.ToSlash(filepath.Dir(h.File))]++
		lines = append(lines, fmt.Sprintf("%s:%d  %s: %q", h.File, h.Line, h.Kind, h.Text))
	}
	if d := os.Getenv("QS_LOCAUDIT_STATIC_OUT"); d != "" {
		_ = os.WriteFile(d, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
	t.Logf("static gate: %d files scanned, %d hits, %d paired through the api tables (checked by api/zz_static_pair_test.go), allow-listed per package %v", scanned, len(hits), len(paired), allowed)
	if len(hits) > 0 {
		t.Errorf("%d single-language user-facing literals (per package %v):\n%s", len(hits), perPkg, strings.Join(lines, "\n"))
	}
}
