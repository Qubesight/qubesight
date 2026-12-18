// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"os"
	"strconv"
	"strings"
)

// containerMemoryLimit: the container's cgroup memory limit (v2: memory.max, v1: memory.limit_in_bytes); 0 if unlimited or unreadable.
func containerMemoryLimit() int64 {
	for _, p := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		if b, err := os.ReadFile(p); err == nil {
			if n := parseCgroupMemory(string(b)); n > 0 {
				return n
			}
		}
	}
	return 0
}

func parseCgroupMemory(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "max" {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n >= 1<<60 { // in cgroup v1 "unlimited" is a very large number
		return 0
	}
	return n
}
