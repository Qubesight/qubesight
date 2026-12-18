// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "strings"

// normalizeSucceeded (2.0.101): converts the succeeded value in the event table to the product's single rule (the same as Guardium reports: TRUE / FALSE).
// The Guardium live path (Kafka/syslog JSON) and Filebeat (MongoDB/Couchbase) wrote raw "1"/"0"; the restore-from-archive, RDS, Azure and Event Hub paths wrote
// TRUE/FALSE. Mixed values missed failed events in reports ("Failed logins" looks only for FALSE), summaries and built-in rules. Unrecognised values (e.g. PARTIAL) are left as they are; an empty
// value stays empty. The event identity (log_id) does not derive from this field, so the conversion does not change the identity of the same event.
func normalizeSucceeded(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	if v := normalizeBool(t); v != "" {
		return v
	}
	return t
}

// normalizeBatchSucceeded converts the succeeded field of all rows in the batch (at the start of flushBatch; built-in rules, the policy and
// the write see the converted value).
func normalizeBatchSucceeded(batch []RawLog) {
	for i := range batch {
		batch[i].Succeeded = normalizeSucceeded(batch[i].Succeeded)
	}
}
