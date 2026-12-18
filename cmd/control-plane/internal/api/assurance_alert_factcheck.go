// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/humantime"
	"github.com/qubesight/control-plane/internal/llm"
)

// Fact check for the alarm explanation (fix120-c). 2.0.119 lab: the summary of the HANA off-hours alarm said "GRANT operations were also seen in the same session"
// but there was no GRANT in the evidence. Small and large models can "complete" a pattern in the evidence. The code checks that every SQL verb, object/user/address name and number
// in the summary and "why it matters" text the model wrote appears in the facts SENT to the model (alarm facts + Investigate evidence) (the same idea as the
// count check in the compliance summary, ValidateSummary). A sentence with an unsupported fact is dropped; if no sentence remains
// the explanation falls back to the rule-based text and says a visible note. The next steps are suggestions (may contain a verb): only names and numbers are checked.

var errExplainUnsupported = errL("asistanın metni, olgularda olmayan bir bilgi içerdiği için atıldı", "the assistant's text was dropped because it stated something that is not in the facts")

var (
	// Upper-case SQL verbs (ordinary lower-case words such as "grant access", "update" are not checked).
	reFactVerb = regexp.MustCompile(`\b(GRANT|REVOKE|CREATE|ALTER|DROP|TRUNCATE|DELETE|INSERT|UPDATE|SELECT|EXEC|EXECUTE|MERGE|DENY|CALL)\b`)
	// Names and IPs joined with a dot/@/\ ("hr.employees", "10.77.0.9", "DOMAIN\ali"); except those where every part is a single letter ("e.g.").
	reFactDotted = regexp.MustCompile(`[A-Za-z0-9_$#]+(?:[.\\@][A-Za-z0-9_$#]+)+`)
	// Names with an underscore ("QS_USER") and letter+digit names ("SQLNODE02", "E1").
	reFactUnder = regexp.MustCompile(`\b[A-Za-z0-9$#]*_[A-Za-z0-9_$#]+\b`)
	reFactAlnum = regexp.MustCompile(`\b[A-Za-z]+\d+[A-Za-z0-9_]*\b`)
	reFactNum   = regexp.MustCompile(`\d+(?:[.,:]\d+)*`)
	reFactTime  = regexp.MustCompile(`\b\d{1,2}:\d{2}(?::\d{2})?\b(\s*(?:UTC|GMT))?`)
)

