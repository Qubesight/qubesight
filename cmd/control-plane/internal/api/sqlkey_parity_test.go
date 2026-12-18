// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"

	"github.com/qubesight/control-plane/internal/sqlkey"
)

// sqlkey.Key must be exactly the same as the Guardium SQL key (statement measurements and the Guardium mapping work with the same rule).
func TestSQLKeyParityWithGuardiumKey(t *testing.T) {
	for _, s := range []string{
		"select * from t where a = 'x''y' and b = 12.5;",
		"SELECT  name\n FROM\tUSERS WHERE id=42 ",
		"insert into ıslak values ('İ', 3)",
		"BEGIN DBMS_SESSION.SET_IDENTIFIER ('com.ibm.guardium.jdbc'); END;",
		"",
	} {
		if got, want := sqlkey.Key(s), guardiumSQLKey(s); got != want {
			t.Fatalf("anahtar farklı: %q → %q, Guardium %q", s, got, want)
		}
	}
}
