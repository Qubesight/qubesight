// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import "testing"

// 2.0.98: there is no all-time window in dashboard summaries; the old 9999/negative values and windows longer than 1 year count as the last 1 year.
func TestClampWindowHoursHasNoAllTime(t *testing.T) {
	for in, want := range map[int]int{0: 24, 24: 24, 168: 168, 720: 720, 8760: 8760, 9600: 8760, 9999: 8760, -1: 8760} {
		if got := ClampWindowHours(in); got != want {
			t.Errorf("ClampWindowHours(%d) = %d, want %d", in, got, want)
		}
	}
}
