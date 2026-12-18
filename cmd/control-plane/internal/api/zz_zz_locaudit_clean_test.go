// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// TestZZLocAuditClean: the last test of the package (the file name sorts last). If a Turkish-only, English-only or plain-text user error was seen in the responses written in all the tests up to then,
// it fails with the list; the findings are also in the file <QS_LOCAUDIT_DIR>/api.txt.
func TestZZLocAuditClean(t *testing.T) { locAuditRec.RequireClean(t) }
