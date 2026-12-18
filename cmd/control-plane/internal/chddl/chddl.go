// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package chddl

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// In the SFTP ClickHouse stream the table definition comes from the backup file: someone who can write to the backup location can change a stream encrypted with the default passphrase.
// For this reason the definition is checked not with text patterns but by being split into tokens (SEC-02 #11): every byte falls into a token,
// a comment, a second command or an unrecognized symbol is rejected; the structure is CREATE TABLE name (columns) ENGINE = <MergeTree family>[(...)] and only the
// PARTITION BY / PRIMARY KEY / ORDER BY / SAMPLE BY / TTL / SETTINGS / COMMENT clauses. The engine name must be unquoted and from the allow list
// (a name inside text or quoted like `URL` does not count); SETTINGS carries only the allowed settings with numeric values (no disk,
// storage_policy...); TTL cannot move data to a disk/volume; no expression can contain SELECT/FROM or a function that reaches outside (url, s3, file, remote,
// dictGet...).

// chRestoreEngines are the engines that can be set up from a backup (replication is removed beforehand).
var chRestoreEngines = map[string]bool{
	"MergeTree": true, "ReplacingMergeTree": true, "SummingMergeTree": true, "AggregatingMergeTree": true,
	"CollapsingMergeTree": true, "VersionedCollapsingMergeTree": true, "GraphiteMergeTree": true,
}

// chRestoreSettings are the table settings that may remain in the definition in the backup; their values are only numbers.
var chRestoreSettings = map[string]bool{
	"index_granularity": true, "index_granularity_bytes": true, "min_index_granularity_bytes": true,
	"enable_mixed_granularity_parts": true, "min_bytes_for_wide_part": true, "min_rows_for_wide_part": true,
	"ttl_only_drop_parts": true, "allow_nullable_key": true, "merge_with_ttl_timeout": true,
}

// chDDLDeniedWords are the keywords that cannot appear in any expression of the definition (subquery, second clause, setting).
var chDDLDeniedWords = map[string]bool{
	"SELECT": true, "FROM": true, "JOIN": true, "UNION": true, "INTO": true, "FORMAT": true, "SETTINGS": true, "WITH": true,
	"AS": true, "EMPTY": true, "CLONE": true, "PROJECTION": true,
}

// chDDLDeniedFuncs are the functions that reach outside (network, file, another table/dictionary); the names are compared in lowercase.
var chDDLDeniedFuncs = map[string]bool{
	"file": true, "url": true, "urlcluster": true, "s3": true, "s3cluster": true, "gcs": true, "cosn": true, "oss": true,
	"hdfs": true, "hdfscluster": true, "azureblobstorage": true, "azureblobstoragecluster": true, "mysql": true, "postgresql": true,
	"mongodb": true, "redis": true, "sqlite": true, "jdbc": true, "odbc": true, "remote": true, "remotesecure": true, "cluster": true,
	"clusterallreplicas": true, "executable": true, "dictionary": true, "input": true, "numbers": true, "numbers_mt": true, "zeros": true,
	"zeros_mt": true, "generaterandom": true, "merge": true, "view": true, "viewifpermitted": true, "values": true, "null": true,
	"format": true, "iceberg": true, "icebergs3": true, "deltalake": true, "hudi": true, "s3queue": true, "disk": true,
	"catboostevaluate": true, "modelevaluate": true, "joinget": true, "joingetornull": true,
}

// Options: which extra features the definition accepts. The zero value is the strictest mode (the SFTP stream).
type Options struct {
	// AllowTiering: tiered storage in the product's own tables (SETTINGS storage_policy = 'name', TTL ... TO VOLUME/DISK 'name'). The name can only be
	// letters, digits, "_" and "-"; no other setting or disk definition is accepted.
	AllowTiering bool
}

var chStorageNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type chTok struct {
	kind byte   // 'i' bare name, 'q' quoted name, 's' text, 'n' number, 'p' symbol
	text string // the form in the source for a bare name, symbol and number; the unquoted name for a quoted name
	pos  int
}

func (t chTok) word(w string) bool  { return t.kind == 'i' && strings.EqualFold(t.text, w) }
func (t chTok) punct(p string) bool { return t.kind == 'p' && t.text == p }
func (t chTok) name() bool          { return t.kind == 'i' || t.kind == 'q' }

