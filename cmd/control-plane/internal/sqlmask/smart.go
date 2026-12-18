// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sqlmask

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/sensitive"
)

// Smart masking (2.0.98): in the SQL that goes to the model (the in-app AI provider or the MCP client) every value is replaced, instead of the value itself, with a token that says its
// type/format: '<TCKN>', '<EMAIL>', '<IBAN>', '<CARD>', '<PHONE>', '<IP>', '<DATE>', '<UUID>',
// '<TEXT len=8>', <NUM>, <NUM len=11>. Attack traces are preserved: if the value contains pieces such as a quote, comment, ;, UNION/SELECT, OR/AND equality, SLEEP,
// xp_, 0x..., the token says so ('<TEXT len=17 contains: quote, OR, comment>'). If the same value appears more than once in a statement the tokens are marked with the same #n: 1=1 -> <NUM #1>=<NUM #1> (equality/tautology is recognized, the value is not visible). Identifiers,
// keywords and structure stay as they are; of comments only the presence and length remain. It is deterministic and single-pass.
//
// Mask (the ingest policy's "masked record") does not change: it masks the stored record with '?'; Smart is only for the copy that goes to the model.

// ColumnClass converts a column name (lowercase, without table prefix) to a sensitive data class (the class in the catalog; "" if none).
type ColumnClass func(column string) string

// SmartResult is the result of smart masking.
type SmartResult struct {
	SQL     string
	Changed bool
	// Signals: the attack traces found in the values and structure (ordered, unique): quote, comment, semicolon, UNION, SELECT, OR, AND,
	// tautology, time-delay, xp_, hex, char-func, schema-probe, xss, multi-statement.
	Signals []string
	// Literals: the number of values masked.
	Literals int
}

type smartLit struct {
	kind  byte   // 's' text, 'n' number, 'h' 0x..., 'd' dollar-quoted body
	value string // unquoted content
	col   string // the column the value is compared with (if any)
	token string // the token produced (unquoted)
	dq    bool   // double-quoted value (MySQL/JSON): written with double quotes in the output
	raw   string // the value's original spelling (with its quotes): only in sensitive-value mode, a non-sensitive value is written back like this
}

type smartSeg struct {
	text string
	lit  *smartLit
}

// Smart masks sql smartly (dialect unknown). class may be nil.
func Smart(sql string, class ColumnClass) SmartResult {
	return SmartDialect(sql, class, DialectUnknown)
}

// SmartDialect is the form of Smart that takes a dialect (SEC-05 #13).
func SmartDialect(sql string, class ColumnClass, d Dialect) SmartResult {
	return smart(sql, class, d, false)
}

// SensitiveDialect is Smart's "sensitive values only" mode (2.0.139, person ticket e-mail): it uses the same lexer and the same type detection
// (TCKN algorithm, Luhn, IBAN mod 97, e-mail, phone; every value compared with a column of a sensitive class in the catalog), but ONLY a value that turns out
// sensitive is replaced with a token ('<TCKN>', '<EMAIL>' ...); other values, comments and structure stay in their original spelling (verbatim). The traces (Signals)
// are the same as in Smart.
func SensitiveDialect(sql string, class ColumnClass, d Dialect) SmartResult {
	return smart(sql, class, d, true)
}

// Free text scan (sensitive-value mode, 2.0.139 owner rule: "if there is a TC ID in the SQL it appears masked in the mail"): comments, text not counted as a value
// and the inside of values that do not turn out sensitive are scanned with the same validators (TCKN algorithm, Luhn, IBAN mod 97, e-mail, a phone starting with +);
// a value found is replaced with a token, the rest stays as is. The boundary is a DIGIT, not a word boundary (2.0.139 D1): in an escaped regular expression such as '\b10000000146\b',
// and adjacent to a letter or _, a value that passes the check is masked (a name like t10000000146 too: over-masking rather than leaking); 11 digits that are part of a longer
// digit run are not masked.
var (
	freeIBANRe  = regexp.MustCompile(`[A-Z]{2}\d{2}(?:[ ]?[A-Z0-9]){11,30}`)
	freeCardRe  = regexp.MustCompile(`\d(?:[ \-]?\d){12,18}`)
	freePhoneRe = regexp.MustCompile(`\+\d[\d ().\-]{8,18}\d`)
)

