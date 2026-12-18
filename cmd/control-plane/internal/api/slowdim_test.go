// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"reflect"
	"strings"
	"testing"
)

// Dashboards -> Slow queries: the database/user filter is applied to the measurement rows with a bound parameter (2.0.136 lab round: when the per-pattern
// sample value was used in the filter, the other user/database that ran the same pattern could not be found).
func TestSlowDimFilter(t *testing.T) {
	if w, a := slowDimFilter("", "  "); w != "" || len(a) != 0 {
		t.Fatalf("süzgeç yokken ek olmamalı: %q %v", w, a)
	}
	w, a := slowDimFilter(" sales136b ", "app136b")
	if w != " AND db_name = ? AND db_user = ?" || !reflect.DeepEqual(a, []any{"sales136b", "app136b"}) {
		t.Fatalf("iki süzgeç: %q %v", w, a)
	}
	if w, a := slowDimFilter("", "etl136b"); w != " AND db_user = ?" || !reflect.DeepEqual(a, []any{"etl136b"}) {
		t.Fatalf("yalnız kullanıcı: %q %v", w, a)
	}
	// The value is never written into the SQL (only the ? placeholder).
	if w, a := slowDimFilter("x' OR 1=1 --", ""); strings.Contains(w, "OR") || len(a) != 1 {
		t.Fatalf("enjeksiyon: %q %v", w, a)
	}
	if w, _ := slowDimFilter(strings.Repeat("a", 300), ""); w != "" {
		t.Fatalf("aşırı uzun değer yok sayılmalı: %q", w)
	}
}
