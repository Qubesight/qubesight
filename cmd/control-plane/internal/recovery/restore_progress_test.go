// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chbackup"
)

func TestProgressLine(t *testing.T) {
	got := ProgressLine(chbackup.Progress{FilesRead: 12, BytesRead: 5 << 20, Elapsed: 90*time.Second + 400*time.Millisecond}, "events", 3, 17)
	want := "table 3/17 events · 12 files read · 5 MB read · running for 1m30s"
	if got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := ProgressLine(chbackup.Progress{Elapsed: time.Second}, "", 0, 0); !strings.Contains(got, "has not reported counters yet") || strings.Contains(got, "table") {
		t.Errorf("no counters, no table: %q", got)
	}
	if got := ProgressLine(chbackup.Progress{FilesRead: 1, Elapsed: time.Second}, "t", 0, 0); !strings.HasPrefix(got, "table t ·") {
		t.Errorf("a table without a count: %q", got)
	}
}
