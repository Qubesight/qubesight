// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sqlmask

import (
	"regexp"
	"strings"
)

// Dialect determines the meaning of the double quote and the backslash (SEC-05 #13). If we guess wrong the safe direction is over-masking: an
// identifier becoming '?' breaks the structure but does not leak a value; a value being treated as an identifier leaks.
type Dialect int

const (
	// DialectUnknown: the database type is unknown. "..." is guessed from context (see dqIsString); \' counts as an escape.
	DialectUnknown Dialect = iota
	// DialectANSI: PostgreSQL, Oracle, SQL Server, DB2... "..." is an identifier; \' is an escape only inside E'...'.
	DialectANSI
	// DialectMySQL: MySQL/MariaDB (ANSI_QUOTES off): "..." is text; \' is an escape.
	DialectMySQL
	// DialectJSON: MongoDB/Couchbase commands (JSON): "..." is a value, a "..." followed by ':' is a key.
	DialectJSON
)

// DialectFor chooses the dialect from the event's server type (server_type: "postgres", "MySQL", "MongoDB", "MSSQL" ...).
func DialectFor(serverType string) Dialect {
	t := strings.ToLower(serverType)
	switch {
	case t == "":
		return DialectUnknown
	case strings.Contains(t, "mysql") || strings.Contains(t, "maria") || strings.Contains(t, "aurora-mysql"):
		return DialectMySQL
	case strings.Contains(t, "mongo") || strings.Contains(t, "couch") || strings.Contains(t, "documentdb") || strings.Contains(t, "cosmos"):
		return DialectJSON
	case strings.Contains(t, "postgre") || strings.Contains(t, "pg") || strings.Contains(t, "oracle") || strings.Contains(t, "mssql") ||
		strings.Contains(t, "sql server") || strings.Contains(t, "sqlserver") || strings.Contains(t, "db2") || strings.Contains(t, "redshift") ||
		strings.Contains(t, "sybase") || strings.Contains(t, "teradata") || strings.Contains(t, "informix") || strings.Contains(t, "netezza"):
		return DialectANSI
	}
	return DialectUnknown
}

// backslashEscapes: is \' an escape inside '...'? In ANSI only with the E'...' prefix; in the others always (in the unknown case, the direction of over-masking).
func backslashEscapes(sql string, i int, d Dialect) bool {
	if d != DialectANSI {
		return true
	}
	return i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e') && (i < 2 || !identByte(sql[i-2]))
}

// looksJSON: metin bir belge komutu mu ({...}, [...], db.koleksiyon...).
func looksJSON(sql string) bool {
	t := strings.TrimLeft(sql, " \t\r\n")
	return strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") || strings.HasPrefix(t, "db.")
}

// identKeywordBefore: is the word before the double quote a keyword that expects an identifier (FROM "t", JOIN "t", AS "x" ...).
var identKeywordBefore = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])(from|join|into|update|table|as|index|view|schema|database|sequence|trigger|function|procedure)\s*$`)

// skipDoubleQuoted gives the end of the double-quoted part at i (the "" and \" escapes).
func skipDoubleQuoted(s string, i int, backslash bool) int {
	n := len(s)
	j := i + 1
	for j < n {
		switch {
		case backslash && s[j] == '\\' && j+1 < n:
			j += 2
		case s[j] == '"' && j+1 < n && s[j+1] == '"':
			j += 2
		case s[j] == '"':
			return j + 1
		default:
			j++
		}
	}
	return n
}

// dqIsString: is the "..." at i a value (or an identifier)?
func dqIsString(sql string, i int, d Dialect) bool {
	switch d {
	case DialectANSI:
		return false
	case DialectMySQL:
		return true
	}
	end := skipDoubleQuoted(sql, i, true)
	next := byte(0)
	for k := end; k < len(sql); k++ {
		if c := sql[k]; c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			next = c
			break
		}
	}
	if d == DialectJSON || looksJSON(sql) {
		return next != ':' // JSON key
	}
	// Unknown SQL: it is an identifier if it is a part of a qualified name ("s"."t", t."c") or comes after a word that expects an identifier; everything else
	// (= "x", IN ("a","b"), VALUES ("...")) is counted as a value.
	prev := byte(0)
	for k := i - 1; k >= 0; k-- {
		if c := sql[k]; c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			prev = c
			break
		}
	}
	if prev == '.' || next == '.' {
		return false
	}
	return !identKeywordBefore.MatchString(sql[:i])
}

// oracleQQuote: does Oracle's q'<delimiter>...<delimiter>' (or nq'...') syntax start at i; if so, the prefix length and the end of the text.
func oracleQQuote(sql string, i int) (prefix, end int, ok bool) {
	n := len(sql)
	j := i
	if j < n && (sql[j] == 'n' || sql[j] == 'N') {
		j++
	}
	if j+2 >= n || (sql[j] != 'q' && sql[j] != 'Q') || sql[j+1] != '\'' {
		return 0, 0, false
	}
	if i > 0 && identByte(sql[i-1]) {
		return 0, 0, false
	}
	open := sql[j+2]
	if open == ' ' || open == '\t' || open == '\n' || open == '\r' || open == '\'' {
		return 0, 0, false
	}
	closer := open
	switch open {
	case '[':
		closer = ']'
	case '(':
		closer = ')'
	case '{':
		closer = '}'
	case '<':
		closer = '>'
	}
	for k := j + 3; k+1 < n; k++ {
		if sql[k] == closer && sql[k+1] == '\'' {
			return j - i + 1, k + 2, true
		}
	}
	return j - i + 1, n, true // unclosed: it is a value to the end
}

// pgDetailRe: the value list in a PostgreSQL error detail: Key (email)=(ali@x.com) already exists.
var pgDetailRe = regexp.MustCompile(`\)=\(([^)]*)\)`)

// ErrorText masks the values in a database error text: single- and double-quoted parts and PostgreSQL's "(column)=(value)" detail.
// Error codes and numbers (ORA-00001, line 3) are preserved: they are needed for diagnosis and are not personal data. The second return: whether anything changed.
func ErrorText(s string) (string, bool) {
	if s == "" {
		return s, false
	}
	out := make([]byte, 0, len(s))
	changed := false
	for i := 0; i < len(s); {
		switch s[i] {
		case '\'':
			i = skipQuoted(s, i, true)
			out = append(out, '\'', '?', '\'')
			changed = true
		case '"':
			i = skipDoubleQuoted(s, i, true)
			out = append(out, '"', '?', '"')
			changed = true
		default:
			out = append(out, s[i])
			i++
		}
	}
	r := pgDetailRe.ReplaceAllString(string(out), ")=(?)")
	_ = changed
	return r, r != s
}
