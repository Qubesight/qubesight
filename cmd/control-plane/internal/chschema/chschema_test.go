// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chschema

import "testing"

func TestDereplicateAndLocalCreate(t *testing.T) {
	cases := map[string]string{
		"CREATE TABLE e1.t UUID 'f759260f-5e55-4718-929f-9c90d39148e3' (`k` UInt64) ENGINE = ReplicatedMergeTree('/clickhouse/tables/{shard}/e1/t', '{replica}') ORDER BY k SETTINGS index_granularity = 8192": "CREATE TABLE `v`.`tmp` (`k` UInt64) ENGINE = MergeTree() ORDER BY k SETTINGS index_granularity = 8192",
		"CREATE TABLE default.g (`a` UInt8, `v` UInt64) ENGINE = ReplicatedReplacingMergeTree('/clickhouse/tables/{shard}/default/g', '{replica}', v) ORDER BY a":                                              "CREATE TABLE `v`.`tmp` (`a` UInt8, `v` UInt64) ENGINE = ReplacingMergeTree(v) ORDER BY a",
		"CREATE TABLE default.s (`a` UInt8, `b` UInt64, `c` UInt64) ENGINE = ReplicatedSummingMergeTree('/p', '{replica}', (b, c)) ORDER BY a":                                                                 "CREATE TABLE `v`.`tmp` (`a` UInt8, `b` UInt64, `c` UInt64) ENGINE = SummingMergeTree((b, c)) ORDER BY a",
		"CREATE TABLE default.p (`a` UInt8) ENGINE = MergeTree ORDER BY a":                                                                                                                                     "CREATE TABLE `v`.`tmp` (`a` UInt8) ENGINE = MergeTree ORDER BY a",
	}
	for in, want := range cases {
		got, err := LocalCreate(in, "v", "tmp")
		if err != nil || got != want {
			t.Errorf("\n in: %s\ngot: %s\nwant %s %v", in, got, want, err)
		}
	}
}
