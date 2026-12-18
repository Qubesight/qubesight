// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// 2.0.124 integration: the job wrapper (Prefer: respond-async) wraps only the known AI endpoints; the report-alarm "try" and
// the automation preview stay synchronous (their own result is a number, there is no model call).
func TestAIJobWrapperCoversOnlyTheAIEndpoints(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`aiJobbed\("([a-z_]+)"`)
	var kinds []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			kinds = append(kinds, m[1])
			if strings.HasPrefix(f, "report_alert") || strings.HasPrefix(f, "automation") {
				t.Errorf("%s sarmalanmamalı (eşzamanlı kalır): aiJobbed(%q)", f, m[1])
			}
		}
	}
	sort.Strings(kinds)
	// sens_explain is wrapped by an Enterprise file (*_ee.go), which an exported Community tree does not contain; ticket_assess is also wrapped
	// by the Community answer (orchestration_ce_http.go), so it is in both lists (once per build: the ee build wraps it in its own file).
	want := "alert_explain,ask,investigate,org_preview,ticket_assess"
	if ee, _ := filepath.Glob("*_ee.go"); len(ee) > 0 {
		want = "alert_explain,ask,investigate,org_preview,sens_explain,ticket_assess,ticket_assess"
	}
	if got := strings.Join(kinds, ","); got != want {
		t.Fatalf("sarmalanan iş türleri: %s (beklenen %s)", got, want)
	}
}
