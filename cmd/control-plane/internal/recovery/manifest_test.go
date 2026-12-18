// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package recovery

import (
	"reflect"
	"testing"
)

// A shortened sample from the .backup file of a real ClickHouse 24.3 incremental backup (credentials masked). The incremental backup's folder
// does not contain the unchanged table definitions; the tables and the base can be learned only from this content file.
const diffManifest = `<config><version>1</version><deduplicate_files>1</deduplicate_files><timestamp>2026-10-20 14:48:44</timestamp>` +
	`<base_backup>S3('http://192.0.2.183:19000/qubesight-dr/qubesight/clickhouse/20261020-143009/', 'ACCESS', 'SECRET')</base_backup>` +
	`<base_backup_uuid>5a5dd6d2-a0c2-45c8-95d1-4a4928efa216</base_backup_uuid><contents>` +
	`<file><name>data/default/t/202609_1_1_0/data.bin</name><size>401715</size><use_base>true</use_base></file>` +
	`<file><name>metadata/default.sql</name><size>40</size><use_base>true</use_base></file>` +
	`<file><name>metadata/default/global_db_activity_logs.sql</name><size>900</size><use_base>true</use_base></file>` +
	`<file><name>metadata/default/qs%2Dodd.sql</name><size>90</size></file>` +
	`<file><name>metadata/other/x.sql</name><size>90</size></file></contents></config>`

func TestParseBackupManifestReadsTablesAndBase(t *testing.T) {
	tables, base := ParseBackupManifest(diffManifest)
	want := map[string][]string{"default": {"global_db_activity_logs", "qs-odd"}, "other": {"x"}}
	if !reflect.DeepEqual(tables, want) || base != "20261020-143009" {
		t.Fatalf("tablolar %v taban %q", tables, base)
	}
	// Tam yedek: taban yok.
	full := `<config><version>1</version><contents><file><name>metadata/default/t.sql</name></file></contents></config>`
	if tables, base := ParseBackupManifest(full); base != "" || len(tables["default"]) != 1 {
		t.Fatalf("tam yedek: %v %q", tables, base)
	}
}
