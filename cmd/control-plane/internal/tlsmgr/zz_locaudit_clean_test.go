// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package tlsmgr

import "testing"

// TestZZLocAuditClean is the package's last test: it fails if there is monolingual user text in the responses written up to that point.
func TestZZLocAuditClean(t *testing.T) { locAuditRec.RequireClean(t) }
