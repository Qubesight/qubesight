// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// 2.0.140 item 20: the empty card says "archive store" only if archive days were searched.
func TestEmptyReportMessageMentionsArchiveOnlyWhenArchiveWasRead(t *testing.T) {
	live := map[string]interface{}{"live_days": 1, "archive_days": 0, "archive_read": false}
	tr, en := emptyReportMessage(live)
	if strings.Contains(tr, "Arşiv") || strings.Contains(en, "archive") {
		t.Fatalf("yalnız canlı veri aranırken arşiv anılmamalı: %q / %q", tr, en)
	}
	if nilTR, nilEN := emptyReportMessage(nil); strings.Contains(nilTR, "Arşiv") || strings.Contains(nilEN, "archive") {
		t.Fatalf("kaynak bilgisi yokken arşiv anılmamalı")
	}
	for _, src := range []map[string]interface{}{
		{"live_days": 3, "archive_days": 4, "archive_read": false},
		{"live_days": 3, "archive_days": 0, "archive_read": true},
	} {
		tr, en = emptyReportMessage(src)
		if !strings.Contains(tr, "Qubesight Arşiv Deposu") || !strings.Contains(en, "Qubesight archive store") {
			t.Fatalf("arşiv günleri aralıktayken ibare olmalı: %v -> %q / %q", src, tr, en)
		}
		if !strings.HasSuffix(tr, ").") || !strings.HasSuffix(en, ").") {
			t.Fatalf("cümle noktayla bitmeli: %q / %q", tr, en)
		}
	}
}
