// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package locaudit

import "testing"

func TestRecorderCatchesSingleLanguage(t *testing.T) {
	r := NewRecorder("t", "boom data")
	r.Walk("w", map[string]any{"error": "geçersiz değer", "error_en": "invalid value"}, true)
	r.Walk("w", map[string]any{"error": "geçersiz değer"}, true)
	r.Walk("w", map[string]any{"error": "the value is required"}, true)
	r.Walk("w", map[string]any{"error": "forbidden"}, true)
	r.Walk("w", map[string]any{"error": "pq: connection refused"}, true)
	r.Walk("w", map[string]any{"message": "rol yasak", "message_tr": "rol yasak", "message_en": "role forbidden"}, true)
	r.Walk("w", map[string]any{"error": "boom data is required"}, true)
	r.Check("w", 400, []byte("no such staged patch"))
	r.Check("w", 400, []byte("yama bulunamadı"))
	r.Check("w", 400, []byte("yama bulunamadı / no such patch"))
	r.Check("w", 200, []byte("the value is fine"))
	if f := r.Findings(); len(f) != 4 {
		t.Fatalf("want 4 findings, got %d: %v", len(f), f)
	}
}
