// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// 2.0.107: when there is no failed channel the test does not write "failed tests: )"; only the problem that exists is written.
func TestDeliveryProblemParts(t *testing.T) {
	if tr, en := deliveryProblemParts(3, nil); en != "3 dead letters in the last 24 hours" || tr != "son 24 saatte 3 ölü mektup" {
		t.Fatalf("yalnız ölü mektup: %q / %q", tr, en)
	}
	if _, en := deliveryProblemParts(0, []string{"Demo e-mail"}); en != "failed tests: Demo e-mail" {
		t.Fatalf("yalnız test: %q", en)
	}
	if _, en := deliveryProblemParts(2, []string{"A", "B"}); en != "2 dead letters in the last 24 hours; failed tests: A, B" {
		t.Fatalf("ikisi: %q", en)
	}
}
