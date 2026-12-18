// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import "database/sql"

// DBProvider provides a database connection pool that dynamically updates on credential reload.
type DBProvider interface {
	DB() *sql.DB
}

type staticDBProvider struct {
	db *sql.DB
}

func (s staticDBProvider) DB() *sql.DB {
	return s.db
}