// explainSentences: splits the text into sentences; dotted names such as "hr.employees" are not split (a dot ends a sentence only if followed by whitespace or the end).
func explainSentences(s string) []string {
	var out []string
	rs := []rune(strings.TrimSpace(s))
	start := 0
	for i, r := range rs {
		if (r == '.' || r == '!' || r == '?') && (i == len(rs)-1 || rs[i+1] == ' ' || rs[i+1] == '\n') {
			if t := strings.TrimSpace(string(rs[start : i+1])); t != "" {
				out = append(out, t)
			}
			start = i + 1
		}
	}
	if start < len(rs) {
		if t := strings.TrimSpace(string(rs[start:])); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func factNumRe(tok string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[^0-9])` + regexp.QuoteMeta(tok) + `(?:[^0-9]|$)`)
}

var reFactDMY = regexp.MustCompile(`^(\d{1,2})\.(\d{1,2})\.(\d{4})$`)

// factDateInCorpus: a day.month.year form such as "27.11.2026" is not found as it is, since the facts write ISO ("2026-11-27"); it counts as correct if the same date is
// in the facts (2.0.120 lab: a correct first sentence was dropped because of the date format).
func factDateInCorpus(tok, corpus string) bool {
	m := reFactDMY.FindStringSubmatch(tok)
	if m == nil {
		return false
	}
	if strings.Contains(corpus, fmt.Sprintf("%s-%02s-%02s", m[3], m[2], m[1])) {
		return true
	}
	// Alert texts write dates in the house shape ("27 Nov 2026" / "27 Kas 2026"); the corpus is lower case.
	d, err := time.Parse("2.1.2006", m[1]+"."+m[2]+"."+m[3])
	if err != nil {
		return false
	}
	for _, lang := range []string{"en", "tr"} {
		if strings.Contains(corpus, strings.ToLower(humantime.Date(d, lang))) {
			return true
		}
	}
	return false
}

// alertUnsupportedFacts: the verbs, names and numbers in the sentence that are not in the corpus (the lower-case fact text). verbs=false: verbs are not checked.
func alertUnsupportedFacts(sentence, corpus string, verbs bool) []string {
	bad := alertUnsupportedBase(sentence, corpus, verbs)
	seen := map[string]bool{}
	for _, b := range bad {
		seen[b] = true
	}
	for _, b := range append(alertUnsupportedNames(sentence, corpus), alertTimeZoneMismatch(sentence, corpus)...) {
		if !seen[b] {
			seen[b] = true
			bad = append(bad, b)
		}
	}
	return bad
}

func alertUnsupportedBase(sentence, corpus string, verbs bool) []string {
	var bad []string
	seen := map[string]bool{}
	flag := func(tok string) {
		if !seen[tok] {
			seen[tok] = true
			bad = append(bad, tok)
		}
	}
	if verbs {
		for _, v := range reFactVerb.FindAllString(sentence, -1) {
			if !regexp.MustCompile(`\b` + strings.ToLower(v) + `\b`).MatchString(corpus) {
				flag(v)
			}
		}
	}
	rest := sentence
	names := map[string]bool{}
	for _, re := range []*regexp.Regexp{reFactDotted, reFactUnder, reFactAlnum} {
		for _, tok := range re.FindAllString(rest, -1) {
			tok = strings.Trim(tok, ".")
			// A string made only of digits and dots (IP, decimal) is checked like a number.
			numeric := strings.Trim(tok, "0123456789.") == ""
			parts := strings.FieldsFunc(tok, func(r rune) bool { return r == '.' || r == '\\' || r == '@' })
			short := true
			for _, p := range parts {
				if len([]rune(p)) > 1 {
					short = false
				}
			}
			if tok == "" || short && !numeric || names[tok] {
				continue
			}
			names[tok] = true
			if numeric {
				if !factNumRe(tok).MatchString(corpus) && !factDateInCorpus(tok, corpus) {
					flag(tok)
				}
				continue
			}
			if !strings.Contains(corpus, strings.ToLower(tok)) {
				flag(tok)
			}
		}
	}
	// The numbers left after the names and IPs are removed.
	for tok := range names {
		rest = strings.ReplaceAll(rest, tok, " ")
	}
	for _, tok := range reFactNum.FindAllString(rest, -1) {
		if strings.Contains(tok, ":") {
			if !strings.Contains(corpus, tok) {
				flag(tok)
			}
			continue
		}
		plain := strings.NewReplacer(".", "", ",", "").Replace(tok)
		if !factNumRe(tok).MatchString(corpus) && !factNumRe(plain).MatchString(corpus) {
			flag(tok)
		}
	}
	return bad
}

// ---- L3: name and command class check ----

var (
	// Command classes: a class name not in the facts (e.g. "DML" when the evidence has only DCL/DDL) is invented; checked in every sentence (steps included).
	reFactClass = regexp.MustCompile(`\b(DML|DDL|DCL|DQL|TCL)\b`)
	// A name inside quotes: a rule / ticket / object name must be as written in the facts.
	reFactQuoted = regexp.MustCompile("[\"“”'‘’`]([^\"“”'‘’`]{3,60})[\"“”'‘’`]")
	// "Schema Tampering rule", "the Data Export rule": a capitalised name phrase + rule/policy.
	reFactRulePhrase = regexp.MustCompile(`((?:[A-ZÇĞİÖŞÜ][\p{L}\d_]*[ ]+){1,3}[A-ZÇĞİÖŞÜ][\p{L}\d_]*)\s+(?:[Kk]ural\p{L}*|[Pp]olitika\p{L}*|rule|policy)\b|\b(?:rule|policy|kuralı|kural|politikası)\s+([A-ZÇĞİÖŞÜ][\p{L}\d_]*(?:[ ]+[A-ZÇĞİÖŞÜ][\p{L}\d_]*){0,2})\b`)
	// "DCL GRANT change ticket", "DDL request": capitalised word(s) + ticket/request.
	reFactTicketPhrase = regexp.MustCompile(`((?:\b[A-Z][A-Z0-9_]{1,}\b[ ]+){1,3})(?:change[ ]+)?(?:ticket|bilet\p{L}*|talep\p{L}*)\b`)
)

// alertUnsupportedNames: returns the rule/ticket/command class names in the sentence that appear nowhere in the facts.
func alertUnsupportedNames(sentence, corpus string) []string {
	var bad []string
	seen := map[string]bool{}
	flag := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok != "" && !seen[tok] {
			seen[tok] = true
			bad = append(bad, tok)
		}
	}
	for _, c := range reFactClass.FindAllString(sentence, -1) {
		if !regexp.MustCompile(`\b` + strings.ToLower(c) + `\b`).MatchString(corpus) {
			flag(c)
		}
	}
	for _, m := range reFactQuoted.FindAllStringSubmatch(sentence, -1) {
		if !strings.Contains(corpus, strings.ToLower(strings.TrimSpace(m[1]))) {
			flag(m[1])
		}
	}
	for _, m := range reFactRulePhrase.FindAllStringSubmatch(sentence, -1) {
		name := m[1]
		if name == "" {
			name = m[2]
		}
		if name != "" && !strings.Contains(corpus, strings.ToLower(strings.TrimSpace(name))) {
			flag(name)
		}
	}
	for _, m := range reFactTicketPhrase.FindAllStringSubmatch(sentence, -1) {
		name := strings.TrimSpace(m[1])
		if name != "" && !strings.Contains(corpus, strings.ToLower(name)) {
			flag(name)
		}
	}
	return bad
}

