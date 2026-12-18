// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import "testing"

func TestParseCgroupMemory(t *testing.T) {
	cases := map[string]int64{
		"1073741824\n":        1 << 30,
		"max\n":               0, // cgroup v2 unlimited
		"":                    0,
		"abc":                 0,
		"-1":                  0,
		"9223372036854771712": 0, // cgroup v1 unlimited
	}
	for in, want := range cases {
		if got := parseCgroupMemory(in); got != want {
			t.Errorf("parseCgroupMemory(%q) = %d, beklenen %d", in, got, want)
		}
	}
}
