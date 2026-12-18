// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import "regexp"

// Replacing personal data in free text with a token (2.0.139 D1): stored agent steps, person ticket mail.
//
// The boundary is a DIGIT, NOT a word boundary (\b): in an escaped regular expression such as "~(?i)\b10000000146\b", in JSON-escaped text (\\b, \n),
// and adjacent to a letter or _, an 11-digit national ID number is masked as well. 11 digits that are part of a longer digit run (e.g. a 22-digit number)
// are not counted as an ID.

var (
	digitRunRe = regexp.MustCompile(`[0-9]+`)
	// E-mail: the @ may not only be plain but also URL-encoded (%40) and JSON-escaped (@).
	freeEmailRe = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+(?:@|%40|\\u0040)[a-z0-9.\-]+\.[a-z]{2,}`)
)

// ReplaceTCKN replaces with repl every complete digit run in the text that is 11 digits and passes the T.C. national ID algorithm.
func ReplaceTCKN(text, repl string) string {
	return digitRunRe.ReplaceAllStringFunc(text, func(m string) string {
		if len(m) == 11 && TCKN(m) {
			return repl
		}
		return m
	})
}

// ReplaceEmails replaces the e-mail addresses in the text (plain, or written as %40 or @) with repl.
func ReplaceEmails(text, repl string) string {
	return freeEmailRe.ReplaceAllString(text, repl)
}

// ReplaceDelimited replaces every match of re with repl if there is no digit before and after it and ok(m) is true (a digit boundary instead of a word boundary
// for checksummed formats such as card, IBAN).
func ReplaceDelimited(text string, re *regexp.Regexp, repl string, ok func(string) bool) string {
	idx := re.FindAllStringIndex(text, -1)
	if idx == nil {
		return text
	}
	isDigit := func(i int) bool { return i >= 0 && i < len(text) && text[i] >= '0' && text[i] <= '9' }
	out := make([]byte, 0, len(text))
	last := 0
	for _, p := range idx {
		m := text[p[0]:p[1]]
		if isDigit(p[0]-1) || isDigit(p[1]) || !ok(m) {
			continue
		}
		out = append(out, text[last:p[0]]...)
		out = append(out, repl...)
		last = p[1]
	}
	out = append(out, text[last:]...)
	return string(out)
}