func chIdentStart(c byte) bool { return c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') }
func chIdentChar(c byte) bool  { return chIdentStart(c) || (c >= '0' && c <= '9') }

// chLexDDL splits the definition into tokens; no byte other than whitespace stays outside a token.
func chLexDDL(s string) ([]chTok, error) {
	var out []chTok
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case chIdentStart(c):
			j := i
			for j < len(s) && chIdentChar(s[j]) {
				j++
			}
			out = append(out, chTok{'i', s[i:j], i})
			i = j
		case c >= '0' && c <= '9':
			j := i
			for j < len(s) && (chIdentChar(s[j]) || s[j] == '.') {
				j++
			}
			out = append(out, chTok{'n', s[i:j], i})
			i = j
		case c == '`' || c == '\'':
			var b strings.Builder
			j := i + 1
			for ; j < len(s); j++ {
				if s[j] == '\\' && j+1 < len(s) {
					j++
					b.WriteByte(s[j])
					continue
				}
				if s[j] == c {
					if j+1 < len(s) && s[j+1] == c {
						j++
						b.WriteByte(c)
						continue
					}
					break
				}
				b.WriteByte(s[j])
			}
			if j >= len(s) {
				return nil, errors.New("kapanmamış tırnak")
			}
			k := byte('s')
			if c == '`' {
				k = 'q'
			}
			out = append(out, chTok{k, b.String(), i})
			i = j + 1
		case (c == '-' && i+1 < len(s) && s[i+1] == '-') || (c == '/' && i+1 < len(s) && s[i+1] == '*'):
			return nil, errors.New("tanımda yorum var")
		case strings.IndexByte("()[],.=<>!+-*/%:?|", c) >= 0:
			out = append(out, chTok{'p', s[i : i+1], i})
			i++
		default:
			return nil, fmt.Errorf("izin verilmeyen karakter %q", c)
		}
	}
	return out, nil
}

// chMatchParen returns the position of the matching ")" if toks[open] is "(" (-1: none).
func chMatchParen(toks []chTok, open int) int {
	depth := 0
	for i := open; i < len(toks); i++ {
		switch {
		case toks[i].punct("(") || toks[i].punct("["):
			depth++
		case toks[i].punct(")") || toks[i].punct("]"):
			depth--
			if depth == 0 {
				return i
			}
			if depth < 0 {
				return -1
			}
		}
	}
	return -1
}

// chSplitTop splits the tokens at the outermost-level commas.
func chSplitTop(toks []chTok) [][]chTok {
	var out [][]chTok
	depth, start := 0, 0
	for i, t := range toks {
		switch {
		case t.punct("(") || t.punct("["):
			depth++
		case t.punct(")") || t.punct("]"):
			depth--
		case t.punct(",") && depth == 0:
			out = append(out, toks[start:i])
			start = i + 1
		}
	}
	return append(out, toks[start:])
}

// chCheckExpr checks that an expression has no subquery or function that reaches outside.
func chCheckExpr(toks []chTok) error {
	depth := 0
	for i, t := range toks {
		switch {
		case t.punct("(") || t.punct("["):
			depth++
		case t.punct(")") || t.punct("]"):
			depth--
		}
		if depth < 0 {
			return errors.New("ayraçlar dengesiz")
		}
		if t.kind == 'i' && chDDLDeniedWords[strings.ToUpper(t.text)] {
			return fmt.Errorf("%s kullanılamaz", strings.ToUpper(t.text))
		}
		if t.name() && i+1 < len(toks) && toks[i+1].punct("(") {
			f := strings.ToLower(t.text)
			if chDDLDeniedFuncs[f] || strings.HasPrefix(f, "dict") {
				return fmt.Errorf("%s işlevi kullanılamaz", t.text)
			}
		}
	}
	if depth != 0 {
		return errors.New("ayraçlar dengesiz")
	}
	return nil
}

// chClauseAt returns the name of the table clause that starts at toks[i] and how many tokens it has (0: not a clause start).
func chClauseAt(toks []chTok, i int) (string, int) {
	two := func(a, b string) bool { return i+1 < len(toks) && toks[i].word(a) && toks[i+1].word(b) }
	switch {
	case two("PARTITION", "BY"):
		return "PARTITION BY", 2
	case two("PRIMARY", "KEY"):
		return "PRIMARY KEY", 2
	case two("ORDER", "BY"):
		return "ORDER BY", 2
	case two("SAMPLE", "BY"):
		return "SAMPLE BY", 2
	case toks[i].word("TTL"):
		return "TTL", 1
	case toks[i].word("SETTINGS"):
		return "SETTINGS", 1
	case toks[i].word("COMMENT"):
		return "COMMENT", 1
	}
	return "", 0
}