// ---- L3: saat dilimi denetimi ----

var (
	// A time in the text: optional date prefix, hour, optional zone suffix (utc/z/gmt, +03, +03:00).
	reTZTime = regexp.MustCompile(`(\d{4}-\d{2}-\d{2}[t ])?(\d{1,2}):(\d{2})(?::\d{2}(?:\.\d+)?)?(?:[ ]*(utc|gmt|z\b|[+-]\d{2}(?::?\d{2})?\b))?`)
	// A zone written at the end of a range with a dated time ("... 18:05 - 2026-11-30 18:15 +03"): the whole range is in that zone.
	reTZRangeEnd = regexp.MustCompile(`^[ ]*[–-][ ]*(?:\d{4}-\d{2}-\d{2}[t ])?\d{1,2}:\d{2}(?::\d{2})?[ ]*(utc|gmt|z\b|[+-]\d{2}(?::?\d{2})?\b)?`)
	reTZName     = regexp.MustCompile(`"(?:time_?zone)"[ ]*:[ ]*"([^"]+)"`)
)

func tzIsUTC(s string) bool {
	s = strings.TrimSpace(s)
	return s == "utc" || s == "gmt" || s == "z" || s == "+00" || s == "+0000" || s == "+00:00" || s == "-00:00"
}

// timeZonesIn: in which zone an hh:mm time is written in the facts (utc: ISO/dated evidence times and those with a UTC/Z suffix; local: free-text times with or without a zone - rule times,
// summary windows with a "+03" suffix).
func timeZonesIn(corpus string, h, m int) (utc, local bool) {
	for _, loc := range reTZTime.FindAllStringSubmatchIndex(corpus, -1) {
		hh, mm := atoiSafe(corpus[loc[4]:loc[5]]), atoiSafe(corpus[loc[6]:loc[7]])
		if hh != h || mm != m {
			continue
		}
		hasDate := loc[2] >= 0
		suffix := ""
		if loc[8] >= 0 {
			suffix = corpus[loc[8]:loc[9]]
		}
		if suffix == "" && hasDate { // the zone at the end of the range
			if rm := reTZRangeEnd.FindStringSubmatch(corpus[loc[1]:min(len(corpus), loc[1]+60)]); rm != nil {
				suffix = rm[1]
			}
		}
		switch {
		case suffix != "":
			if tzIsUTC(suffix) {
				utc = true
			} else {
				local = true
			}
		case hasDate:
			utc = true // evidence table times are UTC
		default:
			local = true
		}
	}
	return
}

