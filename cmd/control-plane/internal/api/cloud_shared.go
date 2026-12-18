// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"github.com/qubesight/control-plane/internal/db"
	"strings"
)

// cwlSourceTags: the two source tags of a CloudWatch Logs integration (live, history). Only itself for other sources.
func cwlSourceTags(src string) []string {
	if strings.HasPrefix(src, "cloudwatch:") {
		return []string{src, "backfill:" + src}
	}
	if strings.HasPrefix(src, db.CWLHistorySourcePrefix) {
		return []string{strings.TrimPrefix(src, "backfill:"), src}
	}
	return []string{src}
}