func scrubText(t string) string {
	if t == "" {
		return t
	}
	t = sensitive.ReplaceEmails(t, "<EMAIL>")
	t = sensitive.ReplaceDelimited(t, freeIBANRe, "<IBAN>", sensitive.IBAN)
	t = sensitive.ReplaceTCKN(t, "<TCKN>")
	t = sensitive.ReplaceDelimited(t, freeCardRe, "<CARD>", sensitive.CardNumber)
	return freePhoneRe.ReplaceAllStringFunc(t, func(m string) string {
		if phoneDigits(m) {
			return "<PHONE>"
		}
		return m
	})
}

// sensitiveKinds: the token kinds that are masked in sensitive-value mode (the first word of the token).
var sensitiveKinds = map[string]bool{"TCKN": true, "IBAN": true, "CARD": true, "EMAIL": true, "PHONE": true}

// sensitiveToken: does the token describe a sensitive value (a type or a catalog class).
func sensitiveToken(tok string) bool {
	if strings.Contains(tok, " class=") {
		return true
	}
	f := strings.Fields(tok)
	return len(f) > 0 && sensitiveKinds[f[0]]
}

func smart(sql string, class ColumnClass, d Dialect, sensitiveOnly bool) SmartResult {
	if sql == "" {
		return SmartResult{SQL: sql}
	}
	var segs []smartSeg
	var plain []byte
	flush := func() {
		if len(plain) > 0 {
			segs = append(segs, smartSeg{text: string(plain)})
			plain = plain[:0]
		}
	}
	addLit := func(l *smartLit) {
		l.col = lastColumn(segs, plain)
		flush()
		segs = append(segs, smartSeg{lit: l})
	}
	signals := map[string]bool{}
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '-' && i+1 < n && sql[i+1] == '-': // line comment: its presence and length remain
			j := i
			for j < n && sql[j] != '\n' {
				j++
			}
			if sensitiveOnly {
				plain = append(plain, sql[i:j]...)
			} else {
				plain = append(plain, commentToken("--", sql[i+2:j], "")...)
			}
			i = j
		case c == '/' && i+1 < n && sql[i+1] == '*': // blok yorum
			j := i + 2
			for j+1 < n && !(sql[j] == '*' && sql[j+1] == '/') {
				j++
			}
			body := sql[i+2 : min(j, n)]
			j += 2
			if j > n {
				j = n
			}
			if sensitiveOnly {
				plain = append(plain, sql[i:j]...)
			} else {
				plain = append(plain, commentToken("/*", body, "*/")...)
			}
			i = j
		case c == '"' && dqIsString(sql, i, d): // a double quote that is a value in the dialect (MySQL, JSON)
			end := skipDoubleQuoted(sql, i, d != DialectANSI)
			body := sql[i+1 : end]
			if strings.HasSuffix(body, `"`) && end-1 > i {
				body = body[:len(body)-1]
			}
			body = strings.ReplaceAll(strings.ReplaceAll(body, `""`, `"`), `\"`, `"`)
			addLit(&smartLit{kind: 's', value: body, dq: true, raw: sql[i:end]})
			i = end
		case (c == 'q' || c == 'Q' || c == 'n' || c == 'N') && isQQuote(sql, i): // Oracle q'[...]'
			p, end, _ := oracleQQuote(sql, i)
			plain = append(plain, sql[i:i+p]...)
			body := sql[i+p+2 : max(i+p+2, min(end-2, len(sql)))]
			addLit(&smartLit{kind: 's', value: body, raw: sql[min(i+p, len(sql)):min(end, len(sql))]})
			i = end
		case c == '"' || c == '`' || c == '[' && bracketIdent(sql, i): // a quoted identifier: as is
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
			plain = append(plain, sql[i:j]...)
			i = j
		case c == '\'':
			backslash := backslashEscapes(sql, i, d)
			end := skipQuoted(sql, i, backslash)
			body := sql[i+1 : end]
			if strings.HasSuffix(body, "'") && end <= n && end-1 > i {
				body = body[:len(body)-1]
			}
			body = strings.ReplaceAll(body, "''", "'")
			if backslash {
				body = strings.ReplaceAll(body, `\'`, "'")
			}
			addLit(&smartLit{kind: 's', value: body, raw: sql[i:end]})
			i = end
		case c == '$' && i+1 < n && (sql[i+1] == '$' || identStart(sql[i+1])) && (i == 0 || !identByte(sql[i-1])):
			if end, ok := dollarQuoted(sql, i); ok {
				addLit(&smartLit{kind: 'd', value: dollarBody(sql[i:end]), raw: sql[i:end]})
				i = end
				continue
			}
			plain = append(plain, c)
			i++
		case isDigit(c) && (i == 0 || !identByte(sql[i-1]) && sql[i-1] != '$' && sql[i-1] != ':' && sql[i-1] != '@'):
			j := skipNumber(sql, i)
			kind := byte('n')
			if j-i > 2 && (sql[i+1] == 'x' || sql[i+1] == 'X') {
				kind = 'h'
			}
			addLit(&smartLit{kind: kind, value: sql[i:j], raw: sql[i:j]})
			i = j
		case c == '.' && i+1 < n && isDigit(sql[i+1]) && (i == 0 || !identByte(sql[i-1])):
			j := skipNumber(sql, i)
			addLit(&smartLit{kind: 'n', value: sql[i:j], raw: sql[i:j]})
			i = j
		default:
			plain = append(plain, c)
			i++
		}
	}
	flush()

	// If the same value appears more than once in a statement (1=1, 'a'='a') the tokens get a shared #n.
	count := map[string]int{}
	lits := 0
	for _, s := range segs {
		if s.lit != nil {
			count[string(s.lit.kind)+s.lit.value]++
			lits++
		}
	}
	ref := map[string]int{}
	// full: the text in which every value is tokenized (the Smart output; the tautology trace is searched on it). b: the returned text -- in Smart the same as full,
	// in sensitive-value mode the original text with only the sensitive values tokenized.
	var b, full strings.Builder
	for _, s := range segs {
		if s.lit == nil {
			if sensitiveOnly {
				b.WriteString(scrubText(s.text)) // comments and text not counted as a value: a sensitive value inside is masked too
			} else {
				b.WriteString(s.text)
			}
			full.WriteString(s.text)
			continue
		}
		l := s.lit
		tok, sig := literalToken(l, class)
		for _, x := range sig {
			signals[x] = true
		}
		keep := sensitiveOnly && !sensitiveToken(tok)
		if k := string(l.kind) + l.value; count[k] > 1 {
			if ref[k] == 0 {
				ref[k] = len(ref) + 1
			}
			tok += " #" + strconv.Itoa(ref[k])
		}
		var w string
		if l.dq {
			w = "\"<" + tok + ">\""
		} else if l.kind == 's' || l.kind == 'd' {
			w = "'<" + tok + ">'"
		} else {
			w = "<" + tok + ">"
		}
		full.WriteString(w)
		if keep {
			b.WriteString(scrubText(l.raw)) // a sensitive value embedded in a non-sensitive value (or an unclosed quote)
		} else {
			b.WriteString(w)
		}
	}
	out := b.String()
	if hasTokenTautology(full.String()) {
		signals["tautology"] = true
	}
	if multiStatement(segs) {
		signals["multi-statement"] = true
	}
	// Traces in the structure (outside values): time delay, xp_/sp_executesql, schema probing -- they already show up as identifiers, and are also given as a
	// flag.
	structure := plainText(segs)
	for _, c := range attackChecks {
		if (c.name == "time-delay" || c.name == "xp_" || c.name == "schema-probe") && c.re.MatchString(structure) {
			signals[c.name] = true
		}
	}
	res := SmartResult{SQL: out, Changed: out != sql, Literals: lits}
	for k := range signals {
		res.Signals = append(res.Signals, k)
	}
	sort.Strings(res.Signals)
	return res
}

