// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package identnorm converts a database/operating system user name into the forms to be searched in the directory (2.0.121). The account directory resolver,
// the LDAP lookup and the ticket plan use the SAME function: "CORP\johndoe", "corp/johndoe", "johndoe@example.com", "'U1042'" -> "johndoe" / "U1042".
package identnorm

import (
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Rule is an optional extra rule specific to the customer (in settings): a prefix/suffix list and/or an RE2 pattern with a single capture group
// (e.g. `^[A-Z]+_(u\d+)$`). It is validated with Validate at save time.
type Rule struct {
	StripPrefixes []string `json:"strip_prefixes,omitempty"`
	StripSuffixes []string `json:"strip_suffixes,omitempty"`
	Regex         string   `json:"regex,omitempty"`
}

// Limits.
const (
	MaxRegexLen  = 200
	MaxListItems = 20
	MaxItemLen   = 64
	MaxNameLen   = 255
)

// Validate validates the rule; the error is a bilingual message (TR, EN).
func (r Rule) Validate() (tr, en string, ok bool) {
	if len(r.StripPrefixes) > MaxListItems || len(r.StripSuffixes) > MaxListItems {
		return "önek/sonek listesi çok uzun", "the prefix/suffix list is too long", false
	}
	for _, v := range append(append([]string{}, r.StripPrefixes...), r.StripSuffixes...) {
		if strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > MaxItemLen || strings.ContainsAny(v, "\r\n\x00") {
			return "önek/sonek boş, çok uzun ya da satır sonu içeriyor", "a prefix/suffix is empty, too long or contains a line break", false
		}
	}
	if r.Regex == "" {
		return "", "", true
	}
	if len(r.Regex) > MaxRegexLen {
		return "desen çok uzun", "the pattern is too long", false
	}
	re, err := regexp.Compile(r.Regex)
	if err != nil {
		return "desen geçersiz (RE2)", "the pattern is not valid (RE2)", false
	}
	if re.NumSubexp() != 1 {
		return "desenin tam olarak bir yakalama grubu olmalı", "the pattern must have exactly one capture group", false
	}
	return "", "", true
}

// ErrInvalid, an invalid rule.
var ErrInvalid = errors.New("identnorm: invalid rule")

var quotePairs = map[rune]rune{'"': '"', '\'': '\'', '[': ']', '(': ')', '<': '>', '`': '`'}

func unwrap(s string) string {
	for {
		s = strings.TrimSpace(s)
		r := []rune(s)
		if len(r) >= 2 {
			if c, ok := quotePairs[r[0]]; ok && r[len(r)-1] == c {
				s = string(r[1 : len(r)-1])
				continue
			}
		}
		return s
	}
}

func stripDomain(s string) string {
	if i := strings.LastIndexAny(s, `\/`); i >= 0 && i < len(s)-1 {
		s = s[i+1:]
	}
	return s
}

func stripAt(s string) string {
	if i := strings.Index(s, "@"); i > 0 {
		s = s[:i]
	}
	return s
}

func (r Rule) apply(s string) string {
	for _, p := range r.StripPrefixes {
		if p != "" && len(s) > len(p) && strings.EqualFold(s[:len(p)], p) {
			s = s[len(p):]
		}
	}
	for _, x := range r.StripSuffixes {
		if x != "" && len(s) > len(x) && strings.EqualFold(s[len(s)-len(x):], x) {
			s = s[:len(s)-len(x)]
		}
	}
	if r.Regex != "" && len(r.Regex) <= MaxRegexLen {
		if re, err := regexp.Compile(r.Regex); err == nil && re.NumSubexp() == 1 {
			if m := re.FindStringSubmatch(s); m != nil && strings.TrimSpace(m[1]) != "" {
				s = m[1]
			}
		}
	}
	return strings.TrimSpace(s)
}

// Forms gives the forms of a name to be tried, in order: first as it is (edges trimmed), then without quotes/parentheses, then
// with the DOMAIN\ and DOMAIN/ prefix dropped, then with the @domain suffix dropped, then both, then the customer rule (applied to every form). Repeats
// (case-insensitive) are dropped, the order first seen is kept; an empty or too long form is not given.
func Forms(raw string, rule Rule) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 4*MaxNameLen {
		return nil
	}
	base := []string{raw}
	u := unwrap(raw)
	d := stripDomain(u)
	a := stripAt(u)
	da := stripAt(d)
	base = append(base, u, d, a, da)
	cands := append([]string{}, base...)
	for _, b := range base {
		cands = append(cands, rule.apply(b))
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range cands {
		c = strings.TrimSpace(c)
		k := strings.ToLower(c)
		if c == "" || len(c) > MaxNameLen || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out
}

// Key is the comparison key (lowercase, trimmed).
func Key(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
