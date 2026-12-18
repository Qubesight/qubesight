// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import "testing"

// TestZZLocAuditClean is the last test of the package: it fails if the responses written up to that point contain single-language user text.
func TestZZLocAuditClean(t *testing.T) { locAuditRec.RequireClean(t) }
