// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "time"

// chSecondCeil: an upper bound time is raised to the next whole second before being given to ClickHouse as a positional (?) parameter.
//
// clickhouse-go ALWAYS writes a time.Time in a positional parameter with second precision (toDateTime('...')); the milliseconds are dropped. A "sql_timestamp <= ?" condition derived from a stored
// DateTime64(3) value (e.g. max(ts) = 11:23:02.476) therefore drops to 11:23:02 and leaves out the record in that second (2.0.74 lab: for records with milliseconds coming from Kafka the Schema Tampering / XSS card
// said "1 match" and showed "No sample record"; it did not appear for old Guardium records with whole seconds). For a lower bound the truncation is harmless anyway (it rounds down).
// Since the bound is used only together with an exact filter such as log_id IN (...) a one-second widening does not bring extra rows.
func chSecondCeil(t time.Time) time.Time {
	if f := t.Truncate(time.Second); !f.Equal(t) {
		return f.Add(time.Second)
	}
	return t
}
