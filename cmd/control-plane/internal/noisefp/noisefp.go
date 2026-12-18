// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package noisefp is the SQL pattern fingerprint of noise management (the QubeSight side of "Summarize"): statements of the same pattern (differing only in their constant
// values) give the same fingerprint. The worker (when summarizing a row) and the control plane (when a rule is created by hand from a sample SQL) use the SAME function;
// it does not need to match ClickHouse's normalizedQueryHash (the fingerprint is not computed in ClickHouse).
//
// Normalization (single pass, byte level, no parser):
//   - comments (-- line, /* block */) are dropped;
//   - quoted text literals ('...', N'...', E'...') and numbers (integer, decimal, exponent, 0x...) become "?";
//   - lists of "?" , "?" , ... become a single "?" (IN (1,2,3) and IN (4,5) stay the same pattern);
//   - bind variables like $1 / :ad / @p1 become "?";
//   - letters are lowercased, every run of whitespace becomes a single space, leading/trailing whitespace and a trailing ";" are dropped (the client's statement terminator is not
//     part of the pattern: Aurora PostgreSQL DAS writes the ";" that psql sends, Guardium often does not).
//
// Identifiers ("table", [table], `table`) do not change (the table name is part of the pattern). Anything beyond the first MaxInput bytes is ignored.
package noisefp

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// MaxInput: the most bytes that go into the fingerprint (so the cost stays bounded for very long batch statements).
const MaxInput = 8192

// Normalize returns the pattern of the statement.
func Normalize(sql string) string {
	if len(sql) > MaxInput {
		sql = sql[:MaxInput]
	}
	b := make([]byte, 0, len(sql))
	space := false
	emit := func(s string) {
		if space && len(b) > 0 {
			b = append(b, ' ')
		}
		space = false
		b = append(b, s...)
	}
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				i++
			}
			space = true
		case c == '/' && i+1 < n && sql[i+1] == '*':
			j := strings.Index(sql[i+2:], "*/")
			if j < 0 {
				i = n
			} else {
				i += j + 4
			}
			space = true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			space = true
			i++
		case c == '\'' || ((c == 'N' || c == 'n' || c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'' && !identBefore(sql, i)):
			if c != '\'' {
				i++
			}
			i = skipQuoted(sql, i+1, '\'')
			b = emitParam(b, &space)
		case c == '"' || c == '`':
			j := skipQuoted(sql, i+1, c)
			emit(strings.ToLower(sql[i:j]))
			i = j
		case c == '[':
			j := strings.IndexByte(sql[i:], ']')
			if j < 0 {
				j = n - i - 1
			}
			emit(strings.ToLower(sql[i : i+j+1]))
			i += j + 1
		case (c >= '0' && c <= '9') || (c == '.' && i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9' && !identBefore(sql, i)):
			if identBefore(sql, i) { // part of an identifier (t1, col2)
				j := i
				for j < n && isIdent(sql[j]) {
					j++
				}
				emit(strings.ToLower(sql[i:j]))
				i = j
				continue
			}
			i = skipNumber(sql, i)
			b = emitParam(b, &space)
		case c == '@' && i+1 < n && sql[i+1] == '@': // a system variable like @@version: it is an identifier
			j := i + 2
			for j < n && isIdent(sql[j]) {
				j++
			}
			emit(strings.ToLower(sql[i:j]))
			i = j
		case (c == '$' || c == ':' || c == '@') && i+1 < n && isIdent(sql[i+1]) && !(c == ':' && i > 0 && sql[i-1] == ':') && !(c == '@' && i+1 < n && sql[i+1] == '@'):
			j := i + 1
			for j < n && isIdent(sql[j]) {
				j++
			}
			i = j
			b = emitParam(b, &space)
		case c == '?':
			i++
			b = emitParam(b, &space)
		case isIdent(c):
			j := i
			for j < n && isIdent(sql[j]) {
				j++
			}
			emit(strings.ToLower(sql[i:j]))
			i = j
		case c == ',':
			// A "?" that follows "?," is folded: the comma is written for now and taken back when the next parameter is written.
			emit(",")
			i++
		default:
			emit(string(c))
			i++
		}
	}
	return strings.TrimRight(strings.TrimSpace(string(b)), "; ")
}