func chCheckClause(name string, body []chTok, o Options) error {
	if len(body) == 0 {
		return fmt.Errorf("%s boş", name)
	}
	switch name {
	case "COMMENT":
		if len(body) != 1 || body[0].kind != 's' {
			return errors.New("COMMENT yalnız bir metin olabilir")
		}
		return nil
	case "SETTINGS":
		for _, kv := range chSplitTop(body) {
			if o.AllowTiering && len(kv) == 3 && kv[0].word("storage_policy") && kv[1].punct("=") && kv[2].kind == 's' && chStorageNameRE.MatchString(kv[2].text) {
				continue
			}
			if len(kv) != 3 || kv[0].kind != 'i' || !kv[1].punct("=") || kv[2].kind != 'n' || !chRestoreSettings[strings.ToLower(kv[0].text)] {
				return errors.New("SETTINGS'te izin verilmeyen ayar (yalnız index_granularity gibi sayısal tablo ayarları)")
			}
		}
		return nil
	case "TTL":
		for i, t := range body {
			if t.word("TO") || t.word("DISK") || t.word("VOLUME") {
				// "... TO VOLUME 'name'" / "... TO DISK 'name'": hot -> cold movement in the product's own tables. Accepted only at the end of the expression, with a single
				// safe name and only in a local backup restore (AllowTiering).
				if o.AllowTiering && t.word("TO") && i+3 == len(body) && (body[i+1].word("VOLUME") || body[i+1].word("DISK")) && body[i+2].kind == 's' && chStorageNameRE.MatchString(body[i+2].text) {
					return chCheckExpr(body[:i])
				}
				return errors.New("TTL veriyi bir diske ya da hacme taşıyamaz")
			}
		}
	}
	return chCheckExpr(body)
}

// Check checks a single "CREATE TABLE [db.]name (columns) ENGINE = <MergeTree family> ..." definition as a whole (replication must have been removed
// beforehand). If accepted it returns the position of the opening parenthesis of the column list.
func Check(ddl string, o Options) (int, error) {
	notCreate := errors.New("yedekteki tanım bir CREATE TABLE değil")
	toks, err := chLexDDL(ddl)
	if err != nil {
		return 0, fmt.Errorf("yedekteki tanım kabul edilmedi: %w", err)
	}
	if len(toks) < 3 || !toks[0].word("CREATE") || !toks[1].word("TABLE") || !toks[2].name() {
		return 0, notCreate
	}
	i := 3
	if i+1 < len(toks) && toks[i].punct(".") && toks[i+1].name() {
		i += 2
	}
	if i >= len(toks) || !toks[i].punct("(") {
		return 0, notCreate
	}
	open := i
	reject := func(why string) (int, error) {
		return 0, fmt.Errorf("yedekteki tanım kabul edilmedi (yalnız MergeTree tabloları geri kurulur): %s", why)
	}
	end := chMatchParen(toks, open)
	if end < 0 {
		return reject("ayraçlar dengesiz")
	}
	for _, el := range chSplitTop(toks[open+1 : end]) {
		if len(el) < 2 || !el[0].name() {
			return reject("sütun tanımı okunamadı")
		}
		if el[0].kind == 'i' && !el[0].word("INDEX") {
			// ClickHouse always writes column names quoted; the first unquoted token can only be INDEX (no PROJECTION, CONSTRAINT...).
			return reject(el[0].text + " kullanılamaz")
		}
		if err := chCheckExpr(el[1:]); err != nil {
			return reject(err.Error())
		}
	}
	j := end + 1
	if j+2 >= len(toks) || !toks[j].word("ENGINE") || !toks[j+1].punct("=") || toks[j+2].kind != 'i' || !chRestoreEngines[toks[j+2].text] {
		return reject("motor MergeTree ailesinden değil")
	}
	j += 3
	if j < len(toks) && toks[j].punct("(") {
		e := chMatchParen(toks, j)
		if e < 0 {
			return reject("ayraçlar dengesiz")
		}
		if err := chCheckExpr(toks[j+1 : e]); err != nil {
			return reject(err.Error())
		}
		j = e + 1
	}
	seen := map[string]bool{}
	for j < len(toks) {
		name, n := chClauseAt(toks, j)
		if n == 0 {
			return reject(fmt.Sprintf("beklenmeyen %q", toks[j].text))
		}
		if seen[name] {
			return reject(name + " iki kez")
		}
		seen[name] = true
		j += n
		k, depth := j, 0
		for ; k < len(toks); k++ {
			switch {
			case toks[k].punct("(") || toks[k].punct("["):
				depth++
			case toks[k].punct(")") || toks[k].punct("]"):
				depth--
			}
			if _, m := chClauseAt(toks, k); depth == 0 && m > 0 {
				break
			}
		}
		if err := chCheckClause(name, toks[j:k], o); err != nil {
			return reject(err.Error())
		}
		j = k
	}
	return toks[open].pos, nil
}
