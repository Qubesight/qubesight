// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "fmt"

// The Guardium aggregator deduplicates the archive without looking at the content, by the tables' primary key
// (INSERT IGNORE): (CONSTRUCT_TEXT_ID, TIMESTAMP, COLLECTOR_ID) for GDM_CONSTRUCT_TEXT,
// (SESSION_ID, SESSION_START, COLLECTOR_ID) for GDM_SESSION. So that ids do not
// collide across devices, each unit's auto-increment counter is separated with its own unique prefix.
// The log_id of a restore row is also produced from the same key: no hash is needed, the same record gets the same identity whichever
// archive or device it comes from, and real repeats in the same second
// naturally stay separate because they carry different CONSTRUCT_TEXT_IDs.
const (
	restoreKindSQL     = 1
	restoreKindSession = 2
	restoreIDLimit     = int64(1) << 60
)

// restoreKeyLogID builds the 16-byte identity directly from the key fields:
// [4] time (s) | [4] collector | [8] type (4 bits) + record id (60 bits).
// If the id does not fit in 60 bits or is invalid it returns ok=false (the caller falls back to the signature).
func restoreKeyLogID(kind byte, id int64, tsUnix int64, collector int64) (string, bool) {
	if id <= 0 || id >= restoreIDLimit || tsUnix < 0 || tsUnix > 0xFFFFFFFF {
		return "", false
	}
	v := uint64(kind)<<60 | uint64(id)
	t := uint32(tsUnix)
	c := uint32(int32(collector))
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		t, c>>16, c&0xFFFF, v>>48, v&0xFFFFFFFFFFFF), true
}