// OfLegacy is the fingerprint from before the trailing ";" was dropped (rules created before November 2026 had their fingerprint computed this way). It is the same as Of if there is no trailing ";",
// in which case "" is returned (the caller skips the second comparison).
func OfLegacy(sql string) string {
	norm := Normalize(sql)
	t := strings.TrimRight(strings.TrimSpace(strings.ToLower(sql)), " \t\r\n")
	if norm == "" || !strings.HasSuffix(t, ";") {
		return ""
	}
	// The old normalization left the trailing ";" (and the whitespace before it).
	sum := sha256.Sum256([]byte(norm + ";"))
	return hex.EncodeToString(sum[:8])
}

// emitParam writes "?"; if it comes right after a "?," or "?, " sequence it does not write it (the list folds into a single "?").
func emitParam(b []byte, space *bool) []byte {
	t := len(b)
	for t > 0 && b[t-1] == ' ' {
		t--
	}
	if t > 0 && b[t-1] == ',' {
		u := t - 1
		for u > 0 && b[u-1] == ' ' {
			u--
		}
		if u > 0 && b[u-1] == '?' {
			// "?," -> "?" (the comma and the space after it are removed; the list folds into a single "?")
			*space = false
			return b[:u]
		}
	}
	if *space && len(b) > 0 {
		b = append(b, ' ')
	}
	*space = false
	return append(b, '?')
}

func isIdent(c byte) bool {
	return c == '_' || c == '#' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c >= 0x80
}

// identBefore: whether the character at i is inside an identifier (the previous byte is an identifier character).
func identBefore(sql string, i int) bool {
	return i > 0 && isIdent(sql[i-1]) && sql[i-1] != '$'
}

// skipQuoted returns the position after the closing quote (doubled-quote escape and backslash are supported).
func skipQuoted(sql string, i int, q byte) int {
	for i < len(sql) {
		switch sql[i] {
		case '\\':
			i += 2
			continue
		case q:
			if i+1 < len(sql) && sql[i+1] == q {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return len(sql)
}

func skipNumber(sql string, i int) int {
	n := len(sql)
	if i+1 < n && sql[i] == '0' && (sql[i+1] == 'x' || sql[i+1] == 'X') {
		i += 2
		for i < n && ((sql[i] >= '0' && sql[i] <= '9') || (sql[i] >= 'a' && sql[i] <= 'f') || (sql[i] >= 'A' && sql[i] <= 'F')) {
			i++
		}
		return i
	}
	for i < n && ((sql[i] >= '0' && sql[i] <= '9') || sql[i] == '.') {
		i++
	}
	if i < n && (sql[i] == 'e' || sql[i] == 'E') {
		j := i + 1
		if j < n && (sql[j] == '+' || sql[j] == '-') {
			j++
		}
		if j < n && sql[j] >= '0' && sql[j] <= '9' {
			for j < n && sql[j] >= '0' && sql[j] <= '9' {
				j++
			}
			return j
		}
	}
	return i
}

// Of is the pattern fingerprint of the statement (the first 8 bytes of the SHA-256 of the normalized text, 16 hex characters). An empty statement gives "".
func Of(sql string) string {
	norm := Normalize(sql)
	if norm == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:8])
}

// Valid checks the format of a fingerprint (16 lowercase hex characters).
func Valid(fp string) bool {
	if len(fp) != 16 {
		return false
	}
	for i := 0; i < len(fp); i++ {
		c := fp[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// DefaultProtectedUsers: privileged DB accounts (the default "protected user" pattern of the Noise management settings). The activity of these users is
// neither ignored with one click in Guardium nor summarized in QubeSight. The DOMAIN\user, domain/user, nested prefix and
// user@host forms count as the same account. The control plane (settings) and the worker (summarizing) use the same value.
const DefaultProtectedUsers = `(?i)^([^\\@/]*[\\/])*(sys|system|sysdba|sysoper|sysman|dbsnmp|root|postgres|sa|admin|administrator|dba|guardium|gdmmonitor)(@.*)?$`
