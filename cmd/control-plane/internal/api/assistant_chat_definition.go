// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Definition questions on the built-in local model (2.0.141, lab build 16). "What is a failed login?" became a failed-logins query over the default year and ended after 125 s with a query timeout. A
// question that asks what a CONCEPT is does not ask for the customer's data: it goes straight to the plain answer (assistant_chat_plain.go). The test is one table of patterns at the start or the end of
// the message, and the message must carry no measure word, no time and no value of its own (a number, an address, a name with a digit): "What is the number of failed logins today?" and "what are the top
// users" are data questions.

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

// askDefinitionWhatIs: "what is / are (a|an|the) <a short noun phrase>"; a phrase with a preposition ("failed logins OF user X", "tables IN schema Y") names something of the customer's data (askDefinitionPrepRe).
var askDefinitionWhatIs = regexp.MustCompile(`^(what is|what are|whats)\s+(a|an|the)?\s*[a-z][a-z' -]*$`)
var askDefinitionPrepRe = regexp.MustCompile(`\b(of|for|in|on|by|from|with|at|to|than|since|during|about|per)\b`)

// askDefinitionPatterns: how a definition question starts or ends (folded text). EN at the start, TR at the end (the Turkish question word comes last).
var askDefinitionPatterns = []*regexp.Regexp{
	// English
	askDefinitionWhatIs,
	regexp.MustCompile(`^what does\s+.+\s+mean$`),
	regexp.MustCompile(`^(explain|define)\b`),
	regexp.MustCompile(`^(the )?meaning of\b`),
	regexp.MustCompile(`\bmeaning of\s+(a|an|the)?\s*[a-z][a-z' -]*$`),
	regexp.MustCompile(`^((what is|whats) )?(the )?difference between\b`),
	// Turkish
	regexp.MustCompile(`\bnedir$`),
	regexp.MustCompile(`\bne demek$`),
	regexp.MustCompile(`\bne anlama gelir$`),
	regexp.MustCompile(`\bne anlama geliyor$`),
	regexp.MustCompile(`\bacikla$`),
	regexp.MustCompile(`\barasindaki fark(i)?( nedir)?$`),
}

// askDefinitionMeasureRe: a word that makes the message a data question even when it fits a pattern (a count, a list, a ranking, a person or time question).
var askDefinitionMeasureRe = regexp.MustCompile(`\b(number of|how many|how much|count|total|average|top|most|least|first|last|latest|newest|oldest|list|show|which|who|whom|whose|when|where|` +
	`kac|sayisi|adet|toplam|ortalama|en cok|en fazla|en az|ilk|son|goster|listele|hangi|hangisi|kim|kimler|kimin|nerede|ne zaman|bugun|dun|today|yesterday|tonight|this week|last week)\b`)

// isDefinitionQuestion: the message asks what a concept is or means (and nothing about the customer's data). A follow-up ("and what is a failed login?") is never one: the follow-up rule runs first.
func isDefinitionQuestion(q string) bool {
	q = strings.TrimSpace(q)
	if q == "" || hasFollowCue(q) {
		return false
	}
	f := askFold(q)
	f = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '?' || r == '.' || r == ',' || r == '!' || r == ':' || r == ';' || r == '"' || r == '“' || r == '”' {
			return -1
		}
		return r
	}, strings.ReplaceAll(f, "'", "")))
	f = strings.Join(strings.Fields(f), " ")
	if f == "" || len(strings.Fields(f)) > 12 {
		return false
	}
	// A value of its own (a number, a date, an address, a name with a digit) or a time the parser reads: a data question.
	if strings.IndexFunc(f, unicode.IsDigit) >= 0 {
		return false
	}
	if _, _, ok := questionTimeRange(q, time.Now().UTC()); ok {
		return false
	}
	if askDefinitionMeasureRe.MatchString(f) {
		return false
	}
	for _, re := range askDefinitionPatterns {
		if re.MatchString(f) {
			if re == askDefinitionWhatIs && askDefinitionPrepRe.MatchString(f) {
				continue
			}
			return true
		}
	}
	return false
}
