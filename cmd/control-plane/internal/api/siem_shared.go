// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"time"
)

const siemSafetyLag = 30 * time.Second // rows whose received_at is this old are read
