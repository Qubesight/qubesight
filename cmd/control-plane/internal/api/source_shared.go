// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
)

func uniqueTrimmed(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || len(s) > 512 || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