// tautologyRe: equality with two tokens (<NUM #1>=<NUM #1>, '<TEXT len=1 #2>' = '<TEXT len=1 #2>'); the equality of the #n's is tested separately
// (Go regular expressions have no backreference).
var tautologyRe = regexp.MustCompile(`<[^<>]*?#(\d+)>'?\s*(?:=|<=|>=|(?i:like))\s*'?<[^<>]*?#(\d+)>`)

func hasTokenTautology(s string) bool {
	for _, m := range tautologyRe.FindAllStringSubmatch(s, -1) {
		if m[1] == m[2] {
			return true
		}
	}
	return false
}

// literalToken produces the value's token and the attack traces in it.
func literalToken(l *smartLit, class ColumnClass) (string, []string) {
	var tok string
	var sig []string
	cls := ""
	if class != nil && l.col != "" {
		cls = class(l.col)
	}
	switch l.kind {
	case 'h':
		tok, sig = "HEX len="+strconv.Itoa(len(l.value)-2), []string{"hex"}
	case 'n':
		tok = numberToken(l.value)
	default:
		sig = attackSignals(l.value)
		if len(sig) > 0 {
			tok = "TEXT len=" + strconv.Itoa(utf8.RuneCountInString(l.value)) + " contains: " + strings.Join(sig, ", ")
		} else {
			tok = textToken(l.value)
		}
	}
	if cls != "" {
		tok += " class=" + cls
	}
	return tok, sig
}

