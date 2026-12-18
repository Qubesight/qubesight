// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/chmut"
)

// A ClickHouse statement that did not finish in time reaches the user in both languages, also when a caller wrapped it in Turkish text.
func TestChmutPendingErrorIsBilingual(t *testing.T) {
	pe := &chmut.PendingError{Op: "DROP PARTITION", Table: "global_db_activity_logs", Submitted: true, Waited: 30 * time.Minute}
	l := locOfErr(pe)
	if !strings.Contains(l.EN, "DROP PARTITION statement on global_db_activity_logs did not finish within 30m0s") || strings.Contains(l.EN, "bitmedi") {
		t.Fatalf("EN: %q", l.EN)
	}
	if !strings.Contains(l.TR, "DROP PARTITION ifadesi") || !strings.Contains(l.TR, "bitmedi") || strings.Contains(l.TR, "did not finish") {
		t.Fatalf("TR: %q", l.TR)
	}
	w := locOfErr(fmt.Errorf("yarım bölüm silinemedi: %w", pe))
	if !strings.HasPrefix(w.TR, "yarım bölüm silinemedi: ") || !strings.Contains(w.TR, "bitmedi") {
		t.Fatalf("wrapped TR: %q", w.TR)
	}
	if strings.Contains(w.EN, "bitmedi") || !strings.Contains(w.EN, "did not finish within 30m0s") {
		t.Fatalf("wrapped EN: %q", w.EN)
	}
}
