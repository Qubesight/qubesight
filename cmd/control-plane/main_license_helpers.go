// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import "database/sql"

// dbOrNil returns the current pool of the optional pool provider (nil if there is no provider).
func dbOrNil(f func() *sql.DB) *sql.DB {
	if f == nil {
		return nil
	}
	return f()
}