func numberToken(v string) string {
	d := strings.TrimLeft(v, "0")
	if strings.ContainsAny(v, ".eE") {
		return "NUM"
	}
	switch {
	case len(v) == 11 && sensitive.TCKN(v):
		return "TCKN"
	case len(v) >= 13 && len(v) <= 19 && sensitive.CardNumber(v):
		return "CARD"
	case len(d) > 6:
		return "NUM len=" + strconv.Itoa(len(v))
	}
	return "NUM"
}

var (
	emailRe = regexp.MustCompile(`^[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}$`)
	ipv4Re  = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$`)
	uuidRe  = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	dateRe  = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}([ T]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+\-]\d{2}:?\d{2})?)?|\d{2}[./]\d{2}[./]\d{4}( \d{2}:\d{2}(:\d{2})?)?)$`)
	phoneRe = regexp.MustCompile(`^\+?[\d\s().\-]{10,20}$`)
	digits  = regexp.MustCompile(`^\d+$`)
	ibanRe  = regexp.MustCompile(`^[A-Za-z]{2}\d{2}[A-Za-z0-9 ]{11,40}$`)
)

// textToken: the type (format) of the quoted value; if unknown, the length.
func textToken(v string) string {
	t := strings.TrimSpace(v)
	switch {
	case t == "":
		return "EMPTY"
	case digits.MatchString(t) && len(t) == 11 && sensitive.TCKN(t):
		return "TCKN"
	case ibanRe.MatchString(t) && sensitive.IBAN(t):
		return "IBAN"
	case sensitive.CardNumber(t):
		return "CARD"
	case emailRe.MatchString(t):
		return "EMAIL"
	case uuidRe.MatchString(t):
		return "UUID"
	case isIPv4(t):
		return "IP"
	case dateRe.MatchString(t):
		return "DATE"
	case digits.MatchString(t):
		if len(t) > 6 {
			return "NUM len=" + strconv.Itoa(len(t))
		}
		return "NUM"
	case phoneRe.MatchString(t) && phoneDigits(t):
		return "PHONE"
	}
	return "TEXT len=" + strconv.Itoa(utf8.RuneCountInString(v))
}

func isIPv4(s string) bool {
	m := ipv4Re.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	for _, p := range m[1:] {
		if n, _ := strconv.Atoi(p); n > 255 {
			return false
		}
	}
	return true
}

func phoneDigits(s string) bool {
	d := 0
	for i := 0; i < len(s); i++ {
		if isDigit(s[i]) {
			d++
		}
	}
	return d >= 10 && d <= 15
}

