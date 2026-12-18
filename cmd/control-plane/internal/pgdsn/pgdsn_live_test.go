// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package pgdsn

import (
	"database/sql"
	"os"
	"testing"

	_ "github.com/lib/pq"
)

// Real Patroni cluster: in URL form, even with a replica first in the list the connection goes to the writable primary. Skipped if QUBESIGHT_TEST_PG_HA_URL is absent.
func TestNormalizedURLReachesTheWritablePrimary(t *testing.T) {
	u := os.Getenv("QUBESIGHT_TEST_PG_HA_URL")
	if u == "" {
		t.Skip("QUBESIGHT_TEST_PG_HA_URL tanımlı değil")
	}
	db, err := sql.Open("postgres", Normalize(u))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ro string
	if err := db.QueryRow(`SHOW transaction_read_only`).Scan(&ro); err != nil || ro != "off" {
		t.Fatalf("birincile bağlanmalı: %q %v", ro, err)
	}
	raw, _ := sql.Open("postgres", u)
	defer raw.Close()
	if err := raw.Ping(); err == nil {
		var r string
		if raw.QueryRow(`SHOW transaction_read_only`).Scan(&r) == nil && r == "off" {
			t.Log("not: normalleştirilmemiş URL de birincile ulaştı (sürücü sürümü değişmiş olabilir)")
		}
	}
}
