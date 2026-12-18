// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package s3lite

import "time"

// SetDialRetryWaitsForTest shortens the connection retry intervals in the test; the returned function puts the old ones back.
func SetDialRetryWaitsForTest(w []time.Duration) func() {
	old := dialRetryWaits
	dialRetryWaits = w
	return func() { dialRetryWaits = old }
}
