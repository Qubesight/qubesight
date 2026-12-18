// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// The ordering of summary reports ends with the group key: so that reading page by page (LIMIT/OFFSET) does not produce repeats or losses among rows with equal counts.
func TestSummaryOrderByEndsWithGroupKey(t *testing.T) {
	for _, kind := range []string{"user", "session", "rule", "exception", "guardium_user"} {
		spec, ok := summarySpecFor(kind)
		if !ok {
			t.Fatalf("%s: spec yok", kind)
		}
		got := summaryOrderBy(spec)
		if !strings.HasSuffix(got, ", "+spec.groupBy) {
			t.Errorf("%s: sıralama grup anahtarıyla bitmiyor: %q", kind, got)
		}
	}
}