func atoiSafe(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// alertTimeZoneMismatch: returns if a time with a zone label in the sentence, such as "HH:MM UTC" or "HH:MM +03", is not written in that zone in the facts
// (2.0.124 lab: a local time was labelled UTC). Unlabelled times pass here; alertLabelTimes adds the label.
func alertTimeZoneMismatch(sentence, corpus string) []string {
	var bad []string
	for _, loc := range reTZTime.FindAllStringSubmatchIndex(strings.ToLower(sentence), -1) {
		low := strings.ToLower(sentence)
		if loc[8] < 0 {
			continue
		}
		h, m := atoiSafe(low[loc[4]:loc[5]]), atoiSafe(low[loc[6]:loc[7]])
		utc, local := timeZonesIn(corpus, h, m)
		if !utc && !local {
			continue // the time is not in the facts at all: the number check already flags it
		}
		suffix := low[loc[8]:loc[9]]
		if tzIsUTC(suffix) && !utc || !tzIsUTC(suffix) && !local {
			bad = append(bad, strings.TrimSpace(sentence[loc[4]:loc[9]]))
		}
	}
	return bad
}

// alertLabelTimes: adds a label to unlabelled times, with their zone in the facts: " UTC" if only UTC evidence times; if only local text
// times, the facts' zone name (time_zone/timezone) or nothing; if both, it is left alone.
func alertLabelTimes(s, corpus string) string {
	zone := ""
	if m := reTZName.FindStringSubmatch(corpus); m != nil {
		zone = m[1]
	}
	low := strings.ToLower(s)
	var b strings.Builder
	last := 0
	for _, loc := range reTZTime.FindAllStringSubmatchIndex(low, -1) {
		if loc[8] >= 0 {
			continue
		}
		h, m := atoiSafe(low[loc[4]:loc[5]]), atoiSafe(low[loc[6]:loc[7]])
		utc, local := timeZonesIn(corpus, h, m)
		add := ""
		switch {
		case local && !utc:
			if zone != "" {
				add = " (" + zone + ")"
			}
		case utc && !local, !utc && !local:
			add = " UTC"
		}
		b.WriteString(s[last:loc[1]])
		b.WriteString(add)
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// alertLabelUTC: the times in the facts are UTC; "UTC" is added to times such as "18:41" in the text (those already labelled are not touched).
func alertLabelUTC(s string) string {
	return reFactTime.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasSuffix(strings.ToUpper(strings.TrimSpace(m)), "UTC") || strings.HasSuffix(strings.ToUpper(strings.TrimSpace(m)), "GMT") {
			return m
		}
		return m + " UTC"
	})
}

// alertFactsCorpus: the lower-case join of the user messages sent to the model (alarm facts + Investigate evidence).
func alertFactsCorpus(reqs ...llm.Request) string {
	var b strings.Builder
	for _, r := range reqs {
		for _, m := range r.Messages {
			b.WriteString(m.Content)
			b.WriteByte('\n')
		}
	}
	return strings.ToLower(b.String())
}

// filterSentences: drops the sentences with an unsupported fact; returns the remaining text and the dropped facts.
func filterSentences(text, corpus string, verbs bool) (string, []string) {
	var keep, bad []string
	for _, s := range explainSentences(text) {
		if b := alertUnsupportedFacts(s, corpus, verbs); len(b) > 0 {
			bad = append(bad, b...)
			continue
		}
		keep = append(keep, s)
	}
	return strings.Join(keep, " "), bad
}

// alertApplyFactCheck: applies the fact check and the UTC label to the model's parsed answer. If no sentence remains in the summary it returns errExplainUnsupported
// (the caller falls back to the rule-based text). note: a visible note if something was dropped.
func alertApplyFactCheck(m alertModelOut, corpus string, tmpl alertExplanation) (alertModelOut, *Loc, error) {
	var dropped []string
	sum, bad := filterSentences(m.Summary, corpus, true)
	dropped = append(dropped, bad...)
	if sum == "" {
		return alertModelOut{}, unsupportedNote(bad, true), fmt.Errorf("%w: %s", errExplainUnsupported, strings.Join(bad, ", "))
	}
	why, bad := filterSentences(m.WhyItMatters, corpus, true)
	dropped = append(dropped, bad...)
	if why == "" {
		why = tmpl.WhyItMatters
	}
	var steps []string
	for _, s := range m.NextSteps {
		if b := alertUnsupportedFacts(s, corpus, false); len(b) > 0 {
			dropped = append(dropped, b...)
			continue
		}
		steps = append(steps, alertLabelTimes(s, corpus))
	}
	for _, s := range tmpl.NextSteps {
		if len(steps) >= 2 {
			break
		}
		steps = append(steps, s)
	}
	out := alertModelOut{Summary: alertLabelTimes(sum, corpus), WhyItMatters: alertLabelTimes(why, corpus), NextSteps: steps}
	if len(dropped) > 0 {
		return out, unsupportedNote(dropped, false), nil
	}
	return out, nil, nil
}

func unsupportedNote(bad []string, all bool) *Loc {
	list := strings.Join(uniqStrings(bad), ", ")
	if all {
		n := Lf("Asistanın metni, kanıtta olmayan bilgi içerdiği için atıldı (%s); kural tabanlı sonuç gösteriliyor.",
			"The assistant's text was dropped because it stated information that is not in the evidence (%s); showing the rule-based result.", list)
		return &n
	}
	n := Lf("Kanıtta olmayan bilgi içeren cümleler çıkarıldı (%s).", "Sentences stating information that is not in the evidence were removed (%s).", list)
	return &n
}
