// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package sqlmine extracts the structure needed for sensitive data discovery from the SQL (and MongoDB/Couchbase command) texts in audit logs: which tables are
// referenced with which columns, which constant value is written to/searched in which column. It is not a SQL parser: it is a lightweight lexer independent of the dialect (PostgreSQL, MySQL,
// SQL Server, Oracle, N1QL, Mongo commands) and a pattern-based extractor; for a statement it does not understand it prefers producing
// nothing over producing a wrong column, it does not crash on any input, and it runs linearly in the input size.
//
// The extracted values are evaluated only in memory; the package stores nothing.
package sqlmine

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind uint8

const (
	tkIdent       tokKind = iota // word (keyword or identifier)
	tkQuotedIdent                // "ad", `ad`, [ad]
	tkString                     // 'text' (including the prefixes N/E/X/B and $$...$$)
	tkNumber                     // 123, 12.5, 1e5, 0xFF
	tkPlaceholder                // ?, $1, :ad, @ad, %s
	tkPunct                      // ( ) , ; = < > + - * / . : and operators
)

type token struct {
	kind tokKind
	text string // identifier/string: unquoted content; others: as is
	pos  int    // bayt konumu
}

// Options are the lexing options.
type Options struct {
	// BackslashEscapes: inside a string \' counts as an escape (MySQL/MariaDB, MongoDB, Couchbase). In PostgreSQL/SQL Server/Oracle the backslash is an ordinary character.
	BackslashEscapes bool
	// DoubleQuotedStrings: double-quoted text is a string (the MySQL/MariaDB default). In other dialects the double quote is an identifier; a string read in the wrong mode
	// would be taken for a column and the raw value would leak as a column name.
	DoubleQuotedStrings bool
	// HashComments: '#' is a comment to the end of the line (MySQL/MariaDB). In other dialects '#' is a temporary table name prefix or an operator.
	HashComments bool
	// JSON: the statement is a command containing JSON-like field/value pairs (MongoDB, Couchbase); "field": value pairs count as column/value pairs.
	JSON bool
}

const (
	maxTokens   = 20000 // very long statements are cut after this number
	maxIdentLen = 128
)