// attackSignals: SQL/command pieces inside the value (only their names, instead of the value itself). The order is fixed.
var attackChecks = []struct {
	name string
	re   *regexp.Regexp
}{
	{"quote", regexp.MustCompile(`['"]`)},
	{"comment", regexp.MustCompile(`--|/\*|\*/|#\s*$`)},
	{"semicolon", regexp.MustCompile(`;`)},
	{"UNION", regexp.MustCompile(`(?i)\bunion\b`)},
	{"SELECT", regexp.MustCompile(`(?i)\bselect\b`)},
	{"INSERT", regexp.MustCompile(`(?i)\binsert\s+into\b`)},
	{"UPDATE", regexp.MustCompile(`(?i)\bupdate\b\s+\S+\s+set\b`)},
	{"DELETE", regexp.MustCompile(`(?i)\bdelete\s+from\b`)},
	{"DROP", regexp.MustCompile(`(?i)\bdrop\s+(table|database|user|schema|view)\b`)},
	{"EXEC", regexp.MustCompile(`(?i)\bexec(ute)?\b\s*[(\w]`)},
	{"OR", regexp.MustCompile(`(?i)\bor\b\s*['"(]?\s*[\w'"]+\s*['")]?\s*(=|like|>|<|\bis\b)`)},
	{"AND", regexp.MustCompile(`(?i)\band\b\s*['"(]?\s*[\w'"]+\s*['")]?\s*(=|like|>|<)`)},
	{"tautology", regexp.MustCompile(`(?i)(\b(\w+)\s*=\s*(\w+)\b|'(\w*)'\s*=\s*'(\w*)')`)},
	{"time-delay", regexp.MustCompile(`(?i)\b(sleep|benchmark|pg_sleep|waitfor\s+delay|dbms_lock\.sleep|dbms_pipe\.receive_message)\b`)},
	{"xp_", regexp.MustCompile(`(?i)\b(xp_\w+|sp_executesql|sp_oacreate)\b`)},
	{"hex", regexp.MustCompile(`(?i)\b0x[0-9a-f]{4,}\b`)},
	{"char-func", regexp.MustCompile(`(?i)\b(char|chr|nchar|concat|ascii|substring|substr)\s*\(`)},
	{"schema-probe", regexp.MustCompile(`(?i)(@@version|information_schema|\bsys\.\w+|\bpg_catalog\b|\bmysql\.user\b|\bv\$\w+|\ball_tables\b)`)},
	{"xss", regexp.MustCompile(`(?i)(<\s*script|javascript:|\bon\w+\s*=|<\s*img[^>]*src)`)},
}

func attackSignals(v string) []string {
	var out []string
	for _, c := range attackChecks {
		if c.name == "tautology" {
			if hasTautology(v) {
				out = append(out, c.name)
			}
			continue
		}
		if c.re.MatchString(v) {
			out = append(out, c.name)
		}
	}
	return out
}

// hasTautology: an equality inside the value whose two sides are the same (1=1, 'a'='a', x=x) -- meaningful only if the value has other SQL traces, but it is still
// given as a separate flag.
var eqRe = regexp.MustCompile(`(?i)'?(\w+)'?\s*=\s*'?(\w+)'?`)

func hasTautology(v string) bool {
	for _, m := range eqRe.FindAllStringSubmatch(v, -1) {
		if strings.EqualFold(m[1], m[2]) {
			return true
		}
	}
	return false
}

func commentToken(open, body, closer string) string {
	n := utf8.RuneCountInString(strings.TrimSpace(body))
	if n == 0 {
		return open + closer
	}
	if closer == "" {
		return open + " <comment len=" + strconv.Itoa(n) + ">"
	}
	return open + " <comment len=" + strconv.Itoa(n) + "> " + closer
}

func dollarBody(s string) string {
	j := strings.IndexByte(s[1:], '$')
	if j < 0 {
		return s
	}
	tag := s[:j+2]
	body := strings.TrimPrefix(s, tag)
	return strings.TrimSuffix(body, tag)
}

// lastColumn: the column name in the "column op" / "column IN (" pattern right before the value (lowercase, last part).
var colBefore = regexp.MustCompile(`(?i)([A-Za-z_][\w$#]*)["\x60\]]?\s*(=|<>|!=|<=|>=|<|>|\blike\b|\bilike\b|\bin\s*\(\s*(?:[^()]*,\s*)?)\s*$`)

func lastColumn(segs []smartSeg, plain []byte) string {
	tail := string(plain)
	if len(tail) < 64 {
		// Join with the previous plain parts (the IN list stays between the values).
		for i := len(segs) - 1; i >= 0 && len(tail) < 64; i-- {
			if segs[i].lit != nil {
				tail = "0" + tail
				continue
			}
			tail = segs[i].text + tail
		}
	}
	m := colBefore.FindStringSubmatch(tail)
	if m == nil {
		return ""
	}
	return strings.ToLower(m[1])
}

// plainText: the structure text with values filled in with 0.
func plainText(segs []smartSeg) string {
	var b strings.Builder
	for _, s := range segs {
		if s.lit != nil {
			b.WriteString("0")
			continue
		}
		b.WriteString(s.text)
	}
	return b.String()
}

// multiStatement: is there another command after a ; outside the values.
func multiStatement(segs []smartSeg) bool {
	t := strings.TrimSpace(plainText(segs))
	i := strings.IndexByte(t, ';')
	return i >= 0 && strings.TrimSpace(strings.Trim(t[i:], "; \n\t")) != ""
}
