// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package sqlmask replaces the values in SQL text (text, number, dollar-quoted body) with a placeholder; the structure of the query (command, table,
// column, condition) stays readable. The ingest policy's "masked record" option applies this to the event before storage: personal data or secret
// values never enter ClickHouse, the backup, or the record forwarded outside.
//
// Difference from noisefp.Normalize: it leaves case, whitespace, comments and IN lists AS THEY ARE (for display), there is no length
// limit. A text value becomes '?' (stays quoted, so its type is evident), a number becomes ?. Bind variables ($1, :ad, @p1, ?) are already not
// values, they are preserved. Identifiers ("..." and `...`) and comments are preserved.
package sqlmask

// Mask masks the values in sql (dialect unknown). The second return: whether at least one value was changed.
func Mask(sql string) (string, bool) { return MaskDialect(sql, DialectUnknown) }

// MaskDialect is the form of Mask that takes a dialect (the double quote and the \' escape depend on the dialect; SEC-05 #13).
func MaskDialect(sql string, d Dialect) (string, bool) {
	if sql == "" {
		return sql, false
	}
	out := make([]byte, 0, len(sql))
	changed := false
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '-' && i+1 < n && sql[i+1] == '-': // line comment
			j := i
			for j < n && sql[j] != '\n' {
				j++
			}
			out = append(out, sql[i:j]...)
			i = j
		case c == '/' && i+1 < n && sql[i+1] == '*': // blok yorum
			j := i + 2
			for j+1 < n && !(sql[j] == '*' && sql[j+1] == '/') {
				j++
			}
			j += 2
			if j > n {
				j = n
			}
			out = append(out, sql[i:j]...)
			i = j
		case c == '"' && dqIsString(sql, i, d): // a double quote that is a value in the dialect (MySQL, JSON)
			i = skipDoubleQuoted(sql, i, d != DialectANSI)
			out = append(out, '"', '?', '"')
			changed = true
		case (c == 'q' || c == 'Q' || c == 'n' || c == 'N') && isQQuote(sql, i): // Oracle q'[...]'
			p, end, _ := oracleQQuote(sql, i)
			out = append(out, sql[i:i+p]...)
			out = append(out, '\'', '?', '\'')
			changed = true
			i = end
		case c == '"' || c == '`' || c == '[' && bracketIdent(sql, i): // quoted identifier
			closer := c
			if c == '[' {
				closer = ']'
			}
			j := i + 1
			for j < n {
				if sql[j] == closer {
					if j+1 < n && sql[j+1] == closer && closer != ']' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			if j < n {
				j++
			}
			out = append(out, sql[i:j]...)
			i = j
		case c == '\'':
			// The prefix (N'..', E'..', X'..', B'..', U&'..') has already been written to the output; the prefix itself carries no value.
			i = skipQuoted(sql, i, backslashEscapes(sql, i, d))
			out = append(out, '\'', '?', '\'')
			changed = true
		case c == '$' && i+1 < n && (sql[i+1] == '$' || identStart(sql[i+1])) && (i == 0 || !identByte(sql[i-1])):
			// Dollar-quoted body ($$...$$, $tag$...$tag$). A bind variable like $1 is not here (it starts with a digit).
			if end, ok := dollarQuoted(sql, i); ok {
				out = append(out, '\'', '?', '\'')
				changed = true
				i = end
				continue
			}
			out = append(out, c)
			i++
		case isDigit(c) && (i == 0 || !identByte(sql[i-1]) && sql[i-1] != '$' && sql[i-1] != ':' && sql[i-1] != '@'):
			i = skipNumber(sql, i)
			out = append(out, '?')
			changed = true
		case c == '.' && i+1 < n && isDigit(sql[i+1]) && (i == 0 || !identByte(sql[i-1])): // .5
			i = skipNumber(sql, i)
			out = append(out, '?')
			changed = true
		default:
			out = append(out, c)
			i++
		}
	}
	if !changed {
		return sql, false
	}
	return string(out), true
}

// skipQuoted skips the text at i that starts with a single quote (the " escape; for backslash dialects the \' escape too). Unclosed text runs to the end.
func skipQuoted(s string, i int, backslash bool) int {
	n := len(s)
	j := i + 1
	for j < n {
		switch {
		case backslash && s[j] == '\\' && j+1 < n:
			j += 2
		case s[j] == '\'' && j+1 < n && s[j+1] == '\'':
			j += 2
		case s[j] == '\'':
			return j + 1
		default:
			j++
		}
	}
	return n
}

// dollarQuoted gives the end of the body opened with $tag$ at i; ok=false if the opening is not valid.
func dollarQuoted(s string, i int) (int, bool) {
	n := len(s)
	j := i + 1
	for j < n && s[j] != '$' {
		if !identByte(s[j]) {
			return 0, false
		}
		j++
	}
	if j >= n {
		return 0, false
	}
	tag := s[i : j+1]
	body := j + 1
	for k := body; k+len(tag) <= n; k++ {
		if s[k] == '$' && s[k:k+len(tag)] == tag {
			return k + len(tag), true
		}
	}
	return n, true // unclosed body: it is a value to the end
}

func skipNumber(s string, i int) int {
	n := len(s)
	j := i
	if j+1 < n && s[j] == '0' && (s[j+1] == 'x' || s[j+1] == 'X') {
		j += 2
		for j < n && isHex(s[j]) {
			j++
		}
		return j
	}
	for j < n && isDigit(s[j]) {
		j++
	}
	if j < n && s[j] == '.' {
		j++
		for j < n && isDigit(s[j]) {
			j++
		}
	}
	if j < n && (s[j] == 'e' || s[j] == 'E') {
		k := j + 1
		if k < n && (s[k] == '+' || s[k] == '-') {
			k++
		}
		if k < n && isDigit(s[k]) {
			j = k
			for j < n && isDigit(s[j]) {
				j++
			}
		}
	}
	return j
}

// bracketIdent: is [ ... ] a SQL Server identifier (not an array index or ARRAY[1,2])? It counts as an identifier if there is no identifier/closing before it and its inside
// contains a letter/digit/_ other than whitespace before it closes.
func bracketIdent(s string, i int) bool {
	if i > 0 && (identByte(s[i-1]) || s[i-1] == ']' || s[i-1] == ')') {
		return false
	}
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == ']':
			return j > i+1
		case identByte(s[j]) || s[j] == ' ' || s[j] == '-' || s[j] >= 0x80:
		default:
			return false
		}
	}
	return false
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isHex(c byte) bool   { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }
func identStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}
func identByte(c byte) bool { return identStart(c) || isDigit(c) || c == '#' }

func isQQuote(sql string, i int) bool { _, _, ok := oracleQQuote(sql, i); return ok }
