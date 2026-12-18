// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The SINGLE upper/lower case rule of the report text filters (2.0.140; owner, 9 December: "case should not matter, both are the same for us").
//
// Rule: two texts are the same if they are equal after THIS folding: İ, I, ı -> i, the other letters to lowercase (including Ş/ş, Ç/ç, Ğ/ğ, Ö/ö, Ü/ü).
// So "İstanbul", "istanbul", "ISTANBUL" and "ıstanbul" find each other (the İ<->i, I<->ı and ASCII I<->i a Turkish user expects). The dotless
// ı finds i too: being tolerant in the search box is better than a false positive.
//
// In ClickHouse lowerUTF8/ILIKE/RE2 (?i) do not fold "İ" and "ı" (lab 24.3: lowerUTF8('İ')='İ', 'İ' ILIKE 'i' = 0), therefore:
//   - CONTAINS (substring): the column is not copied even once. For each i-letter in the searched term the options {i, ı, İ} are expanded
//     (positionCaseInsensitiveUTF8 already folds I<->i) and searched with multiSearchAnyCaseInsensitiveUTF8. If the term has no i-letter the old
//     positionCaseInsensitiveUTF8 stays as it is. Folding the column with translateUTF8+lowerUTF8 was 5-6 times slower in the lab (sql_query, 30 days:
//     4.7 s -> 27-33 s); expanding options is the same speed (7.0 s against 6.2-9.8 s).
//   - EXACT EQUALITY / != / group membership / % patterns: on narrow columns (user, IP, name) the column and the value are folded with the same SQL expression;
//     if the value has no letter at all (digits/punctuation: session no, IPv4) a plain "=" stays (the primary key/skip indexes are not broken).
//   - REGULAR EXPRESSION ("~"): always case-insensitive; every i-letter in the pattern becomes [iIıİ] (ıİ is added inside a class).
//
// This file is the single entry point: appendColumnPredicate (report filters, summary/archive pruning, question-answer "Open in report", report alarm,
// scheduled delivery, export use the same SQL), the search box (report_search.go) and the count mode always go through here.

// turkishIClass: the "i" class of the folding.
const turkishIClass = "iIıİ"

// foldTranslateFrom/To: the translateUTF8 mapping (İ, I, ı -> i); the lowercasing is done with lowerUTF8.
const (
	foldTranslateFrom = "İIı"
	foldTranslateTo   = "iii"
)

// foldSQL: the folded form of the expression (the column and the value are folded with the same expression; there is no copy of the rule on the Go side).
func foldSQL(expr string) string {
	return "lowerUTF8(translateUTF8(toString(" + expr + "), '" + foldTranslateFrom + "', '" + foldTranslateTo + "'))"
}

// hasCaseLetters: does the value have a letter that could differ in case? If not, plain equality gives the same result.
func hasCaseLetters(s string) bool {
	if strings.ContainsAny(s, turkishIClass) {
		return true
	}
	return strings.ToLower(s) != strings.ToUpper(s)
}

// maxTermVariants: the most spellings a term can be expanded to (3^4); beyond that the regular expression path is used.
const maxTermVariants = 81

// termVariants: the spellings with every i-letter in the term being {i, ı, İ}. If the term has no i-letter a single spelling (itself). ok=false: too many.
func termVariants(term string) (variants []string, k int, ok bool) {
	runes := []rune(term)
	for _, r := range runes {
		if strings.ContainsRune(turkishIClass, r) {
			k++
		}
	}
	if k == 0 {
		return []string{term}, 0, true
	}
	n := 1
	for i := 0; i < k; i++ {
		n *= 3
		if n > maxTermVariants {
			return nil, k, false
		}
	}
	variants = []string{""}
	for _, r := range runes {
		if !strings.ContainsRune(turkishIClass, r) {
			for i := range variants {
				variants[i] += string(r)
			}
			continue
		}
		next := make([]string, 0, len(variants)*3)
		for _, v := range variants {
			next = append(next, v+"i", v+"ı", v+"İ")
		}
		variants = next
	}
	return variants, k, true
}

