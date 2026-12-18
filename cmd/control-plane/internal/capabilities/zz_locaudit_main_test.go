// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package capabilities

import (
	"os"
	"testing"

	"github.com/qubesight/control-plane/internal/locaudit"
)

// 2.0.133: every response returned to the user goes through the bilingual check (locerr.Hook); findings are written to the file <QS_LOCAUDIT_DIR>/capabilities.txt and zz_locaudit_clean_test.go fails.
var locAuditRec = locaudit.NewRecorder("capabilities")

func TestMain(m *testing.M) {
	locAuditRec.Install()
	os.Exit(locAuditRec.Exit(m.Run()))
}
