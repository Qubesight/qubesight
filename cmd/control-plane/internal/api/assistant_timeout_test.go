// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// 2.0.124: a local model request has no total time limit (it runs slowly on CPU); stopping is by context cancellation (ai_local_infer.go).
func TestAssistantHTTPClientHasNoTotalTimeout(t *testing.T) {
	s := NewAssistantService(nil)
	if s.client.Timeout != 0 {
		t.Fatalf("asistan istemci sınırı %v: yerel çıkarım için toplam süre sınırı olmamalı", s.client.Timeout)
	}
}