// longestIFreeRun: the longest part of the term that contains no i-letter (for the pre-filter; at least 2 characters, otherwise "").
func longestIFreeRun(term string) string {
	best, cur := "", ""
	for _, r := range term {
		if strings.ContainsRune(turkishIClass, r) {
			cur = ""
			continue
		}
		cur += string(r)
		if utf8.RuneCountInString(cur) > utf8.RuneCountInString(best) {
			best = cur
		}
	}
	if utf8.RuneCountInString(best) < 2 {
		return ""
	}
	return best
}

// containsCond: "column contains term" (insensitive to case and Turkish i). col is a String expression or a lambda variable.
// Returns a single condition (the "len(c) == 1" rule of summary/archive pruning); bound values are appended to args in order.
func containsCond(col, term string) (string, []any) {
	variants, k, ok := termVariants(term)
	switch {
	case k == 0:
		return fmt.Sprintf("positionCaseInsensitiveUTF8(%s, ?) > 0", col), []any{term}
	case ok:
		// If there is an i-free part of at least 3 letters a single-needle SIMD search first eliminates rows, the multi-spelling search looks only at the remaining ones.
		if run := longestIFreeRun(term); utf8.RuneCountInString(run) >= 3 {
			return fmt.Sprintf("(positionCaseInsensitiveUTF8(%s, ?) > 0 AND multiSearchAnyCaseInsensitiveUTF8(%s, ?))", col, col), []any{run, variants}
		}
		return fmt.Sprintf("multiSearchAnyCaseInsensitiveUTF8(%s, ?)", col), []any{variants}
	}
	// Long term with many i-letters: regular expression; a cheap substring pre-filter (if any) eliminates rows first.
	re := ciRegex(regexp.QuoteMeta(term))
	if run := longestIFreeRun(term); run != "" {
		return fmt.Sprintf("(positionCaseInsensitiveUTF8(%s, ?) > 0 AND match(%s, ?))", col, col), []any{run, re}
	}
	return fmt.Sprintf("match(%s, ?)", col), []any{re}
}

// containsPrefilterTokens: word spellings for the regular expression's cheap pre-filter (a superset: the real filter is still match()). ok=false: the pre-filter
// cannot be built (too many spellings); the caller continues without it.
func containsPrefilterTokens(words []string) ([]string, bool) {
	var out []string
	for _, w := range words {
		v, _, ok := termVariants(w)
		if !ok {
			return nil, false
		}
		out = append(out, v...)
		if len(out) > 400 {
			return nil, false
		}
	}
	return out, true
}

// eqCond: exact equality, insensitive to case and Turkish i. If the value has no letter a plain "=".
func eqCond(col, val string) (string, []any) {
	if !hasCaseLetters(val) {
		return fmt.Sprintf("%s = ?", col), []any{val}
	}
	return fmt.Sprintf("%s = %s", foldSQL(col), foldSQL("?")), []any{val}
}

// neqCond: the opposite of eqCond (an empty column also counts as "not equal"; the same as the old "col != ?").
func neqCond(col, val string) (string, []any) {
	if !hasCaseLetters(val) {
		return fmt.Sprintf("%s != ?", col), []any{val}
	}
	return fmt.Sprintf("%s != %s", foldSQL(col), foldSQL("?")), []any{val}
}

// likeCond: LIKE pattern (% and _ wildcards) on the folded column, the pattern with the same folding.
func likeCond(col, pattern string) (string, []any) {
	return fmt.Sprintf("%s LIKE %s", foldSQL(col), foldSQL("?")), []any{pattern}
}

// anyOfEqCond: the column equals (folded) one of the values. If all values have no letters a plain IN.
func anyOfEqCond(col string, vals []string) (string, []any) {
	args := make([]any, len(vals))
	letters := false
	for i, v := range vals {
		args[i] = v
		letters = letters || hasCaseLetters(v)
	}
	if !letters {
		return fmt.Sprintf("%s IN (%s)", col, strings.TrimSuffix(strings.Repeat("?, ", len(vals)), ", ")), args
	}
	return fmt.Sprintf("%s IN (%s)", foldSQL(col), strings.TrimSuffix(strings.Repeat(foldSQL("?")+", ", len(vals)), ", ")), args
}

