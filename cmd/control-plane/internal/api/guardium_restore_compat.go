// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "github.com/qubesight/control-plane/internal/db"

// Keep historical restore signatures stable. Older rows used an incorrect
// STATEMENT_TYPE-to-verb mapping as part of their identity. This value must
// never be presented as Guardium's SQL Verb.
var guardiumLegacySignatureVerbs = map[int]string{
	0: "SELECT", 1: "INSERT", 2: "UPDATE", 3: "DELETE", 4: "CREATE",
	5: "DROP", 6: "ALTER", 7: "GRANT", 8: "REVOKE", 9: "EXECUTE",
	10: "TRUNCATE", 11: "MERGE",
}

// Restored rows use the source GDM_SENTENCE verb. Rows whose sentence has not
// been imported remain unknown; the old numeric inference is never shown.
// Guardium's own UI derives the verb from the statement text when the archive
// carries no sentence row, so fall back to the first SQL token (upper-cased)
// for parity - GDM_SENTENCE rarely covers simple statements.
const legacyEffectiveVerbExpr = `if(startsWith(source, 'restore:'),
	if(notEmpty(construct_id) AND notEmpty(joinGet('guardium_sentence_global_join', 'verb', construct_id)),
		joinGet('guardium_sentence_global_join', 'verb', construct_id),
		if(notEmpty(verb), verb, if(notEmpty(sql_query), upper(splitByChar(' ', trimLeft(sql_query))[1]), ''))),
	verb)`

var guardiumEffectiveVerbExpr = legacyEffectiveVerbExpr

// guardiumDisplayTimestampExpr shows the event time with the "Display time zone" in Settings
// (see db.DisplayTimestampExpr): DB_SQL is converted because it is a real instant, session times
// that carry no time zone are shown as they are.
func guardiumDisplayTimestampExpr() string { return db.DisplayTimestampExpr() }
