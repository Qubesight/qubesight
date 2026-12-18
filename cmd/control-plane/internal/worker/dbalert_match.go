// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "strings"

// tableSegments: "[dbo].[Salary]" / "`hr`.salary" / "HR.dbo.salary" -> lowercase, unquoted name parts.
func tableSegments(name string) []string {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	parts := strings.Split(strings.ToLower(name), ".")
	for i, p := range parts {
		parts[i] = strings.Trim(strings.TrimSpace(p), "[]`\"")
	}
	return parts
}

// tableConditionMatches: does the table name in a DB_ALERT rule (condTable) match the table affected by the query (affected)?
// If the rule is written without a schema ("salary"), schema-qualified queries ("dbo.salary", "hr.dbo.salary") also match; otherwise
// qualifying the query with the schema would bypass the rule. A schema-qualified rule ("dbo.salary") matches the same or more qualified names ("hr.dbo.salary") and does not
// match a query without a schema ("salary"): the default schema is unknown. There is no distinction of case, square brackets, backticks and double quotes.
func tableConditionMatches(condTable, affected string) bool {
	r, a := tableSegments(condTable), tableSegments(affected)
	if len(r) == 0 || len(a) < len(r) {
		return false
	}
	for i := 1; i <= len(r); i++ {
		if r[len(r)-i] == "" || r[len(r)-i] != a[len(a)-i] {
			return false
		}
	}
	return true
}
