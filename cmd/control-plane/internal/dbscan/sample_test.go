// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"strings"
	"testing"
)

func TestSampleModeFor(t *testing.T) {
	for _, c := range []struct {
		t      Table
		blocks bool
		want   sampleMode
	}{
		{Table{Type: "TABLE", RowEstimate: 600}, true, sampleShuffle},
		{Table{Type: "TABLE", RowEstimate: shuffleMaxRows + 1}, true, sampleBlocks},
		{Table{Type: "TABLE", RowEstimate: shuffleMaxRows + 1}, false, sampleFirst}, // MySQL: no block sampling
		{Table{Type: "VIEW", RowEstimate: 600}, true, sampleFirst},
		{Table{Type: "TABLE", RowEstimate: -1}, true, sampleFirst}, // tahmin yok
		{Table{Type: "TABLE", RowEstimate: 0}, true, sampleFirst},
	} {
		if got, _ := sampleModeFor(c.t, 100, c.blocks); got != c.want {
			t.Errorf("%+v blocks=%v: %s, beklenen %s", c.t, c.blocks, got, c.want)
		}
	}
	if _, p := sampleModeFor(Table{Type: "TABLE", RowEstimate: 10_000_000}, 100, true); p <= 0 || p >= 1 {
		t.Fatalf("10M satırda 100 örnek için yüzde küçük olmalı: %v", p)
	}
	if p := blockPercent(60_000, 20_000); p != 99 {
		t.Fatalf("yüzde en çok 99: %v", p)
	}
}

func TestSampleQueries(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{pgSampleQuery("a", `"s"."t"`, 100, sampleShuffle, 0), `SELECT a FROM "s"."t" ORDER BY random() LIMIT 100`},
		{pgSampleQuery("a", `"s"."t"`, 100, sampleBlocks, 0.004), `SELECT a FROM "s"."t" TABLESAMPLE SYSTEM (0.004) LIMIT 100`},
		{pgSampleQuery("a", `"s"."t"`, 100, sampleFirst, 0), `SELECT a FROM "s"."t" LIMIT 100`},
		{mysqlSampleQuery("a", "`d`.`t`", 50, sampleShuffle), "SELECT a FROM `d`.`t` ORDER BY RAND() LIMIT 50"},
		{oracleSampleQuery("a", `"S"."T"`, 10, sampleShuffle, 0), `SELECT * FROM (SELECT a FROM "S"."T" ORDER BY dbms_random.value) WHERE ROWNUM <= 10`},
		{oracleSampleQuery("a", `"S"."T"`, 10, sampleBlocks, 2.5), `SELECT a FROM "S"."T" SAMPLE BLOCK (2.5) WHERE ROWNUM <= 10`},
	} {
		if c.got != c.want {
			t.Errorf("sorgu:\n  %s\nbeklenen:\n  %s", c.got, c.want)
		}
	}
	q := mssqlSampleQuery("a", "[s].[t]", 100, sampleBlocks, 1)
	if !strings.Contains(q, "TABLESAMPLE (1 PERCENT) WITH (NOLOCK)") || !strings.HasPrefix(q, "SET LOCK_TIMEOUT 5000;") {
		t.Fatalf("SQL Server blok örneklemesi (kilit korumaları korunur): %s", q)
	}
	if q := mssqlSampleQuery("a", "[s].[t]", 100, sampleShuffle, 0); !strings.HasSuffix(q, "WITH (NOLOCK) ORDER BY NEWID()") {
		t.Fatalf("SQL Server karıştırma: %s", q)
	}
}