func isIdentStart(r rune) bool { return r == '_' || unicode.IsLetter(r) }
func isIdentPart(r rune) bool {
	return r == '_' || r == '$' || r == '#' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// lex splits the statement into words. truncated: an unclosed quote/comment or the token limit was exceeded (the statement may have been cut off midway).
func lex(sql string, opts Options) (toks []token, truncated bool) {
	n := len(sql)
	i := 0
	emit := func(k tokKind, text string, pos int) {
		if len(toks) < maxTokens {
			toks = append(toks, token{kind: k, text: text, pos: pos})
		} else {
			truncated = true
		}
	}
	for i < n {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < n && sql[i+1] == '-', c == '#' && opts.HashComments:
			for i < n && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				truncated = true
				i = n
			} else {
				i += 2 + end + 2
			}
		case c == '\'':
			s, next, ok := scanQuoted(sql, i, '\'', opts.BackslashEscapes)
			if !ok {
				truncated = true
			}
			emit(tkString, s, i)
			i = next
		case c == '"':
			// Double quote: an identifier in SQL; a string in JSON/Mongo commands and in MySQL (ANSI_QUOTES off).
			s, next, ok := scanQuoted(sql, i, '"', opts.BackslashEscapes || opts.JSON)
			if !ok {
				truncated = true
			}
			if opts.JSON || opts.DoubleQuotedStrings {
				emit(tkString, s, i)
			} else {
				emit(tkQuotedIdent, s, i)
			}
			i = next
		case c == '`':
			s, next, ok := scanQuoted(sql, i, '`', false)
			if !ok {
				truncated = true
			}
			emit(tkQuotedIdent, s, i)
			i = next
		case c == '[' && !opts.JSON && bracketIdentAt(sql, i):
			end := strings.IndexByte(sql[i+1:], ']')
			emit(tkQuotedIdent, sql[i+1:i+1+end], i)
			i += end + 2
		case c == '$' && i+1 < n && (sql[i+1] == '$' || isIdentStart(rune(sql[i+1]))):
			// PostgreSQL dollar quote: $$...$$ or $tag$...$tag$
			j := i + 1
			for j < n && sql[j] != '$' && isIdentPart(rune(sql[j])) {
				j++
			}
			if j < n && sql[j] == '$' {
				tag := sql[i : j+1]
				end := strings.Index(sql[j+1:], tag)
				if end < 0 {
					truncated = true
					emit(tkString, sql[j+1:], i)
					i = n
				} else {
					emit(tkString, sql[j+1:j+1+end], i)
					i = j + 1 + end + len(tag)
				}
				continue
			}
			emit(tkPunct, "$", i)
			i++
		case c == '$' && i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9':
			j := i + 1
			for j < n && sql[j] >= '0' && sql[j] <= '9' {
				j++
			}
			emit(tkPlaceholder, sql[i:j], i)
			i = j
		case c == '?':
			emit(tkPlaceholder, "?", i)
			i++
		case c == ':' && i+1 < n && sql[i+1] == ':':
			emit(tkPunct, "::", i)
			i += 2
		case c == ':' && i+1 < n && isIdentStart(rune(sql[i+1])) && !opts.JSON:
			j := i + 1
			for j < n && isIdentPart(rune(sql[j])) {
				j++
			}
			emit(tkPlaceholder, sql[i:j], i)
			i = j
		case c == '@' && i+1 < n && (isIdentStart(rune(sql[i+1])) || sql[i+1] == '@'):
			j := i + 1
			for j < n && (sql[j] == '@' || isIdentPart(rune(sql[j]))) {
				j++
			}
			emit(tkPlaceholder, sql[i:j], i)
			i = j
		case c == '%' && i+1 < n && (sql[i+1] == 's' || sql[i+1] == 'd'):
			emit(tkPlaceholder, sql[i:i+2], i)
			i += 2
		case c >= '0' && c <= '9' || (c == '.' && i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9' && !prevIsIdent(toks)):
			j := i
			if c == '0' && i+1 < n && (sql[i+1] == 'x' || sql[i+1] == 'X') {
				j = i + 2
				for j < n && isHex(sql[j]) {
					j++
				}
			} else {
				for j < n && sql[j] >= '0' && sql[j] <= '9' {
					j++
				}
				if j < n && sql[j] == '.' && j+1 < n && sql[j+1] >= '0' && sql[j+1] <= '9' {
					j++
					for j < n && sql[j] >= '0' && sql[j] <= '9' {
						j++
					}
				}
				if j < n && (sql[j] == 'e' || sql[j] == 'E') {
					k := j + 1
					if k < n && (sql[k] == '+' || sql[k] == '-') {
						k++
					}
					if k < n && sql[k] >= '0' && sql[k] <= '9' {
						for k < n && sql[k] >= '0' && sql[k] <= '9' {
							k++
						}
						j = k
					}
				}
			}
			// A word that starts with a digit and continues with letters is not a number but an identifier (like 1st_col); in practice rare, it is split as number + word.
			emit(tkNumber, sql[i:j], i)
			i = j
		default:
			r, size := utf8.DecodeRuneInString(sql[i:])
			// T-SQL temporary table names (#tmp, ##global) are an identifier; in MySQL '#' is a comment so it does not come here.
			if isIdentStart(r) || (r == '#' && i+1 < n && (sql[i+1] == '#' || isIdentStart(rune(sql[i+1])))) {
				j := i + size
				for j < n {
					r2, s2 := utf8.DecodeRuneInString(sql[j:])
					if !isIdentPart(r2) {
						break
					}
					j += s2
				}
				word := sql[i:j]
				// String prefixes: N'..', E'..', X'..', B'..', U&'..'
				if j < n && sql[j] == '\'' && len(word) == 1 && strings.ContainsAny(word, "NnEeXxBb") {
					s, next, ok := scanQuoted(sql, j, '\'', opts.BackslashEscapes || word == "E" || word == "e")
					if !ok {
						truncated = true
					}
					emit(tkString, s, i)
					i = next
					continue
				}
				if len(word) > maxIdentLen {
					word = word[:maxIdentLen]
				}
				emit(tkIdent, word, i)
				i = j
				continue
			}
			// Operators
			if i+1 < n {
				two := sql[i : i+2]
				switch two {
				case "<>", "!=", "<=", ">=", "||", "->", "=>", ":=":
					if two == "->" && i+2 < n && sql[i+2] == '>' {
						emit(tkPunct, "->>", i)
						i += 3
						continue
					}
					emit(tkPunct, two, i)
					i += 2
					continue
				}
			}
			emit(tkPunct, string(sql[i]), i)
			i++
		}
		if len(toks) >= maxTokens {
			truncated = true
			break
		}
	}
	return toks, truncated
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func prevIsIdent(toks []token) bool {
	if len(toks) == 0 {
		return false
	}
	k := toks[len(toks)-1].kind
	return k == tkIdent || k == tkQuotedIdent
}

// bracketIdentAt: if sql[i] == '[' says whether it is a T-SQL bracketed identifier (e.g. [Customer Name]) or an array index (a[1]).
func bracketIdentAt(sql string, i int) bool {
	if i > 0 {
		p := sql[i-1]
		if isIdentPart(rune(p)) || p == ')' || p == ']' || p == '"' || p == '`' {
			return false // an array index like a[1]
		}
	}
	end := strings.IndexByte(sql[i+1:], ']')
	if end <= 0 || end > maxIdentLen {
		return false
	}
	inner := sql[i+1 : i+1+end]
	r, _ := utf8.DecodeRuneInString(inner)
	if !isIdentStart(r) {
		return false
	}
	return !strings.ContainsAny(inner, "'\",()[]")
}

// scanQuoted reads from the opening quote at sql[start] to the closing one; a doubled quote (") is an escape, and a backslash too if requested. If no closing is found ok=false and
// the remaining text counts as content.
func scanQuoted(sql string, start int, quote byte, backslash bool) (content string, next int, ok bool) {
	n := len(sql)
	var b strings.Builder
	i := start + 1
	for i < n {
		c := sql[i]
		if backslash && c == '\\' && i+1 < n {
			b.WriteByte(sql[i+1])
			i += 2
			continue
		}
		if c == quote {
			if i+1 < n && sql[i+1] == quote {
				b.WriteByte(quote)
				i += 2
				continue
			}
			return b.String(), i + 1, true
		}
		b.WriteByte(c)
		i++
	}
	return b.String(), n, false
}