var iClassRe = "[" + turkishIClass + "]"

// ciRegex: the RE2 pattern becomes case-insensitive and Turkish-i-insensitive: with a (?i) prefix; every i-letter in the pattern [iIıİ]; if a character class contains i/I
// or a range covers i or I, ıİ is added to the class (a negated class too: [^i] -> [^iIıİ]). Escapes (\b, \s, \x{..}) stay as they are.
func ciRegex(p string) string {
	var b strings.Builder
	b.WriteString("(?i)")
	rs := []rune(p)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\' && i+1 < len(rs):
			b.WriteRune(r)
			i++
			b.WriteRune(rs[i])
			// \x{...} and \p{...}: copy the curly-brace group whole
			if (rs[i] == 'x' || rs[i] == 'p' || rs[i] == 'P' || rs[i] == 'Q') && i+1 < len(rs) && rs[i+1] == '{' {
				for i+1 < len(rs) {
					i++
					b.WriteRune(rs[i])
					if rs[i] == '}' {
						break
					}
				}
			}
		case r == '(' && i+1 < len(rs) && rs[i+1] == '?':
			// (?i) (?s) (?:...) (?P<name>...) (?i:...): the header of a flag/name group is copied as it is (the "i" inside is a flag, not a letter)
			b.WriteString("(?")
			i += 2
			for i < len(rs) {
				b.WriteRune(rs[i])
				if rs[i] == ':' || rs[i] == ')' || rs[i] == '>' {
					break
				}
				i++
			}
		case r == '[':
			j, cls := ciClass(rs, i)
			b.WriteString(cls)
			i = j
		case strings.ContainsRune(turkishIClass, r):
			b.WriteString(iClassRe)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ciClass: reads a character class starting with rs[start] == '['; returns the index where the class ends and its rewritten form.
func ciClass(rs []rune, start int) (int, string) {
	var body strings.Builder
	i := start + 1
	neg := false
	if i < len(rs) && rs[i] == '^' {
		neg = true
		i++
	}
	first := true
	needs := false
	var lastLit rune = -1
	for ; i < len(rs); i++ {
		r := rs[i]
		if r == ']' && !first {
			break
		}
		first = false
		switch {
		case r == '[' && i+1 < len(rs) && rs[i+1] == ':':
			// a POSIX class like [:alpha:]
			end := i
			for end+1 < len(rs) && !(rs[end] == ':' && rs[end+1] == ']') {
				end++
			}
			for k := i; k <= end+1 && k < len(rs); k++ {
				body.WriteRune(rs[k])
			}
			i = end + 1
			lastLit = -1
		case r == '\\' && i+1 < len(rs):
			body.WriteRune(r)
			i++
			body.WriteRune(rs[i])
			lastLit = -1
		case r == '-' && lastLit >= 0 && i+1 < len(rs) && rs[i+1] != ']':
			// range lastLit-hi
			hi := rs[i+1]
			if hi == '\\' && i+2 < len(rs) {
				body.WriteRune(r)
				body.WriteRune(hi)
				i += 2
				body.WriteRune(rs[i])
				needs = true // escaped end: be cautious
				lastLit = -1
				break
			}
			if (lastLit <= 'i' && 'i' <= hi) || (lastLit <= 'I' && 'I' <= hi) {
				needs = true
			}
			body.WriteRune(r)
			body.WriteRune(hi)
			i++
			lastLit = -1
		default:
			if strings.ContainsRune(turkishIClass, r) {
				needs = true
			}
			body.WriteRune(r)
			lastLit = r
		}
	}
	out := "["
	if neg {
		out += "^"
	}
	out += body.String()
	if needs {
		out += "ıİ"
	}
	out += "]"
	if i >= len(rs) { // unclosed class: leave the pattern as it is (RE2 gives an error; the same as the old behaviour)
		return len(rs) - 1, string(rs[start:])
	}
	return i, out
}
