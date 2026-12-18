// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// F3 (2.0.140 lab round 2): reading a duplicate archive day must use bounded memory (external group by / sort, two threads); plain archive reads stay untouched.
func TestArchArmSettingsBoundDedupMemory(t *testing.T) {
	d := archArmSettings(true)
	for _, want := range []string{"max_bytes_before_external_group_by", "max_bytes_before_external_sort", "max_threads = 2", "input_format_parquet_allow_missing_columns = 1"} {
		if !strings.Contains(d, want) {
			t.Errorf("dedup settings lack %q: %s", want, d)
		}
	}
	if p := archArmSettings(false); strings.Contains(p, "external") || strings.Contains(p, "max_threads") {
		t.Errorf("plain archive read must stay unbounded-by-settings: %s", p)
	}
	if !strings.Contains(dupDetailSQL("src", nil, false), "max_bytes_before_external_group_by") {
		t.Error("the duplicate measurement statement must be bounded too")
	}
}
