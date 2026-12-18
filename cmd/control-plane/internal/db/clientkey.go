// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package db

import "strings"

// UnknownClient is the SINGLE "unknown client" key of the client dimension. Placeholders such as an empty value, "Unknown", "(none)", "n/a", "?"
// (source products write different words when there is no client address; e.g. SQL Server audit writes "Unknown") are gathered in the same row in the list, in the report count mode and in the assistant
// answer. On screen it is translated into the language (UI: dashLabel); in exports this constant key is written.
// Truly local sessions ("local machine", "localhost", "127.0.0.1", "[local]") are separate real values: they are NOT placeholders and stay as they are.
const UnknownClient = "Unknown"

var unknownClientTokens = []string{"", "?", "n/a", "na", "null", "none", "(none)", "unknown", "(unknown)", "(yok)", "bilinmeyen", "(bilinmeyen)"}

// IsUnknownClient: is the value an unknown-client placeholder (case and leading/trailing whitespace do not matter)?
func IsUnknownClient(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, t := range unknownClientTokens {
		if v == t {
			return true
		}
	}
	return false
}

// CanonClient: placeholder -> UnknownClient, any other value as it is.
func CanonClient(v string) string {
	if IsUnknownClient(v) {
		return UnknownClient
	}
	return v
}

// ClientKeySQL: the ClickHouse counterpart of IsUnknownClient (col: the raw column expression). It uses the same set.
func ClientKeySQL(col string) string {
	return "if(lower(trimBoth(toString(" + col + "))) IN (" + unknownClientSQLList() + "), '" + UnknownClient + "', toString(" + col + "))"
}

func unknownClientSQLList() string {
	q := make([]string, len(unknownClientTokens))
	for i, t := range unknownClientTokens {
		q[i] = "'" + t + "'"
	}
	return strings.Join(q, ",")
}

// UnknownClientRegex: the "View in report" filter (client_ip ~ value): it fetches all the raw values counted by the unknown-client row.
func UnknownClientRegex() string {
	parts := make([]string, 0, len(unknownClientTokens))
	for _, t := range unknownClientTokens {
		parts = append(parts, regexpQuote(t))
	}
	return `(?i)^\s*(` + strings.Join(parts, "|") + `)\s*$`
}

func regexpQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`, `?`, `\?`, `.`, `\.`, `*`, `\*`, `+`, `\+`, `[`, `\[`, `]`, `\]`, `|`, `\|`, `^`, `\^`, `$`, `\$`, `{`, `\{`, `}`, `\}`)
	return r.Replace(s)
}
