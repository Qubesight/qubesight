// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package auth

import (
	"database/sql"
	"testing"
)

func newDBStore(t *testing.T, db *sql.DB) *SessionStore {
	t.Helper()
	s := setupTestStore(t)
	if err := s.SetDB(db); err != nil {
		t.Fatal(err)
	}
	return s
}
